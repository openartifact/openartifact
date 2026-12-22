<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ecf625fcd8dfc71c1be0216323bad09704a86b23388de569bef9bd8967fd9fd1 -->

# Void Linux (xbps)

> 简体中文 · [English](../../formats/xbps.md)

用 xbps 仓库托管 Void Linux 软件包,或缓存 Void 镜像,并用 `xbps-install` 安装。仓库是扁平的,与 Void 官方镜像一致:每个架构一个 `<arch>-repodata` 索引,以及 `.xbps` 软件包和它们的 `.sig2` 签名。服务器生成索引并为软件包签名。

## 配置客户端

`xbps-install` 会拒绝索引不含公钥的远程仓库,因此托管仓库必须设置 `OPENARTIFACT_SECRET_KEY`:服务器在首次使用时为每个仓库生成一个 RSA 密钥,用该密钥封存私钥,并把公钥放入每个索引。未设置时索引不含公钥,客户端会拒绝它。

```sh
echo "repository=HOST/repos/xbps/REPO" > /etc/xbps.d/10-openartifact-REPO.conf
xbps-install -S            # 显示密钥指纹并询问一次是否信任
xbps-install PACKAGE
```

指纹与 `xbps-install` 保存在 `/var/db/xbps/keys/` 下的一致。`-y` 不会回答该问题;在脚本中请管道输入答案:`yes | xbps-install -S`。私有仓库把凭据放进 URL;用户名不会被检查。写入令牌之前,先创建只有 root 能读取的文件:

```sh
install -m 600 /dev/null /etc/xbps.d/10-openartifact-REPO.conf
echo "repository=https://USER:TOKEN@HOST/repos/xbps/REPO" > /etc/xbps.d/10-openartifact-REPO.conf
```

## 参考

| 项目 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/xbps/REPO`(末尾不带斜杠) |
| 索引 | `<arch>-repodata` |
| 软件包 | `<name>-<version>_<revision>.<arch>.xbps` 与 `.xbps.sig2` |
| 格式 id | `xbps` |
| 仓库类型 | 托管、代理(无组合) |
| 默认上游(代理) | `https://repo-default.voidlinux.org/current` |

`<arch>` 例如 `x86_64`、`x86_64-musl`、`aarch64` 或 `armv7l`;`noarch` 软件包会列入每个有自有软件包的架构的索引。

## 上传

用 `xbps-src` 或 `xbps-create` 构建软件包,并以原文件名上传 `.xbps` 文件:

```sh
curl -H "Authorization: Bearer <TOKEN>" -T hello-1.0_1.x86_64.xbps HOST/repos/xbps/REPO/hello-1.0_1.x86_64.xbps
```

`PUT /repos/xbps/REPO/<pkgver>.<arch>.xbps` 会读取归档中的 `props.plist`。名称、版本和架构必须与文件名一致(否则 `400`),已存在的文件返回 `409`,并适用[存储配额](../repositories/cleanup-and-quotas.md#存储配额)和[许可证策略](../security/licenses.md)。压缩可为 zstd、xz、gzip、bzip2 或 lz4。索引(`<arch>-repodata`)和 `.sig2` 文件不能上传:二者都是生成的,由其他密钥生成的 `.sig2` 无法通过验证。

上传后,该架构的索引会在后台重新生成,通常一两秒内完成;之后 `xbps-install -S` 即可看到软件包。索引列出每个包名的最新版本。只含 `noarch` 软件包的仓库还没有索引:请上传一个真实架构的软件包。

`DELETE /repos/xbps/REPO/<pkgver>.<arch>.xbps` 会把软件包移入[回收站](../operations/trash.md)(类型 `xbps_package`)。

## 签名

- 索引(`index-meta.plist`)携带仓库公钥,`xbps-install` 会询问是否信任它,然后用它检查每个软件包的签名。索引本身没有签名(该格式没有索引签名),因此请通过 HTTPS 提供仓库。
- 每个软件包在 `<package>.xbps.sig2` 有签名:对文件 SHA-256 摘要的 RSA PKCS#1 v1.5 签名,在请求文件时用仓库密钥生成。
- 密钥为 4096 位。指纹是公钥 SSH 线路编码的 MD5,与 `xbps-install` 显示的一致。
- 暂不支持通过 API 轮换密钥。
- 密钥不包含在[备份](../operations/backup.md)中,也不会随[从存储重建](../operations/rebuild-from-storage.md)恢复。之后服务器会在首次使用时生成新密钥,每个客户端都必须重新信任它。PostgreSQL 转储会保留密钥,前提是你也保留了 `OPENARTIFACT_SECRET_KEY`。

## 代理仓库

代理镜像一个 xbps 仓库(设置 `upstream_url`,或留空使用 `https://repo-default.voidlinux.org/current`;Void 的子仓库是独立的上游,如 `.../current/nonfree`、`.../current/musl`、`.../current/aarch64`)。文件按上游发布的原样提供,**并保留上游的签名**:客户端继续用镜像中自带的 Void 密钥验证,代理不提供密钥。缓存的索引最多五分钟后过期,并在下一次请求时刷新;上游不可达时,会在仓库的[陈旧副本窗口](../repositories/hosted-proxy-group.md#上游故障与继续提供陈旧副本)内继续提供旧副本。软件包使用仓库 TTL。代理是只读的,[策展](../repositories/hosted-proxy-group.md#软件包策展)规则匹配 `name` 和 `version_revision`。

## 不支持

- 组合仓库:合并后的索引必须用组合自己的密钥签名,客户端就要信任一个不属于任何成员的密钥。请按架构集合使用不同仓库,或配置多行 `repository=`。
- Stage 索引(`<arch>-stagedata`)和客户端签名(`xbps-rindex --sign-pkg`):上传由服务器签名。
- `.xbps` 文件的漏洞扫描和 SBOM。
