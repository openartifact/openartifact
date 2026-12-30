<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 22e56443cbd48f6924cdc095da78388367bf9d6c6dd62268828f019cacaca9f9 -->

# npm

> 简体中文 · [English](../../formats/npm.md)

用 npm 仓库,就能通过 `npm`、`pnpm` 和 `yarn` 发布、安装、打标签和撤回发布软件包,作用域包也支持。它可以是托管仓库、上游仓库的代理仓库,或两者的组合仓库。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO/` |
| 格式 id | `npm` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无:设置 `upstream_url`,例如 `https://registry.npmjs.org` |

## 配置客户端

Web UI 的连接面板会用你自己的地址显示同样的命令。`HOSTPORT` 是带端口的 `HOST`,例如 `localhost:8080`。

```sh
# npm
npm config set registry HOST/repos/REPO/
npm config set //HOSTPORT/repos/REPO/:_authToken <TOKEN>
npm publish --registry HOST/repos/REPO/

# pnpm
pnpm config set registry HOST/repos/REPO/
pnpm config set //HOSTPORT/repos/REPO/:_authToken <TOKEN>
pnpm publish --registry HOST/repos/REPO/

# yarn (berry)
yarn config set npmRegistryServer HOST/repos/REPO/
yarn config set npmAuthToken <TOKEN>
yarn npm publish
```

如果只想把某一个命名空间指向这个仓库,保留默认仓库并为其设置作用域:

```sh
npm config set @myscope:registry HOST/repos/REPO/
```

没有登录端点。请按上面的方式配置令牌,而不要运行 `npm login`。

## 发布

发布使用 npm 线上协议:`PUT /repos/REPO/<package>`,请求体是软件包元数据 JSON 和一个 base64 编码的 `_attachments` tarball。作用域名称可以写成 `@scope%2Fname`。这个元数据 JSON 称为 packument。

- 发布需要一个已通过认证的主体。匿名调用者会得到 `401`,即使仓库是公开的。
- 已存在的版本返回 `409 {"error": "version already exists"}`。版本不可变。
- 发布失败会回滚它创建的版本和软件包。

存储任何内容之前会做这些检查(失败返回 `400`):

- 软件包名称合法,且不超过 214 个字符。
- 请求体中的 `name` 与 URL 一致。
- 每个版本都是合法的 semver,且清单的 `name` 和 `version` 匹配。
- 版本不能带构建元数据:`1.0.0+x` 会被拒绝,因为它会遮蔽已发布的 `1.0.0`。预发布版本如 `1.0.0-rc.1` 可以通过。
- tarball 附件存在,键为 `<name>-<version>.tgz` 或裸文件名。
- 发送了 `dist.integrity` 时,它与 tarball 匹配。
- 每个 `dist-tags` 条目都指向请求中的版本或已存在的版本。
- 标签名不是合法的 semver 版本。

限制:请求体最大 200 MiB(`413 payload too large`),并保存在内存中。[存储配额](../repositories/cleanup-and-quotas.md)会被强制执行。

### 撤回发布与弃用

