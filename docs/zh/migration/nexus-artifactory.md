<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 2d20774295d1a7b9393a473aa868e61e0db78199ee829320c892974ccf25a9cc -->

# 从 Nexus 和 Artifactory 迁移

> 简体中文 · [English](../../migration/nexus-artifactory.md)

用 `oa import` 把 Sonatype Nexus 3 或 JFrog Artifactory 服务端的托管仓库复制到 OpenArtifact。文件会流式进入常规上传端点。每个文件都与源端以及服务端存储的内容做 SHA-256 校验,并保留它原来的创建时间。

要从 OpenArtifact 0.14 迁移,请看[从 OpenArtifact 0.14 升级](openartifact.md)。

## 快速开始

1. 确认你有一个 OpenArtifact **管理员**访问令牌([要求](#要求))。
2. 先规划导入。这只会列出将会上传什么,不写入任何内容:

   ```sh
   oa import nexus --source-url https://nexus.example.com \
     --repo maven-releases:maven-releases --repo ubuntu-hosted:ubuntu --dry-run
   ```

3. 导入。源端密码或令牌从文件读取,或从 stdin 读取(用 `-`),或取自 `$OA_IMPORT_SOURCE_TOKEN`;绝不从命令行读取:

   ```sh
   oa import nexus --source-url https://nexus.example.com \
     --source-user migrator --source-token-file ~/.nexus-token \
     --repo maven-releases:maven-releases --repo ubuntu-hosted:ubuntu \
     --create-repos --concurrency 8 --state-file nexus-import.state
   ```

4. 重新运行同样的命令,只重试缺失的部分。

Artifactory 使用相同的旗标。仓库键就是源端的名称:

```sh
oa import artifactory --source-url https://acme.jfrog.io/artifactory \
  --source-user migrator --source-token-file ~/.jfrog-token \
  --repo libs-release-local:libs-release --repo rpm-local --state-file jfrog.state
```

语法:`oa [global flags] import <nexus|artifactory> --source-url URL --repo SRC[:DST] [--repo ...] [flags]`。全局旗标 `--server`、`--token` 和 `--format`(见 [CLI 页](../integrations/cli.md))放在 `import` 之前,例如 `oa --format json import nexus ...`。

## 要求

使用 OpenArtifact **管理员**访问令牌(`oa auth login`、`--token` 或 `OA_TOKEN`;见[认证](../security/authentication.md))。导入器会调用仓库管理和属性 API,并发送 `X-OA-Import-Created-At`,服务端只对拥有 `manage` 动作的主体认可它。部署令牌不能导入。没有令牌的运行会立刻失败,`--dry-run` 除外。

## 支持的仓库和格式

只导入托管仓库:Nexus 的 `hosted`,Artifactory 的 `local`(以及 `federated`)。代理仓库、组合仓库和虚拟仓库,以及没有导入器的格式([见下](#没有-nexus-或-artifactory-导入器的格式)),会针对该 `--repo` 报错拒绝;请在 OpenArtifact 中重建它们(见[托管、代理和组合仓库](../repositories/hosted-proxy-group.md))。

### 格式支持

源端的格式名与 OpenArtifact 的不同:

| OpenArtifact 中的格式 | Nexus 3 | Artifactory(包类型) |
|---|---|---|
| `cargo` | `cargo` | `cargo` |
| `conan` | `conan`(布局类似 Artifactory) | `conan`(Conan 2 布局) |
| `conda` | `conda` | `conda` |
| `deb` | `apt` | `debian` |
| `docker` | `docker` | `docker` |
| `go` | `go` | `go` |
| `helm` | `helm` | `helm` |
| `ivy` | 无 | `ivy` |
| `maven` | `maven2` | `maven`、`gradle` |
| `npm` | `npm` | `npm` |
| `nuget` | `nuget` | `nuget` |
| `pypi` | `pypi` | `pypi` |
| `raw` | `raw` | `generic` |
| `rpm` | `yum` | `rpm` |
| `rubygems` | `rubygems` | `gems` |
| `sbt` | 无 | `sbt` |

### 没有 Nexus 或 Artifactory 导入器的格式

OpenArtifact 支持 31 种格式;以下 15 种没有 Nexus 或 Artifactory 导入器,会针对该 `--repo` 报错拒绝:`ansible`、`apk`、`cocoapods`、`composer`、`cran`、`gitlfs`、`homebrew`、`huggingface`、`nix`、`p2`、`pacman`、`pub`、`swift`、`terraform` 和 `xbps`。其中四种不能发布软件包,请改为创建代理仓库:[`cocoapods`](../formats/cocoapods.md#创建代理仓库)、[`homebrew`](../../formats/homebrew.md#create-a-proxy-repository)(英文)、[`huggingface`](../formats/huggingface.md#创建代理仓库)和 [`p2`](../formats/p2.md#创建代理仓库)。请在 OpenArtifact 中重建其余仓库,并用原生客户端发布它们的软件包。[从 OpenArtifact 0.14 升级](openartifact.md)里的 0.14 导入器覆盖了 0.14 已有的那些(不含 `cocoapods`、`cran`、`gitlfs`、`homebrew`、`p2`、`pub`、`swift` 和 `xbps`),但只适用于 OpenArtifact 源端。

## 旗标

| 旗标 | 含义 |
|---|---|
| `--source-url` | 源端的基础 URL(`$OA_IMPORT_SOURCE_URL`);`http` 或 `https`。URL 中内嵌的凭据会被拒绝,通过纯 HTTP 发送的源端凭据也会被拒绝(环回主机除外)。必填。 |
| `--source-user` | 源端用户名(`$OA_IMPORT_SOURCE_USER`)。 |
| `--source-token-file` | 存放源端密码/令牌的文件;`-` 读取 stdin 的第一行。省略时使用 `$OA_IMPORT_SOURCE_TOKEN`。同时给用户时使用 HTTP Basic(用户,令牌);只给令牌时使用 `Bearer`。源端允许时匿名访问也可用。凭据只发送到源端自己的源站。 |
| `--repo SRC[:DST]` | 要导入的仓库,可重复,至少需要一个。`DST` 默认为 `SRC`。 |
| `--dry-run` | 打印计划和一个汇总;不创建仓库,也不上传任何内容。源端和目标端仍会被读取。 |
| `--create-repos` | 把缺失的目标仓库创建为格式匹配的**托管**仓库。不加这个旗标,它们必须已经存在。已存在的目标必须是托管仓库,且与源格式相同。 |
| `--concurrency N` | 并行传输数(默认 `4`,最小 1)。 |
| `--state-file F` | 只追加的续传文件(JSON lines,模式 `0600`)。源端 SHA-256 未变时,下次运行会跳过已完成的资产。文件记录源服务器和目标服务器，针对其他服务器的运行会拒绝它；旧版本写出的文件会绑定到下一次写入它的运行所用的服务器。只有源和目标都相同时才重用这样的文件：否则文件中列出的资产会被跳过，即使目标上并没有它们。不确定时请使用新文件。 |
| `--properties` | 要复制的属性:逗号分隔的键,或 `prefix*` 模式。默认 `deb.*,rpm.*,build.name,build.number,vcs.*`;`none` 关闭。 |
| `--deb-distribution`、`--deb-component` | Debian 归置的回退值,见 [Debian 归置](#debian-归置)。 |
| `--artifactory-listing aql\|storage` | Artifactory 如何枚举。`aql`(默认)每 1000 个文件用一次 AQL 查询,并带上创建时间和属性;`storage` 使用存储 API,每个文件有额外调用。Artifactory OSS 拒绝 AQL 排序,所以在那里导入器改为不排序地重复查询;存储 API 仅限 Pro。 |
| `--path-prefix P` | 只导入仓库路径以 `P` 开头的资产(例如 `com/acme/`),便于分批迁移或测试。 |
| `--retries N` | 源端请求或上传发生瞬时失败后的重试次数(默认 `3`;`0` 关闭)。见[重试](#重试)。 |
| `--retry-max-wait D` | 重试之间最长的等待时间,Go duration(默认 `30s`,必须为正)。 |
| `--quiet` | 只打印汇总。 |

`--format json`(全局旗标)把汇总打印为 JSON:`dry_run`、`uploaded`、`bytes`、`skipped_present`、`skipped_state`、`ignored`、`failed`、`retries`、`interrupted`、`failures[]`(`repo`、`path`、`error`)。进度写到 stderr,汇总写到 stdout。

退出码:成功为 `0`;任一资产失败或运行被中断(`SIGINT`/`SIGTERM`)为 `1`;参数非法或缺少令牌为 `2`。

## 导入如何工作

### 选取

每种格式只导入负载文件。索引、签名和校验和边车文件由服务端重新生成。以 `.` 开头的路径(Artifactory 内部文件)会被跳过,并计入"不可导入"。

| 格式 | 导入 | 不导入 |
|---|---|---|
| `cargo` | `*.crate` | 稀疏索引、`config.json` |
| `conan` | Conan 2 布局:`.../<rrev>/export/*` 和 `.../<rrev>/package/<id>/<prev>/*` | Conan 1 布局、`index.json` |
| `conda` | `<subdir>/<file>.conda`、`.tar.bz2` | `repodata.json*`、`channeldata.json`、`index.html` |
| `deb` / `rpm` | `*.deb` / `*.rpm` | `dists/`、`repodata/` |
| `docker` | 每个 **tag** 一个镜像(Nexus `v2/<image>/manifests/<tag>`,Artifactory `<image>/<tag>/manifest.json`) | 未打 tag 的清单、referrers、外部层、schema 1 清单 |
| `go` | `<module>/@v/<version>.zip` | `.mod`、`.info`、`list`、`@latest`(服务端从 zip 推导) |
| `helm` | `*.tgz` chart | `index.yaml`、`.prov` |
| `ivy` / `sbt` | 路径至少四段的每个文件 | 校验和文件、`maven-metadata.xml` |
| `maven` | 路径至少四段的文件 | 校验和文件(`.md5`、`.sha1`、`.sha256`、`.sha512`)、`maven-metadata.xml` |
| `npm` | tarball(`<pkg>/-/<file>.tgz`,含作用域包) | packument、`.npm/` 元数据 |
| `nuget` | `*.nupkg`(Nexus `<Id>/<version>`) | 符号包(`.snupkg`、`.symbols.nupkg`)、`.nuspec` |
| `pypi` | `.whl`、`.tar.gz`、`.zip`、`.egg`、`.tar.bz2`、`.tar.xz`、`.tar` | 签名、`simple/` 索引、`.whl.metadata`、安装器(`.exe`、`.msi`、...) |
| `raw` | 每个文件 | |
| `rubygems` | `gems/*.gem` | `quick/`、`specs.4.8.gz` 及其他索引 |

软件包身份来自源端自己的组件元数据(Nexus components,Artifactory 的 `npm.name`、`pypi.version`、`nuget.id` 等软件包属性),否则来自文件名或归档内部的元数据(`package.json`、`.nuspec`、`Cargo.toml`、`PKG-INFO`)。

### 幂等与重跑

- Maven 和 raw 资产按路径和 SHA-256 匹配。
- 其他所有格式都按 SHA-256 与目标端的软件包列表匹配,因为服务端从软件包元数据推导文件名。Docker 按 tag 和清单摘要匹配。
- 已存在的资产不会再次上传,但它的属性会再次应用。带不带 `--state-file` 都如此。
- 源端没有报告某文件 SHA-256 时(nexus 对 npm 和 NuGet 就不报告),在格式允许的地方回退到名称和版本。不允许的地方,资产会再次上传。
- npm 上传遇到完全相同的软件包(`409`,摘要相同)会被接受,但计为已上传,而不是已存在。

### 校验与坏副本

- 优先使用源端的 SHA-256,SHA-1 作为回退。源端报告大小时会比较大小。然后把已发送内容的摘要与服务端存储的内容比对。
- 校验失败的副本会从目标端移除,并报告为失败。替换了既有内容的副本会留在原处。
- API 没有硬删除的格式无法清理。坏的 RubyGems 副本会被 yank。坏的 Cargo、Conan 和 Go 副本会报告并留在原处;从修正后的源端重跑会替换 Conan 文件。
- 对创建时间较旧的版本,npm 的删除会被服务端 72 小时不可撤回发布的规则拒绝。

### 内存、磁盘与顺序

- 文件是流式处理的。Cargo、npm、NuGet 和 PyPI 上传需要归档内部的元数据,所以这些文件会先复制到 `$TMPDIR` 中的临时文件(每个并发传输一个)。内存占用不随文件大小增长。
- 在一个软件包内,导入器按固定顺序工作:Conan recipe 文件先于 package 文件,`conanmanifest.txt` 最后;docker blob 和子清单先于 tag;npm 版本从旧到新,让 `latest` tag 落在最高正式版上。

### 重试

瞬时失败会以指数退避重试,最多 `--retries` 次(0.5 秒、1 秒、2 秒、...;上限为 `--retry-max-wait`;每次等待在半值和全值之间随机)。

- 会重试:连接错误和超时、提前结束的响应体,以及 HTTP 408、429 和 5xx。
- 绝不重试:其他任何 4xx(400、401、403、404、409、...)、校验失败和取消。
- 429 或 503 上的 `Retry-After`(秒数或 HTTP 日期)会取代退避。它超过 `--retry-max-wait` 时资产立刻失败,以便之后续传这次运行。
- 源端读取(列表、逐文件详情、下载)可以安全重复。每次尝试都会重新打开源端流;中途断掉的下载从第 0 字节重新开始。
- 只有不会造成重复时才会重传。Conan、ivy、Maven、raw 和 sbt 文件是就地覆盖的 `PUT`。其他所有格式会先按 SHA-256 搜索目标端:如果之前的尝试其实已经落盘(只是响应丢了),软件包计为已上传,否则重新发送。源端没有报告 SHA-256 的资产无法检查,所以它失败的上传不会重试。
- 汇总会计入已执行的重试次数;耗尽重试的失败会在消息里说明这一点。

## 保留了什么

- `created_at`:来自 Nexus 的 `blobCreated`(回退到 `lastModified`)或 Artifactory 的 `created`(带 `--artifactory-listing storage` 时是文件信息的 `created`)。它供基于时长的[清理策略](../repositories/cleanup-and-quotas.md)使用。`updated_at` 是导入时间。不到一分钟大或位于未来的日期不会被发送,这样上传时间就保留下来。
- 属性:由 `--properties` 选中的属性成为 OpenArtifact 的[制品属性](../repositories/properties.md);多值属性用逗号连接。只有 Artifactory 有按资产区分的属性;Nexus 没有。
- Debian 归置,如下。
- Docker tag 保留自己的摘要:blob 和清单逐字节复制,所以镜像摘要与源端一致。只推送 tag(blob 在 tag 之间共享,每次运行只上传一次);清单列表连同其所有子项一起复制。

### Debian 归置

每个 `.deb` 的 distribution 和 component 按以下顺序取值:

1. 资产自己的 `deb.distribution` / `deb.component` 属性(Artifactory);
2. Nexus apt 仓库配置(`distribution`;从 Nexus API 读取,这通常需要较高权限,这种情况下跳过本步);
3. 源端的 `dists/<dist>/<component>/binary-*` 布局,前提是它恰好指明一个 distribution/component;
4. `--deb-distribution` / `--deb-component`。

没有答案的资产会报告为失败(传入旗标即可修复)。注意即使 `--properties` 排除了 `deb.*`,第 1 步仍然适用。

## 不会导入

- 代理仓库、组合仓库和虚拟仓库(见上文)。
- 仓库元数据是重新生成而不是复制:Maven 校验和文件与 `maven-metadata.xml` 由服务端重建;apt `dists/` 和 yum `repodata/` 索引重建并用 OpenArtifact 唯一的全局 GPG 密钥签名。客户端必须信任那把密钥,而不是旧的仓库密钥(见[签名](../security/signing.md))。
- 只推导 `latest` 这一个 npm dist-tag;其他 dist-tag 不复制。Cargo 的 yank 状态、RubyGems 被 yank 的 gem 和 Conan 1 软件包都不会导入。
- Artifactory build-info、Nexus tag、用户、权限、清理策略、发布捆绑包以及其他服务端配置。

## 服务端契约

导入器依赖什么。你自己的工具也可以用。

### 创建时间请求头

`X-OA-Import-Created-At: <RFC 3339>` 设置一次上传的创建时间。每次托管上传都接受它:

- Ivy、Maven、raw 和 sbt 的 `PUT`;
- Cargo `crates/new`、Conda 和 Conan 的文件上传;
- Debian(`POST /api/v1/repositories/REPO/debs`)和 RPM(`POST /api/v1/repositories/REPO/packages`);
- docker 清单 `PUT`,它会同时打上清单和 tag 的时间;
- Go `@v/<version>`、Helm `charts`、npm publish、NuGet `v3/package`、PyPI `legacy` 和 RubyGems `api/v1/gems`。

服务端只对拥有 `manage` 动作的主体认可该请求头。对其他任何调用方(包括匿名调用),它都被静默忽略,所以无法给制品回填时间。对 `manage` 主体,格式错误的时间戳或超过当前时间一分钟的时间戳会返回 `400`。

### 制品 id

导入器需要每次上传的 id 才能附加属性。

- Maven `PUT` 在 `X-OA-Artifact-Id` 响应头里返回它。
- Debian 和 RPM 在 JSON 响应体里以 `data.id` 返回,raw 以顶层 `id` 返回。
- 其他格式的导入器从响应里读取,响应里没有时从 `GET /api/v1/repositories/REPO/packages` 读取。

### 属性

属性之后用 `PATCH /api/v1/repositories/REPO/artifacts/ID/properties` 附加(见[属性](../repositories/properties.md))。
