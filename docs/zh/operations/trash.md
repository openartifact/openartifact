<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ad8b5ec5f048fa528380bd5b52c280264ba913ee260a861156a40c2115fd982a -->

# 回收站:软删除与删除保护

> 简体中文 · [English](../../operations/trash.md)

删除一个制品、一个版本、一个 Docker 标签或整个仓库,并不会销毁它。该条目会移入回收站,对所有客户端消失,并在保留期内(默认 7 天)保持可恢复。随后一个后台 worker 会把它彻底移除。仓库可以选择退出这段延迟,或开启 `immutable_releases` 来保护已发布的版本。

## 哪些内容会被软删除

删除能移除的一切,覆盖每种格式,外加仓库:

- 托管格式的包记录:Alpine 包、Ansible 集合、Cargo、Composer、Conan、Conda、Debian 包、Docker manifest 和标签、Go 模块、Helm、Ivy、Maven、Nix 存储路径、npm 版本、NuGet、Arch Linux(pacman)、Pub、PyPI、Raw 文件、RPM、RubyGems、sbt,以及 Terraform 模块和提供方。
- 整个仓库。
- 被[清理策略](../repositories/cleanup-and-quotas.md#清理策略)移除的条目。

删除一个 Docker manifest 时,指向它的每个标签都会在同一步移入回收站;恢复该 manifest 会把这些标签一并带回。

移入回收站的条目不会被复制或重命名:它是同一条记录,只是多了一个 `deleted_at` 时间戳,其 blob 保持原位。除回收站本身外,一切表现得就像该条目不存在:

| Area | Behavior while an item is in the trash |
|---|---|
| Native protocols | `404`, like any missing path or version |
| Listings, UI, search, counts and statistics | the item is absent |
| Generated indexes (Debian `Packages`, Helm `index.yaml`, Maven `maven-metadata.xml`, npm packuments, PyPI index, RPM `repodata`, ...) | rebuilt without the item; metadata is regenerated on delete and again on restore |
| Proxy and group repositories | a trashed hosted item is not served through a group; a trashed repository is not a group member |
| Uniqueness | the path or version can be published again while the old copy is in the trash (see [restore conflicts](#恢复)) |
| Blobs | kept until purge; storage usage does not drop on delete |
| Quota | trashed bytes keep counting ([below](#配额)) |
| Authorization cache | see [below](#多个副本与认证缓存) |

### 多个副本与认证缓存

授权请求时进行的仓库、项目和成员关系查询会缓存在内存中,持续 `DB_AUTH_CACHE_TTL_MS`(默认 2000 ms)。通过某个副本把一个仓库移入或移出回收站,会立刻让该副本的缓存失效,但其他副本会保留缓存副本,直到 TTL 到期。在这段时间内(最多这么久),另一个副本仍可能继续提供刚移入回收站的仓库(并继续拒绝刚恢复的那个)。直接改数据库做变更时也一样。如果这个时间窗口不可接受,请调低 TTL 或设为 `0`;另见 [RBAC](../security/rbac.md)。

## 保留期

| Setting | Environment variable | YAML key | Default |
|---|---|---|---|
| Server-wide retention in days | `OPENARTIFACT_TRASH_RETENTION` | `trash.retentionDays` | `7` |
| Pause between purge passes | `OPENARTIFACT_TRASH_PURGE_INTERVAL` | `trash.purgeInterval` | `15m` |

完整表格见[配置](../getting-started/configuration.md#回收站trash)。把保留期设为 `0` 会关闭回收站:删除立即且永久生效,与引入该功能之前一样。`trash.purgeInterval: 0` 禁用定时清除(此后条目会一直保留,直到管理员手动清除)。

这里刻意没有 `OPENARTIFACT_REPO_DELETE_DELAY`。回收站窗口就是删除延迟:被删除的仓库会立刻隐藏,在保留期内可以恢复,之后被移除。

### 按仓库覆盖

每个仓库都有一个 `trash_retention_days` 设置,作用于其内容的删除,也作用于删除该仓库本身:

| Value | Meaning |
|---|---|
| `null` or omitted | use the server-wide retention |
| `N >= 1` | keep deleted items `N` days |
| `0` | delete immediately and permanently (the behavior before the trash) |

```sh
curl -X PATCH HOST/api/v1/repository/builds -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"trash_retention_days":30}'

# CI scratch repository: no safety net, free space at once
curl -X PATCH HOST/api/v1/repository/ci-scratch -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"trash_retention_days":0}'
```

创建时也可设置(`POST /api/v1/repositories`),在仓库的 Settings 标签页和 CLI 里也可以:`oa repo create|update --trash-retention-days N`(`update` 上的 `default` 回到服务端范围的值)。负值返回 `400`。

## 类别

回收站条目以 `kind` 和 `id` 寻址(两者都由列表端点显示)。

| Kind | What it is |
|---|---|
| `repository` | a whole repository |
| `ansible` | an Ansible collection version |
| `apk_package` | one Alpine `.apk` package; restoring it regenerates the directory's `APKINDEX.tar.gz` |
| `cargo_crate` | a Cargo crate version |
| `composer` | a Composer package version |
| `conan_package` | one stored file of a Conan recipe or package revision |
| `conda_package` | a Conda package |
| `cran_package` | an R package file (a source tarball or a binary) |
| `deb_package` | a Debian package |
| `docker_manifest` | a Docker/OCI manifest (and its tags) |
| `docker_tag` | a single Docker tag |
| `gitlfs_object` | a Git LFS object |
| `go_module` | a Go module version |
| `helm_chart` | a Helm chart version |
| `ivy_artifact`, `maven_artifact`, `sbt_artifact` | a file in an Ivy, Maven or sbt repository |
| `nix_path` | a Nix store path (its NAR and narinfo) |
| `pub` | a Pub package version |
| `npm_version` | one npm package version |
| `nuget_package` | a NuGet package version |
| `pacman` | an Arch Linux (pacman) package |
| `pypi_package` | a PyPI distribution file |
| `raw_artifact` | a raw file |
| `rpm_package` | an RPM package |
| `rubygems_gem` | a gem version |
| `swift_release` | a Swift package release (its source archive) |
| `xbps_package` | an xbps package file |
| `terraform_module` | a Terraform/OpenTofu module version |
| `terraform_provider` | one platform zip of a Terraform/OpenTofu provider version |

## API

JSON 是 snake_case。一个条目:

```json
{
  "id": "6f0c2b9e-...",
  "kind": "maven_artifact",
  "repository_id": "b1d1...",
  "repository": "releases",
  "format": "maven",
  "name": "com/acme/app/1.4.0/app-1.4.0.jar",
  "version": "1.4.0",
  "size_bytes": 1048576,
  "deleted_at": "2026-01-02T15:04:05Z",
  "deleted_by": "alice",
  "deleted_by_name": "alice",
  "expires_at": "2026-01-09T15:04:05Z",
  "purge_at": "2026-01-09T15:04:05Z"
}
```

`expires_at` 是保留期清除把该条目彻底移除的时间;`purge_at` 是同一个值,沿用其原名,为既有客户端保留。`deleted_by_name` 是删除者的显示名:用户名,或执行删除的策略或对等节点(`cleanup-policy`、`federation:<peer>`);删除者未被记录时为空,此时它等于 `deleted_by`。

列表是 `{"items":[...],"total":N,"page":P,"limit":L}`(`page` 从 1 开始)。

| Method and path | Who | Purpose |
|---|---|---|
| `GET /api/v1/trash` | admin | All trashed items, trashed repositories included. Query `page`, `limit`, `kind`, `repository` |
| `GET /api/v1/repositories/{name}/trash` | `delete` on the repository | One repository's trashed items. Query `page`, `limit`, `kind` |
| `POST /api/v1/trash/{kind}/{id}/restore` | admin | Restore any item or a repository; `200` with the item |
| `POST /api/v1/repositories/{name}/trash/{kind}/{id}/restore` | `delete` on the repository | Restore an item of that repository (not for kind `repository`) |
| `DELETE /api/v1/trash/{kind}/{id}` | admin | Purge now, permanently; `204` |
| `DELETE /api/v1/trash` | admin | Empty the whole trash: purge the trashed items of every repository now (not the trashed repositories). `200` `{"purged": N, "remaining": M}` |
| `DELETE /api/v1/repositories/{name}/trash` | `manage` on the repository (or admin) | Empty the repository's trash: purge all its trashed items now. `200` `{"purged": N, "remaining": M}` |

```sh
HOST=http://localhost:8080

# what is in the trash (admin)
curl -sS -H "Authorization: Bearer <TOKEN>" "$HOST/api/v1/trash?kind=maven_artifact&limit=50"

# one repository's trash, as a user who can delete there
curl -sS -H "Authorization: Bearer <TOKEN>" "$HOST/api/v1/repositories/releases/trash"

# restore an item
curl -sS -X POST -H "Authorization: Bearer <TOKEN>" \
  "$HOST/api/v1/repositories/releases/trash/maven_artifact/<ID>/restore"

# restore a deleted repository (admin)
curl -sS -X POST -H "Authorization: Bearer <TOKEN>" "$HOST/api/v1/trash/repository/<ID>/restore"

# purge now
curl -sS -X DELETE -H "Authorization: Bearer <TOKEN>" "$HOST/api/v1/trash/docker_tag/<ID>"
```

错误:未知或已不再在回收站中的条目返回 `404`,恢复冲突返回 `409`(`trash_conflict`,或条目所在仓库本身在回收站中时返回 `repository_in_trash`;请先恢复仓库)。权限见 [RBAC](../security/rbac.md)。

## UI

仓库有一个 **回收站** 标签页(`/repos/NAME?tab=trash`),列出其已删除条目,显示谁删的(`deleted_by_name`)、何时删的,以及它们何时会被清除(`expires_at`);对有权在此删除的用户提供 Restore。管理员还能看到实例范围的 **设置 > 回收站**(`/settings/trash`:条目和被删除的仓库),带 Restore 和 Purge now。删除仓库时会要求输入其名称,与下面的 API 和 CLI 一致。

## CLI

```sh
oa trash list                                    # everything (admin)
oa trash list --repo releases --kind maven_artifact
oa trash restore maven_artifact <id> --repo releases
oa trash restore repository <id>                 # admin
oa trash purge docker_tag <id> --yes             # admin; prompts without --yes
oa trash purge --repo releases --all --yes       # empty a repository's trash (repository manage permission)
oa trash purge --all --yes                       # empty the whole trash (admin; items only, trashed repositories stay)
oa repo delete old-repo --confirm old-repo
```

细节与旗标见 [CLI](../integrations/cli.md#回收站)。

## 仓库

`DELETE /api/v1/repository/{name}` 是 API 里最具破坏性的调用,所以它需要仓库名作为确认,以查询参数或 JSON 请求体传入:

```sh
curl -X DELETE "$HOST/api/v1/repository/old-repo?confirm=old-repo" -H "Authorization: Bearer <TOKEN>"
curl -X DELETE "$HOST/api/v1/repository/old-repo" -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"confirm":"old-repo"}'
```

`confirm` 缺失或错误返回 `400 confirmation_required`;`oa` CLI 在终端上会提示输入,在脚本里则接受 `--confirm <name>`。

接下来会发生什么:

- 仓库立刻隐藏:它的原生 URL、列表、搜索结果、组合成员关系和 API 路由都返回 `404`。它的软件包不会被逐个改动;它们保持原样,随仓库一起隐藏。
- 它在回收站期间**名称保持被占用**。用同名创建仓库返回 `409`,直到旧仓库被清除或恢复。
- 管理员可以在保留期内从回收站恢复它(`kind` 为 `repository`);一切都会按原样回来,包括其软件包和设置。保留期结束后(或当仓库的 `trash_retention_days` 为 `0` 时立即),清除会移除该仓库、其软件包和其配额计数。
- 在仓库之前被单独移入回收站的条目,保留它们当时剩余的保留窗口:一次恢复会按仓库在回收站中度过的时间推迟它们的删除时间。
- 只要一个项目拥有仓库(包括在回收站中的仓库),该项目就不能被删除(`409`);请先清除或恢复它们。
- 既有保护仍然适用:当有发布捆绑包或晋级引用该仓库时,删除返回 `409`。

## 恢复

恢复会带回内容和元数据完全相同的条目,生成的索引会重建以重新包含它。

恢复可能冲突:

- **该路径或版本在此期间又被发布过。** 因为唯一性只作用于存活的行,你可以在旧副本还在回收站时重新发布相同坐标。此时恢复旧副本会返回 `409 trash_conflict`。请先删除或移动新的副本,或清除旧的副本。
- **仓库在回收站中**(`409 repository_in_trash`):请先恢复仓库。
- **某个 docker 标签的 manifest 在回收站中**(`409 manifest_in_trash`):请先恢复 manifest。恢复 manifest 也会恢复随它一起进入回收站的标签。

**已移入回收站的镜像的 Docker blob。** 镜像在回收站期间,其 manifest 和标签返回 `404`,并且只有被移入回收站的 manifest 引用的层和配置 blob 也返回 `404`(按摘要 `GET`/`HEAD` 时返回 `404 BLOB_UNKNOWN`);存活镜像共享的层仍会继续提供,恢复 manifest 会使其 blob 再次可取。只有当 manifest 被清除且垃圾回收运行后,这些 blob 才会被删除。见 [Docker](../formats/docker.md#垃圾回收)。

## 清除

清除 worker 每隔 `OPENARTIFACT_TRASH_PURGE_INTERVAL`(默认 `15m`)运行一次,永久删除保留期已过的条目,仓库也包含在内。管理员可以用 `DELETE /api/v1/trash/{kind}/{id}` 立即清除任意条目(UI:Purge now;CLI:`oa trash purge`)。

### 清空仓库的回收站

`DELETE /api/v1/repositories/{name}/trash` 立即清除某个仓库的所有回收站条目(UI:仓库回收站标签页上的 Empty trash;CLI:`oa trash purge --repo NAME --all`)。它会对每个条目执行与单次清除相同的步骤:记录被移除,blob 通过引用计数路径释放,[配额](#配额)被释放,写入一条 `artifact.purged` 审计条目,并发出 Webhook 事件。它需要仓库范围的 `manage` 权限(全局管理员处处都有),因为这是批量的破坏性操作。只清除条目:仓库本身,以及本身就在回收站中的仓库(`404`),都不会被触碰。一次请求最多清除 1000 个条目,并返回 `{"purged": N, "remaining": M}`;当 `remaining` 大于 0 时重复请求(CLI 会自行处理)。

### 清空整个回收站

`DELETE /api/v1/trash` 立即清除所有仓库的回收站条目(UI:设置 > 回收站上的 Empty trash;CLI:`oa trash purge --all`)。每个条目执行与单次清除相同的步骤:记录被移除,blob 通过引用计数路径释放,配额被释放,写入一条 `artifact.purged` 审计条目,并发出 Webhook 事件。仅管理员可用。与仓库版本一样,只清除条目:回收站中的仓库会保留,需逐个清除;列表的类型过滤器不适用。一次请求最多清除 1000 个条目,并返回 `{"purged": N, "remaining": M}`;当 `remaining` 大于 0 时重复请求(CLI 会自行处理)。

清除会移除记录,释放仓库的[配额](#配额)(对 npm 它还会删掉没有版本的 dist-tag 和包),并通过通常的引用计数路径释放 blob。blob 是内容寻址且去重的:只有当没有任何其他行引用某个 blob 时,它才会从存储中移除,这些行包括其他仓库和其他格式的行,也包括仍在回收站中的其他条目。因此,清除共享文件的其中一份副本不会释放任何空间。

## 配额

软删除的字节会一直计入仓库的[配额](../repositories/cleanup-and-quotas.md#回收站与配额),直到被清除:删除不会释放预留,配额核对也会计入回收站中的行。清除才会释放它。配额错误会说明这一点:因超配额被拒的上传返回 `507`,附带 `repository storage quota exceeded (bytes of trashed items count until purged; see the repository trash)`。如果你是为了腾空间而删除,要么[清空仓库的回收站](#清空仓库的回收站),要么清除这些条目,要么把仓库的 `trash_retention_days` 设为 `0`。恢复不需要新的预留。

## 不可变发布

`immutable_releases` 是每个仓库的设置(`POST /api/v1/repositories`、`PATCH /api/v1/repository/{name}`、仓库的 Settings 标签页、`oa repo ... --immutable-releases`),默认关闭。开启后,一个**已发布**版本既不能删除也不能覆盖:请求返回 `409`,并采用该格式自己的错误风格。管理员可以用 `?force=true` 覆盖单个请求;对其他任何人,该参数会被忽略。预发布版和快照保持可变,这样 CI 可以继续在其上发布。

什么算发布版:

| Format | A version is a release when |
|---|---|
| Ansible, Cargo, Helm, npm, NuGet, Pub, Terraform | it is semver without a pre-release part (`1.2.3` yes, `1.2.3-rc.1` no) |
| Alpine, Conan, Conda, Debian, Docker, Nix, pacman, Raw, RPM | every version is a release; there is no snapshot concept |
| Go | semver without a pre-release part; pseudo-versions (`v0.0.0-2026...-abcdef123456`) count as pre-releases |
| Ivy, Maven, sbt | it is not a `-SNAPSHOT` version |
| PyPI | PEP 440 without an `a`, `b`, `rc` or `dev` segment (`1.0`, `1.0.post1` are releases; `1.0rc1`, `1.0.dev3` are not) |
| RubyGems | the version has no letters (`1.2.3` yes, `1.2.3.pre` no) |

该规则覆盖两个方向:

- **删除**已发布版本(包括 Docker 标签或 manifest)会被拒绝。
- **覆盖**已有发布版会被拒绝,前提是该格式本来允许覆盖,例如对已存在路径执行 raw `PUT`、Ivy 或 sbt 的发布文件,以及把某个 Docker 标签重新指向不同摘要。`?force=true` 允许管理员做这些操作。本来就会对重复返回 `409` 的格式,无论该设置如何都继续如此,`?force=true` 也改变不了:这包括用不同内容重新部署的 Maven 发布文件,此时 `?force=true` 只对删除生效。再次推送相同的 Docker 摘要不算变更。
- [清理策略](../repositories/cleanup-and-quotas.md#清理策略)会跳过这类仓库的已发布版本。

```sh
# refused
curl -X DELETE -H "Authorization: Bearer <TOKEN>" "$HOST/repos/maven/releases/com/acme/app/1.4.0/app-1.4.0.jar"   # 409

# admin override
curl -X DELETE -H "Authorization: Bearer <ADMIN_TOKEN>" "$HOST/repos/maven/releases/com/acme/app/1.4.0/app-1.4.0.jar?force=true"
```

通过预签名 URL 上传的 raw 文件,在**完成**上传时才受保护,而不是在创建时:`POST /api/v1/repositories/{name}/uploads/{id}/complete` 覆盖已存在路径时返回 `409`,代码为 `immutable_release`,且不记录任何内容。该上传保持待处理(清理 worker 会在其过期后移除它),所以管理员可以用 `?force=true` 完成它;普通重试会被再次拒绝。

## 审计与 Webhook 事件

| Event | Audit | Webhook | When |
|---|---|---|---|
| `artifact.deleted` | yes, details `moved to trash` or `deleted` | yes | any delete, soft or permanent |
| `artifact.restored` | yes | yes | an item is restored |
| `artifact.purged` | yes | yes | an item is purged, by an admin or by the worker |
| `repository.deleted` | yes | yes | a repository is deleted (moved to the trash, or permanently with retention 0) |
| `repository.restored` | yes | yes | a repository is restored |
| `repository.purged` | yes | yes | a repository is purged |

负载保持既有形状:制品事件携带制品负载,仓库事件携带仓库负载([Webhook](webhooks.md#负载))。订阅 `artifact.deleted` 和 `repository.deleted` 时要知道它们现在也意味着“已移入回收站”。审计条目列在[监控](monitoring.md#审计日志)里。

## 备份

[备份](backup.md)不包含回收站中的仓库或包行(它们通过客户端所用的查询导出,而那些查询会隐藏回收站),所以恢复只带回存活数据;在备份前先从回收站恢复你需要的部分。按仓库的 `trash_retention_days` 和 `immutable_releases` 设置属于仓库记录。

## 相关

- [清理策略与配额](../repositories/cleanup-and-quotas.md):策略把版本移入回收站;配额核算。
- [Docker 垃圾回收](../formats/docker.md#垃圾回收):移入回收站的 manifest 及其层不会被回收。
- [升级](../getting-started/upgrading.md#050):行为变更和迁移 `017`/`018`(加锁、索引构建)。
