<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 760c997909fff7cabe115c4f5c667848849e38a6e9ca048ae062b27dbee78b42 -->

# 扫描器设置：Trivy 与 Grype

> 简体中文 · [English](../../security/scanner-setup.md)

`osv` 开箱即用。`trivy` 和 `grype` 是外部程序：服务端把它们作为子进程运行，并把它们的漏洞数据库放在缓存目录里。两者都不在发布镜像里（镜像没有 shell，只装服务端），所以用下面的一种方式启用：

| 服务端运行在哪 | 如何启用 |
|---|---|
| 二进制 / 虚拟机 | 安装 `trivy` 和/或 `grype`，让它们在服务端的 `PATH` 上，或者设置 [`OPENARTIFACT_TRIVY_PATH` / `OPENARTIFACT_GRYPE_PATH`](../getting-started/configuration.md#漏洞扫描器scanners) |
| 任意方式，不重新构建 | `OPENARTIFACT_TRIVY_INSTALL=auto` 和/或 `OPENARTIFACT_GRYPE_INSTALL=auto`：服务端把一个固定版本、已校验和的发行版下载到缓存目录（[详情](#运行时下载install-auto)） |
| Docker Compose | 在 `docker/.env` 里设 `OPENARTIFACT_SCANNERS=trivy`（或 `grype`、`all`），然后 `docker compose build openartifact`；compose 文件已经挂载了一个 `scanner_cache` 卷 |
| 你自己的构建 | `docker build -f docker/Dockerfile --build-arg SCANNERS=trivy .`（默认 `none`，可选 `trivy`、`grype`、`all`） |
| 发布镜像，Kubernetes | 构建一个派生镜像（见下文），并给 Pod 一个可写的卷用于缓存目录 |

服务端在启动时解析这些二进制文件，并按扫描器记录它找到的路径（`vulnerability scanner available`，带 `binary`、`cache_dir`、`db_state`），缺失时记录一条警告。之后安装的二进制会在下一次请求时被发现（无需重启），但它的数据库下载只在服务端启动时开始（或者，在用 `install: auto` 时，安装器把二进制就位之后）。

## 运行时下载（`install: auto`）

设置 `OPENARTIFACT_TRIVY_INSTALL=auto`（`scanners.trivy.install`）和/或 `OPENARTIFACT_GRYPE_INSTALL=auto` 后，服务端自己安装扫描器，所以发布镜像和普通的二进制安装都无需派生镜像即可工作。默认是 `none`：除非你明确要求，不会下载和执行任何东西。

- **优先级**：配置的路径（`OPENARTIFACT_TRIVY_PATH`）始终优先，其次是 `PATH` 上的二进制，最后是已安装的那份副本。配置的路径不存在是错误，绝不会被下载替换。
- **下载什么**：编译进服务端的那个发行版（写作时是 Trivy 0.76.1、Grype 0.121.0，与 `SCANNERS` 镜像变体打包的版本相同；仅 `linux/amd64` 和 `linux/arm64`）。URL 是 `<downloadBaseUrl>/<owner>/<repo>/releases/download/v<version>/<archive>.tar.gz`，例如 `https://github.com/aquasecurity/trivy/releases/download/v0.76.1/trivy_0.76.1_Linux-64bit.tar.gz`。
- **如何校验**：归档以流式写入一个临时文件（大小上限 256 MiB），同时计算它的 sha256；与服务端固定的校验和不一致就删除它，不提取任何内容。只提取扫描器二进制（上限 512 MiB），提取出的二进制的 sha256 也必须匹配它固定的值。包含符号链接、硬链接、绝对路径或 `..` 路径的归档，或者不是普通文件的二进制，整体被拒绝。文件以 0755 写入、fsync，然后重命名到 `<cacheDir>/bin/<scanner>/<version>/<scanner>`，所以崩溃绝不会留下写了一半的二进制。检查通过之前不会执行任何东西。
- **重启**：已安装的副本在启动时按固定的校验和重新哈希并复用，不重新下载（离线模式下也一样）；未通过检查的副本会被丢弃并重新下载。把缓存目录放在持久卷上，避免每次启动都下载。
- **私有安装目录**：只有当它的目录和文件对服务端用户私有，已安装的二进制才会被使用。
  - `<cacheDir>/bin` 及它下面的一切都必须是真实目录和一个普通文件，不能有符号链接。
  - 它们必须归服务端的用户所有，且不能对用户组或其他人可写。
  - 服务端在安装或复用这份副本时检查这一点，并在每次使用前再检查。如果文件在被校验之后发生了变化，会重新哈希并要求匹配固定的校验和。
  - 违规会报告为 `scanner_install_failed`（"install directory is not private to the server's user"），并且不运行该二进制。
- **必须有持久缓存目录**：没有 `OPENARTIFACT_SCANNER_CACHE_DIR` 也没有用户缓存目录（没有 `$XDG_CACHE_HOME` 或 `$HOME`）时，默认会落到共享临时目录；此时 `install: auto` 会被拒绝（以 error 级别记录，状态 `scanner_install_failed`，消息为 "set OPENARTIFACT_SCANNER_CACHE_DIR"），因为下载来的二进制会被从每个本地用户都可写的目录里执行。
- **一个卷上的多个副本**：共享缓存卷的副本在安装或更新扫描器时轮流进行，所以每个扫描器只下载一次。
  - 使用支持文件锁的卷。许多网络文件系统不支持；在这种情况下，给每个副本各自的卷（或一个 `emptyDir`）。
  - 在非 Unix 平台上没有跨进程锁。
  - 被中断的安装留下的残留会在 10 分钟后被移除，所以另一个进程正在进行的下载绝不会被删掉。
- **重试**：下载或校验失败会以与数据库更新器相同的退避重试（1 分钟到 1 小时）。离线模式只采用已经安装的副本。
- **`noexec` 挂载**：安装之后，服务端会运行一次该二进制（`--version`）。如果缓存目录在 `noexec` 挂载上，这次运行会失败，扫描器报告 `scanner_install_noexec`；请用 exec 挂载该卷、把 `OPENARTIFACT_SCANNER_CACHE_DIR` 指向可执行的位置，或者自己提供该二进制。
- **镜像站**：设置 `OPENARTIFACT_SCANNER_DOWNLOAD_BASE_URL`（`scanners.downloadBaseUrl`，默认 `https://github.com`）来使用你自己的下载主机。
  - URL 必须是 `https`，不带凭据、查询或片段。允许带路径前缀。
  - 镜像站必须提供 GitHub 的发行版布局，例如 `<base>/aquasecurity/trivy/releases/download/v0.76.1/trivy_0.76.1_Linux-64bit.tar.gz` 和 `<base>/anchore/grype/releases/download/v0.121.0/grype_0.121.0_linux_amd64.tar.gz`（以及 `arm64` 归档）。
  - 固定的校验和仍然生效，所以镜像站无法替换成其他字节。
  - `HTTP_PROXY`、`HTTPS_PROXY` 和 `NO_PROXY` 会被遵循。镜像站主机可以在私有网络上。
  - 重定向只在 `https` 上跟随，最多 3 次，凭据绝不转发。
  - 直连私有、回环或链路本地地址会被拒绝，镜像站本身除外。在代理之后，服务端只能检查协议和重定向里的字面 IP，所以代理的出网策略必须让重定向远离内部主机。
- **出网**：`github.com` 和 `release-assets.githubusercontent.com`（GitHub 把发布资产重定向到那里；重定向主机可能变化，所以只有在必须时才按名称把它加入允许列表，下载在防火墙后失败时请查看服务端日志），或者只用你的镜像站。数据库还需要更多主机（见[网络访问](#网络访问)）。
- **状态**：下载期间，[就绪](#检查扫描器就绪状态)端点报告 `install_state: "installing"` 和代码 `scanner_installing`；失败后为 `install_state: "failed"`，带 `scanner_install_failed` 或 `scanner_install_noexec`。Prometheus 计数器 `openartifact_scanner_install_attempts_total{scanner,result}` 统计尝试次数；`result` 是 `installed`、`reused`、`unsupported_platform`、`download_failed`、`checksum_mismatch`、`extract_failed`、`noexec`、`insecure_location`、`failed` 之一。
- **版本**：固定的版本和校验和是 OpenArtifact 发行版的一部分，只随新发行版变化。想用其他版本，请自行安装并设置 `OPENARTIFACT_TRIVY_PATH` 或 `OPENARTIFACT_GRYPE_PATH`。

安全提示：`auto` 让服务端在运行时下载并执行第三方代码。校验和来自上游发行版自己的 `checksums.txt` 文件（生成清单时通过 TLS 获取，未做签名校验），所以保证的是服务端运行它在自己发行版里固定的那个构建，而不是上游可信。如果这不可接受，就在构建时把二进制打包进去（`SCANNERS` 构建参数），或者自己提供它们。

## 数据库与缓存目录

- **扫描从不下载。** 一次扫描离线运行 CLI，使用缓存目录里已有的数据库（`trivy --skip-db-update --offline-scan`、`GRYPE_DB_AUTO_UPDATE=false`），所以缓慢或被阻断的网络无法吃掉 120 秒的扫描时限。如果数据库不在那里，扫描会立刻以 `scanner_db_unavailable` 失败。
- **一个后台更新器负责下载它们。** 启动时（之后每隔 `OPENARTIFACT_SCANNER_UPDATE_INTERVAL`，默认 6h，最少 1h，`0` = 只跑一次），服务端为每个已安装的扫描器运行 `trivy image --download-db-only` 和 `grype db update`。失败会记录日志并以指数退避重试（1 分钟到 1 小时）。首次下载从不到一分钟（Trivy）到几分钟（Grype）不等；在它完成之前扫描器处于 `updating`（见[就绪](#检查扫描器就绪状态)）。
- **扫描器拿到的是裁剪过的环境**：Trivy 和 Grype 运行时带 `PATH`、`HOME`、`TMPDIR`/`TMP`/`TEMP`、`USER`、`LANG`/`LC_*`、`TZ`、代理变量（`HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`、`ALL_PROXY`，大小写皆可）、`SSL_CERT_FILE`、`SSL_CERT_DIR`、`XDG_CACHE_HOME`、`XDG_CONFIG_HOME`、`XDG_DATA_HOME`、`DOCKER_CONFIG`，以及服务端的任何 `TRIVY_*` / `GRYPE_*` 变量；服务端的其他变量（数据库密码、签名密钥、存储凭据）不会被传递。扫描器需要其他变量时（例如私有仓库的令牌），必须以 `TRIVY_*` / `GRYPE_*` 的形式给它。
- **缓存目录**：`OPENARTIFACT_SCANNER_CACHE_DIR`（`scanners.cacheDir`，一个绝对路径）。Trivy 用 `<dir>/trivy`，Grype 用 `<dir>/grype`。默认是 `<user cache dir>/openartifact/scanners`（`$XDG_CACHE_HOME` 或 `~/.cache`，否则是临时目录，在那里 `install: auto` 会被拒绝，见上文）。镜像设置的是 `/var/cache/openartifact/scanners`，归 uid 10001 所有，并声明为一个 `VOLUME`；根文件系统只读时把它留在卷上，并且持久化它，这样重启不会再次下载。镜像里环境变量已经设好，所以要改就用这个变量而不是 YAML 文件。
- **磁盘**：Trivy 数据库约占 1.6 GB，Grype 数据库约占 3.3 GB（Trivy 0.76.1、Grype 0.121.0）。缓存卷要为两者留出空间，并为刷新数据库时的第二份副本留出余量。
  - 在新的数据库就绪之前，扫描继续使用旧的。
  - 未完成的 Grype 下载目录会在每次更新前后被移除。
  - 除非你设置 `OPENARTIFACT_TRIVY_JAVA_DB_REPOSITORY`，Trivy 的 Java 索引（几百 MB）不会被下载。OpenArtifact 扫描的是软件包名称和版本，不是 JAR。

## 网络访问

| 扫描器 | 需要向哪出站 HTTPS | 用途 |
|---|---|---|
| `osv` | `api.osv.dev` | 每次扫描 |
| `trivy` | `mirror.gcr.io`（先尝试；它自己提供数据库）和 `ghcr.io`（它的 blob 来自 `pkg-containers.githubusercontent.com`） | 数据库下载，仅由后台更新器发起 |
| `grype` | `grype.anchore.io`（它自己提供列表和归档） | 数据库下载，仅由后台更新器发起 |
| 任意，带 `install: auto` | `github.com` 和 `release-assets.githubusercontent.com`（或你的 `downloadBaseUrl`） | 扫描器二进制，每个版本一次 |

对于 `trivy` 和 `grype`，扫描本身不需要网络。在受限网络里，要么放行这些主机，要么把更新器指向镜像站：`OPENARTIFACT_TRIVY_DB_REPOSITORY`（一个存放 `trivy-db` 副本的 OCI 仓库）和 `OPENARTIFACT_GRYPE_DB_URL`（一个 grype `listing.json` 的 URL）。在服务端环境里配置的 HTTP(S) 代理（`HTTPS_PROXY`、`NO_PROXY`）会传给这些 CLI。

## 离线（气隙）模式

`OPENARTIFACT_SCANNER_OFFLINE=true` 让更新器永不接触网络。你自己填充缓存目录，例如：

```sh
trivy image --download-db-only --cache-dir /srv/scanners/trivy            # on a connected host
GRYPE_DB_CACHE_DIR=/srv/scanners/grype grype db update                    # on a connected host
# copy /srv/scanners to the server's OPENARTIFACT_SCANNER_CACHE_DIR, owned by the server's user
```

打开离线模式且目录里没有数据库时，扫描器报告 `missing`，扫描以 `scanner_db_unavailable` 失败。更新就手动刷新这些文件；服务端会在下一次请求时注意到新的数据库文件。

## Docker 与 Kubernetes

构建打包了扫描器的镜像（这些二进制从上游 `aquasec/trivy` 和 `anchore/grype` 镜像按摘要固定地复制过来；最终阶段仍然没有 shell）：

```sh
docker build -f docker/Dockerfile --build-arg RUNTIME=distroless --build-arg SCANNERS=trivy -t openartifact:trivy .
```

想继续使用发布镜像，就从它派生：

```dockerfile
FROM ghcr.io/openartifact/openartifact:X.Y.Z
COPY --from=docker.io/aquasec/trivy:0.76.1@sha256:790fd66d1697395d8693d1acaa1ea702406a20f109b6fc7bac8db623eca6c06c /usr/local/bin/trivy /usr/local/bin/trivy
# grype: COPY --from=docker.io/anchore/grype:v0.121.0@sha256:621d56d1d68106b787022c81546f7e0a36202a25d1239f0c20195fab8c16f7ea /grype /usr/local/bin/grype
```

在 Kubernetes 和 Helm 上：

- 在缓存目录挂载一个可写的卷。`emptyDir` 就够了；PVC 能避免重启后再次下载。
- 让它可由 uid 和 gid 10001 写入（设置 Pod 的 `fsGroup: 10001`）。
- 放行到上述主机的出网，或者设置镜像站变量。保留只读的根文件系统。
- 每个 Pod 用各自的卷时，每个 Pod 都下载自己的一份。共享一个卷的副本只下载一次（见[运行时下载](#运行时下载install-auto)）。

## 检查扫描器就绪状态

`GET /api/v1/repositories/{name}/vuln/scanners`（仅管理员）按 `osv`、`trivy`、`grype` 的顺序报告每个扫描器：

```json
{"scanners":[
  {"name":"osv","available":true,"ready":true,"db_state":null,"db_updated_at":null,"install_state":null,"code":null,"message":null,"docs_url":null},
  {"name":"trivy","available":true,"ready":false,"db_state":"updating","db_updated_at":null,"install_state":"ready",
   "code":"scanner_db_unavailable","message":"The vulnerability database is being downloaded: retry in a few minutes.","docs_url":"…"},
  {"name":"grype","available":false,"ready":false,"db_state":null,"db_updated_at":null,"install_state":null,
   "code":"scanner_unavailable","message":"grype was not found on the server's PATH: …","docs_url":"…"}]}
```

`available` 是二进制能否启动；`ready` 是现在能否运行一次扫描。`db_state` 是 `ready`、`updating`、`failed`（上一次下载失败：见服务端日志）或 `missing`。`install_state`（`installing`、`ready` 或 `failed`，否则 `null`）表示[运行时下载](#运行时下载install-auto)的进度。当二进制在 `PATH` 上、已配置，或者 `install` 为 `none` 时它是 `null`。响应绝不包含文件系统路径或下载主机。Web UI 用它来在 *Scan package* 表单里禁用未就绪的扫描器，并显示 `message`，带上指向本节的一个链接。

| `code` | 含义 | 修复 |
|---|---|---|
| `scanner_unavailable` | 找不到该二进制，或者它不可执行 | 安装它、设置 `OPENARTIFACT_TRIVY_PATH` / `OPENARTIFACT_GRYPE_PATH`，或者设置 `…_INSTALL=auto` |
| `scanner_installing` | 正在下载固定的发行版（`install: auto`） | 等一两分钟 |
| `scanner_install_failed` | 下载、校验和检查或解压失败；这个平台没有固定的构建（消息会指出它）；安装目录对服务端用户不私有；缓存目录是共享临时目录；或者已安装的二进制在通过校验后消失或改变了（重启服务端） | 检查到下载主机（或 `downloadBaseUrl`）的出网、修正目录的所有权和权限、设置 `OPENARTIFACT_SCANNER_CACHE_DIR`；服务端日志里有原因；在其他平台上请自行提供二进制 |
| `scanner_install_noexec` | 二进制已安装但无法执行（`noexec` 挂载） | 用 exec 挂载缓存目录，或者自行提供二进制 |
| `scanner_db_unavailable` | 还没有漏洞数据库（仍在下载、下载失败，或者离线且没有数据库） | 等待、放行出网 / 设置镜像站，或者在离线模式下填充缓存 |

## 为什么用外部二进制

这个设计沿用 [zot](https://zotregistry.dev/) 的 CVE 扫描：扫描离线运行，针对一个由后台任务按间隔带退避刷新的数据库，并提供可配置的数据库仓库和就绪报告。zot 把 Trivy 作为 Go 库嵌入；OpenArtifact 改为运行这些 CLI，因为这样能让服务端二进制保持当前的大小，让它的模块图和漏洞面不引入 Trivy 的，让运维可以独立于服务端升级 Trivy，而且这也是同时提供 Grype 的唯一方式。如果 Trivy 提供稳定的库 API，会重新考虑嵌入。
