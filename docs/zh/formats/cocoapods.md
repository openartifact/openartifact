<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 5594b1a0c84189028c4f57ddf0f97097a108dec24d49475cf1b3ac883a1a3fca -->

# CocoaPods

> 简体中文 · [English](../../formats/cocoapods.md)

用 CocoaPods 仓库通过你自己的服务端安装 pod。`pod install` 从 OpenArtifact 而非 `cdn.cocoapods.org` 读取 pod 列表和 podspec,从 OpenArtifact 下载源码归档,内容只缓存一次,策展规则决定哪些 pod 版本可以被提供。

| 项 | 值 |
|---|---|
| 客户端来源 | Podfile 里的 `source 'https://HOST/repos/REPO'`,或 `pod repo add-cdn NAME https://HOST/repos/REPO` |
| 格式 id | `cocoapods` |
| 仓库类型 | 仅[代理](#创建代理仓库) |
| 默认上游(代理) | `https://cdn.cocoapods.org` |

这种格式没有托管仓库或组合仓库:创建它们会被拒绝。CocoaPods spec 仓库是静态的文件树,代理一次镜像一个请求,而 CocoaPods 没有对应的上传协议。代理不保留软件包列表。已缓存的文件显示在仓库的缓存列表里,并按常规的[代理缓存控制](../repositories/hosted-proxy-group.md#缓存-ttl)淘汰。[软件包回收站](../operations/trash.md)、清理策略、联邦和晋级不适用。

## 创建代理仓库

以管理员身份创建代理。默认上游就是公共 CDN,所以不需要其他字段。

Web UI:选择 **新建仓库**,类型选 **代理**,格式选 **CocoaPods**。

API:

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"trunk","format":"cocoapods","repo_type":"proxy"}'
```

声明式配置,用 `oa apply -f trunk.yaml` 应用([声明式配置](../integrations/declarative.md)):

```yaml
apiVersion: openartifact.io/v1
kind: Repository
metadata:
  name: trunk
spec:
  format: cocoapods
  repo_type: proxy
```

仓库字段在[创建仓库](../repositories/hosted-proxy-group.md#创建仓库)中有描述。要镜像私有的 CDN spec 仓库,设置 `upstream_url`,需要的话还设置 `upstream_username` 和 `upstream_password`。凭据只发往上游主机,绝不发往 pod 源码归档所在的主机。

## 配置客户端

按[认证](../security/authentication.md)中所述创建 OpenArtifact API 令牌;读权限就够。公开仓库,或开启了 `allowAnonymousRead` 的服务端,无需令牌即可读取。Web UI 的连接面板会用你自己的 URL 显示同样的片段。

CocoaPods 用 `curl` 下载,它从 `~/.netrc` 取凭据。`machine` 是不带端口的主机名,用户名被忽略,令牌是密码:

```text
machine HOST login oa password <TOKEN>
```

把该仓库用作 Podfile 的 source:

```ruby
source 'https://HOST/repos/REPO'

platform :ios, '15.0'

target 'App' do
  pod 'Alamofire', '5.9.1'
end
```

然后运行 `pod install`。要从命令行搜索和读取 spec,一次性注册该仓库:

```sh
pod repo add-cdn openartifact https://HOST/repos/REPO
pod search Alamofire
pod spec cat Alamofire --version=5.9.1
pod repo update openartifact
```

带多个 `source` 行的 Podfile 可以先把该仓库列在前面,再列一个私有 spec 仓库。存在于多个 source 中的 pod 取自第一个。

## 缓存了哪些内容

所有路径相对于 `HOST/repos/REPO`。

| 请求 | 行为 |
|---|---|
| `CocoaPods-version.yml` | 按仓库的缓存 TTL 缓存。它告诉客户端 pod 列表如何分片。 |
| `all_pods.txt` | pod 名称列表,缓存并按原样提供。 |
| `all_pods_versions_X_Y_Z.txt` | 一个分片里各 pod 的版本,按缓存 TTL 缓存。有策展规则时,服务端移除被隐藏的版本,以及不剩任何版本的 pod。 |
| `deprecated_podspecs.txt` | 按缓存 TTL 缓存。 |
| `Specs/X/Y/Z/NAME/VERSION/NAME.podspec.json` | 只缓存一次,因为已发布的 podspec 永不改变。服务端把它的 `source` 指向 OpenArtifact。 |
| `dl/X/Y/Z/NAME/VERSION/REF/FILE` | 某个 pod 版本的源码归档。服务端从上游 podspec 里的地址获取它,检查后缓存。 |

每个文档在缓存之前都会检查,所以强制门户的登录页不会被存储。服务端跟随 CDN 应答的重定向(公共 CDN 把 `Specs/` 请求转给 `cdn.jsdelivr.net`)。

源码归档从 podspec 发布的地址下载,绝不从客户端发来的地址下载。请求一个 podspec 没有发布的归档返回 `404`。

### 源码归档

podspec 说明 pod 的代码来自哪里。服务端提供两类源码,并重写 podspec 使其指向自己:

- **HTTP 源码。** 归档从发布的 URL 下载。podspec 给出 `sha256` 或 `sha1` 时,下载不匹配就会被拒绝,归档则永久缓存。
- **GitHub 仓库在 `tag` 或 `commit` 上的 git 源码。** 服务端下载 GitHub 为该 tag 或 commit 提供的 tarball。commit 永不改变,所以归档永久缓存。tag 可以移动,所以 tag 归档按仓库的缓存 TTL 缓存。

其他源码保持作者发布的样子,客户端直接从其来源获取:其他主机上的 git 源码、分支上的 git 源码,以及 Subversion 和 Mercurial 源码。它们不经过 OpenArtifact,所以没有互联网访问的构建无法安装这类 pod。在公共 CDN 的 250 个 pod 样本中,22 个属于这一类。

## 最小发布时长与策展

规则遵循[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。格式特有的部分:

- **名称。** 规则按发布时的样子命名 pod,含大小写:`Alamofire`。像 `Firebase*` 这样的 glob 匹配多个 pod。
- **版本。** 版本就是 pod 版本,例如 `5.9.1`。用 `*` 匹配任意版本。
- **被隐藏的版本**从它的分片里消失,它的 podspec 和归档返回 `403`。
- **`all_pods.txt`** 列出每个 pod 名称,包括规则隐藏的 pod。规则隐藏分片里的版本并拒绝 podspec,所以安装被隐藏版本的 `pod install` 会以明确的错误失败。
- **最小发布时长。** CDN 不发布日期,所以 `min_age_hours` 对这种格式不扣留任何东西。用策展规则阻止版本。

## 限制与行为

- **校验和会变。** 服务端重写每个 podspec 的 `source`,所以 `Podfile.lock` 里的 `SPEC CHECKSUMS` 与从公共 CDN 得到的不同,而且取决于你服务端的 URL。让每个开发者和 CI 都针对 OpenArtifact 运行 `pod install`,并提交生成出来的锁文件。针对 `cdn.cocoapods.org` 生成的锁文件会让 `pod install` 在首次使用时更新校验和。
- **GitHub tarball。** git 源码变成一个 tarball,它没有 `.git` 目录、没有子模块,也没有标记 `export-ignore` 的文件。需要它们的 pod 无法通过代理安装。
- **仅限分片仓库。** 上游必须像公共 CDN 一样发布带 `prefix_lengths` 的 `CocoaPods-version.yml`。没有它的上游不受支持。
- **Pod 名称。** 名称可以包含空格,正如少数已发布的 pod 那样。
- **只读。** 所有不是 `GET` 或 `HEAD` 的请求都返回 `405`。
- **纯 HTTP 警告。** 如果你的服务端通过 `http` 访问,`pod install` 会警告 pod 正通过未加密协议下载。请用 HTTPS 提供 OpenArtifact。
- **配额与缓存。** 代理缓存不按[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)计量。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `CDN: URL couldn't be downloaded ... 401` | `~/.netrc` 里没有该主机的条目,或令牌错误。 | 添加 `machine HOST login oa password <TOKEN>`,只用主机名,不带端口、不带 scheme。 |
| `Unable to find a specification for 'NAME'` | 上游不存在该 pod,或每个版本都被规则隐藏。 | 检查名称和策展规则。 |
| podspec 或归档返回 `403` | 策展扣留了该版本。 | 换一个版本,或修改规则。 |
| `dl/...` 返回 `404` | URL 与缓存的 podspec 不匹配,例如从另一个服务端复制来的锁文件或 podspec。 | 再次运行 `pod repo update` 和 `pod install`。 |
| 归档返回 `502` | 归档与其 podspec 发布的校验和不匹配,或来源无法访问。不缓存任何内容。 | 重试;若持续出现,报告给该 pod 的作者。 |
| `pod install` 改动 `Podfile.lock` 校验和 | 锁文件是针对另一个 source 生成的。 | 见[校验和会变](#限制与行为);提交新的锁文件。 |
| pod 下载绕过了 OpenArtifact | 它的源码是分支、非 GitHub git 主机或 Subversion。 | 单独镜像它,或固定一个代理能提供的源码。 |
| 创建托管仓库或组合仓库被拒绝 | 该格式仅限代理。 | 创建代理仓库。 |
