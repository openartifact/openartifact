<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: be9d4d52de4bd41c9f35050fd5d2204edd01556fb4439c61e39b3e0eac996dce -->

# 设计:格式插件与通用软件包表

> 简体中文 · [English](../../design/format-plugins.md)

> **开发者内部设计记录。** 本页说明格式插件与通用软件包表为何是现在这个样子。运行 OpenArtifact 时并不需要读它;要新增格式见[新增格式](../../development/adding-a-format.md)。

状态:已在 0.15 中实现(issue [#332](https://github.com/openartifact/openartifact/issues/332),第 1 项)。本页是正式设计:模式契约、哪些变成了数据、哪些仍是代码、升级路径与取舍。

目标:新增一个包格式只需约十个文件,无需改动任何 union 查询、触发器、回收站规格、恢复条目或穷尽性测试。

0.15 之前,一个格式的代价是:

- 一张表(或两张);
- 约 21 处枚举里的一个分支:列表、计数、目录、详情、用量、安全、blob 引用、分层存储、回收站、配额、清理、快照与备份、晋级、恢复日志、联邦、搜索等;
- 约 24 个 `quota_pending_*` 函数,每个带三个触发器;
- 每个按格式分支的 `switch` 旁边都有一个 `format_exhaustive_test.go`;
- 每个子系统都有一份手工维护的清单,它会悄悄过时。ansible 格式改动了 120 个文件;`auditPackageKinds` 漏掉了 Nix,`finishRoutes` 漏掉了 apk 的 Webhook 发布器。

解决方案分两半,一并交付:

1. **通用软件包表**(`packages`、`package_versions`、`package_files`、`package_tags`)保存除 docker 之外所有格式的数据。凡是跨格式的功能都直接一次性读取它们,而不是为每个格式 union 一组表。
2. **格式插件**(`internal/format/plugin`)是格式所做的唯一一处注册:托管路由、分析钩子(依赖、许可证、PURL、清单)、客户端配置、代理与组合钩子、生命周期钩子以及存储描述符。接口的每个方法都是必填的,所以漏掉一个能力会变成编译错误。那些只为找出遗漏 switch 分支而存在的穷尽性测试已删除。

## 范围

| 纳入 | 排除(保持专用) |
|---|---|
| ansible, apk, cargo, composer, conan, conda, deb, go, helm, ivy, maven, npm, nix, nuget, pacman, pub, pypi, raw, rpm, rubygems, sbt, terraform | **docker** |

**为什么 docker 保持专用。** docker 是一张对象图,不是一份软件包清单。manifest、层 blob、referrer(`subject_digest`)、上传会话、GC 咨询锁(`docker-repo:<id>`)、跨仓库挂载以及手写的联邦编解码器,全都依赖专用的 `docker_*` 表。列表单元是标签,不是文件。把它并进来是另一项更大的改动。

Docker 是每个跨格式子系统中的**唯一显式特例**:列表、用量、blob 引用、回收站、配额、分层存储、清理、搜索、恢复、备份、晋级与联邦。它按格式名 `docker` 选择,从不按描述符选择。

## 通用表

这些表由 `migrations/001_baseline.sql` 创建(见[基线与升级](#基线与升级))。它们全部被恢复日志记录,并有 `update_updated_at` 触发器。下面的名称、类型与索引是每个类型化存储和每个子系统编写代码时所依据的契约。

```sql
-- One row per logical package of a repository (maven group:artifact, npm @scope/name, deb name, ...).
CREATE TABLE packages (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    repository_id uuid        NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    format        varchar(16) NOT NULL,           -- = repositories.format, denormalised for partial indexes
    name          text        NOT NULL,           -- listing/display name (what the UI and search show)
    name_key      text        NOT NULL,           -- identity inside the repository (normalised name); = name when the format does not normalise
    attrs         jsonb       NOT NULL DEFAULT '{}',  -- identity parts and package-level facts (maven group_id/artifact_id, npm scope, apk branch/repo, terraform kind)
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_packages_name ON packages (repository_id, name_key);
CREATE INDEX idx_packages_name_trgm ON packages USING gin (name gin_trgm_ops);

-- One row per version incarnation. Soft-deleted with its files (see Lifecycle).
CREATE TABLE package_versions (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    package_id    uuid        NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    repository_id uuid        NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    version       text        NOT NULL,           -- display version
    version_key   text        NOT NULL,           -- identity inside the package: = version, or version plus the coordinates the format keys on
                                                  -- (deb/rpm/conda: arch, release, build, component, ...). Also the text cleanup policies rank by.
    metadata      jsonb       NOT NULL DEFAULT '{}',  -- the format's version-level facts (cargo description/keywords/yanked, npm manifest, ...)
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    deleted_at    timestamptz,
    deleted_by    text                            -- the principal name (user, token, federation:<peer>)
);
CREATE UNIQUE INDEX uq_package_versions_live ON package_versions (package_id, version_key) WHERE deleted_at IS NULL;
CREATE INDEX idx_package_versions_pkg ON package_versions (package_id, created_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX idx_package_versions_repository ON package_versions (repository_id);  -- also serves the repository's FK cascade
CREATE INDEX idx_package_versions_version_trgm ON package_versions USING gin (version gin_trgm_ops) WHERE deleted_at IS NULL;
CREATE INDEX idx_package_versions_deleted ON package_versions (package_id) WHERE deleted_at IS NOT NULL;

-- One row per stored file. The unit of listing, trash, quota, blob references and scan ids.
CREATE TABLE package_files (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),   -- the artifact id
    version_id     uuid        NOT NULL REFERENCES package_versions(id) ON DELETE CASCADE,
    repository_id  uuid        NOT NULL REFERENCES repositories(id) ON DELETE CASCADE,
    path           text        NOT NULL,          -- repository-wide locator, unique while live; also the tiering path_glob subject
    filename       text        NOT NULL,          -- what a client downloads
    blob_id        uuid        REFERENCES blobs(id) ON DELETE RESTRICT, -- NULL only for files that have no blob (a go.mod file carries its text in attrs)
    size_bytes     bigint,                         -- declared size; wins over the blob's when set (rpm, rubygems)
    role           text        NOT NULL DEFAULT 'primary',  -- 'primary' counts as one artifact for quota; any other role (go mod, signature) counts 0
    listed         boolean     NOT NULL DEFAULT true,       -- true: a unit of the repository listing
    arch           text        NOT NULL DEFAULT '',  -- platform qualifier shown by the listing (arch, platform, python tag, os_arch, scala version, classifier)
    part           text        NOT NULL DEFAULT '',  -- extra retention-partition suffix (deb distribution, maven snapshot flag); '' for most formats
    attrs          jsonb       NOT NULL DEFAULT '{}',  -- file-level facts: listing extras (release, epoch, build_time, installed_size), per-format keys
    checksums      jsonb       NOT NULL DEFAULT '{}',  -- {"sha1":..,"md5":..,"shasum":..,"integrity":..} for checksum search; sha256 is the blob's
    unit_key       text,                           -- federation unit key when the unit is the file (or the version's primary file)
    download_count bigint      NOT NULL DEFAULT 0,  -- journal Exclude; federation ignores it
    last_downloaded_at timestamptz,                -- written with download_count; journal Exclude; federation ignores it
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    deleted_at     timestamptz,
    deleted_by     text
);
CREATE UNIQUE INDEX uq_package_files_path       ON package_files (repository_id, path text_pattern_ops) WHERE deleted_at IS NULL;   -- equality, ON CONFLICT (repository_id, path) and prefix listing
CREATE INDEX idx_package_files_listing          ON package_files (repository_id, created_at DESC, id) WHERE deleted_at IS NULL AND listed;
CREATE INDEX idx_package_files_version          ON package_files (version_id);
CREATE INDEX idx_package_files_repository       ON package_files (repository_id) INCLUDE (id, deleted_at, arch, listed);   -- the repository's FK cascade; covers the ETag stamp queries (index-only)
CREATE INDEX idx_package_files_filename         ON package_files (repository_id, filename) WHERE deleted_at IS NULL;
CREATE INDEX idx_package_files_blob             ON package_files (blob_id) WHERE blob_id IS NOT NULL;   -- full: a trashed row still pins its blob
CREATE INDEX idx_package_files_trash            ON package_files (repository_id, deleted_at) WHERE deleted_at IS NOT NULL;
CREATE INDEX idx_package_files_sha1             ON package_files ((checksums->>'sha1'))   WHERE checksums ? 'sha1'   AND deleted_at IS NULL;  -- likewise md5 and shasum
CREATE INDEX idx_package_files_unit             ON package_files (repository_id, unit_key) WHERE unit_key IS NOT NULL AND deleted_at IS NULL;

-- Mutable named pointers to versions (npm dist-tags; the next format with channels).
CREATE TABLE package_tags (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    package_id uuid        NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    tag        text        NOT NULL,
    version    text        NOT NULL,   -- a version string, resolved at read time (a tag may name a trashed version)
    unit_key   text,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (package_id, tag)
);
CREATE INDEX idx_package_tags_unit ON package_tags (unit_key) WHERE unit_key IS NOT NULL;
```

由此得出的设计规则:

- **插件负责计算,子系统负责读取。** 跨格式子系统所需的、原本要按格式求值的每一项(列表名称、文件名、尺寸规则、arch、分层存储路径、搜索名称、保留期分区、联邦单元键),都是*存储发布时写入的列*,而不是读取时的 `CASE format`。因此子系统里不含任何格式名。
- **`package_files.id` 就是制品 id。** 列表 id、`GET/DELETE /packages/{id}`、`TrashRef{Kind,ID}`、`artifact_refs.artifact_path`、`vex_statements.artifact_id`、`release_bundle_items`、`audit_logs.resource_id`、恢复行键以及按 id 扫描的结果,指向的都是某一行 `package_files`。对于以版本为单元的格式(cargo、helm、nuget、npm、go 等),id 由该版本的主文件承载;go module 的 `.mod` 文件是额外的文件,`listed = false`。
- **两个存活期间唯一的键取代了 24 个按格式的键:** 版本上的 `(package_id, version_key)` 与文件上的 `(repository_id, path)`。存储把格式的自然键渲染进 `version_key` 与 `path`:
  - rpm: `version-release:epoch|arch` 与 `name-version-release.arch.rpm`;
  - conda: `version-build|platform` 与 `platform/filename`;
  - conan: `version@user_channel#rrev` 与 `name/version@user_channel#rrev/[<package_id>#<prev>/]<filename>`;
  - maven: `version[#snapshot_ts-build]` 与仓库路径。

  软删除的重复项仍然合法,因为两个索引都是部分索引。写入时冲突是 `database.ErrDuplicate`(消息里含 "already exists");恢复时冲突是 `ErrTrashConflict`。
- **一个版本存活的充要条件是它有存活的文件。** 把文件移入回收站会给该文件打上相同的 `deleted_at`/`deleted_by`,并且当没有存活文件剩下时,也给版本打上;恢复一个文件时,若存在相同 `version_key` 的存活版本(合并),则把它重新挂到该版本上,否则复活它自己的版本。清空最后一个文件会删除该版本,清空最后一个版本会删除该软件包。
- **计数。** 一个仓库的制品数是 `role = 'primary'` 的存活或已移入回收站的 `package_files` 数量;字节数是所有文件 blob 大小之和。软删除不释放任何东西;硬删除与清空会释放,通过 `quota_pending` 协议(`package_files` 上的基线触发器只按精确的 `(size, count)` 消费或排队预留项)。存储是**按文件**预留的:一个 go module 预留 `(zip size, 1)` 与 `(go.mod size, 0)`。
- **`size_bytes`** 为 NULL,除非格式自己的尺寸必须优先于 blob 的尺寸(rpm 的 `package_size`、rubygems 的 `size`);列表计算 `COALESCE(size_bytes, blob.size_bytes, 0)`。
- **易变状态通过点名的方式排除在日志与联邦之外**:`download_count` 与 `last_downloaded_at`(日志 `Exclude`,从不复制)以及 npm 的 `packages.attrs` 键 `latest_version` 与 `packument_stale`(从不复制;日志记录 `packument_stale`,因为它只能按整列排除)。

### 保留的附属表与专用表(每张都有理由)

附属表扩展 `package_files`(`id uuid PRIMARY KEY REFERENCES package_files ON DELETE CASCADE`;该列名为 `id`,因为日志触发器以它为键)。它只放无法搭乘 `attrs`/`metadata` 的东西:一个外键、该格式自己的查询所需的索引,或必须留在窄列表行之外的批量数据。它随父表一起记入日志(父表在前),一起备份与晋级,且只被该格式自己的存储读取。没有任何跨格式代码读取附属表。

| 表 | 格式 | 为何保持独立 |
|---|---|---|
| `conan_files (id, package_id, package_revision)` | conan | 二进制软件包通过包含 `package_id` 与 `package_revision` 的 8 列键寻址;查找需要类型化的列。 |
| `deb_files (id, distribution_id, component_id, control_fields)` | deb | 指向发行版图的外键、按发行版的清理分区与元数据生成;`control_fields` 是批量数据(日志排除)。 |
| `maven_files (id, classifier, extension, snapshot_timestamp, snapshot_build_number, is_snapshot, md5, sha1, sha512)` | maven | snapshot 排序、`maven-metadata.xml` 生成与最新 snapshot 保留期保护,都需要类型化、有索引的坐标与摘要。 |
| `pacman_files (id, file_list, signature, signature_source, signature_key)` | pacman | `file_list` 为 NULL 表示"尚未从软件包中读取",并驱动 worker 的反连接;它很大且可推导,因此日志排除它(以及 `signature`)。 |
| `rpm_files (id, header_start, header_end, rpm_extra)` | rpm | `rpm_extra`(文件列表、changelog、依赖)每行数 MB,且只被 repodata 生成读取;按原样复制,从不重新解析(重新解析会重读每个软件包 blob)。日志排除。 |
| `debian_distributions`, `debian_components`, `debian_architectures` | deb | 生成 `Release` 文件所依据的发行版图;是仓库范围内的状态,不是软件包行。deb 备份描述符的伴随表。 |
| `rpm_repos` | rpm | 按仓库的 repodata 状态(`metadata_stale`、基础 arch)。 |
| `apk_signing_keys`, `nix_signing_keys` | apk, nix | 按仓库的签名密钥;绝不是软件包数据。 |
| `nix_pending_nars` | nix | 等待各自 narinfo 的 NAR 的暂存行;它们钉住 blob,但不是软件包。 |
| `group_metadata_state`, `group_package_owners` | 组合仓库 | 生成的组合元数据的仓库级状态;没有软件包行。 |
| `docker_blobs`, `docker_blob_images`, `docker_manifests`, `docker_manifest_refs`, `docker_tags`, `docker_uploads` | docker | 见[范围](#范围)。 |

### 各格式映射

`P` = `packages`,`V` = `package_versions`,`F` = `package_files`。各格式精确的列到 JSON 映射,见其 `internal/database/pkg_<format>.go` 的文档注释;本表只是概览。

| 格式 | 粒度 | P name(`name_key`) | V `version_key` | F path / arch / 说明 |
|---|---|---|---|---|
| ansible | 1 V, 1 F | `namespace.name` | version | filename;deps 与 `requires_ansible` 在 `V.metadata` |
| apk | 1 V, 1 F | `branch/repo/name` | `version\|arch` | `branch/repo/arch/name-version.apk`, arch |
| cargo | 1 V, 1 F | name(`name_key` = `lower(name)`) | version | `name-version.crate`;`yanked` 在 `V.metadata`;单元键 `name@version` |
| composer | 1 V, 1 F | `vendor/package` | `version_normalized` | 合成的 zip 名称;`composer_json` 在 `V.metadata` |
| conan | V per recipe revision, F per file | name | `version@user_channel#rrev` | role 按文件;只有 recipe manifest(`''`/`conanmanifest.txt`)是 `listed`,其 `filename` 是完整引用(真正的名字是 `attrs.filename`);`conan_files` |
| conda | V per build and platform, F per extension | name | `version-build\|platform` | `platform/filename`, arch = platform;`depends` 按顺序保留 |
| deb | 1 V, 1 F | name | `version\|arch\|<component id>` | pool 路径,arch,part = distribution id;`deb_files` |
| go | one V; F = zip (primary, listed) + `.mod` (role `mod`, unlisted) | module path | version | `module/@v/version.zip`;`go_mod_content` 在 `.mod` 行的 `attrs` 里;单元键 `module@version` 在 zip 上 |
| helm | 1 V, 1 F | name | version | `name-version.tgz`;单元键 `name@version` |
| ivy | V per revision, F per artifact | `organisation:module` | revision | `organisation/module/revision/artifact` |
| maven | V per version (a snapshot build is its own V), F per file | `group:artifact`, `attrs{group_id,artifact_id}` | `version[#snapshot_ts-build]` | 仓库路径(= 单元键);arch = classifier;part 对 snapshot 为 `true:<version>`,对 release 为 `false`;`maven_files` |
| npm | P per package, V per version, F = tarball | `@scope/name` | version | `full_name/-/filename`;单元键 `full_name@version`;`checksums{integrity,shasum}`;manifest 在 `V.metadata`;dist-tag 在 `package_tags`(单元键 `full_name#tag`);`packument_stale`、`latest_version` 在 `P.attrs` |
| nix | 1 V, 1 F | name | store hash | `<hash>.narinfo` |
| nuget | 1 V, 1 F | package id(`name_key` = `lower(id)`) | version | `id.version.nupkg`;单元键 `package_id@version` |
| pacman | 1 V, 1 F | name | `version\|arch` | filename, arch;`pacman_files`;md5 在 `F.attrs` |
| pypi | V per release, F per distribution file | normalised name | version | filename;arch = python tag;单元键 `name/version/filename` |
| raw | one P+V+F per path | the path | `''` | 该路径(= 单元键) |
| rpm | 1 V, 1 F | name | `version-release:epoch\|arch` | `name-version-release.arch.rpm`(epoch 非零时带 `<epoch>:` 前缀),arch;`size_bytes = package_size`;`rpm_files` |
| rubygems | 1 V, 1 F | name | `version[-platform]` | `name-version[-platform].gem`, arch = platform;`size_bytes = size` |
| sbt | V per version, F per file | `group:artifact` | version | filename, arch = scala version |
| terraform | modules 1:1; providers V per version, F per os/arch | `modules/name/system`, `providers/type` (`attrs.kind`) | version | module 归档 / provider zip;arch = `os_arch` |

## 基于通用表的跨格式子系统

| 子系统 | 之前 | 之后 |
|---|---|---|
| 列表与计数:`ListRepoComponents`、`…ByName`、`CountRepoComponents`、`GetRepoComponentBlob`、`ResolveComponentNames` | 每个 22 个分支,按 `package-listing.md` 分两级 | **一个通用分支**基于 `package_files`(listed、存活),外加两个伪分支:docker 标签与代理缓存条目;见表格下方 |
| 目录汇总、`catalog_detail`、`repo_usage`、发现项名称匹配 | 按表分支 | 一个基于 F/V/P 的分支。制品详情是一个**数据描述符**(`storage.Detail`:每个显示字段位于 `p`、`v`、`f`、校验和、附属表还是兄弟文件,以及 `internal/api` 中某个依赖解码器的名字),由一个纯函数解析;没有按格式的 Go 解码 switch。 |
| blob 引用(`blobRefSpecs`)、分层存储 | 26 个条目 | `package_files.blob_id`,外加拥有 blob 列的 docker 表与附属表。分层存储的 `path_glob` 匹配 `package_files.path`。 |
| 回收站(24 个规格)、恢复、清空、列表 | 按种类的表规格 | 在 `package_files` 上带版本打戳的通用文件范围操作。`storage.Trash` 携带按格式的 kind 字符串、范围(`ScopeFile`,go 则为 `ScopeVersion`:zip 会带上 `.mod`)、名称/版本显示表达式、再生成键以及 npm 钩子。Docker 有自己的路径(`trash_docker.go`)。 |
| 配额 | 24 个函数 × 3 个触发器 | 一组作用于 `package_files`(以及 `docker_blobs`)的函数,`role = 'primary'` 计为一个制品 |
| 保留期清理 | 每个格式一个 `formatTable` | 通用的 `DENSE_RANK`,基于 `storage.Cleanup` 的 `(partition, version expression)`;保护(`ProtectExpr`)是编译期 SQL 片段(npm 已打标签的版本、最新的 maven snapshot build);删除走通用的回收站/硬删除路径。 |
| 搜索与校验和搜索 | 23 个分支的 `UNION ALL` | 一个查询基于 F/V/P(+ docker 标签);sha256 按 blob,sha1/md5 走 `checksums` 表达式索引。 |
| 晋级 | 17 个 `rowSpec` + 6 个专用晋级器 | **一个**晋级器复制 P/V/F、附属表行与 npm 标签,由 `storage.Promotion` 参数化。 |
| 备份 | 带 22 个 case 的 `exportFormatTables`,39 个恢复函数 | 一组 `package_rows/<repo>/<table>.jsonl`,对应 `packages`、`package_versions`、`package_files`、`package_tags` 以及描述符的附属表与伴随表。归档版本 **2.0**。 |
| 恢复日志 | 39 个表条目与触发器 | 由 `recovery.NewRegistry()` 从通用表、已注册描述符的 `SideTables` 以及 docker 表构建的注册表;sidecar magic **2**。 |
| 联邦 | 11 个捕获触发器,9 个按格式的编解码器 | `package_files`、`package_versions`(update)与 `package_tags` 上的捕获触发器;一个由 `storage.Federation` 参数化的通用编解码器;docker 保留自己的编解码器。**协议 2。** |

通用列表分支的工作方式:第 1 级从 `idx_package_files_listing` 按 `(created_at DESC, id)` 取前 `limit+offset` 个文件,只有在设置 `format_filter`、`name_filter` 或 `q` 时才连接 V 与 P。第 2 级按主键解析该页的 name、version 与 blobs。`ResolveComponentNames` 没有 deleted 或 listed 过滤,所以已移入回收站的行仍能解析。

## 插件

`internal/format/plugin` 定义接口与注册表。`internal/formats` 列出各个注册:每个格式一个文件,`registrations()` 里各占一行,没有 `init()`。

- 插件层位于各库**之上**。`proxy`、`group`、`vuln`、`sbom`、`pkgdeps`、`licensemeta`、`presign` 之类从不导入它。
- `formats.Register()` 把每个注册*推送*进各叶子注册表(`proxy.Register`、组合、分析与生命周期钩子、`storage.Register`),所以库查自己的注册表,而不是查插件。
- 每个需要这些钩子的二进制与测试二进制,都在 `main` 或 `TestMain` 里调用 `formats.Register()`(幂等)。
- `internal/formats` 不得导入 `internal/api`、`internal/worker` 或 `internal/middleware`。

```go
// Format is the one registration a package format makes. Every method is required:
// a format without a capability returns the explicit zero value (plugin.NoProxy,
// plugin.NoGroup, plugin.NoAnalysis, lifecycle.None), never nil.
type Format interface {
    Name() string                          // = repotype.Spec.Name = repositories.format
    Hosted(*Deps) (Hosted, error)          // the hosted-repository handler and its routes
    Analysis() Analysis                    // Manifest, Deps, License, Vuln, SBOM hooks
    ClientSetup() clientsetup.Builder      // "Use this repository" snippets
    Proxy() Proxy                          // NoProxy or ProxyOf(hooks)
    Group() Group                          // NoGroup, FirstHitGroup or GroupOf(hooks)
    Lifecycle() lifecycle.Hooks            // Stale, Removed, Restored: metadata refresh outside the handler
    Storage() storage.Storage              // how the generic engines treat the format's rows
}
```

`plugin.Definition{ID, NewHosted, Supply, Snippets, Mirror, Merge, Meta, Store}` 是大多数格式使用的表格式。托管处理器的可选能力通过接口发现:`Guarded`、`APIRouted`、`PublicRouted`、`WriteRouted`、`PutRouted`。

- 路由挂载在何处由 `repotype.Spec.Mount` 决定(`Shared`、`Guarded`、`Isolated`、`Dispatcher`、`OCI`)。
- 注册顺序就是共享 `/repos/{name}` 子路由的优先级。出现新的路由形态冲突时,`TestSharedRouteClashesAreKnown` 会失败。
- `TestRegistrationsMatchSpecs` 断言已注册集合等于 `repotype.Names()`,并且 `Spec.Proxy`、`Spec.Group` 与 `Spec.Federation` 与各注册一致。

### 存储描述符

`internal/format/storage` 是一个叶子包(只依赖标准库与 `internal/registry`),所以数据库、worker、搜索、晋级、联邦、备份与恢复都能读取它而不产生循环。每个字段的零值都是通用默认值;格式只声明与之不同的部分。

| 字段 | 说明 | 与默认值不同的取值 |
|---|---|---|
| `Trash{Kind, Scope, NameExpr, VersionExpr, RegenKeys, OnTrash, OnRestore, OnPurge}` | API 回收站种类(每个格式一个)、单元范围、基于 `f`、`v`、`p` 的显示表达式、再生成键、钩子 | go 的 `Scope: ScopeVersion`;npm 钩子(在移入回收站、恢复与清空时 `UPDATE packages SET updated_at = now()`:packument 的 ETag;删除被清空版本的 `package_tags`);maven 的 `RegenKeys` = group id 与 artifact id;conda/rpm/deb/conan/raw 的 `VersionExpr`;rubygems、apk、terraform、ivy、sbt、pypi、raw、conda 的 `NameExpr` |
| `Cleanup{Partition, VersionExpr, ProtectExpr}` | 什么算作"同一个软件包",以及什么受到保护 | 默认分区 `p.id, f.arch, f.part`;maven 的 `p.id, f.part` 与最新 snapshot 保护;npm 保护已打标签的版本;pypi 为 `p.id`;raw 为路径目录;conan 按 `split_part(version_key,'#',1)` 排序(revision 不是版本);apk/deb/pacman/rpm/rubygems 按 `split_part(version_key,'\|',1)` 排序;conda 去掉 platform |
| `Federation{Unit, Tags, TouchPackage, StaleAttr, LocalPackageAttrs}` | nil = 不参与联邦 | cargo、helm、nuget、go:`UnitVersion`;raw、pypi、maven:`UnitFile`;npm:`UnitVersion` + `Tags` + `TouchPackage` + `StaleAttr: packument_stale` + `LocalPackageAttrs: latest_version, packument_stale` |
| `Detail{Summary, Description, License, Homepage, MD5, SHA1, Info[], Deps, Decoder}` | 制品详情页从哪里读取每个字段(`p`, `v`, `f`, `c`hecksums, `s`ide table, `k` columns, `m` sibling file) | 仅数据;依赖 `Decoder` 是 `internal/api` 里的一个名字(`npm-manifest`、`cargo-metadata`、`go-mod` 等) |
| `Promotion{WholeVersion, SharedVersion, Tags, Regen, Licenses, PackageAttrs, VersionKey, Part, Collide, Prepare, AfterCopy, SideSet}` | 单个晋级器如何复制行 | go、conan 为 `WholeVersion`;conan、maven、ivy、sbt、terraform、pypi 为 `SharedVersion`;npm 为 `Tags` + `AfterCopy`(latest 标签、packument 陈旧);deb 为 `Prepare`(目标发行版、component、architecture)+ `VersionKey` + `Part` + `SideSet` + `Collide`;rpm 为 `Collide` + `AfterCopy`(陈旧标志);`Licenses` 用于 ansible、cargo、composer、conda、npm、pypi、rpm、apk、pacman、rubygems;不带它的格式(helm、nuget、maven、ivy、sbt)通过 `promote.LicenseSource` 从软件包文件读取 |
| `Backup{Companions, Regen}` | 恢复时必须先引入的表,以及要再生成的已生成元数据 | deb:`debian_*` 伴随表与 `RegenDeb`;`Regen` 用于 rpm、apk、maven、npm、pacman |
| `SideTables []SideTable{Name, Exclude, Refs}` | 该格式的附属表,父表在前 | conan 的 `conan_files`;deb 的 `deb_files`(排除 `control_fields`,引用 distribution 与 component);maven 的 `maven_files`;pacman 的 `pacman_files`(排除 `file_list`);rpm 的 `rpm_files`(排除 `rpm_extra`) |

未注册的格式没有描述符,通用引擎会拒绝它(`ErrTrashUnknownKind`、`ErrNoStorageDescriptor`、`ErrUnsupportedFormat`),而不是去猜测。

### 哪些变成数据,哪些仍是代码

| 决策点(每一处按格式分支的地方) | 之后 |
|---|---|
| 路由器挂载、`SetPublisher` 列表、REST 上传路由、上传指标路由 | 对注册表的一次循环;挂载位置来自 `Spec.Mount`;守卫与额外路由是托管值的可选能力 |
| proxy `formatServer`、`Immutable`、元数据/blob 谓词、预签名 blob 路径 | `Proxy` 钩子,注册进 proxy 包 |
| 组合 `serveMerged`、`packageRef`、托管优先的软件包探测 | `Group` 钩子;探测读取 `packages` |
| worker 在陈旧/恢复/移除后的元数据刷新、gpg 密钥刷新 | `Lifecycle` |
| `pkgdeps`、`licensemeta`、`vuln` 的 PURL/Trivy、`sbom` 的 PURL、`ai/manifest` | `Analysis` |
| `clientsetup.builderFor` | `ClientSetup()` |
| 制品详情解码器 | `storage.Detail`(数据)+ 具名解码器 |
| 回收站种类与规格、清理表、联邦编解码器、晋级行、备份恢复函数、恢复表清单 | `storage.Storage` |
| 列表、用量、配额、分层存储、搜索、blob 引用 | 各一个通用查询;没有格式名 |

仅用于钉住这些分支之一的测试已删除(`format_exhaustive_test.go`、`TestPackageTablesInUnions`、旧的列表等价性 oracle 等)。守护真正的按格式*决策*的测试保留(`TestRegistrationsMatchSpecs`、`TestTrashKindsComeFromDescriptors`、`TestCleanupFormatSupported`、`TestGroupMetadataCoversEveryFormat`)。

### 仍然保留的显式分支及原因

这些之所以仍是代码,是因为它们的分支执行的是真正不同的代码,或者依赖方向不允许变成数据:

- **Docker,每个引擎一次**(列表、用量、blob 引用、回收站、配额、分层存储、清理、搜索、备份、晋级、恢复、联邦):专用表。
- `cmd/server` 的 `restUploadHandlers()`:REST 上传处理器位于 `internal/api`,而 `internal/formats` 不得导入它;该 map 以格式名为键。
- `cmd/server/app_scan.go`:为只有 worker 的进程直接构建 docker 处理器。
- `repodispatch`:conan 的只读会话检查。
- Worker 的 `group_metadata.go`:按格式的合并元数据构建器(deb、rpm、pacman、apk)。
- 恢复或晋级后的元数据再生成按 `storage.RegenKind` 分支(`deb`、`rpm`、`apk`、`maven`、`npm`、`pacman`):再生成器是不同的代码。
- `cmd/server/federation.go` 的 `regenNotifier`:maven 与 npm 的通知需要按格式的键。
- `api/vuln_distro.go`(deb/rpm 发行版检测)与 `server.go` 的 `quarantineKeys`(处理器路径写法)。
- 重建的 npm packument 循环。

新格式要加的其他一切,都只是某个描述符里的一行表数据。

## 基线与升级

**没有原地数据迁移。** 0.15 只提供一个被压缩的 `migrations/001_baseline.sql`,它取代 0.x 系列的 001-099 号迁移,并直接创建通用表。这是有意为之:对每一张软件包表做 expand/backfill/switch/contract 迁移(在 25 张旧表上建镜像触发器、分批回填、旧表可以删除前还要多一个发行版),与干净的模式相比被否决,因为数据可以从仓库已经提供的内容精确复现,而那种迁移会让两套模式并存一个发行版。

- **升级路径。** 在**空**数据库上启动 0.15,再用 `oa import openartifact` 从运行中的 0.14 服务端复制数据(REST 下载,然后按格式正常上传,因此每一行都通过新的存储重建)。操作手册:[docs/migration/openartifact.md](../migration/openartifact.md#操作手册014-到-015)。用户可见的流程与行为变化见[升级](../getting-started/upgrading.md#0150)。
- **0.14 数据库上的 0.15 二进制会拒绝启动**,报 `database.ErrLegacySchema`:`schema_migrations` 里是 0.15 不提供的迁移,而不是 `001_baseline.sql`。错误消息会点名 `oa import`。
- **0.14 的备份归档会被拒绝**(归档版本现在为 `2.0`;错误会指向 `oa import`)。**0.14 的恢复 sidecar 会被拒绝**(`SidecarMagic` 为 2;`recovery.ErrSidecarLegacy`,报告在 `Report.SidecarsLegacy` 里;只找到旧式 sidecar 的重建会失败)。**联邦协议 2** 会拒绝协议 1 的对等节点("请把该对等节点升级到 0.15 或更高");升级所有成员。
- **id 不会保留。** 文件会得到新的 `package_files.id`。恢复会按 `md5(repoID||oldID)::uuid` 重新推导 id。扫描结果、VEX 决策、属性与审计历史不会被 `oa import` 携带(见操作手册的"哪些内容无法获取")。
- **未来的迁移沿用基线。** 每个都取 `migrations/` 里下一个空闲编号。放宽 `chk_repo_format` 是新格式唯一需要的模式改动(`NNN_<format>.sql` 加上 `NNN_<format>_validate.no_tx.sql`)。

## 新增格式

约十个文件;完整清单与一份逐项改动示例见[新增格式](../../development/adding-a-format.md)。简而言之:

- 一个 `repotype.Spec` 条目及其上传路由;
- 一个放宽 `chk_repo_format` 的 `migrations/NNN_<format>.sql`;
- 处理器包 `internal/format/<format>/`;
- 带查询的类型化存储 `internal/database/pkg_<format>.go`;
- `internal/formats/<format>.go`,`registrations()` 里一行,携带存储描述符;
- 客户端配置构建器、Web 的标签、颜色与图标、`scripts/smoke/<format>.sh` 以及 `docs/formats/<format>.md`。

没有表、union 分支、触发器、回收站、配额、清理、备份、晋级或恢复条目,也没有穷尽性测试。

## 取舍与风险

- **docker 保持专用。** 代价是每个引擎里都有一个显式的 docker 分支;好处是 OCI 对象图不受影响。把它并入是另一项改动。
- **按格式的语义放在 jsonb 里。** `attrs`、`metadata` 与 `checksums` 不是类型化的列;存储的文档注释就是其格式的模式,每个存储的往返测试钉住它。热谓词被提升为真实列或表达式索引(`listed`、`role`、`arch`、`part`、`unit_key`,以及 sha1/md5/shasum 索引)。sha512 与 npm 的 `integrity` 没有索引,也无法搜索。
- **列表只有一个分支。** 在 105 万文件上测得(其中一个 npm 仓库占 60 万):第一页 2.4 ms,offset 100 000 为 133 ms,`name_filter` 77 ms,计数 62 ms。天生全表扫描的情形依然存在:罕见的 `q`(在 60 万文件上 4.7-5.9 s,`strpos` 无法估算,且 `version` 没有 trigram 索引)、什么都匹配不到的 `format_filter`,以及按名称排序。两级形态与 `idx_package_files_listing` 按 `.agents/rules/package-listing.md` 保留。
- **回收站种类按格式划分,由描述符推导。** Terraform provider 以 `terraform_module` 这个种类列出;一个回收站种类需要已注册的描述符、docker 种类或 `repository`,否则报 `ErrTrashUnknownKind`。
- **联邦的 `Enable` 更重。** 它在回填期间以 SHARE 模式锁定 `package_files`/`package_versions`(npm 还加 `package_tags`),这会在此期间阻塞所有仓库的软件包写入者。
- **有意的行为变化**与发行说明一起列出:[升级](../getting-started/upgrading.md#0150)。
