<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: a9d820bfb33c453e3e1c1ca73240c3e6f011834765de617b5c36613c25f3a10b -->

# 从 OpenArtifact 0.14 升级（到 0.15 及以后）

> 简体中文 · [English](../../migration/openartifact.md)

> **只有你还在跑 0.14 时才需要。** 0.15 及以后的实例原地升级；见[升级](../getting-started/upgrading.md)。

0.15 版从数据库迁移的一份压缩基线开始，所以 0.14 的数据库无法原地升级。你在 0.14 实例旁边另跑一个全新的 0.15 实例，用 `oa` 把内容和配置复制过去：

- `oa import openartifact` 通过 0.14 实例公开的 REST 与原生协议 API 读取它。它把每个托管仓库经由各格式正常的上传接口重新发布到 0.15 实例。
- `oa import config openartifact` 读取 0.14 实例的配置，写出[声明式清单](../integrations/declarative.md)加一份映射报告。随后 `oa apply` 把它们载入 0.15。

不会向 0.14 实例写入任何东西，也不必在那儿停掉任何服务：它在被复制的过程中继续对外提供服务。

先看操作手册，其后的[参考](#参考openartifact-来源)描述旗标、复制了什么、没复制什么。共用的旗标、行为和校验和规则属于 [Nexus 与 Artifactory 导入器](nexus-artifactory.md)。

## 操作手册：0.14 到 0.15

1. **在 0.14 旁边部署 0.15。** 给 0.15 自己的数据库（一个新的空库）和自己的 URL。它可以与 0.14 共用同一个对象存储存储桶，这种情况下 blob 存储的 SHA-256 去重会作用在已经存过的内容上。不要把 0.15 指向 0.14 的数据库。在每个实例上各创建一个管理员令牌（`oa auth token create`）：配置导出会从 0.14 读取用户、权限目标和其他仅管理员可读的对象，而 `oa apply` 和内容导入需要 0.15 上的 `manage`。
2. **配置。** 对 0.14 运行 `oa import config openartifact`，阅读 `mapping-report.json` 和摘要，补上缺失的机密（导出报告里点名的 `OA_*` 环境变量，加上代理的 `upstream_password` 值），然后在 0.15 上运行 `oa apply -f DIR -R --validate-only` 和 `oa apply -f DIR -R`。这会创建仓库（空的）、用户、用户组、权限目标、项目、Webhook 等。用户创建时没有密码：用管理员密码重置设一个，或让他们通过单点登录登录。
3. **内容，先做一次试运行。**

   ```sh
   oa --server https://oa015.example.com --token "$OA_TOKEN" import openartifact \
     --source-url https://oa014.example.com --source-token-file ~/.oa014-token \
     --all --deb-distribution jammy,noble --dry-run
   ```

   把按仓库的计数与你预期对照，然后不带 `--dry-run`、带上 `--state-file oa014.state` 跑同一条命令。反复跑，直到它报告没有失败；重跑只复制缺失的部分。要在复制期间让 0.14 保持可写，就现在跑一次、切换前再跑一次：第二次跑复制增量。
4. **校验。** 把导入的按仓库计数（`--format json` 的 `repositories[]`）与两个实例上的 `oa repo packages` 或 Web UI 对比，再看重跑摘要（`uploaded: 0`）。用真实客户端对着 0.15 拉取每种格式的几个制品。检查代理仓库和组合仓库能解析。
5. **切换客户端与 DNS。** 把 DNS 或入口指向 0.15，更新那些用过令牌或签名密钥的客户端（令牌是新的；apt、yum、apk 和 nix 客户端必须信任新的仓库密钥）。停止向 0.14 发布，再跑一次导入，接走最后的上传。
6. **下线 0.14。** 只要还需要它的审计日志和扫描历史，就一直让它只读；停的时候，关掉它，删除它的数据库，如果它没有和 0.15 共用一个存储桶，就删掉它的存储桶。不要删除共用的存储桶：0.15 在用它。

## 参考：OpenArtifact 来源

```sh
# every hosted repository, same names; the source token is read from a file
oa import openartifact --source-url https://oa014.example.com \
  --source-token-file ~/.oa014-token --all --dry-run

# a selection, with renaming and a state file for resuming
oa import openartifact --source-url https://oa014.example.com \
  --source-token-file ~/.oa014-token \
  --repo libs-release:releases --repo images --state-file oa014.state
```

语法：`oa [global flags] import openartifact --source-url URL (--all | --repo SRC[:DST]...) [flags]`。

- 全局旗标 `--server` 和 `--token` 选择并认证**目标**，即 0.15 实例。它的令牌需要 `manage` 动作；否则原始创建时间会被忽略（见[创建时间](#创建时间)）。
- `--source-url` 和 `--source-token-file` 选择并认证**来源**，即 0.14 实例。来源令牌从文件、用 `-` 从 stdin，或从 `$OA_IMPORT_SOURCE_TOKEN` 读取。它需要对你复制的每个仓库的读权限；管理员令牌能读取一切。
- 对来源用纯 HTTP 会被拒绝，回环主机除外。

| 旗标 | 含义 |
|---|---|
| `--all` | 用来源里每个托管仓库自己的名字导入它。代理仓库和组合仓库会被跳过并记一行日志：它们不持有数据（见[代理仓库与组合仓库](#代理仓库与组合仓库)）。不能与 `--repo` 组合。 |
| `--formats F,F` | 配合 `--all`：只导入这些格式的仓库，例如 `--formats maven,docker`。 |
| `--repo SRC[:DST]` | 一个仓库，可重复，与其他来源一样。必须是托管仓库。 |
| `--dry-run` | 统计会被复制的内容，对目标**不写入**：按仓库和格式给出列出的制品数量，以及会上传、已存在、从状态文件续传或忽略的数量和它们的字节数。来源和目标都会被读取。 |
| `--state-file F` | 续传文件，与其他来源一样：它只属于一对源服务器和目标服务器。 |
| `--create-repos` | 把缺失的目标仓库创建为同格式的托管仓库。`oa apply` 过[配置清单](#配置)之后就不需要了。 |
| `--properties` | 要复制的制品属性。对这个来源，默认是 `*`（制品的每个属性，包括 `deb.*` 和 `build.*`）；`none` 会关闭它。 |
| `--deb-distribution D[,D...]` | 为每个 `.deb` 查找其放置位置所依据的 Debian 发行版（默认 `stable`），见 [Debian 放置](#debian-放置)。 |
| `--deb-component C` | 来源的索引没有点名的 `.deb` 所用的回退组件。 |
| `--path-prefix`、`--concurrency`、`--retries`、`--retry-max-wait`、`--quiet` | 同[旗标表](nexus-artifactory.md#旗标)。 |

`--format json` 打印带 `repositories[]` 数组的摘要（`source`、`target`、`format`、`assets`、`uploaded`、`bytes`、`skipped_present`、`skipped_state`、`ignored`、`failed`），并在旁边给出总计。复制超过一个仓库时，表格模式下也会打印按仓库的表。

### 复制什么

对每个托管仓库，导入器通过 REST API 列出软件包（分页、顺序稳定），读取列表缺少的元数据，下载字节，并用该格式自己的上传把它们上传到目标。因此目标会像客户端发布那样校验、索引和存储它们，并构建自己的仓库元数据（Maven `maven-metadata.xml`、apt `dists/`、yum `repodata/`、Helm `index.yaml` 等等）。

| 格式 | 从来源读取 | 发布到目标 |
|---|---|---|
| `ansible` | 通过 REST 下载 collection tarball | Galaxy v3 collection 上传 |
| `apk` | 通过 REST 下载 `.apk`（分支、架构来自列表） | `PUT <branch>/<repo>/<arch>/<file>.apk` |
| `cargo` | 通过 REST 下载 `.crate`；**撤回**状态来自 sparse index（`/repos/<repo>/index/...`） | `crates/new`，然后重放撤回 |
| `composer` | 用列出的名称和版本通过 REST 下载 dist `.zip` | Composer 上传 |
| `conan` | 原生 Conan 2 API：配方与软件包修订及其文件，逐个进行 | Conan v2 逐文件 `PUT`，最后是 manifest |
| `conda` | 通过 REST 下载 | Conda channel 上传 |
| `deb` | 通过 REST 下载；发行版和组件来自来源的 `dists/<dist>/Release` 和 `Packages` | `POST .../debs` |
| `docker` | 来源的仓库 API（`/v2/<repo>/...`）：每个标签及其 manifest、子 manifest、配置、层，以及 OCI referrers（签名、SBOM、证明） | 仓库推送；摘要不变。没有镜像名推送的标签（`<repo>:<tag>`）保持没有镜像名 |
| `go` | 通过 REST 下载模块 zip | `@v/<version>` 上传 |
| `helm` | 通过 REST 下载 chart | `charts` 上传 |
| `ivy`、`maven`、`sbt` | 通过 REST 下载每个文件 | 按各自的路径 `PUT` 每个文件 |
| `nix` | 通过 REST 下载 NAR，并原生读取 `.narinfo` | `PUT nar/<file>`，然后 `PUT <hash>.narinfo` |
| `npm` | 通过 REST 下载 tarball | npm 发布（最旧的版本在前） |
| `nuget` | 用其 id 和版本通过 REST 下载 `.nupkg` | NuGet 推送 |
| `pacman` | 通过 REST 下载 | pacman 上传 |
| `pypi` | 通过 REST 下载 | `legacy` 上传 |
| `raw` | 通过 REST 下载 | 在同一路径 `PUT` |
| `rpm` | 通过 REST 下载 | `POST .../packages` |
| `rubygems` | 通过 REST 下载 | `api/v1/gems` |
| `terraform` | 通过 REST 下载模块和提供方；提供方的**协议**来自 `/repos/<repo>/<type>/versions` | 带 `?protocols=` 的模块或提供方上传 |

0.14 的全部 22 种托管格式都有一个导入器。真正重要的例外在[什么无法获取](#什么无法获取)。

### 创建时间

每次上传都带上 `X-OA-Import-Created-At`，值为来源那一行的 `created_at`，所以基于时长的[清理策略](../repositories/cleanup-and-quotas.md)表现与原来一样。服务端只对带 `manage` 动作的主体认这个头（[服务器契约](nexus-artifactory.md#服务端契约)）。`updated_at` 是导入的时间。

### 幂等与可续传

- 制品通过与目标已有内容做 SHA-256 比对来匹配（Maven 和 raw 按路径加 SHA-256），所以重跑不会上传已经在那儿的东西，无论有没有 `--state-file`。带 `--state-file` 时，记录为已完成的制品会被直接跳过，完全不问目标。
- **共享存储。** 导入器经由目标正常的上传发送字节，而上传按 SHA-256 存储 blob，所以当 0.14 和 0.15 共用一个对象存储存储桶时，blob 存储自身的去重会起作用：已经存过的内容不会被写两次。导入器从不写来源。给 0.15 保持一个独立的数据库；这次迁移**不是**把 0.15 指向 0.14 数据库的办法。
- 摘要与来源不符的副本会被删除并报告为失败，与其他来源一样。

### Debian 放置

API 会列出 deb 仓库的软件包，但不列出它的发行版。导入器会为 `--deb-distribution` 中的每个发行版读取来源的 `dists/<dist>/Release` 和 `dists/<dist>/<component>/binary-<arch>/Packages`，并把每个 `.deb` 放到索引指明的位置。

- 在多个发行版中出现的 `.deb` 只复制一次，放进最先找到的那个。
- 列出的发行版的索引都没有点名的 `.deb`，回退到第一个 `--deb-distribution` 和 `--deb-component`。
- 把仓库的每个发行版都传进去，例如 `--deb-distribution jammy,noble`。不存在的发行版会被忽略。

### 代理仓库与组合仓库

代理仓库和组合仓库不持有自己的数据，所以内容导入会跳过它们。`oa import config` 重建它们的定义（上游地址、缓存设置、组合成员与顺序、合并设置）；代理缓存会从它的上游重新填充。它们按设计重建为空。

### 配置

```sh
oa import config openartifact --source-url https://oa014.example.com \
  --source-token-file ~/.oa014-token --output ./oa014-config
oa --server https://oa015.example.com --token "$OA_TOKEN" apply -f ./oa014-config -R --validate-only
oa --server https://oa015.example.com --token "$OA_TOKEN" apply -f ./oa014-config -R
```

`oa import config` 对**来源**（用管理员令牌）运行声明式导出器，带上成员，并按与 `oa export -o DIR` 相同的布局写出结果，每种对象一个文件，放在按种类划分的目录下。每个用户都会写成 `must_change_password: true`。它还会把 `mapping-report.json` 写进那个目录（一个 `oa apply` 不读的文件），并打印它的一份摘要（报告本身用全局 `--format json` 打印）。可选的 `--kind K`（可重复）把导出限制到一个种类。

| 类别 | 在清单中 |
|---|---|
| 仓库 | 名称、格式、类型（托管、代理、组合）、描述、可见性、不可变发布、预签名下载、回收站保留期、配额、清理（保留期）策略、代理上游地址 / 用户名 / 缓存 TTL、组合成员与合并设置、rpm `sign_packages` |
| 用户 | 名称、邮箱、全名、禁用；**没有密码** |
| 用户组 | 名称、描述、成员 |
| 权限目标 | 过滤器、路径模式、动作、用户与用户组分配 |
| 项目 | 策略、成员、用户组授权 |
| Webhook | 全局的和按仓库的，密钥用占位符 |
| SSO 提供方 | 定义，客户端密钥用占位符 |
| 存储层级与层级策略 | 排名和规则；一个层级点名一个必须在目标上已存在的后端 |

只携带来源的 REST API 能读、声明式 API 能写的内容。制品**属性**随内容一起走（`oa import openartifact --properties`）。

#### 映射报告

每个导出的对象都会列在 `mapping-report.json` 和摘要里，各带一个状态：

| 状态 | 含义 |
|---|---|
| `translated` | 原样带过来（可能有说明性备注，例如“内容由 `oa import` 复制”或“重建为空：不复制代理缓存”） |
| `approximated` | 重建了，但有差异；原因会说明该怎么做（详见表格下方） |
| `skipped` | 未写入；原因会说明为什么 |

`approximated` 对象需要你做的事：

- **用户**没有密码。用管理员密码重置设一个，或让他们通过单点登录登录。
- **机密**是占位符：一个指向环境变量（例如 `OA_WEBHOOK_NOTIFY_SECRET`）的 `secretRef`。在 `oa apply` 之前导出它。
- **向它的上游认证的代理**需要补上它的 `upstream_password`。
- **给软件包签名的仓库**会拿到自己的签名密钥。
- **一个存储层级**点名一个必须在目标上已存在的后端。

报告在它的 `out_of_scope` 列表里明确指出没有携带的东西：扫描结果、漏洞发现和 SBOM（新实例会扫描你导入的内容）、审计日志、用户会话、API 和 CI 令牌、用户密码与哈希、机密（只有占位符）、GPG、apk 与 nix 签名密钥、存储后端定义和服务端配置、代理缓存、回收站，以及每个实例都有的内置对象。

## 什么无法获取

- **机密与凭据。** 密码、密码哈希、令牌、Webhook 与 SSO 机密、代理上游密码和签名密钥都是只写的。在 0.15 上新建令牌和密码；客户端必须信任 0.15 生成的签名密钥（apt、yum、apk 和 nix 仓库用实例或仓库的密钥签名；见[签名](../security/signing.md)）。
- **SSO 账号**导出为没有密码的本地用户；当用户通过同一个提供方登录且设置了 `link_by_email` 时，它们会重新关联。
- **Docker。** 不是某个标签的 OCI referrer 的未打标签 manifest 无法通过仓库 API 列出，所以不会被复制。从某个标签能到达的一切都会被复制。
- **Go。** 只有 `.mod` 而没有 zip 的行（一个仅凭 go.mod 就已知的模块）没有可重新发布的内容。
- **被隔离和被阻止的软件包**无法从来源下载，所以会带着来源的错误失败；先解除隔离或删除它们。
- **扫描结果、审计日志、会话、令牌**：见映射报告。
- **存储后端和服务端配置**（环境、Helm values）不经由 API 管理：你自己配置 0.15。