- `npm unpublish pkg@ver` 删除该版本。如果没有版本剩下,软件包也会被删除。
- `npm unpublish pkg` 删除所有版本和软件包。
- 如果 npm 撤回发布期间有人发布版本或移动 dist-tag,请求会以 `409` 被拒绝,不会删除任何内容:再次运行该命令即可。完整版 packument 为此带有 `_rev`,npm 会把它发回。
- 超过 72 小时的版本无法撤回发布:`403 cannot unpublish after 72h, use npm deprecate instead`。在托管仓库上开启 `allow_full_unpublish` 后,可以撤回任意时间的版本:在仓库“设置”标签页的“策略”行中开启,或使用 `oa repo update <name> --allow-full-unpublish`,或使用 `PATCH /api/v1/repository/{name}`。仅有发布权限还不够:撤回发布仍然需要 `delete`。开启[不可变发布](../operations/trash.md#不可变发布)时,删除正式版本仍返回 `409`。
- `npm deprecate` 可用。不带 `_attachments`、只携带已有版本的 `PUT` 仅更新它们的 `deprecated` 字段,其中携带的 `dist-tags` 会被忽略。空消息会移除弃用标记。

### Dist-tags

| 请求 | 行为 |
|---|---|
| `GET /-/package/<pkg>/dist-tags` | 返回 `{tag: version}` |
| `PUT /-/package/<pkg>/dist-tags/<tag>` | 请求体是作为 JSON 字符串的版本(最大 1 KiB);版本不存在时返回 `404` |
| `DELETE /-/package/<pkg>/dist-tags/<tag>` | 删除该标签;`latest` 不能删除(`400`) |

只要软件包还有版本,就一定有 `latest` 标签:

- 软件包首次发布时会设置它,使用 `npm publish --tag beta` 时也一样。
- 它指向的版本被删除或在回收站中时,客户端得到剩余版本中未弃用的正式版本的最高者;没有时得到未弃用的预发布版本的最高者;再没有时得到已弃用版本中的最高者,正式版本优先于预发布版本。恢复该版本后,标签随之恢复。

## 安装与使用

| 请求 | 响应 |
|---|---|
| `GET /<pkg>` | 由已存储的版本和 dist-tags 构建的 packument |
| `GET /<pkg>` 带 `Accept: application/vnd.npm.install-v1+json` | 精简版 packument |
| `GET /<pkg>/<version-or-tag>` | 某一个版本已存储的清单 |
| `GET /<pkg>/-/<file>.tgz`, `GET /@scope/<pkg>/-/<file>.tgz` | tarball |

- 版本带有非空的 `preinstall`、`install` 或 `postinstall` 脚本时,精简版 packument 中该版本有 `"hasInstallScript": true`。只有存在该字段时,npm 才会运行这些脚本。
- tarball 名称是 `<unscoped-name>-<version>.tgz`。
- `dist.tarball` 是绝对 URL `ORIGIN/repos/REPO/<pkg>/-/<tarball>`,因为 npm 把它存为 `resolved`。
- `ORIGIN` 来自请求。只有当对端在 `OPENARTIFACT_TRUSTED_PROXIES` 中时,才信任 `X-Forwarded-Host` 和 `X-Forwarded-Proto`。反向代理必须在主机中转发非默认端口。
- 显式设置的 `BASE_URL` 始终优先于请求来源。
- 与其他格式路由冲突的软件包名称(`charts`、`index.yaml`、`config.json`、`public.key`),在 npm 仓库中按 npm 软件包提供。
- 没有搜索端点。

## 代理

用 `repo_type: "proxy"`、并把上游仓库设为 `upstream_url` 来创建代理仓库:

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"npmjs","format":"npm","repo_type":"proxy","upstream_url":"https://registry.npmjs.org"}'
```

按[配置客户端](#配置客户端)中所示,把客户端指向 `HOST/repos/PROXY/`。代理是一个仓库,不是路径镜像。

- **Packument** 从上游获取,并按 `cache_ttl_seconds` 缓存。上游不可用时继续提供陈旧副本,最长到过期后再过 `max_stale_seconds`(`Warning: 110`)。
- 精简版和完整版 packument 分开缓存。每个 `dist.tarball` 在提供时都会重写为代理地址。其他所有字段,包括 `dist.integrity` 和 `dist.shasum`,都不改动。
- **Tarball** 从 packument 为该文件指定的 URL 获取。已缓存的 packument 没有列出该文件时,会先重新获取 packument;每个软件包每分钟最多一次,除非已经提供过更新的精简版 packument。重新获取失败时,保留已缓存的 packument。之后仍没有任何版本列出的文件返回 `404`,并且永远不会被获取。
- tarball 会用 `dist.integrity`(存在的算法中最强的一个)或 `dist.shasum` 校验,然后缓存。不匹配返回 `502`,且不存储任何内容。
- 校验通过的 tarball 不可变。未声明摘要的版本会被接受,但只按仓库 TTL 缓存。
- 上游凭据只发送到配置的上游主机,绝不发送到 packument 指向的其他主机。
- 上游不可用时,已缓存的 tarball 仍会提供。之前从未请求过的软件包返回 `502`。
- 对代理执行 `npm publish`、`unpublish`、`deprecate` 和 `dist-tag` 返回 `405`(`Allow: GET, HEAD`)。搜索和登录不做代理;审计见 [npm audit](#npm-audit)。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。npm 特有的部分:

- **拼写:** 规则中的软件包名用小写并带作用域(`@scope/name`),版本按 packument 中的写法。
- **时长来源:** 上游 packument 中该版本的 `time[version]`。没有 `time` 的版本不受阻止。
- **被隐藏的版本:** 它从 `versions` 和 `time` 中移除(`created` 和 `modified` 保留),`GET /<pkg>/<version>` 返回 `404`。它的 tarball 返回 `403` 并附带原因,除非它已被缓存且只是被最小发布时长阻止。策展规则也会阻止已缓存的 tarball。
- **Dist-tags:** 原先指向它的 `latest` 标签会移到剩余版本中非预发布版本的最高者;如果只剩预发布版本,则移到剩余版本的最高者。指向它的其他标签会被丢弃。
- **没有版本剩下:** 软件包返回 `404`。
- **精简请求:** 精简版 packument 没有发布时间。最小发布时长或策展生效期间,服务端用完整 packument 应答精简请求。客户端的读取方式不变。

## 组合

组合仓库是在一个仓库 URL 后面、由托管成员和代理成员组成的有序列表。

- 托管成员先赢得软件包名。在其余成员中,第一个拥有该版本的成员胜出。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- `merge_proxy_versions` 设为 `true` 时,托管成员持有的软件包名还会从代理成员合并版本。
- packument 会合并:版本取并集,每个 dist-tag 取自第一个拥有它的成员。
- tarball URL 指向组合仓库。tarball 来自第一个拥有它的成员。
- 代理成员贡献它已过滤过的 packument,所以最小发布时长和策展在组合仓库上同样生效。
- 向组合仓库发布返回 `405`。请发布到托管成员,并通过组合仓库读取。

客户端像使用任何其他 npm 仓库一样使用 `HOST/repos/GROUP/`:

```sh
npm config set registry HOST/repos/GROUP/
npm config set //HOSTPORT/repos/GROUP/:_authToken <TOKEN>
npm install lodash @babel/core
```

如果合并时跳过了某个失败的成员,响应的 `Cache-Control: no-store`,且不带 `ETag`。

## npm audit

只配置 OpenArtifact 这一个 registry 时,`npm audit`、`npm audit --omit=dev` 和 `pnpm audit`(pnpm 11 及以上)在托管、代理和组合仓库上都可以使用。它们调用 `POST /repos/REPO/-/npm/v1/security/advisories/bulk`,只需要该仓库的 `read` 权限,因此只读令牌就够了,公开仓库也会应答匿名调用者。请求体是一个由软件包名到已安装版本的 JSON 对象,可以用 gzip 编码。

应答来自服务器的 [OSV 镜像](../security/findings.md):与发现项和可用性检查使用同样的公告数据和匹配逻辑。用 `osvMirror.enabled` 打开镜像,并让 `npm` 保留在它的生态系统列表中([配置](../getting-started/configuration.md))。已撤回的公告不包含在内。严重级别报告为 `low`、`moderate`、`high` 或 `critical`;没有评级的恶意软件包报告为 `critical`,其他没有评级的公告为 `info`。

没有公告数据时(镜像关闭,或尚未完成首次 npm 导入),请求返回 `503`,审计命令以非零状态退出。它绝不会把没有检查过的依赖树报告为干净。

### 转发到上游

npm 代理仓库可以把 `npm_audit_upstream` 设为 `true`(默认 `false`;在其设置页的 Policies 行,或用 `oa repo update <name> --npm-audit-upstream`)。在镜像没有 npm 数据期间,对该代理的审计由它的上游 registry 应答,使用仓库的上游凭据和转发代理。通过组合仓库时,只询问调用者可读且开启了该设置的成员。任一上游没有应答时,审计返回 `502`。

转发会把软件包名和版本发送到上游,但以下名称除外:

- 本服务器任一托管 npm 仓库(包括回收站中的)持有的名称;
- 代理的[策展](#最小发布时长与策展)整体阻止的带作用域名称。

被排除的名称不会询问上游,因此应答中缺少它们的公告,即使是被某个托管仓库保存了副本的公开软件包也一样。如果没有任何可询问的名称,审计返回 `503`。

### 旧版客户端

pnpm 10 及更早版本和 npm 6 调用 `/-/npm/v1/security/audits` 和 `/-/npm/v1/security/audits/quick`。服务器不提供这两个接口;请升级客户端。

### 限制

请求最大为发送大小 4 MiB、解压后 16 MiB、10000 个软件包名、每个名称 1000 个版本、总计 50000 个版本(`413`)。

## 限制与行为

- packument 带有 `ETag`;`If-None-Match` 返回 `304`。它还会发送 `Vary: Accept` 以及 `Vary: Host, X-Forwarded-Host, X-Forwarded-Proto`,因为 tarball URL 取决于来源。针对一个主机的 `304` 永远不会提供给另一个主机。
- packument 上的 `Cache-Control` 在匿名读取公开仓库时是 `public, max-age=60`,其他情况是 `private, no-cache`。
- npm 没有仓库签名。完整性由 SHA-512 的 `dist.integrity` 加上发布时计算的 SHA-1 `shasum` 保证。GPG 签名只覆盖 Debian 和 RPM(见[签名](../security/signing.md))。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| 发布时返回 `401` | 匿名调用,或未配置令牌 | 为仓库主机和路径设置 `_authToken` |
| `409 version already exists` | 版本不可变 | 提升版本号 |
| 撤回发布时返回 `409`,`the package was changed since its metadata was read` | 同时有另一次发布、撤回发布或 dist-tag 变更 | 再次运行 `npm unpublish` |
| 发布时返回 `400` | 名称、版本、标签或完整性检查失败 | 把请求体与[发布](#发布)下的检查项对照 |
| `413 payload too large` | 请求体超过 200 MiB | 发布更小的软件包 |
| `403 cannot unpublish after 72h` | 版本超过 72 小时 | 改用 `npm deprecate` |
| 发布时返回 `405` | 仓库是代理仓库或组合仓库 | 发布到托管仓库 |
| 通过代理获取 tarball 时返回 `502` | 下载内容与其摘要不匹配 | 重试,然后检查上游 |
| 获取 tarball 时返回 `403` | 最小发布时长或策展规则阻止了它 | 见[最小发布时长与策展](#最小发布时长与策展) |
| `dist.tarball` 指向了错误的主机 | 不信任反向代理头 | 把代理加入 `OPENARTIFACT_TRUSTED_PROXIES`,或设置 `BASE_URL` |
