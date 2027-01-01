<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: c1b8ecf0f67c013142f2185274b064f5a494658ada77da0404d6b9d96614c49a -->

# 包格式

> 简体中文 · [English](../../formats/README.md)

OpenArtifact 原生支持多种包格式,每种都位于其客户端期望的 URL 上,共用一个权限模型。用这一页找到你的格式对应的 URL、上传命令和页面。

从这里开始:

1. [安装服务端并创建第一个仓库](../getting-started/installation.md)。
2. 为你的客户端[创建 API 令牌](../security/authentication.md)。
3. 在下面的矩阵中打开你的格式页面,或从[客户端设置](client-setup.md)复制现成的命令。
4. 要镜像一个公共仓库或组合多个仓库,见[托管、代理与组合仓库](../repositories/hosted-proxy-group.md)。

## URL 约定

把 `HOST` 换成你的服务端(例如 `http://localhost:8080`),把 `REPO` 换成仓库名称(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)。

- 每个仓库都在 `/repos/REPO/...` 下提供服务。
- CRAN、Eclipse p2、Git LFS、Ivy、Maven、Pub、Raw、sbt、Swift 和 xbps 位于格式前缀之下:`/repos/cran/REPO`、`/repos/gitlfs/REPO`、`/repos/ivy/REPO`、`/repos/maven/REPO`、`/repos/p2/REPO`、`/repos/pub/REPO`、`/repos/raw/REPO`、`/repos/sbt/REPO`、`/repos/swift/REPO`、`/repos/xbps/REPO`。以这些前缀命名的仓库无法通过通用 URL 访问。
- Docker / OCI 是例外:仓库 API 位于 `HOST/v2/`,`/v2/` 之后的第一个路径段就是仓库名称([详情](docker.md))。
- 对包客户端来说,`BASE_URL`(`baseUrl`)是可选的。当服务端位于不转发原始主机的代理之后时,才需要设置它。
  - Helm、PyPI 和 Terraform 元数据使用相对引用,不需要主机。
  - npm、Cargo、NuGet、Conan 1.x、Composer 的 `dist.url`、Pub 的 `archive_url` 和 Ansible 使用请求的来源(`Host`,或来自受信任代理的 `X-Forwarded-Host` 和 `X-Forwarded-Proto`)。设置了 `BASE_URL` 时它会覆盖该来源。
  - 详情:[公开 URL](../getting-started/installation.md#公共-url-与-base_url)。

## 格式矩阵

`Format id` 是创建仓库时使用的 `format` 值。除 Git LFS 外,每种格式都能作为代理仓库;除 CocoaPods、Git LFS、Homebrew 和 Eclipse p2 外,每种格式都能作为组合仓库;除 CocoaPods、Homebrew、Hugging Face 和 Eclipse p2 外,每种格式都能作为托管仓库(见[托管、代理与组合](../repositories/hosted-proxy-group.md))。Upload 列展示如何发布到托管仓库。

| 格式 | 格式 id | 客户端 URL | 类型 | 上传 | 页面 |
|---|---|---|---|---|---|
| Ansible 集合 | `ansible` | `HOST/repos/REPO/api/`(Galaxy API v3) | 托管、代理、组合 | `ansible-galaxy collection publish`(`POST /api/v3/artifacts/collections/`,multipart) | [ansible](ansible.md) |
| Alpine (apk) | `apk` | `HOST/repos/REPO/<branch>/<repo>`(`<arch>/APKINDEX.tar.gz`) | 托管、代理、组合 | `PUT <branch>/<repo>/<arch>/<name>-<version>.apk` 或 `POST /api/v1/repositories/REPO/apks`(multipart) | [apk](apk.md) |
| Cargo | `cargo` | `sparse+HOST/repos/REPO/index/` | 托管、代理、组合 | `cargo publish`(`PUT /api/v1/crates/new`) | [cargo](cargo.md) |
| CocoaPods | `cocoapods` | Podfile 中的 `source 'HOST/repos/REPO'`,或 `pod repo add-cdn NAME HOST/repos/REPO` | 代理 | 无(仅下载) | [cocoapods](cocoapods.md) |
| Composer (PHP) | `composer` | `HOST/repos/REPO`(`packages.json`,Composer repository v2) | 托管、代理、组合 | `PUT /packages/upload/VENDOR/NAME/VERSION`(zip) | [composer](composer.md) |
| Conan (1.x 和 2) | `conan` | `HOST/repos/REPO/`(`v2/conans/...`、`v1/conans/...`) | 托管、代理、组合 | `conan upload` | [conan](conan.md) |
| Conda | `conda` | `HOST/repos/REPO/<platform>/repodata.json` | 托管、代理、组合 | 带 `X-Filename` 的 `POST /<platform>` | [conda](conda.md) |
| CRAN (R) | `cran` | `HOST/repos/cran/REPO`(`src/contrib/PACKAGES`、`bin/`) | 托管、代理、组合 | `PUT src/contrib/<pkg>_<ver>.tar.gz`(`curl -T`) | [cran](cran.md) |
| Debian (APT) | `deb` | `HOST/repos/REPO/`(`dists/`、`pool/`) | 托管、代理、组合 | `POST /api/v1/repositories/REPO/debs`(multipart) | [debian](debian.md) |
| Docker / OCI | `docker` | `HOST/v2/`(镜像 `HOST/REPO[/image]`) | 托管、代理、组合 | `docker push` | [docker](docker.md) |
| Git LFS | `gitlfs` | `HOST/repos/gitlfs/REPO`(`lfs.url`) | 托管 | `git push`(在 `POST /objects/batch` 之后 `PUT /objects/<oid>`) | [gitlfs](gitlfs.md) |
| Go 模块 | `go` | `GOPROXY=HOST/repos/REPO` | 托管、代理、组合 | `PUT <module>/@v/<version>`(模块 zip) | [go](go.md) |
| Helm | `helm` | `HOST/repos/REPO/`(`index.yaml`、`charts/`) | 托管、代理、组合 | `POST /charts`(原始 chart `.tgz`) | [helm](helm.md) |
| Homebrew | `homebrew` | `HOMEBREW_API_DOMAIN=HOST/repos/REPO/api` 和 `HOMEBREW_ARTIFACT_DOMAIN=HOST/repos/REPO` | 代理 | 无(仅下载) | [homebrew(英文)](../../formats/homebrew.md) |
| Hugging Face | `huggingface` | `HF_ENDPOINT=HOST/repos/REPO` | 代理、组合 | 无(仅下载) | [huggingface](huggingface.md) |
| Ivy | `ivy` | `HOST/repos/ivy/REPO` | 托管、代理、组合 | 逐文件 `PUT`(`ivy:publish`) | [ivy-sbt](ivy-sbt.md) |
| Maven | `maven` | `HOST/repos/maven/REPO` | 托管、代理、组合 | 逐文件 `PUT`(`mvn deploy`) | [maven](maven.md) |
| Nix | `nix` | `HOST/repos/REPO`(`/nix-cache-info`、`/<hash>.narinfo`、`/nar/`) | 托管、代理、组合 | `nix copy --to 'HOST/repos/REPO' /nix/store/...`(netrc 令牌) | [nix](nix.md) |
| npm | `npm` | `HOST/repos/REPO/` | 托管、代理、组合 | `npm publish`(`PUT /<pkg>`) | [npm](npm.md) |
| NuGet | `nuget` | `HOST/repos/REPO/v3/index.json` | 托管、代理、组合 | `dotnet nuget push`(`PUT /v3/package`) | [nuget](nuget.md) |
| Eclipse p2 | `p2` | `HOST/repos/p2/REPO/`(更新站点:`p2.index`、`content.jar`、`artifacts.jar`) | 代理 | 无(仅下载) | [p2](p2.md) |
| Arch Linux (pacman) | `pacman` | `HOST/repos/REPO/os/<arch>`(`<name>.db`、软件包) | 托管、代理、组合 | `PUT /os/<arch>/<pkg>.pkg.tar.zst`(+ `.sig`) | [pacman](pacman.md) |
| Pub (Dart 和 Flutter) | `pub` | `PUB_HOSTED_URL=HOST/repos/pub/REPO` | 托管、代理、组合 | `dart pub publish --server HOST/repos/pub/REPO` | [pub](pub.md) |
| PyPI | `pypi` | `HOST/repos/REPO/simple/` | 托管、代理、组合 | `twine upload` 到 `HOST/repos/REPO/legacy/` | [pypi](pypi.md) |
| Raw | `raw` | `HOST/repos/raw/REPO/<path>` | 托管、代理、组合 | `PUT <path>`(`curl -T`) | [raw](raw.md) |
| RPM (YUM/DNF) | `rpm` | `HOST/repos/REPO/`(`repodata/repomd.xml`、`Packages/`) | 托管、代理、组合 | `POST /api/v1/repositories/REPO/packages`(multipart) | [rpm](rpm.md) |
| RubyGems | `rubygems` | `HOST/repos/REPO/` | 托管、代理、组合 | `gem push`(`POST /api/v1/gems`) | [rubygems](rubygems.md) |
| sbt | `sbt` | `HOST/repos/sbt/REPO` | 托管、代理、组合 | 逐文件 `PUT`(`sbt publish`) | [ivy-sbt](ivy-sbt.md) |
| Swift | `swift` | `HOST/repos/swift/REPO`(Swift Package Registry,id 形如 `scope.name`) | 托管、代理、组合(代理需要 `upstream_url`) | `swift package-registry publish`(`PUT /repos/swift/REPO/<scope>/<name>/<version>`) | [swift](swift.md) |
| Void Linux (xbps) | `xbps` | `HOST/repos/xbps/REPO`(`<arch>-repodata`、软件包、`.sig2`) | 托管、代理 | `PUT <pkgver>.<arch>.xbps`(`curl -T`) | [xbps](xbps.md) |
| Terraform / OpenTofu | `terraform` | 仓库主机 `HOST`,源 `HOST/REPO/...`(发现于 `/.well-known/terraform.json`) | 托管、代理、组合 | `PUT /_api/modules/MODULE/SYSTEM/VERSION`、`PUT /_api/providers/TYPE/VERSION/OS/ARCH`(相对于 `HOST/repos/REPO`) | [terraform](terraform.md) |

## 从 Web UI 上传

托管仓库上的 *Upload* 按钮(拥有写权限的用户可用)用浏览器会话发送文件,走的是上面客户端相同的路由。文件自身带有坐标时,表单会从中读取;否则它会询问。

| 格式 | 表单询问的内容 | 从文件中读取的内容 |
| --- | --- | --- |
| Raw | 可选目录 | 文件名 |
| npm | dist-tag(默认 `latest`) | 从 tarball 中的 `package.json` 读取名称和版本;发布文档由浏览器构造 |
| PyPI | 无 | 从 wheel 或 sdist 文件名读取名称、版本和类型 |
| Maven | group ID、artifact ID、版本 | 无;文件名必须以 `artifactId-version` 开头,校验和与 `maven-metadata.xml` 会自动生成 |
| Helm、RubyGems、NuGet、Ansible | 无 | 所有信息都在软件包里 |
| Conda | 平台(默认 `noarch`) | 文件名 |
| Composer | `vendor/name` 和版本 | 无 |
| Terraform | 模块或 provider;模块名、system 和版本 | 从 `terraform-provider-TYPE_VERSION_OS_ARCH.zip` 读取 provider 类型、版本、OS 和 arch |
| Go | 无 | 从模块 zip 的第一个条目读取模块路径和版本 |
| xbps | 无 | 软件包 `props.plist` 中的名称、版本和架构 |
| APK、Debian、RPM、pacman | branch/repo/arch(apk)、架构(pacman) | 软件包本身 |

浏览器中不可用:

- Cargo:`cargo publish` 会计算出仓库所存储的依赖元数据。
- CRAN:浏览器表单还没有 R 软件包读取器;请用 `curl -T`。
- Conan、Docker、Ivy 和 sbt:文件众多,且布局由客户端决定。
- Pub:`dart pub publish` 是三步交互。
- Nix:`nix copy` 会推送 NAR 和 `.narinfo`;页面会显示该命令。

这些格式请使用矩阵中的客户端。你可以一次拖入多个文件;每个都显示进度,且可以取消。

Debian 和 RPM 在 `/repos/REPO/` 下没有上传路由。请通过 `/api/v1/repositories/REPO/` 下的 REST 端点上传。向这类仓库的 `HOST/repos/REPO/upload` 发送 `POST` 或 `PUT` 会返回 `404`,并指出该用哪个端点。

## 代理与组合仓库

矩阵中除 Git LFS 外,每种格式都能作为代理仓库;除 CocoaPods、Eclipse p2、Git LFS、Homebrew 和 xbps 外,每种格式都能作为组合仓库。Hugging Face 只作为代理和组合存在,CocoaPods、Eclipse p2 和 Homebrew 只作为代理,Git LFS 只作为托管;xbps 没有组合。代理和组合仓库是只读的:写入返回 `405`。每个格式页面都有 Proxy 和 Group 小节,说明该格式特有的行为。

## 认证

除非启用了 `allowAnonymousRead` 或仓库被标记为公开,否则需要认证(仅匿名读取;写入始终需要令牌)。包客户端用 API 令牌认证:`Authorization: Bearer <TOKEN>`,或用 HTTP Basic 把令牌作为密码(用户名随意)。账号密码只被 Web UI 登录接受。令牌的创建见[认证](../security/authentication.md);令牌能做什么由 [RBAC](../security/rbac.md) 决定。

读取请求对应仓库上的 `read` 动作,写入(`PUT`、`POST`、`PATCH`、`DELETE`)对应 `write`。`/api/v1/repositories/REPO/{debs,packages,comps}` 下的 Debian/RPM REST 上传端点也以同样的方式针对仓库授权。

## 所有格式共有的行为

- Blob 按 SHA-256 内容寻址,并在各仓库之间去重;只有没有任何软件包引用某个 blob 时,它才会从存储中删除。
- 删除默认是软删除:制品、版本或标签会移入[回收站](../operations/trash.md)(原生协议上返回 404,不出现在列表、搜索和生成的索引中),在其保留期到期前都能恢复。仓库可以启用 `immutable_releases` 来阻止删除或覆盖已发布的版本。
- Cargo、Docker、Go、Helm、Maven、npm、NuGet、PyPI 和 Raw 的托管仓库可以在实例之间复制([联邦](../operations/federation.md))。
- 上传会发出 `artifact.uploaded`、删除会发出 `artifact.deleted` Webhook 事件([Webhook](../operations/webhooks.md))。
- 每种托管格式在上传时都强制执行存储配额;代理缓存不计量([配额](../repositories/cleanup-and-quotas.md#计入配额的内容))。
- 仓库启用了 action 为 `block` 的[许可证策略](../security/scanning.md#阻止许可证)时,会拒绝声明的许可证被禁止的上传(`403`,代码 `LICENSE_BLOCKED`)。许可证从软件包元数据中读取;Conan、Go、Terraform 和 Raw 的上传不携带许可证,因此不做检查。
- [客户端设置](client-setup.md)会用你自己的服务端 URL 和仓库名称,为每个客户端渲染代码片段。Web UI 和 MCP `repository` 工具显示同样的片段。
