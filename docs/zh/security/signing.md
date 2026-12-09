<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ad2b35ed3865caad11f8bdedecf531ab4fe44bf51d1a24127b0cfec34d52cacc -->

# 签名与发布校验

> 简体中文 · [English](../../security/signing.md)

用这一页设置给仓库元数据签名的密钥，并校验 OpenArtifact 自身发布二进制与容器镜像上的签名。

## 仓库元数据签名（GPG）

GPG 密钥给 Debian 和 RPM 仓库的元数据，以及已封存[发布捆绑包](../repositories/release-bundles.md)的清单签名。上传的软件包按原样存储：OpenArtifact 不签名也不重新签名 `.deb`/`.rpm` 文件，只签名列出它们的索引文件。Alpine（apk）仓库用一把独立的按仓库 RSA 密钥（[见下](#alpineapk索引签名密钥)），Nix 仓库用一把按仓库的 ed25519 密钥给每个 `.narinfo` 签名（[见下](#nixnarinfo签名密钥)）。其他格式不签名。完整列表见[哪些内容会被签名](#哪些内容会被签名)。Deb 和 RPM 组合仓库发布自己合并后的索引，并用为组合仓库自身解析出的密钥签名（它自己的密钥，否则是全局活动密钥，再否则是文件 / 环境密钥）；代理成员的上游签名不会被透传（[组合仓库](../repositories/hosted-proxy-group.md#debrpm-和-pacman-组合仓库)）。

有两种提供密钥的方式，它们可以叠加：

- **托管密钥**（推荐）：用管理 API、`oa gpg` CLI 或 **Settings > GPG and signing**（`/settings/signing`）生成或导入密钥。私钥存在数据库里，以 AES-256-GCM 在 `OPENARTIFACT_SECRET_KEY` 下密封，API 从不返回它们。托管密钥无需重启，可以在运行时轮换。
- **文件 / 环境密钥**：来自 `gpg.keyPath` 的 ASCII armor 私钥，启动时加载。它在密钥列表里显示为一条只读条目（`id: config`），从不存进数据库。

### 哪个密钥给仓库签名

对每个托管 Debian 或 RPM 仓库，第一个命中的生效：

1. 为该仓库**激活**的密钥，
2. **全局活动**密钥（至多一把），
3. 文件 / 环境密钥（配置了的话）。

没有命中意味着该仓库未签名。激活、停用或删除一把密钥会重新渲染每个受影响仓库的元数据，所以它们的签名会跟着变化，不必等到下一次上传。如果签名密钥无法解析（例如数据库错误），元数据**不会**以未签名状态重新生成；之前已签名的元数据保持原位，再生会在下一次变更时重试。

### 配置

| YAML | 环境变量 | 含义 |
|---|---|---|
| `gpg.enabled` | `GPG_ENABLED` | 加载文件 / 环境密钥（默认 `false`）。只要有托管密钥处于活动状态，托管密钥就会签名，与此开关无关 |
| `gpg.keyPath` | `GPG_KEY_PATH` | ASCII armor 的**私钥**文件；只使用文件里的第一把密钥 |
| `gpg.passphrase` | `GPG_PASSPHRASE` | 文件密钥被加密时的口令 |
| `gpg.autoGenerate` | `GPG_AUTO_GENERATE` | 启动时，如果一把密钥都不存在（没有托管密钥，没有文件密钥），生成一把 RSA-4096 密钥并把它设为全局活动密钥（默认 `false`） |
| （仅环境变量） | `OPENARTIFACT_SECRET_KEY` | **存储**托管密钥时必需：没有它就拒绝导入、生成和 `autoGenerate`（或跳过并给出警告）。保持它稳定：丢了它会让已存的私钥无法读取 |

`autoGenerate` 在多个副本下是安全的：“是否有密钥？”的检查和插入作为一步运行，一次只有一个副本能执行，所以一起启动的副本只会创建一把密钥。该密钥名为 `auto-generated`；之后导出它的公钥并分发给客户端。

如果文件密钥无法读取或解密，服务端会记录 `Failed to initialize the configured GPG signer` 并继续运行，所以在启动日志里查找 `GPG signer initialized`（它会打印指纹）。让密钥文件只对服务端可读。见 [../../.env.example](../../../.env.example) 和 [../../openartifact.example.yaml](../../../openartifact.example.yaml)。

要在 OpenArtifact 之外创建密钥并导入它（或使用 `gpg.keyPath`）：

```sh
gpg --quick-generate-key 'OpenArtifact Repo <repo@example.com>' rsa4096 sign 0
gpg --armor --export-secret-keys <FINGERPRINT> > private.key
gpg --armor --export <FINGERPRINT> > public.key
```

### 哪些内容会被签名

| 格式 | 被签名的文件 | 公钥 |
|---|---|---|
| Debian | `dists/<dist>/InRelease`（明文签名）和 `dists/<dist>/Release.gpg`（分离签名，ASCII armor） | `HOST/repos/REPO/public.key` |
| RPM | `repodata/repomd.xml.asc`（分离签名，ASCII armor） | `HOST/repos/REPO/public.key` |
| RPM 软件包（可选） | 每个已上传 `.rpm` 内部的 OpenPGP 头签名，当仓库的 `sign_packages` 打开时 | `HOST/repos/REPO/public.key` |
| Arch Linux（pacman） | `<name>.db.sig`、`<name>.files.sig` 以及每个软件包一个 `.sig`（已上传的签名会保留，缺失的由服务端创建；[详情](../formats/pacman.md#签名)）；格式为 `pacman` 的仓库可以像 Debian 和 RPM 那样分配一把密钥 | `HOST/repos/REPO/public.key` |
| Nix | 每个 `.narinfo`，提供时用仓库的 ed25519 密钥签名（上传者的 `Sig:` 行会保留；[详情](../formats/nix.md#签名)）；不是 GPG | `HOST/repos/REPO/public.key`（`name:base64`） |
| 发布捆绑包 | 捆绑包清单，作为分离的 ASCII armor 签名 | `GET /api/v1/admin/gpg/keys/{id}/export` |

Debian 软件包不逐个签名：apt 信任已签名的 `Release`/`InRelease`，它的校验和覆盖 `Packages`，因而覆盖每个 `.deb`（按软件包的 `debsigs` 签名很少被检查，服务端也不生成它们）。只有当仓库用 `sign_packages` 选择加入时，RPM 软件包才按文件签名；它存储的是签名后的文件，不是上传内容，而且不会在密钥轮换时重新签名已有的软件包。dnf 默认的 `gpgcheck=1` 需要它；见 [RPM 签名](../formats/rpm.md#签名软件包sign_packages)。

签名是 SHA-256 OpenPGP 签名，在仓库元数据每次生成时创建。`public.key` 与签名一起生成，来自给它签名的密钥，并跟随密钥变更（密钥被移除的仓库会停止提供它）。没有签名者时，`InRelease`、`Release.gpg`、`repomd.xml.asc` 和 `public.key` 返回 404。Ed25519 密钥需要较新的校验器（APT 需带 `sqv`/GnuPG ≥ 2.1，DNF5/RPM 在当前 Fedora 上需 ≥ 4.14）；为老发行版选 `rsa4096`。

### 配置客户端

APT（仓库行与 UI 生成的一致）：

```sh
curl -fsSL HOST/repos/REPO/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/REPO.gpg
echo "deb [signed-by=/etc/apt/keyrings/REPO.gpg] HOST/repos/REPO stable main" | sudo tee /etc/apt/sources.list.d/REPO.list
sudo apt update
```

私有仓库的凭据见 [Debian](../formats/debian.md)；对它们用同样的凭据下载 `public.key`。

DNF / YUM（`/etc/yum.repos.d/REPO.repo`）：

```ini
[REPO]
name=REPO
baseurl=HOST/repos/REPO
enabled=1
repo_gpgcheck=1
gpgkey=HOST/repos/REPO/public.key
```

`repo_gpgcheck=1` 校验已签名的元数据。软件包签名检查（`gpgcheck`）使用每个已上传 RPM 自带的签名，因为服务端不重新签名软件包；把供应方密钥加入 `gpgkey`，或对未签名的软件包设 `gpgcheck=0`。详情：[Debian](../formats/debian.md)、[RPM](../formats/rpm.md)。

### 管理密钥

所有路由都需要全局 `manage` 权限（管理员）。变更会审计为 `gpg_key.created`、`gpg_key.deleted`、`gpg_key.activated`、`gpg_key.deactivated` 和 `gpg_key.exported`。

| 路由 | 用途 |
|---|---|
| `GET /api/v1/admin/gpg/keys` | 列出密钥以及只读的 `config` 条目；没有 `OPENARTIFACT_SECRET_KEY` 时 `can_store_keys` 为 `false` |
| `POST /api/v1/admin/gpg/keys` | 导入 `{name?, private_key, passphrase?, activate?}`；受保护的密钥用口令解锁后不带口令（密封）存储 |
| `POST /api/v1/admin/gpg/keys/generate` | 生成 `{name?, algorithm?: "ed25519"\|"rsa4096" (default `ed25519`), user_name?, email?, comment?, activate?}` |
| `PUT /api/v1/admin/gpg/keys/{id}/activate` | `{repository?}`：让该密钥成为全局签名者，或某个托管 deb/rpm 仓库的签名者 |
| `DELETE /api/v1/admin/gpg/keys/{id}/activate?repository=NAME` | 停止全局签名 / 停止为该仓库签名 |
| `DELETE /api/v1/admin/gpg/keys/{id}?force=true` | 删除；活动密钥需要 `force=true`（否则返回 `409 key_in_use`） |
| `GET /api/v1/admin/gpg/keys/{id}/export` | ASCII armor 公钥（`application/pgp-keys`） |

在导入/生成时，`activate` 默认*只在还没有任何全局签名者时为 true*，所以添加第二把密钥绝不会悄悄改变签名者。导入会拒绝仅含公钥、已吊销、已过期和不用于签名的密钥。密钥 id 是列表里的 UUID，或文件 / 环境密钥的 `config`（只读：可以导出，但不能删除，也不能按仓库激活）。

```sh
oa gpg generate --name release-2026 --algorithm ed25519        # first key becomes the global signer
oa gpg list
oa gpg export release-2026 --output public.key
oa gpg activate release-2026 --repository apt-prod             # per-repository signer
oa gpg delete old-key --force
```

**轮换。** 用 `--no-activate` 生成或导入新密钥，把它的公钥与旧公钥并列发布给客户端，然后 `oa gpg activate NEW`。仓库会立即重新签名；在客户端拿到新密钥之前一直保留旧密钥的发布，之后再删除它。

### 给发布捆绑包签名

用 `{"gpg_key_id": "<key id | fingerprint>"}` 封存一个捆绑包会给一份规范化 JSON 清单（`openartifact.release-bundle/v1`：捆绑包名称、版本、描述及其按摘要排序的条目）签名。ASCII armor 的分离签名与捆绑包一起存储：捆绑包的 `gpg_key_id` 是签名者的指纹（删除密钥后它仍然存在），`gpg_signature` 是签名。下载两者并校验：

```sh
curl -H "Authorization: Bearer $TOKEN" -o manifest.json     HOST/api/v1/bundles/NAME/VERSION/manifest
curl -H "Authorization: Bearer $TOKEN" -o manifest.json.asc HOST/api/v1/bundles/NAME/VERSION/manifest.asc
gpg --import public.key && gpg --verify manifest.json.asc manifest.json
```

谁可以签名：拥有全局 `manage` 权限的用户可以使用任意已存储的密钥；其他人需要一条 `gpg.bundleSigners` 条目（`GPG_BUNDLE_SIGNERS`，逗号分隔），形式为 `<key id or fingerprint>=<username>`，例如 `0123…4567=release-bot`。`gpg.keyPath` / `GPG_KEY_PATH` 的密钥只给软件包元数据签名：它对捆绑包会被拒绝，对管理员也一样。`GET /api/v1/bundles/signing-keys` 返回调用用户可以用于给捆绑包签名的已存储密钥（Web 端的封存对话框用它）。封存是一个审计事件（`bundle.sealed`），它会记录签名的指纹。

见[发布捆绑包](../repositories/release-bundles.md)。

### 从 Nexus 或 Artifactory 迁移

导入器重建 `dists/` 和 `repodata/` 而不是复制它们，所以它们用适用于该仓库的密钥签名。客户端必须信任它，而不是旧的仓库密钥：[迁移](../migration/nexus-artifactory.md)。

## 校验 OpenArtifact 发布

带标签的发布（`v*.*.*`，工作流 `.github/workflows/release.yml`）会发布：

| 制品 | 位置 | 保护 |
|---|---|---|
| `openartifact_<VERSION>_linux_{amd64,arm64}.tar.gz`（服务端、`resetpw`）、`oa_<VERSION>_{linux,darwin,windows}_{amd64,arm64}`（Windows 上为 `.tar.gz`、`.zip`）和 `SHA256SUMS` | GitHub release | SHA-256 校验和、一份无密钥 cosign 签名捆绑包（`SHA256SUMS.sigstore.json`），以及每个归档和 `SHA256SUMS` 的 GitHub 构建来源证明；证明还作为发布资产 `openartifact-<VERSION>.intoto.jsonl` 附加 |
| 容器镜像 `ghcr.io/openartifact/openartifact`（多架构；标签为 `X.Y.Z`、`X.Y`，非预发布版本的 `latest`） | GHCR | 无密钥 cosign 签名、构建来源证明、`provenance: mode=max`，以及 BuildKit 附加的 SBOM |

在推送任何标签之前，镜像会用 Trivy 扫描（可修复的 HIGH/CRITICAL 会让发布失败）。

归档与校验和：

```sh
sha256sum --ignore-missing -c SHA256SUMS
gh attestation verify openartifact_<VERSION>_linux_amd64.tar.gz --repo openartifact/openartifact

# keyless signature of the checksum file (release assets)
cosign verify-blob SHA256SUMS --bundle SHA256SUMS.sigstore.json \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/openartifact/openartifact/\.github/workflows/release\.yml@'

# offline provenance check with the attached bundle
gh attestation verify openartifact_<VERSION>_linux_amd64.tar.gz --repo openartifact/openartifact \
  --bundle openartifact-<VERSION>.intoto.jsonl
```

直到 v0.7.0 的发布早于 `SHA256SUMS.sigstore.json` 签名；对它们来说，原始构建来源证明是之后以 `openartifact-<VERSION>.intoto.jsonl` 补加的。

容器镜像（无密钥签名绑定到本仓库的发布工作流）：

```sh
cosign verify ghcr.io/openartifact/openartifact:<VERSION> \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  --certificate-identity-regexp '^https://github\.com/openartifact/openartifact/\.github/workflows/release\.yml@'

gh attestation verify oci://ghcr.io/openartifact/openartifact:<VERSION> --repo openartifact/openartifact
```

在生产环境按摘要固定（`ghcr.io/openartifact/openartifact@sha256:…`）。检查附加的 BuildKit SBOM 和来源证明：

```sh
docker buildx imagetools inspect ghcr.io/openartifact/openartifact:<VERSION> --format '{{ json .SBOM }}'
docker buildx imagetools inspect ghcr.io/openartifact/openartifact:<VERSION> --format '{{ json .Provenance }}'
```

漏洞报告策略：[../../SECURITY.md](../../../SECURITY.md)。

## Alpine（apk）索引签名密钥

`apk` 不使用 GPG。每个托管 apk 仓库有自己的 RSA 密钥，用 abuild 格式（`.SIGN.RSA256.<keyname>`，SHA-256）给每个 `APKINDEX.tar.gz` 签名。已上传的 `.apk` 文件按原样存储；它们的完整性由签名索引里的校验和覆盖。

| | |
|---|---|
| 生成 | 惰性生成，RSA-4096，首次使用时；默认密钥名 `openartifact-REPO.rsa.pub` |
| 存储 | 私钥以 AES-256-GCM 在 `OPENARTIFACT_SECRET_KEY` 下密封存放在数据库里；API 从不返回它 |
| 分发 | `HOST/repos/REPO/public.key`（以及 `HOST/repos/REPO/<keyname>`）；客户端把它放进 `/etc/apk/keys/` |
| 管理方式 | `GET`/`POST /api/v1/repositories/REPO/apk-key`（全局 manage 权限）以及仓库的 **Settings** 页面 |

轮换或导入密钥会重新签名仓库的每个索引，客户端必须安装新的公钥。没有 `OPENARTIFACT_SECRET_KEY` 时，索引以未签名方式提供，密钥 API 应答 `409 secret_key_required`。见 [Alpine（apk）](../formats/apk.md#签名密钥与轮换)。

## Nix（narinfo）签名密钥

`nix` 不使用 GPG。每个托管 nix 仓库有自己的 ed25519 密钥，用 Nix 二进制缓存格式（`Sig: name:base64`）给每个 `.narinfo` 签名。NAR 按上传原样存储；它们的完整性由已签名的 `NarHash`、`FileHash` 和 `.narinfo` 的大小覆盖。

| | |
|---|---|
| 生成 | 惰性生成，首次使用时；默认密钥名 `openartifact-REPO-1` |
| 存储 | 私钥以 AES-256-GCM 在 `OPENARTIFACT_SECRET_KEY` 下密封存放在数据库里；API 从不返回它 |
| 分发 | `HOST/repos/REPO/public.key`（纯文本，`name:base64`）；客户端把它加入 `trusted-public-keys` |
| 管理方式 | `GET`/`POST /api/v1/repositories/REPO/nix-key`（全局 manage 权限）以及仓库的 **Settings** 页面 |

`.narinfo` 文件在提供时签名，所以轮换或导入密钥会一次性重新签名所有文件；客户端必须加入新的公钥。没有 `OPENARTIFACT_SECRET_KEY` 时，`.narinfo` 文件不带有仓库签名，密钥 API 应答 `409 secret_key_required`。见 [Nix](../formats/nix.md#签名)。
