<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: f5a1df6f3998cc839314a61601439f280a882edaf9781063529142ba641efcca -->

# Kairos

> 简体中文 · [English](../../integrations/kairos.md)

从 OpenArtifact 提供 [Kairos](https://kairos.io) 的镜像和软件包。先从 `quay.io` 的代理开始,它不需要镜像清单。对于物理隔离的站点,把你用到的镜像复制到托管仓库。

```sh
curl -fsS -X POST https://HOST/api/v1/repositories \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"quay","format":"docker","repo_type":"proxy","upstream_url":"https://quay.io"}'
```

镜像在仓库名之下保留原来的路径:`quay.io/kairos/kairos-init:v4.5.0` 变成 `HOST/quay/kairos/kairos-init:v4.5.0`。

Kairos 不需要自己的软件包格式。它的软件包用 [luet](https://luet.io) 构建并以容器镜像发布,所以由 [Docker 格式](../formats/docker.md)提供。

## 选择仓库

| 内容 | 上游 | 仓库 |
|---|---|---|
| `kairos-init`、`auroraboot`、`hadron`、bundle | `quay.io/kairos/...` | `docker` 代理 |
| amd64 的 luet 软件包 | `quay.io/kairos/packages` | 同一个代理 |
| arm64 的 luet 软件包 | `quay.io/kairos/packages-arm64` | 同一个代理 |
| 你自己的系统镜像和 bundle | 你的构建 | `docker` 托管 |
| ISO 与校验和 | GitHub 上的 Kairos 发布 | `raw` 代理或托管 |
| 系统扩展(`.sysext.raw`) | 你的构建 | `raw` 托管 |
| 基础发行版的软件包 | 发行版的镜像站 | `deb`、`rpm` 或 `apk` 代理 |

`kairos-init` 运行时会安装基础发行版的软件包。没有互联网访问的构建也需要这些仓库,并要在基础镜像里配置好。

通过 HTTPS 提供 OpenArtifact,并使用构建主机和节点都信任的证书。

## 通过代理构建镜像

如果仓库是私有的,先登录:`docker login HOST`,用[访问令牌](../security/authentication.md#api-令牌)作密码。

```dockerfile
FROM HOST/quay/kairos/kairos-init:v4.5.0 AS kairos-init

FROM ubuntu:24.04
ARG VERSION=1.0.0
RUN --mount=type=bind,from=kairos-init,src=/kairos-init,dst=/kairos-init \
    /kairos-init --version "${VERSION}"
```

把结果推送到托管仓库。节点从它安装和升级。

## 安装 luet 软件包

让 luet 指向软件包镜像,而不是 `quay.io`。在 arm64 上使用 `packages-arm64`。

```yaml
# luet.yaml
repositories:
  - name: kairos
    type: docker
    enable: true
    urls: ["HOST/quay/kairos/packages"]
    auth:                 # 公开仓库可省略
      username: luet      # 任意名称
      password: <TOKEN>
```

```sh
luet --config luet.yaml install -y static/grub-config
```

luet 不校验镜像签名,即使仓库设置了 `verify: true` 也一样。

## 安装和升级节点

在 cloud-config 里写明镜像。使用只读的令牌。

```yaml
#cloud-config
install:
  source: "oci:HOST/os/kairos:1.0.0"
  registry-auth:
    username: kairos      # 任意名称
    password: <TOKEN>

upgrade:
  system:
    source: "oci:HOST/os/kairos:1.1.0"
  registry-auth:
    username: kairos
    password: <TOKEN>
```

cloud-config 可能连同明文令牌一起留在安装好的系统上。Kairos 也可以从文件读取凭据,见它的[私有镜像仓库](https://kairos.io/docs/advanced/private_registry_auth/)页面。Bundle 不使用 `registry-auth`。它们需要公开仓库,或节点上的镜像仓库登录文件。

## 迁移到物理隔离的站点

代理不是离线镜像。它只保存经它拉取过的内容,并会[逐出一段时间无人拉取的内容](../formats/docker.md#校验与缓存)。请改为把镜像复制到隔离站点服务端的托管仓库。

### 1. 列出镜像

固定每个版本。一个 luet 软件包就是标签 `NAME-CATEGORY-VERSION`,其中 `+` 写成 `-`。它依赖的软件包也要加上。

```text
kairos/kairos-init:v4.5.0
kairos/packages:grub-config-static-0.11
kairos/packages:tree.tar.gz
kairos/packages:repository.meta.yaml.tar
kairos/packages:repository.yaml
```

最后三个标签是 luet 索引。把它们放在一起,并让 `repository.yaml` 排在最后,因为它指明另外两个。

### 2. 在联网侧保存镜像

这里使用 [crane](https://github.com/google/go-containerregistry/tree/main/cmd/crane)。如果仓库是私有的,先用 `crane auth login HOST -u NAME --password-stdin` 登录,并向它提供可读取的访问令牌。

```sh
rm -rf bundle
while read -r image; do
  crane pull --format=oci "HOST/quay/$image" "bundle/$image"
done < images.txt
```

Kairos 几乎每天发布新的 luet 索引。请在同一次运行里保存索引和软件包,让它们相互匹配。每次都从空的 `bundle` 目录开始:`crane pull` 会追加到已有的镜像里,随后 `crane push` 会拒绝它。

节点还需要你自己的系统镜像。选择一种方式,并在循环之后加上对应的命令:

- **复制你构建好的镜像。**对节点要安装或升级到的每个版本重复执行:

  ```sh
  crane pull --format=oci HOST/os/kairos:1.0.0 bundle/os/kairos:1.0.0
  ```

- **在隔离侧构建。**保存 Dockerfile 的基础镜像:

  ```sh
  crane pull --format=oci ubuntu:24.04 bundle/ubuntu:24.04
  ```

### 3. 在隔离侧载入

把 `images.txt` 和 `bundle` 目录带过去。创建两个托管的 `docker` 仓库(这里叫 `mirror` 和 `os`)。用隔离站点服务端上对两者都有写权限的令牌登录,然后推送:

```sh
printf '%s' '<AIRGAP_TOKEN>' | crane auth login AIRGAP_HOST -u mirror --password-stdin
while read -r image; do
  crane push "bundle/$image" "AIRGAP_HOST/mirror/$image"
done < images.txt
```

摘要保持不变,所以按摘要固定的引用继续有效。不要给 `crane push` 加 `--index`:它会把镜像包进一个摘要不同的新索引。

然后推送你为系统镜像保存的内容:

- **复制的镜像:**`crane push bundle/os/kairos:1.0.0 AIRGAP_HOST/os/kairos:1.0.0`,每个版本执行一次。
- **基础镜像:**`crane push bundle/ubuntu:24.04 AIRGAP_HOST/mirror/ubuntu:24.04`。完成第 4 步后再构建系统镜像,并推送到 `AIRGAP_HOST/os/kairos`。

### 4. 使用镜像仓库

在 Dockerfile 和 `luet.yaml` 里把 `HOST/quay` 换成 `AIRGAP_HOST/mirror`。luet 会列出索引里的每个软件包,但只能安装你复制过的那些。

如果在隔离侧构建,还要把 `FROM ubuntu:24.04` 改成 `FROM AIRGAP_HOST/mirror/ubuntu:24.04`。构建仍然需要[基础发行版的软件包](#选择仓库)。

在 cloud-config 里,让 `install.source` 和 `upgrade.system.source` 指向隔离站点的服务端,例如 `oci:AIRGAP_HOST/os/kairos:1.0.0`,并使用该服务端的只读令牌。

不要为这个仓库开启[不可变发布](../operations/trash.md#不可变发布)。下一次复制必须移动索引标签。

## 提供 ISO 和扩展

GitHub 的 raw 代理提供 Kairos 的发布文件:

```sh
curl -fsS -X POST https://HOST/api/v1/repositories \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"name":"github","format":"raw","repo_type":"proxy","upstream_url":"https://github.com"}'
curl -fO -H "Authorization: Bearer <TOKEN>" \
  https://HOST/repos/raw/github/kairos-io/kairos/releases/download/v4.7.4/kairos-hadron-v0.6.3-core-amd64-generic-v4.7.4.iso
```

对于物理隔离的站点,把 ISO 和你的 `.sysext.raw` 文件上传到托管的 [raw 仓库](../formats/raw.md#发布)。

## 故障排查

| 现象 | 原因 | 处理 |
|---|---|---|
| luet:`no image available from repositories` | 软件包在索引里,但没有复制 | 把它的标签加进 `images.txt` 再复制一次 |
| luet 或 crane:`UNAUTHORIZED` | 没有令牌,或令牌不能读取该仓库 | 在 `luet.yaml` 里设置 `auth`,或先登录 |
| `repository.yaml` 返回 `409` | 该仓库开启了不可变发布 | 关闭它 |
| 代理返回 `502` | 服务端访问不到 `quay.io` | 检查服务端的互联网访问,或使用镜像仓库 |
