<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 348c6a1a699138c7f1afd2d64679d4f4f89a1afa2eebb53f7d798d60ff93c7b1 -->

# 发布 yap 软件包

> 简体中文 · [English](../../integrations/yap.md)

[yap](https://github.com/M0Rf30/yap) 从一份 `PKGBUILD` 配方构建 `.apk`、`.deb`、`.pkg.tar.zst` 和 `.rpm` 软件包。它不托管软件包,也不生成仓库索引。OpenArtifact 两者都做:上传构建好的文件,Debian 或 RPM 仓库索引(`Packages`、`Release`、`repomd.xml`)就会为你重新生成,还可以选择签名([Debian](../formats/debian.md)、[RPM](../formats/rpm.md))。

## 1. 创建仓库

两个托管仓库,每种格式一个(创建仓库需要管理员;见 [API](api.md)):

```sh
HOST=https://artifacts.example.com
curl -sS -X POST "$HOST/api/v1/repositories" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name":"acme-deb","format":"deb","public":false}'
curl -sS -X POST "$HOST/api/v1/repositories" -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' -d '{"name":"acme-rpm","format":"rpm","public":false}'
```

签发一个对这两个仓库都有 `write` 权限的令牌(CI 用 `deploy` 令牌就够了;见[认证](api.md))。把它放进文件或 CI 机密里,永远不要放在命令行上。

## 2. 用 yap 构建

```sh
yap build ubuntu-jammy .      # -> artifacts/*.deb
yap build rocky-9 .           # -> artifacts/*.rpm
```

软件包名称、版本和架构来自配方,最终写入 control 文件或 RPM 头;OpenArtifact 从那里读取它们。

## 3. 发布

用 `yap publish`(yap 来自包含它的那个发布版,M0Rf30/yap#248):

```sh
export YAP_OA_URL=https://artifacts.example.com
export YAP_OA_TOKEN_FILE=$HOME/.config/oa-token   # or YAP_OA_TOKEN
export YAP_OA_DEB_REPO=acme-deb
export YAP_OA_RPM_REPO=acme-rpm

yap publish artifacts/            # every .deb and .rpm in the directory
yap publish --dry-run artifacts/  # show what would be uploaded
```

同样的设置也可用旗标(`--url`、`--token-file`、`--deb-repo`、`--rpm-repo`、`--distribution` 默认 `stable`、`--component` 默认 `main`、`--retries`、`--timeout`),或在 `yap.json` 里写一个 `publish` 块(`url`、`debRepo`、`rpmRepo`、`distribution`、`component`;令牌永远不会从文件里读取)。只有在向非回环主机用明文 HTTP 发送令牌时才需要 `--insecure-http`。每次上传都会拿服务端报告的 SHA-256 校验。`.apk` 和 `.pkg.tar.*` 文件发到托管 Raw 仓库(`--apk-repo`、`--pacman-repo`);OpenArtifact 没有原生 apk 或 pacman 格式。

`yap publish` 只是这些路由的轻量客户端,你也可以用 `curl` 直接调用:

```sh
# Debian: POST /api/v1/repositories/REPO/debs
curl -fsS -H "Authorization: Bearer $TOKEN" \
  -F file=@artifacts/acme_1.0.0_amd64.deb -F distribution=stable -F component=main \
  "$HOST/api/v1/repositories/acme-deb/debs"

# RPM: POST /api/v1/repositories/REPO/packages
curl -fsS -H "Authorization: Bearer $TOKEN" \
  -F file=@artifacts/acme-1.0.0-1.x86_64.rpm \
  "$HOST/api/v1/repositories/acme-rpm/packages"
```

软件包不可变。对同样的字节再次 `yap publish` 是无操作(报告为 `unchanged`);相同的名称和版本配不同的字节返回 `409`(用 `curl` 原生上传一个已存在的文件也返回 `409`)。请改为在配方里升版。

## 4. 在客户端上安装

Debian 和 Ubuntu:

```sh
# the repository's public key (served when a signing key applies to the repository)
sudo install -d -m 0755 /etc/apt/keyrings
curl -fsSL -H "Authorization: Bearer $TOKEN" "$HOST/repos/acme-deb/public.key" |
  sudo gpg --dearmor -o /etc/apt/keyrings/acme.gpg
echo "deb [signed-by=/etc/apt/keyrings/acme.gpg] $HOST/repos/acme-deb stable main" |
  sudo tee /etc/apt/sources.list.d/acme.list
sudo apt update && sudo apt install acme
```

没有签名密钥时 `public.key` 返回 `404`:改用 `[trusted=yes]` 代替 `signed-by=`(仅用于测试)。私有仓库请把令牌放进 `/etc/apt/auth.conf.d/acme.conf`(`machine HOST login USERNAME password <TOKEN>`)。

Fedora、RHEL 和 Rocky:

```ini
# /etc/yum.repos.d/acme.repo
[acme]
name=acme
baseurl=https://artifacts.example.com/repos/acme-rpm
enabled=1
gpgcheck=0
repo_gpgcheck=1
gpgkey=https://artifacts.example.com/repos/acme-rpm/public.key
username=USERNAME
password=<TOKEN>
```

```sh
sudo dnf install acme
```

`repo_gpgcheck=1` 和 `gpgkey` 需要服务端启用签名(`GPG_ENABLED=true`);否则设置 `repo_gpgcheck=0` 并去掉 `gpgkey`。OpenArtifact 不会重新签名软件包文件:除非 yap 自己签了那个 RPM,否则保持 `gpgcheck=0`。

## 验证一次完整的往返

`scripts/smoke-formats.sh` 会在用完即弃的容器里发布并安装一个 deb、一个 rpm 等;见 `AGENTS.md` 的验证一节。
