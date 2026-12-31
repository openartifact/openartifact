<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 09d0defff1ed0d60473d9555ffb8e0aa25bf5aa588999228394fcf411e16fa8e -->

# Terraform 与 OpenTofu

> 简体中文 · [English](../../formats/terraform.md)

把格式为 `terraform` 的仓库用作 Terraform 和 OpenTofu 模块与提供商的私有仓库。托管仓库存储你发布的内容,代理仓库镜像公共仓库,组合仓库把两者合并到同一个命名空间下。提供商的校验和由服务端签名。

| 项 | 值 |
|---|---|
| 仓库主机 | OpenArtifact 主机,即下文的 `HOST`(不带 `https://`,不带路径) |
| 模块来源 | `HOST/REPO/MODULE/SYSTEM` |
| 提供商来源 | `HOST/REPO/TYPE` |
| 发布 URL | `HOST/repos/REPO/_api/...` |
| 格式 id | `terraform` |
| 仓库类型 | 托管、[代理](#代理仓库)、[组合](#组合仓库);见[托管、代理、组合](../repositories/hosted-proxy-group.md) |
| 默认上游(代理) | `https://registry.terraform.io` |

仓库名就是命名空间。名为 `acme` 的仓库让 `HOST/acme/vpc/aws` 成为系统 `aws` 的模块 `vpc`,让 `HOST/acme/random` 成为提供商 `random`。模块和提供商共用同一个仓库。权限、配额、[回收站](../operations/trash.md)、Webhook 和[清理](../repositories/cleanup-and-quotas.md)与其他格式一样工作。

`ivy`、`maven`、`raw` 和 `sbt` 这几个名字不能用作命名空间。这些仓库在各自的 `/repos/ivy/REPO` 等前缀下提供服务,所以仓库 API 永远访问不到它们。见 [URL 约定](README.md#url-约定)。

## 配置客户端

Terraform 读取 `~/.terraformrc`(或 `TF_CLI_CONFIG_FILE` 指定的文件)。OpenTofu 读取 `~/.tofurc`(或 `TF_CLI_CONFIG_FILE`)。两者内容相同。Web UI 的连接面板会用你自己的 URL 显示同样的片段。

按[认证](../security/authentication.md)中所述创建 API 令牌。对仓库的读权限让你可以安装;写权限让你可以发布。

```hcl
credentials "HOST" {
  token = "<TOKEN>"
}
```

主机名的写法要与 source 地址中完全一致,有端口就带上端口。不想用文件,就改为导出令牌。把主机名中的点替换成下划线(连字符变成双下划线):

```sh
export TF_TOKEN_artifacts_example_com=<TOKEN>
```

不支持 `terraform login` 和 `tofu login`,因为它们使用 OpenArtifact 不提供的 OAuth 流程。公共仓库(或 `allowAnonymousRead`)无需凭据即可读取。写入始终需要令牌。

### 仓库要求

以下要求是两款客户端对仓库提出的,不是对 OpenArtifact 提出的。

| 要求 | 原因 |
|---|---|
| 使用客户端信任证书的 HTTPS | 服务发现和每次仓库调用都用 `https://`。 |
| 主机名含点,例如 `artifacts.example.com` | 只有当 source 的第一段含点时,客户端才把它读作仓库主机。允许带端口。 |
| `https://HOST/.well-known/terraform.json` 处的发现文档 | OpenArtifact 自行提供它,无需认证。 |
| 私有仓库需要带 API 令牌的 `credentials` 块 | 两款客户端都以 `Authorization: Bearer <TOKEN>` 发送它。 |
| 任何反向代理都转发公共主机名 | 下载 URL 是相对客户端调用的仓库 URL 解析的。 |

`localhost` 和 `oa` 这类单标签名字会失败,报 `must contain at least one dot`。

反向代理与 TLS:

- 在 OpenArtifact 前面终止 TLS,或给服务端自己的证书。原样转发 `/`,包括 `/.well-known/terraform.json` 和 `/terraform/dl/`。
- 在路径前缀下运行时,设置 `BASE_URL`。只有它的路径用于票据 URL。发现文档仍在主机根路径,所以要把公共主机上的 `/.well-known/terraform.json` 也路由到服务端。
- 转发 `Host` 或 `X-Forwarded-Host`,带上公共主机名和任何非默认端口。`X-Forwarded-*` 只信任来自 `OPENARTIFACT_TRUSTED_PROXIES` 中的对端。
- 允许请求体大到你的文件那么大:提供商 zip 最大 1 GiB,模块归档最大 256 MiB。代理缓冲和 `client_max_body_size` 这类限制不能截断它们。
- 私有 CA 通过操作系统信任库或 `SSL_CERT_FILE` 获得信任。两款客户端都没有跳过校验的旗标。

## 发布

两款客户端都不能发布,所以仓库有自己的端点 `HOST/repos/REPO/_api/...`。开头的 `_api` 永远不是合法的 Terraform 名字,所以绝不会与仓库读取冲突。你需要具有写权限的令牌(`DELETE` 需要删除权限)。代理仓库和组合仓库是只读的。

```sh
export OA_URL=https://HOST
export OA_TOKEN=<TOKEN>
```

### 发布模块

模块归档是 `.zip` 或 `.tar.gz`。服务端从内容判断类型,而不是从文件名或 `Content-Type`。模块的 `*.tf` 或 `*.tf.json` 文件必须位于归档根目录,或位于单个顶层目录内。在后一种情况下,下载响应指向该目录(`…//DIR`),因此 `terraform init` 安装的是它的内容;目录名可以使用字母、数字和 `. _ + @ ~ -`。模块按名称、系统(它面向的提供商,例如 `aws`)和不带 `v` 前缀的 [semver](https://semver.org) 版本寻址。

```sh
tar -czf vpc-1.0.0.tar.gz -C ./vpc .
curl -fsS -X PUT -H "Authorization: Bearer $OA_TOKEN" \
  --data-binary @vpc-1.0.0.tar.gz \
  "$OA_URL/repos/REPO/_api/modules/vpc/aws/1.0.0"
```

成功返回 `201` 和 `{"id", "name", "system", "version", "sha256", "size"}`。发布已存在的版本返回 `409`;请先删除它。

### 发布提供商

一个提供商版本是每个平台一个 zip,分别上传到 `.../providers/TYPE/VERSION/OS/ARCH`。`OS` 和 `ARCH` 是小写的 Go 名称(`linux`、`darwin`、`windows`、`freebsd`;`amd64`、`arm64`、`386`、`arm`)。

- zip 根目录下以 `terraform-provider-TYPE_vVERSION` 存放提供商二进制文件。接受 `_x5` 后缀和 `.exe` 扩展名。
- 按约定把 zip 命名为 `terraform-provider-TYPE_VERSION_OS_ARCH.zip`。服务端从 URL 推导平台,无论上传时叫什么名字,都以该名字提供文件。
- 协议版本取自以下第一项存在的内容:
  1. 请求上的 `?protocols=5.0,6.0`。
  2. zip 内 `terraform-registry-manifest.json` 中的 `metadata.protocol_versions`。
  3. 该版本已存储的协议。
  4. `5.0`。
- 同一版本的所有平台最终必须具有相同的协议列表。显式给出的列表与已存储的不同则返回 `409`。
- `X-Checksum-Sha256` 是可选的,但在 CI 中推荐使用。发送文件的十六进制 SHA-256。存储的摘要不同时服务端返回 `400`,因此被截断的传输永远不会变成已发布版本。

```sh
for platform in linux/amd64 linux/arm64 darwin/arm64; do
  os=${platform%/*}; arch=${platform#*/}
  GOOS=$os GOARCH=$arch go build -o terraform-provider-hello_v1.0.0
  zip -q "terraform-provider-hello_1.0.0_${os}_${arch}.zip" terraform-provider-hello_v1.0.0 terraform-registry-manifest.json
  curl -fsS -X PUT -H "Authorization: Bearer $OA_TOKEN" \
    -H "X-Checksum-Sha256: $(sha256sum "terraform-provider-hello_1.0.0_${os}_${arch}.zip" | cut -d' ' -f1)" \
    --data-binary @"terraform-provider-hello_1.0.0_${os}_${arch}.zip" \
    "$OA_URL/repos/REPO/_api/providers/hello/1.0.0/$os/$arch"
done
```

成功返回 `201` 和 `{"id", "type", "version", "os", "arch", "protocols", "sha256", "size"}`。已经产出 `terraform-provider-TYPE_VERSION_OS_ARCH.zip` 文件的 GoReleaser 构建按同样方式上传,每个 zip 一个 `PUT`。

### 删除

```sh
# one module version
curl -fsS -X DELETE -H "Authorization: Bearer $OA_TOKEN" "$OA_URL/repos/REPO/_api/modules/vpc/aws/1.0.0"
# one provider platform
curl -fsS -X DELETE -H "Authorization: Bearer $OA_TOKEN" "$OA_URL/repos/REPO/_api/providers/hello/1.0.0/linux/amd64"
# every platform of a provider version
curl -fsS -X DELETE -H "Authorization: Bearer $OA_TOKEN" "$OA_URL/repos/REPO/_api/providers/hello/1.0.0"
```

删除会进入[回收站](../operations/trash.md)。成功返回 `200` 和 `{"deleted": N}`;没有匹配项返回 `404`。

## 安装与使用

### 安装模块

```hcl
module "vpc" {
  source  = "HOST/REPO/vpc/aws"
  version = "1.0.0"
}
```

```sh
terraform init        # or: tofu init
```

`version` 遵循通常的约束语法(`~> 1.0`)。不带它时使用最新的稳定版本。带子目录的 source(`HOST/REPO/vpc/aws//modules/subnet`)可用,因为归档是整体解包的。

### 安装提供商

```hcl
terraform {
  required_providers {
    hello = {
      source  = "HOST/REPO/hello"
      version = "1.0.0"
    }
  }
}
```

`init` 下载当前平台的 zip,用已签名的 `SHA256SUMS` 校验它,并写入 `.terraform.lock.hcl`。请提交锁文件。要为每个目标平台预填校验和,在仓库可达时运行:

```sh
terraform providers lock -platform=linux_amd64 -platform=darwin_arm64   # or: tofu providers lock ...
```

### 服务发现

服务端根路径的 `GET /.well-known/terraform.json` 是公开的,以 `application/json` 响应,并带 `Cache-Control: public, max-age=300`:

```json
{"modules.v1": "https://HOST/repos/", "providers.v1": "https://HOST/repos/"}
```

值是 `PREFIX/repos/`,其中 `PREFIX` 是显式 `BASE_URL` 的路径(否则为空)。客户端会在其后追加 `REPO/...`。

### 端点

路径相对于 `HOST/repos/REPO`。响应是 JSON。错误是 `{"errors": ["message"]}` 并带对应状态码。读取需要 `read`,`PUT` 需要 `write`,`DELETE` 需要 `delete`。公共仓库上的匿名读取可用。

| 方法与路径 | 用途 |
|---|---|
| `GET /MODULE/SYSTEM/versions` | `{"modules": [{"versions": [{"version": "1.0.0"}]}]}`;没有版本时 `404` |
| `GET /MODULE/SYSTEM/VERSION/download` | `204`,带 `X-Terraform-Get: <ticket URL>`,打包在目录中的模块后面跟 `//DIR` |
| `GET /MODULE/SYSTEM/download` | `302` 到最新稳定版本的下载路径(没有稳定版本时是最新版本) |
| `GET /MODULE/SYSTEM/VERSION`, `GET /MODULE/SYSTEM` | 详情:`id`、`namespace`、`name`、`provider`、`version`、`published_at`、`downloads`(第二种形式返回最新版) |
| `GET /TYPE/versions` | `{"versions": [{"version", "protocols", "platforms": [{"os", "arch"}]}]}` |
| `GET /TYPE/VERSION/download/OS/ARCH` | 软件包详情:`protocols`、`os`、`arch`、`filename`、`download_url`、`shasums_url`、`shasums_signature_url`、`shasum`(zip 的 SHA-256)、`signing_keys`;没有签名密钥时 `503` |
| `GET`, `HEAD /terraform/dl/TICKET/FILE`(服务端根路径) | [票据](#下载票据)中指定的文件 |
| `GET /.well-known/terraform.json`(服务端根路径) | [服务发现](#服务发现) |
| `PUT /_api/modules/MODULE/SYSTEM/VERSION` | 发布模块(`201`;已存在时 `409`) |
| `PUT /_api/providers/TYPE/VERSION/OS/ARCH[?protocols=5.0,6.0]` | 发布一个平台 zip;可选 `X-Checksum-Sha256` |
| `DELETE /_api/modules/MODULE/SYSTEM/VERSION` | 删除一个模块版本 |
| `DELETE /_api/providers/TYPE/VERSION/OS/ARCH` | 删除一个平台 |
| `DELETE /_api/providers/TYPE/VERSION` | 删除一个版本的所有平台 |

## 提供商签名

Terraform 和 OpenTofu 会拒绝其 zip 未列入 `SHA256SUMS` 文件的提供商,该文件必须用仓库发布的密钥签名。OpenArtifact 在服务端签名。

- 对提供商版本的每次请求,服务端都用已存储的 zip 构建 `SHA256SUMS`,并用分离的 OpenPGP 签名对它签名。该文件每个平台一行(`<sha256>  terraform-provider-TYPE_VERSION_OS_ARCH.zip`),按文件名排序。
- 仓库响应在 `signing_keys` 中带签名者的公钥,所以客户端无需导入密钥。
- 签名者是仓库的活动 GPG 密钥:为它激活的密钥,否则是全局活动密钥。用 `oa gpg`(`generate`、`import`、`activate KEY --repository REPO`)、**Settings > GPG and signing** 或 [管理员 GPG API](../security/signing.md#仓库元数据签名gpg) 管理密钥。密钥在 `OPENARTIFACT_SECRET_KEY` 下密封存储;见[签名](../security/signing.md)。
- 没有活动密钥时,提供商端点返回 `503` 和 `no GPG signing key is configured for this repository`,`init` 会失败。模块不签名,也不需要密钥。
- 别处生成的 `SHA256SUMS` 文件和签名(GoReleaser 的 `signs:` 步骤)无法上传。只存储 zip,由服务端对它们签名。你的构建可以保持不签名。

```sh
oa gpg generate --name registry --algorithm rsa4096 --activate
# or: oa gpg activate registry --repository REPO
```

向已有版本添加平台会改变 `SHA256SUMS` 及其签名。已经锁定该版本的客户端继续用锁文件中的校验和工作。

更换活动密钥只影响之后的 `init` 运行。不存储任何签名,所以激活、轮换或移除密钥都无需重新签名,并在下次请求时生效。已有的锁文件锁定的是 zip 哈希(`zh:`),不是密钥。在轮换前一刻取到软件包文档、在轮换后一刻取到签名的客户端,那一次 `init` 会失败;重试即可。

## 下载票据

Terraform 和 OpenTofu 不会向仓库返回的下载 URL 发送凭据(模块用 `X-Terraform-Get`;提供商用在 `download_url`、`shasums_url` 和 `shasums_signature_url`)。它们还会先对归档发 `HEAD`。因此私有仓库无法用 API 令牌保护这些 URL。

改为由已认证的仓库调用签发下载票据。该调用已经通过访问、隔离和许可证检查。返回的 URL 是路径绝对式的:`PREFIX/terraform/dl/<ticket>/<file name>`。`PREFIX` 只是显式 `BASE_URL` 的路径。Terraform 相对仓库调用来解析该 URL。

- 票据用从 `AUTH_HMAC_KEY` 派生的密钥签名,有效期为 15 分钟。
- URL 以真实文件名结尾(`vpc-aws-1.0.0.zip`、`terraform-provider-hello_1.0.0_linux_amd64.zip`),因为客户端从扩展名选择解包器。
- 一张票据只授予对某个仓库某一文件的读访问。过期、被改动或来自别处的票据返回 `403`,但不说明是哪种。
- 任何持有票据 URL 的人都能在该文件过期前下载它。别让它们出现在公共日志里。它们不能用在任何其他路由上。
- 票据路由按设计位于访问控制之外。它以 `Cache-Control: private, no-store` 响应 `GET` 和 `HEAD`。
- 下载在票据签发时计数。
- 各副本必须共享同一个 `AUTH_HMAC_KEY`(见[需要保留的机密](../getting-started/upgrading.md#必须保留的机密))。否则一个副本签发的票据会被另一个副本拒绝。没有票据密钥时,下载调用返回 `503`。
- 下载发往客户端用于仓库调用的主机。在路径前缀下部署却没有设置 `BASE_URL`,或 `BASE_URL` 路径写错,会最先在这里暴露:仓库调用正常,下载失败。

## 代理仓库

代理仓库通过 OpenArtifact 提供公共仓库。客户端像使用托管仓库一样使用它,主机、凭据和[配置客户端](#配置客户端)都相同。

用 API 或 Web UI 创建。`upstream_url` 默认为 `https://registry.terraform.io`。OpenTofu 用 `https://registry.opentofu.org`。任何实现同一协议的仓库都可用。

```sh
curl -fsS -X POST -H "Authorization: Bearer $OA_TOKEN" -H "Content-Type: application/json" \
  "$OA_URL/api/v1/repositories" \
  -d '{"name":"hashicorp","format":"terraform","repo_type":"proxy"}'
```

之后提供商块写 `source = "HOST/hashicorp/random"`。

### 仓库名称

仓库名就是上游命名空间,而且必须是合法的命名空间(见[名称](#限制与行为))。名为 `hashicorp` 的代理仓库提供 `registry.terraform.io/hashicorp/*`:提供商 `HOST/hashicorp/random` 和模块 `HOST/hashicorp/consul/aws`。

提供商需要真实命名空间,因为它的类型和发布校验和属于该命名空间。为你使用的每个上游命名空间创建一个代理仓库。想要单一名字就用[组合仓库](#组合仓库)合并它们。

### 缓存与上游发现

- 需要时读取上游的 `/.well-known/terraform.json`。`modules.v1` 和 `providers.v1` 可以是相对或绝对的。两者都不声明的仓库返回 `502`。
- 模块版本列表、提供商版本列表、提供商软件包文档和发现文档按仓库的缓存 TTL 缓存。不存在的软件包做负缓存。见[缓存 TTL](../repositories/hosted-proxy-group.md#缓存-ttl)。
- 上游失败时,已缓存文档以陈旧副本继续提供,并带 `Warning` 头,最长到最大陈旧时长。
- 版本列表会被清理:不是合法 semver 的版本、不是合法 `os_arch` 名称的平台会被丢弃。
- 代理缓存不计入存储配额。

### 归档文件

模块归档和提供商 zip 通常位于其他主机,例如 GitHub releases 或 `releases.hashicorp.com`。代理把 `X-Terraform-Get`、`download_url`、`shasums_url` 和 `shasums_signature_url` 重写为本服务端的[下载票据](#下载票据)。客户端从不访问那些主机。

文件在首次下载时获取,之后存储并从缓存提供。每次重定向跳转都会重新校验。仓库的上游凭据只发给仓库主机,绝不发给归档主机。

### 提供商完整性

- 存储前,zip 会对照软件包文档的 `shasum` 和上游 `SHA256SUMS` 中它那一行做校验。不匹配,或响应体不是 zip,返回 `502` 且什么都不存储。
- 已缓存的 zip 会被固定。当上游之后为同一版本声明另一个 `shasum` 时,缓存的副本、它的 `SHA256SUMS` 和签名都会被丢弃。随后校验并获取新文件。
- `SHA256SUMS`、它的签名和上游 `signing_keys` 原样提供。提供商自己的签名密钥保持不变,不涉及 OpenArtifact 的密钥,客户端像对照公共仓库一样校验。

### 模块完整性

各仓库不发布模块归档的校验和。代理存储它取到的第一份副本的 SHA-256。之后同一版本若有不同副本则拒绝(`502`,记录日志,绝不存储)。因此版本在缓存期间不会在你脚下改变。

比较需要缓存条目。该条目生存一个缓存 TTL,之后保留 `max_stale_seconds`,再过一个小时被代理缓存 worker 淘汰(见[上游失败](../repositories/hosted-proxy-group.md#上游故障与继续提供陈旧副本))。在那之前变更过的归档返回 `502`;之后下一次下载会固定上游提供的内容。未缓存的归档无从比较。对于绝不能改变的模块,把它们发布到托管仓库。

### 模块来源

会获取两类模块来源。

- **GitHub 仓库。** 公共仓库对几乎每次模块下载都返回 `git::https://github.com/ORG/REPO?ref=SHA`。代理接受 `git::https://github.com/ORG/REPO[.git]`、`https://github.com/ORG/REPO[.git]` 和裸的 `github.com/ORG/REPO`。每种都可以带 `?ref=`(提交、标签或分支;不带时是 `HEAD`)。`depth` 参数被忽略。代理下载 `https://codeload.github.com/ORG/REPO/tar.gz/REF` 并以 `.tar.gz` 提供。owner、仓库和 ref 会严格校验:不能有 `..`、不能有 `//`、不能以 `-` 开头、不能有空格。
- **普通归档 URL。** 以 `.zip`、`.tar.gz`、`.tgz`、`.tar.bz2`、`.tbz2`、`.tar.xz`、`.txz` 或 `.tar` 结尾的 `https://` 或 `http://` URL,或带 `?archive=zip`(或 `tar.gz` 等)提示的 URL,代理在获取前会剥掉该提示。不是裸仓库地址的 `github.com` URL,例如发布归档,属于普通归档 URL。

`//subdir` 选择器可用于 GitHub 来源以及 `.zip`、`.tar.gz` 和 `.tgz` URL,例如 `https://host/x.tar.gz//modules/net`。它相对于归档根目录(普通归档)或仓库根目录(GitHub)。它必须是干净的相对路径:不能有 `..`、不能有空段、不能有反斜杠。

模块在缓存前会重新打包:

- 对 GitHub 来源,剥掉单一的包装目录(`REPO-SHA/`)。带子目录时,只保留它下面的条目,并去掉该前缀。
- `.zip` 保持为 zip。其他一切以 `.tar.gz` 提供。
- 重新打包应用与已发布模块相同的限制。它拒绝符号链接、硬链接、设备文件、重复条目和路径穿越。这样的归档返回 `502`,绝不存储。

重新打包后字节的 SHA-256 在该版本首次缓存时被固定。缓存条目过期后移动过的分支或标签会返回 `502`,而不是悄悄改变模块。像各仓库那样,使用提交 SHA 或发布标签。

其他所有来源都以 `501` 拒绝,并在消息中指向此处:

- GitHub 上除 `git::` 以外的强制 getter(`hg::`、`s3::`、`gcs::`……)
- `github.com` 以外的 Git 主机
- scp 风格地址(`git@github.com:org/repo`)和 `ssh://` URL
- 带凭据的 URL
- zip 或 tar.gz 以外归档格式上的 `//subdir`
- getter 参数 `sshkey`、`checksum` 和 `filename`,以及 GitHub 来源上除 `ref` 和 `depth` 以外的一切

### 模块详情

代理仓库上的 `GET /MODULE/SYSTEM/VERSION` 由版本列表生成。`published_at` 不存在,`downloads` 为 `0`。托管仓库返回上传时间和真实下载计数(批量写入,所以最多滞后 `DB_DOWNLOAD_COUNT_FLUSH_INTERVAL`)。

### 隔离与访问

被阻止的仓库返回 `403`。被隔离的软件包返回 `403` 和代码 `ARTIFACT_QUARANTINED`,且不签发票据。

### 最小发布时长与策展

两者都不适用于 terraform 代理仓库。API 会拒绝 `off` 以外的 `curation_mode`。它接受 `min_age_hours`,但该设置不起作用。该协议的版本列表、软件包文档和模块下载响应都不带发布时间,策展规则也不会被评估。支持这两项的格式见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。

## 组合仓库

组合仓库把格式为 `terraform` 的托管仓库和代理仓库合并到同一个命名空间下,即组合仓库的名称。它是只读的。

合并按模块名称和提供商类型进行,而不是按上游命名空间。来自 `hashicorp` 代理仓库的 `random` 和托管仓库中的自研 `random` 算作同一个提供商。

- **托管成员赢得名称。** 调用者可以读取的托管成员拥有的模块名称(`MODULE/SYSTEM`)或提供商类型,只由托管成员提供。代理成员绝不会为它添加版本。没有可读托管成员拥有的名称,按成员顺序由代理仓库提供。这防止公共软件包遮蔽内部软件包。[`merge_proxy_versions`](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称) 设为 `true` 会关掉该规则。
- **版本列表会被合并**,跨越提供该名称的成员,升序排序。出现两次的版本由顺序上第一个成员提供。提供商平台按版本合并。不带版本的模块调用(`MODULE/SYSTEM` 和 `MODULE/SYSTEM/download`)表示合并列表中最新的稳定版本。
- **下载来自所属成员。** 软件包文档和模块下载由提供该版本的成员应答,票据 URL 属于该成员的仓库。
- **签名密钥留在成员处。** 托管成员用自己的仓库密钥签名。代理成员提供上游密钥和校验和。组合仓库没有自己的密钥。
- **详情和 id 会被重写**为组合仓库的命名空间(`id`、`namespace`),因为客户端寻址的是组合仓库。
- **访问。** 读取组合仓库需要对它拥有读权限。调用者不能读取的成员会被跳过。对托管优先规则而言,它视为不存在:只由这样的成员拥有的名称,由代理仓库提供。
- **权限查询失败。** 如果无法查询对某个成员的权限,请求将返回 `503`。

## 限制与行为

- **名称。** 命名空间、模块名称、系统和提供商类型使用 Terraform 自己的规则:字母、数字、`-` 和 `_`,以字母或数字开头和结尾,最多 64 个字符。`packages` 被拒绝用作模块名称或提供商类型,因为 Web UI 占用 `/repos/REPO/packages/...`。`versions` 被拒绝用作模块系统,因为它会与 `versions` 端点冲突。两者都返回 `400`,和任何格式错误的名称、版本、OS 或架构一样。
- **版本**是不带 `v` 前缀的 semver 2.0,最多 100 个字符。允许预发布版(`1.0.0-rc.1`)。拒绝构建元数据(`1.0.0+b1`)。不带版本的模块下载在选择最新稳定版本时会跳过预发布版。
- **不可变版本。** 活动版本绝不会被覆盖;第二次 `PUT` 返回 `409`。删除它再重新发布。[回收站](../operations/trash.md)不阻塞坐标。提供商平台也是不可变的,但允许向已发布版本添加缺失的平台。开启[不可变发布](../operations/trash.md#不可变发布)后,删除稳定版本返回 `409`,除非管理员传入 `?force=true`。
- **大小限制。** 模块归档最大 256 MiB,提供商 zip 最大 1 GiB。更大的请求体返回 `413`。
- **归档安全。** 上传的归档在存储前会校验,失败绝不会是 `500`。
  - 损坏或不安全的归档返回 `400`:不是合法的 zip 或 tar.gz、零字节、绝对路径、`..` 段、反斜杠、NUL 字节、符号链接、硬链接、重复条目、超过 20000 个条目、单个条目或解包总大小超过 2 GiB(模块总计 1 GiB),或总大小超过 100 MiB 后压缩比高于 1000。
  - 格式良好但形状不对的归档返回 `422`:模块在根目录或它的单个顶层目录下没有 `*.tf` 或 `*.tf.json` 文件、提供商 zip 根目录下没有 `terraform-provider-TYPE_vVERSION`,或 `terraform-registry-manifest.json` 无效。
- **配额。** [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)在上传存储前预留,每次失败时释放。超出配额返回 `507`。一个模块版本是一个制品;每个提供商平台是一个制品。
- **隔离与许可证策略。** 被[隔离](../security/scanning.md#上传后隔离)的模块或提供商平台不会被提供:本该签发票据的仓库调用返回 `403` 和代码 `ARTIFACT_QUARANTINED`。隔离前签发的票据在过期前一直可用,最多 15 分钟。Terraform 上传不声明许可证,所以 `block` 许可证策略不会在上传时拒绝它们。设置许可证[属性](../repositories/properties.md)以让上传后路径生效。
- **缓存。** `versions` 端点应答 ETag/304。对公共仓库的匿名读取发送 `Cache-Control: public, max-age=N`,否则发送 `private, no-cache`。发现文档始终是 `public, max-age=300`。票据下载是 `private, no-store`。
- **回收站。** 每个模块版本和每个提供商平台都是独立的 `terraform_module` 条目,列作 `modules/MODULE/SYSTEM` 或 `providers/TYPE`,提供商带平台 `OS_ARCH`。恢复每个平台才能带回一个版本。见[回收站](../operations/trash.md)。
- **清理。** 清理策略按模块和提供商计数版本,同一提供商版本的所有平台算在一起。见[清理策略](../repositories/cleanup-and-quotas.md#支持的格式)。
- **扫描与 SBOM。** 归档像其他制品一样被列出和搜索。不会解析模块的 `.tf` 文件来获取依赖,所以不会从它们产生 SBOM 组件或漏洞发现。
- **Webhook 与指标。** `artifact.uploaded` 和 `artifact.deleted` 像其他格式一样触发。`openartifact_uploads_total{format="terraform"}` 统计发布请求。
- **目录。** Web UI 每个模块版本显示一行,每个提供商平台显示一行,并带模块或提供商来源的安装片段。

## 排错

| 现象 | 原因与修复 |
|---|---|
| `must contain at least one dot` | 仓库主机不含点,所以客户端把它读作公共仓库上的命名空间。请使用真实 DNS 名称。在一台机器上测试时,添加 `/etc/hosts` 条目和该名称的证书。 |
| `Failed to request discovery document` ... `x509: certificate signed by unknown authority` | 客户端不信任该证书。在系统信任库中安装 CA,或设置 `SSL_CERT_FILE`。没有不安全模式。 |
| `Failed to request discovery document` ... `server gave HTTP response to HTTPS client`,或连接被拒绝 | 访问主机时用了错误的端口,或没走 TLS。把 TLS 放在 OpenArtifact 前面;服务发现始终是 `https://`。 |
| 服务发现因内容类型或无效响应错误而失败 | 反向代理拦截了 `/.well-known/` 或改写了内容类型,或者该主机不是 OpenArtifact。`curl -i https://HOST/.well-known/terraform.json` 必须显示 `200` 和 `Content-Type: application/json`。 |
| 私有仓库 `init` 时返回 `401`、`403` 或 `Unauthorized` | 没有针对确切主机的 `credentials` 块(或 `TF_TOKEN_...`)、令牌过期,或令牌没有读权限。 |
| 仓库调用正常,下载返回 `403` | 票据已过期(15 分钟,例如插件缓存卡住),或由 `AUTH_HMAC_KEY` 不同的副本签发。重试,并检查所有副本上的 `AUTH_HMAC_KEY`。 |
| 仓库调用正常,下载因连接错误或 `http://` URL 而失败 | 前面的代理没有转发公共主机或协议(检查 `X-Forwarded-Host`、`X-Forwarded-Proto`、`OPENARTIFACT_TRUSTED_PROXIES`),或 `BASE_URL` 的路径写错。修复后重启。 |
| `503` 和 `no GPG signing key is configured for this repository` | 仓库没有活动密钥,也没有全局密钥。运行 `oa gpg generate --activate`,或 `oa gpg activate KEY --repository REPO`。 |
| `Failed to install provider` ... `doesn't match any of the checksums` | 写锁文件后版本改变了(添加了平台,或版本被删除后重新发布)。对你的平台运行 `terraform init -upgrade` 或 `terraform providers lock`。 |
| `does not support the platform linux_arm64` 或 `no available releases match` | 没有为该 OS 和架构上传 zip,或约束没有匹配项。`GET /repos/REPO/TYPE/versions` 会列出每个版本的平台。 |
| 代理上返回 `501` 和 `unsupported module source` | 仓库把模块指向代理不获取的来源。见[模块来源](#模块来源)。对该模块改用托管仓库,或直接使用来源地址。 |
| 之前可用的模块下载返回 `502` | 模块在上游改变了(移动的分支或标签),或归档未通过重新打包检查。已固定的副本会保留到缓存 worker 淘汰它;见[模块完整性](#模块完整性)。 |
| 代理下载提供商或模块时返回 `502` | 上游或发布主机宕机、重定向到被阻止的地址,或提供的文件校验和失败或不是归档。什么都不存储。服务端日志会指明仓库、路径和摘要。 |
| 发布返回 `409` | 版本或平台已存在,或新平台的 `protocols` 与已存储的不同。请先删除它,或传入相同的 `?protocols=`。 |
| 发布提供商时返回 `400` 且消息中含 `checksum` | `X-Checksum-Sha256` 与收到的字节不匹配。请重试上传。 |
| 发布返回 `422` 或 `400` | 归档被拒绝,见[归档安全](#限制与行为)。提供商二进制文件命名有误,或模块没有 `.tf` 文件。 |
