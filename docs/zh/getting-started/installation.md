<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: b4d2e537822a6593d7b7e05e5b1bf78a3c7fe4912a97ff0bc542883276ae2c8e -->

# 安装

> 简体中文 · [English](../../getting-started/installation.md)

用 Docker Compose、Kubernetes 上的 Helm、原生 deb 或 rpm 软件包,或对着你自己的 PostgreSQL 编译单个二进制,来安装 OpenArtifact。先在一台机器上用 Compose 试起来。

OpenArtifact 是一个 Go 二进制,内嵌 Web UI。它需要 PostgreSQL(compose 文件和 CI 使用 `postgres:19-alpine`)和一个 blob 存储。blob 存储默认是本地文件系统;其他后端见[存储](../operations/storage.md)。

| 方式 | 用途 |
|---|---|
| [Docker Compose](#docker-compose) | 试用和小型单机安装。从检出构建镜像并自带 PostgreSQL。 |
| [Helm](#helm) | Kubernetes,可选 CloudNativePG 数据库、高可用和 Ingress 或 Gateway API。 |
| [用 Terraform 部署到 AWS](#在-aws-上用-terraform) | AWS,用 ECS Fargate 或已有 EKS 集群、S3、RDS PostgreSQL 和 HTTPS 负载均衡器。 |
| [原生软件包(deb 与 rpm)](#原生软件包deb-与-rpm) | Debian 12/13、Fedora、RHEL、CentOS 和 openSUSE 主机,配合 systemd 和你自己的 PostgreSQL。 |
| [发布二进制或源码构建](#二进制与源码构建) | 裸机、虚拟机和 systemd,配合你自己的 PostgreSQL。 |

## Docker Compose

用它在单台机器上运行 OpenArtifact。它需要带 Compose 的 Docker、`make`、`openssl`,以及本仓库的一个检出。

1. 创建设置文件,填入三个必需的机密:

   ```sh
   cp docker/.env.example docker/.env
   for k in POSTGRES_PASSWORD OPENARTIFACT_SECRET_KEY AUTH_HMAC_KEY; do
     sed -i "s|^$k=.*|$k=$(openssl rand -hex 32)|" docker/.env
   done
   ```

   在 macOS 上用 `sed -i ''` 代替 `sed -i`。三者中任何一个为空时,Compose 会拒绝启动。

2. 选择运行时容器的基础镜像。默认是 Docker Hardened Images,需要一个免费的 Docker ID:

   ```sh
   docker login dhi.io
   ```

   没有 Docker ID 时,改用匿名拉取的 distroless 基础镜像:

   ```sh
   export OPENARTIFACT_RUNTIME=distroless
   ```

3. 构建并启动:

   ```sh
   make docker-up
   ```

4. 打开 <http://localhost:8080>,以 `admin` 登录。首个密码只会在服务端日志里打印一次;见[首次登录](#首次登录)。

保留 `OPENARTIFACT_SECRET_KEY` 和 `AUTH_HMAC_KEY`。升级或恢复备份时它们必须保持不变,所以要备份 `docker/.env`。

端口只绑定到 `127.0.0.1`。要对外发布它,设置 `OPENARTIFACT_BIND=0.0.0.0`,并在前面放一个 TLS 反向代理([反向代理与 TLS](#反向代理与-tls))。PostgreSQL 不发布到宿主机。

下一步:[创建你的第一个仓库](first-repository.md)。

`make docker-up` 运行 `docker compose -f docker/docker-compose.yml --env-file docker/.env up -d --build`,并把版本、提交和构建时间写入镜像。你自己运行那条 `docker compose` 命令也可以,但那样系统页面会显示版本 `dev`,提交和构建时间显示"未记录"。

### Compose 设置参考

这些变量放在 `docker/.env`。Compose 只读取 `docker/.env`。仓库根目录的 [`.env.example`](../../../.env.example) 是给裸二进制的,[配置](configuration.md)解释了每一个设置。

必需:

| 变量 | 含义 |
|---|---|
| `POSTGRES_PASSWORD` | 自带 PostgreSQL 的密码。`POSTGRES_USER`(`postgres`)和 `POSTGRES_DB`(`artifact_repo`)可选。 |
| `OPENARTIFACT_SECRET_KEY` | 加密静态存储的上游密码、Webhook 机密和签名密钥。之后绝不更改。 |
| `AUTH_HMAC_KEY` | 签名 OIDC 和 SAML 登录状态以及仓库令牌。 |

每一项都用 `openssl rand -hex 32` 生成。

可选的运行时设置:

| 变量 | 默认值 | 作用 |
|---|---|---|
| `OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD` | 空 | 首个管理员的密码。为空则生成一个;见[首次登录](#首次登录)。 |
| `BASE_URL` | 空 | 公共 URL,用于 SSO 和 Webhook。 |
| `OPENARTIFACT_TRUSTED_PROXIES` | 空 | 其转发请求头被信任的反向代理 CIDR。 |
| `OPENARTIFACT_ROLE` | `all` | 进程角色:`all`、`web` 或 `worker`。见[扩缩容](../operations/scaling.md)。 |
| `OPENARTIFACT_BIND` | `127.0.0.1` | 发布端口绑定的主机地址。 |
| `OPENARTIFACT_PORT` | `8080` | 映射到容器 8080 的主机端口。 |

构建选项:

| 变量 | 默认值 | 作用 |
|---|---|---|
| `OPENARTIFACT_RUNTIME` | `dhi` | 运行时基础镜像:`dhi` 或 `distroless`。 |
| `OPENARTIFACT_SCANNERS` | `none` | 打包进镜像的扫描器:`none`、`trivy`、`grype` 或 `all`。 |
| `OPENARTIFACT_VERSION` | `dev` | 镜像标签和上报的版本。`make docker-up` 从 `VERSION` 文件设置它。 |
| `OPENARTIFACT_COMMIT` | `unknown` | 上报的提交。`make docker-up` 设置 7 个字符的短 SHA。 |
| `OPENARTIFACT_BUILD_TIME` | `unknown` | 上报的构建时间,UTC 的 RFC 3339。`make docker-up` 会设置它。 |

- `dhi` 是 Docker Hardened Images(`dhi.io/static`),需要 `docker login dhi.io`。`distroless` 是 `gcr.io/distroless/static-debian13`,匿名拉取。两个镜像布局相同,都没有 shell。
- 默认镜像不打包任何扫描器,所以在启用之前,Trivy 和 Grype 扫描都会失败。用 `OPENARTIFACT_SCANNERS=trivy`(或 `grype`、`all`)重新构建,或设置 `OPENARTIFACT_TRIVY_INSTALL=auto` 和 `OPENARTIFACT_GRYPE_INSTALL=auto`,让服务端把固定版本、已校验和的发行版下载到 `scanner_cache` 卷。见[扫描器安装](../security/scanner-setup.md)。
- 其他扫描器设置从 `docker/.env` 透传:`OPENARTIFACT_SCANNER_OFFLINE`、`OPENARTIFACT_SCANNER_UPDATE_INTERVAL`、`OPENARTIFACT_SCANNER_DOWNLOAD_BASE_URL`、`OPENARTIFACT_TRIVY_DB_REPOSITORY` 和 `OPENARTIFACT_GRYPE_DB_URL`。`scanner_cache` 卷存放数据库,两个扫描器都用时会占到几 GB。
- OpenTelemetry 变量(`OPENARTIFACT_OTLP_ENABLED`、`OTEL_*`)也会透传;见[监控](../operations/monitoring.md#opentelemetry)。

compose 文件只透传它列出的变量。其他变量,比如 `METRICS_AUTH_TOKEN`、`METRICS_ALLOW_ANONYMOUS` 和 `*_PASSWORD_FILE` 系列,只有把它们加到 `openartifact` 服务的 `environment:` 块或一个 compose 覆盖文件里,才会到达服务端。

要并行运行多个项目,给每个项目自己的项目名和端口。给 `down` 加 `-v` 可删除该项目的卷:

```sh
OPENARTIFACT_PORT=18080 docker compose -p oa-test -f docker/docker-compose.yml --env-file docker/.env up -d --build
docker compose -p oa-test -f docker/docker-compose.yml --env-file docker/.env down -v
```

服务以 uid 10001 运行,根文件系统只读。数据存放在四个命名卷里:

| 卷 | 挂载点 | 内容 |
|---|---|---|
| `postgres_data` | `/var/lib/postgresql` | 数据库。 |
| `artifacts_data` | `/var/lib/artifacts` | 软件包 blob。 |
| `backups_data` | `/var/lib/openartifact/backups` | 备份。 |
| `scanner_cache` | `/var/cache/openartifact/scanners` | Trivy 和 Grype 的二进制与数据库。 |

### 运行已发布的镜像

已发布的镜像发布到 `ghcr.io/openartifact/openartifact`,支持 `linux/amd64` 和 `linux/arm64`;标签列在[升级](upgrading.md#版本与镜像标签)中。要直接运行已发布的镜像而不自己构建,把 `openartifact` 服务(以及 `openartifact-worker`,如果你用它)的 `build:` 和 `image:` 行替换为 `image: ghcr.io/openartifact/openartifact:<version>`。按[签名](../security/signing.md)所述校验签名。

### 以两个进程运行 Web 和 worker

在 `docker/.env` 里设置 `OPENARTIFACT_ROLE=web`,并给 `docker compose` 命令加上 `--profile worker`。可选的 `openartifact-worker` 服务共用同一个镜像、数据库和卷。见[扩缩容与角色](../operations/scaling.md#docker-compose)。

### 操作无 shell 的镜像

运行时镜像没有 shell、`wget` 或 `nc`,所以 `exec` 进容器不管用。

- **健康检查。** 容器运行 `/app/openartifact -healthcheck`。服务端自己等待 PostgreSQL(`DB_CONNECT_TIMEOUT`,默认 60s)。
- **调试。** 把一个临时容器接入服务端的网络命名空间:`docker run --rm -it --network container:<container> busybox`。在 Kubernetes 上用 `kubectl debug -it <pod> --image=busybox --target=openartifact`。
- **自定义 CA。** 把 CA 包挂载进容器,并把 `SSL_CERT_FILE`(单个文件)或 `SSL_CERT_DIR`(一个目录)指向它。`update-ca-certificates` 无法在镜像里运行。
- **CLI。** `oa` 命令在镜像里的 `/usr/local/bin/oa`。

### 首次登录

在空数据库上首次启动时,OpenArtifact 创建用户 `admin`。默认情况下它生成密码并只打印一次。

#### 读取生成的密码

服务端把密码打印到 stderr,而不是结构化日志:

```text
===== OPENARTIFACT BOOTSTRAP =====
 admin password: <random>
 valid for 24h0m0s (after that, reset it with cmd/resetpw)
 Change immediately at /api/v1/auth/change-password
 To choose the password instead, set OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD_FILE
 (bootstrap.adminPasswordFile) before the first start.
===================================
```

从容器输出里读取它:

```sh
docker compose -f docker/docker-compose.yml logs openartifact | grep -A6 'OPENARTIFACT BOOTSTRAP'
```

- 在 Kubernetes 上,用 `kubectl -n openartifact logs <pod>` 找到同一个块。
- 生成的账号必须修改密码。UI 会把重定向到改密页面,在改密之前 API 拒绝其他一切操作。新密码至少需要 12 个字符。
- 生成的密码在 24 小时后失效,由 `OPENARTIFACT_BOOTSTRAP_GENERATED_PASSWORD_TTL` 设置(`0` 表示永不过期)。修改密码会移除该限制。
- 多个副本同时启动时,只有创建该用户的副本会打印密码。

过期的密码会像错误密码一样被拒绝(`401 invalid_credentials`)。按[重置管理员密码](#重置管理员密码)所述重置它。

#### 自己选择密码

在首次启动前设置密码,以及可选的管理员 API 令牌。不会打印任何东西,也不会强制修改密码。自动化场景适合这么做。

| 环境变量 | YAML 键 | 含义 |
|---|---|---|
| `OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD_FILE` | `bootstrap.adminPasswordFile` | 存放管理员密码的文件。推荐:挂载的文件不会出现在 `docker inspect` 里。 |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD` | `bootstrap.adminPassword` | 密码本身,用于 compose 和本地试用。两者都设置时以文件为准。 |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_FILE` | `bootstrap.adminTokenFile` | 存放管理员 API 令牌的文件。它成为 `admin` 的访问令牌 `bootstrap`,所以首次运行就能用 `oa apply`。 |
| `OPENARTIFACT_BOOTSTRAP_ADMIN_TOKEN_TTL` | `bootstrap.adminTokenTtl` | 该令牌的有效期,例如 `720h`。`0`(默认)表示永不过期。 |
| `OPENARTIFACT_BOOTSTRAP_FORCE_PASSWORD_CHANGE` | `bootstrap.forcePasswordChange` | 首次登录时强制改密。默认 `false`。 |

创建这些文件:

```sh
umask 077
openssl rand -base64 24 > admin-password
echo "oa_pat_$(openssl rand -hex 32)" > admin-token
```

- 密码必须是 12 到 1024 个字符。文件末尾的换行会被去掉。
- 令牌必须是 `oa_pat_` 后跟 32 到 128 个来自 `A-Za-z0-9_-` 的字符,其中至少 12 个不同字符。上面的命令总能满足。
- 服务端只存储令牌的 SHA-256。该令牌带有 `admin` 的 `manage` 权限,可以在 UI 里吊销。
- 无效的密码、不可读的文件或无效令牌会让服务端停止,并报出指明该设置的错误。该值绝不会写入日志。
- 这些设置只对空实例生效。它们绝不会重置已有的管理员,也不会在之后添加令牌。

下一步:[创建你的第一个仓库](first-repository.md)。

### 重置管理员密码

生成的密码过期或管理员密码丢失时用这个方法。`resetpw` 直接写数据库,绝不把密码作为参数。它随 `openartifact` 一起放在[发布归档](#发布归档)里;容器镜像不包含它。

| 输入 | 含义 |
|---|---|
| `OPENARTIFACT_RESET_PASSWORD` | 新密码。未设置时从 stdin 读一行;拒绝交互式终端。 |
| `-username NAME` 或 `OPENARTIFACT_RESET_USERNAME` | 要重置的用户。默认 `admin`。 |
| `-sslmode MODE` 或 `DB_SSLMODE` | `disable`、`allow`、`prefer`、`require`、`verify-ca` 或 `verify-full`。默认 `require`。 |
| `DB_HOST`、`DB_PORT`、`DB_USER`、`DB_PASSWORD`、`DB_NAME` | 连接设置。默认 `localhost`、`5432`、`postgres`、空、`artifact_repo`。只从环境变量读取。 |

#### 用 Docker Compose

从与你版本匹配的发布归档里解出 `resetpw`(必须是 Linux 二进制),然后在 compose 网络里运行一次。该服务已经带有数据库设置:

```sh
tar -xzf openartifact_<version>_linux_amd64.tar.gz resetpw
printf '%s\n' '<new-password>' | OPENARTIFACT_VERSION=$(cat VERSION) \
  docker compose -f docker/docker-compose.yml --env-file docker/.env \
  run --rm -T --no-deps -v "$PWD/resetpw:/tmp/resetpw:ro" --entrypoint /tmp/resetpw openartifact
```

- `OPENARTIFACT_VERSION` 让 compose 找到你用 `make docker-up` 启动的镜像。没有它时,compose 会找 `openartifact:dev` 并构建它。
- 如果数据库没在运行,去掉 `--no-deps`。

#### 用二进制

```sh
OPENARTIFACT_RESET_PASSWORD='<new-password>' DB_HOST=… DB_USER=… DB_PASSWORD=… DB_NAME=… ./resetpw
# or: printf '%s\n' '<new-password>' | ./resetpw -username admin
```

在源码检出里,`go run ./cmd/resetpw` 的作用相同。

它做了什么:

- 密码必须是 12 到 1024 个字符。用户不存在时该工具会失败。
- 它设置新密码,移除强制改密和任何过期时间(密码是你选的),并结束该用户的所有会话。
- 正在运行的服务端最多需要 `DB_AUTH_CACHE_TTL_MS`(默认 2000 ms)才会感知到。

## Helm

chart 住在自己的仓库 [openartifact/helm-charts](https://github.com/openartifact/helm-charts),同时以 OCI 制品和经典 Helm 仓库两种形式发布:

```sh
# OCI
helm install openartifact oci://ghcr.io/openartifact/charts/openartifact \
  --namespace openartifact --create-namespace -f my-values.yaml

# Classic repository
helm repo add openartifact https://openartifact.github.io/helm-charts
helm repo update
helm install openartifact openartifact/openartifact \
  --namespace openartifact --create-namespace -f my-values.yaml
```

来自 [chart README](https://github.com/openartifact/helm-charts/blob/main/charts/openartifact/README.md) 的要点(选项参考是 [`values.yaml`](https://github.com/openartifact/helm-charts/blob/main/charts/openartifact/values.yaml)):

- 需要 Kubernetes 1.29+ 和 PostgreSQL:`database.external.*` 或 `cnpg.enabled=true`(CloudNativePG operator)二选一。
- Blob 存储:PVC 上的 `filesystem`,或一个对象存储(`s3`、`garage`、`seaweedfs`、`gcs`、`azure`、`oci`)。多于一个副本就需要对象存储或 `ReadWriteMany` 卷。
- chart 管理的 Secret 存放 `AUTH_HMAC_KEY` 和 `OPENARTIFACT_SECRET_KEY`,首次安装时生成,升级时复用。请备份它;见[升级](upgrading.md#必须保留的机密)。
- 把 `baseUrl` 设为公共 URL,把 `config.trustedProxies` 设为你的 ingress 控制器的 CIDR。
- 任何服务端变量都可以通过 `env` 或 `secrets.extra` 设置。
- 首次登录密码:在 Pod 日志里找 `OPENARTIFACT BOOTSTRAP` 块(`kubectl -n openartifact logs <pod>`),见[读取生成的密码](#读取生成的密码)。

## 在 AWS 上用 Terraform

要在 AWS 上运行 OpenArtifact,用 [terraform-aws-openartifact](https://github.com/openartifact/terraform-aws-openartifact) 模块。它适用于 Terraform 和 OpenTofu 1.11 或更新版本。

二选一:

- **ECS Fargate。** 根模块把 OpenArtifact 作为负载均衡器后面的 ECS 服务运行。
- **已有 EKS 集群。** `//modules/eks` 子模块在你的集群上安装 [Helm](#helm) chart,并用 EKS Pod Identity 授予 S3 访问权限。

两种方式都会创建:

- 一个用 KMS 密钥加密的 S3 存储桶,用于软件包 blob;
- 一个 RDS PostgreSQL 数据库,其主密码由 AWS 管理;
- 存放 `OPENARTIFACT_SECRET_KEY` 和 `AUTH_HMAC_KEY` 的 Secrets Manager 机密;
- 一个带 HTTPS 的 Application Load Balancer。

用你的网络和证书调用该模块:

```hcl
module "openartifact" {
  source  = "openartifact/openartifact/aws"
  version = "~> 0.1"

  name                 = "openartifact"
  vpc_id                = "vpc-0123456789abcdef0"
  private_subnet_ids    = ["subnet-0aaa", "subnet-0bbb"]
  public_subnet_ids     = ["subnet-0ccc", "subnet-0ddd"]
  certificate_arn       = "arn:aws:acm:eu-west-1:111122223333:certificate/EXAMPLE"
  allowed_ingress_cidrs = ["10.0.0.0/8"]
  image_tag             = "0.19.2"
}
```

运行 `terraform init && terraform apply`,然后打开负载均衡器地址。该模块在 [Terraform Registry](https://registry.terraform.io/modules/openartifact/openartifact/aws) 上。要用未发布的提交,设置 `source = "git::https://github.com/openartifact/terraform-aws-openartifact.git?ref=vX.Y.Z"` 并去掉 `version`。

上面的片段用于 ECS 方式。EKS 方式改用这个 source:

```hcl
source  = "openartifact/openartifact/aws//modules/eks"
version = "~> 0.1"
```

EKS 模块接受不同的输入:集群名、VPC、数据库子网、你工作负载的安全组、命名空间和 chart 版本。仓库 README 列出了两个模块的每一个输入和输出。

OpenArtifact 通过任务角色(ECS)或 Pod 身份(EKS)访问 S3。该模块不设置访问密钥,所以 `STORAGE_ACCESS_KEY` 保持未设置,服务端使用 AWS 默认凭据链。

保管好 `OPENARTIFACT_SECRET_KEY`:一旦丢失,已存储的上游密码和签名密钥就无法读取。管理员密码见[首次登录](#首次登录)。

## 二进制与源码构建

### 发布归档

每个 [GitHub release](https://github.com/openartifact/openartifact/releases)(标签 `vX.Y.Z`)都附带 GoReleaser 构建的归档,以及 `SHA256SUMS`:

| 归档 | 内容 | 平台 |
|---|---|---|
| `openartifact_<version>_<os>_<arch>.tar.gz` | `openartifact`(服务端)、`resetpw`、`LICENSE`、`README.md`、`openartifact.example.yaml`、`.env.example` | linux amd64, arm64 |
| `oa_<version>_<os>_<arch>.tar.gz`(Windows 上是 `.zip`) | `oa` CLI、`LICENSE` | linux, darwin, windows × amd64, arm64 |

归档和校验和带有构建来源证明;校验命令见[签名](../security/signing.md)。CLI 见 [CLI](../integrations/cli.md)。

```sh
sha256sum -c SHA256SUMS --ignore-missing
tar -xzf openartifact_<version>_linux_amd64.tar.gz
cp openartifact.example.yaml openartifact.yaml   # edit database.*, baseUrl, storage.*
./openartifact verify openartifact.yaml
./openartifact -config openartifact.yaml
```

示例文件预置了 `database.password: CHANGE_ME`、`sslMode: require` 和一个占位符 `corsOrigins` 条目;三者都要调整(数据库密码仍是 `CHANGE_ME` 时服务端会拒绝启动)。默认的 `storage.path: /var/lib/artifacts` 和 `backup.backupDir: /var/lib/openartifact/backups` 必须存在,或能由进程用户创建(文件系统存储会创建自己的目录)。迁移在启动时运行;首次启动会创建 `admin` 用户(见[首次登录](#首次登录))。选项和环境变量见[配置](configuration.md)。

### 原生软件包(deb 与 rpm)

每个 release 还附带原生软件包,由与归档相同的二进制构建。有两个独立的软件包,所以你可以只装服务端、只装 CLI,或两个都装:

| 软件包 | 内容 | 格式 |
|---|---|---|
| `openartifact_<version>_amd64.deb` / `openartifact-<version>-1.x86_64.rpm` | `openartifact`(服务端)、`resetpw`、一个 systemd unit 及其配置 `/etc/openartifact/openartifact.yaml` | deb(Debian 12/13)、rpm(Fedora、RHEL、CentOS、openSUSE) |
| `oa_<version>_amd64.deb` / `oa-<version>-1.x86_64.rpm` | `oa` CLI,带 bash、zsh 和 fish 补全 | 同上 |

两者都有 amd64 和 arm64 版本。用你的系统包管理器安装:

```sh
# Debian 12/13
sudo apt install ./openartifact_0.34.1_amd64.deb ./oa_0.34.1_amd64.deb

# Fedora / RHEL / CentOS
sudo dnf install ./openartifact-0.34.1-1.x86_64.rpm ./oa-0.34.1-1.x86_64.rpm

# openSUSE
sudo zypper install ./openartifact-0.34.1-1.x86_64.rpm ./oa-0.34.1-1.x86_64.rpm
```

服务端软件包创建系统用户 `openartifact`、`/var/lib` 下的状态目录、systemd unit `/usr/lib/systemd/system/openartifact.service`,以及配置 `/etc/openartifact/openartifact.yaml`(conffile:升级会保留你的修改;由于它存放数据库密码,只有 root 和 `openartifact` 用户组可读)。首次安装时它还会把 `OPENARTIFACT_SECRET_KEY` 生成到 `/etc/openartifact/openartifact.env`,由 systemd unit 加载。该密钥加密静态存储的上游密码、Webhook 机密和签名密钥:请备份该文件且绝不更改(见[升级](upgrading.md#必须保留的机密));卸载软件包会保留它。其他环境变量覆盖也可以放进同一个文件。完成安装:

```sh
sudoedit /etc/openartifact/openartifact.yaml   # database.*, baseUrl, storage.*; the server refuses to start while database.password is CHANGE_ME
sudo systemctl enable --now openartifact
sudo journalctl -u openartifact   # the first start prints the generated admin password (OPENARTIFACT BOOTSTRAP block)
```

该软件包不安装 PostgreSQL;把 `database.*` 指向你自己的服务器([compose 文件](https://github.com/openartifact/openartifact/blob/main/docker/docker-compose.yml)是一种运行它的方式)。升级后,正在运行的服务端会自动重启;用 `systemctl status openartifact` 查看。要重置管理员密码,用已安装的 `resetpw`(见[重置管理员密码](#重置管理员密码))。

### 从源码构建

需要 Go 1.27(`go.mod`:`go 1.27.0`;CI 和发布使用 1.27.4)和 [bun](https://bun.sh) 1.4.4(Web UI 被嵌入二进制)。

```sh
make build        # web UI + bin/openartifact
make build-cli    # bin/oa
make run          # build, then run ./bin/openartifact
make help         # list all targets
```

版本来自 `VERSION` 文件。用 `make build CI_VERSION=1.2.3 CI_COMMIT=abc1234` 覆盖它。直接 `go build ./cmd/server` 上报的版本是 `dev`。

查看二进制上报的内容:

```sh
openartifact -version    # <version> <commit> <build time> <go>/<os>/<arch>
```

其他有用的 target:

- `make migrate` 运行数据库迁移后退出。
- `make docker-build` 构建镜像 `openartifact:latest`;如果 Docker 能够存储,还会附带 SBOM 和来源证明([构建参数及关闭方法](../../development/README.md#image-build-flags))。
- `make docker-run` 用 `docker/.env` 里的外部 PostgreSQL 运行该镜像。

开发用的 target 见[开发指南](../../development/README.md)。

## 反向代理与 TLS

- 使用 SSO 或 Webhook 时,把 `BASE_URL` 设为公共 URL(见[公共 URL](#公共-url-与-base_url));包客户端没有它也能工作。
- `OPENARTIFACT_TRUSTED_PROXIES`(逗号分隔的 CIDR):只有 TCP 对端在此列表中的请求才能设置 `X-Forwarded-For`/`X-Real-IP`,以及(对软件包元数据里的 URL)设置 `X-Forwarded-Host`/`X-Forwarded-Proto`。没有它时,对端地址始终是客户端 IP,所以 IP 允许列表、速率限制和登录限流看到的都是代理的地址。
- 请求经 TLS 到达或带有 `X-Forwarded-Proto: https` 时,会话和登录下发的 CSRF cookie 会带上 `Secure`,所以让代理设置该请求头。服务端在 API 读取时种下的 CSRF cookie,以及保护来自浏览器的 Basic 令牌请求的来源检查,只信任来自 `OPENARTIFACT_TRUSTED_PROXIES` 的 `X-Forwarded-Proto` 和 `X-Forwarded-Host`(或跟随 `https://` 开头的 `BASE_URL`),所以要在那里列出代理。
- 要在 OpenArtifact 里终止 TLS:`SERVER_TLS_ENABLED=true` 配合 `SERVER_TLS_CERT` 和 `SERVER_TLS_KEY`(PEM 文件;二者都必需,最低 TLS 1.2)。当 `SERVER_TLS_ENABLED=true` 或 `BASE_URL` 以 `https://` 开头时,服务端会发送 `Strict-Transport-Security`;在 TLS 终止代理后面把 `BASE_URL` 设为 `http://` 时,服务端不发 HSTS,要在代理上设置它。
- 仓库客户端(docker、podman)在同一来源上从 `/v2/token` 获取令牌:把整个 `/v2/` 连同公共 `Host`(或来自受信任代理的 `X-Forwarded-Host` 和 `X-Forwarded-Proto`)转发给 OpenArtifact,并且不要在它前面加代理自己的登录。`WWW-Authenticate` 的 realm 由该来源或 `BASE_URL` 构建;见 [Docker 认证](../formats/docker.md#认证)。
- 上传可能很大,读/写超时默认是 `0`(不限制)。也要放宽或去掉代理上的请求体大小和超时限制。
- `GET /health` 返回 JSON,含版本和每个组件的状态。即使某组件降级它也返回 200,只有服务端仍在启动时才返回 503。
- 数据库不可用时 `GET /ready` 返回 503。用它作为就绪探针。
- compose 的健康检查运行 `/app/openartifact -healthcheck`,它会调用 `/health`。

### 公共 URL 与 BASE_URL

软件包元数据在某些地方会写出服务端地址。客户端协议允许时,OpenArtifact 写相对引用,这样不涉及主机名。协议需要完整 URL 时,来源取自客户端发出的请求,所以同一个实例既能应答 `127.0.0.1`、`localhost`,也能应答服务名和 ingress 主机名,通过一个名字安装的客户端换另一个名字依然可用。

请求的来源按以下顺序确定:

1. `BASE_URL`,当运维人员设置了它。它是显式覆盖,始终优先;其中的路径前缀(`https://example.com/artifacts`)会保留。
2. 请求的 `Host` 请求头和 TLS 状态。
3. `X-Forwarded-Host` 和 `X-Forwarded-Proto`,仅当 TCP 对端在 `OPENARTIFACT_TRUSTED_PROXIES` 中时才替换第 2 条。其他任何人都无法左右这些 URL。让代理转发公共主机名(含非默认端口,如 `artifacts.example.com:8443`)和 scheme。

无效的主机名(含 userinfo、路径、空白)会被忽略,请求回退到 `BASE_URL`,再回退到 `http://localhost:8080`。带有派生来源的响应会发送 `Vary: Host, X-Forwarded-Host, X-Forwarded-Proto`,且其 `ETag` 包含该来源,所以缓存或条件请求绝不会把一个主机名的 URL 提供给另一个。

| 协议 | 生成的 URL | 形式 | 原因 |
|---|---|---|---|
| Docker | `/v2/` `WWW-Authenticate` 挑战里的令牌 realm | 请求来源 | 客户端从一个绝对 URL 获取令牌 |
| Helm | `index.yaml` chart 的 `urls` | 相对(`charts/NAME-VERSION.tgz`) | Helm 用仓库 URL 解析它们(`pkg/repo/v1/chartrepo.go`、`ResolveReferenceURL`) |
| PyPI | 简单页面(HTML 和 JSON) | 相对 | PEP 503 和 PEP 691;pip 用 `urljoin` 解析它们 |
| Terraform / OpenTofu | 提供方 `download_url`、`shasums_url`、`shasums_signature_url`,模块 `X-Terraform-Get` | 路径绝对(`/terraform/dl/...`) | Terraform 用请求 URL 解析它们(`registry_client.go`、`registry/client.go`) |
| Composer | `packages.json` 的 `metadata-url`、`list`、`search` | 路径绝对 | `ComposerRepository::canonicalizeUrl` 会给以 `/` 开头的值加上仓库来源 |
| npm | `dist.tarball` | 请求来源 | pacote 把它按原样存为 `resolved` |
| Composer | `dist.url` | 请求来源 | Composer 按原样下载它 |
| Cargo | `config.json` 的 `dl` 和 `api`、`login_url` | 请求来源 | `dl` 是一个 URL 模板 |
| NuGet | 服务索引和 registration 的 `@id`、`packageContent` | 请求来源 | 资源 URL 是绝对的 |
| Conan 1.x | `download_urls`、`upload_urls` | 请求来源 | 相对 URL 会在 remote 上去掉尾斜杠后解析 |
| Ansible | `download_url`、`href`、分页 | 请求来源 | `ansible-core` 2.15 无法解析根相对的 `download_url` |
| PyPI | 旧版 `json/PACKAGE` 文件 URL | 请求来源 | 旧版 JSON API 没有相对形式 |
| Docker / OCI | `Location` 请求头 | 路径绝对 | 仓库客户端按仓库地址解析它们 |
| 全部 | SSO 和 SAML 回调、SAML 元数据、Webhook 和事件链接、SBOM id、MCP OAuth 元数据、CSRF 与 `Secure` cookie 决策 | 配置的 `BASE_URL` | IdP、接收方或邮件阅读器没有请求可供取来源 |

使用 SSO、SAML 或 Webhook 时,服务端发布在路径前缀下时(见[下文](#发布在路径前缀下)),或你想让 URL 固定、不受请求影响时,设置 `BASE_URL`。在代理后面且没有 `BASE_URL` 时,把代理加入 `OPENARTIFACT_TRUSTED_PROXIES`;否则这些 URL 会写出代理的后端地址。Docker Compose 会透传 `BASE_URL` 和 `OPENARTIFACT_TRUSTED_PROXIES`。

### 发布在路径前缀下

要与其他应用共用一个主机,可以把 OpenArtifact 发布在某个路径之下,例如 `https://example.com/artifacts`:

1. 设置 `BASE_URL=https://example.com/artifacts`。`BASE_URL` 的路径就是前缀。
2. 把 `/artifacts/` 转发给 OpenArtifact。代理可以去掉前缀,也可以原样传递;两种都行。
3. 如果使用 Docker 或 OCI 仓库,还要把主机根路径的 `/v2/` 原样转发给 OpenArtifact。无论镜像名怎么写,仓库客户端总是在主机根路径调用 `/v2/`。

```nginx
location /artifacts/ {
    proxy_pass http://127.0.0.1:8080/;   # the trailing slash strips /artifacts
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
    client_max_body_size 0;
    proxy_request_buffering off;
}

# Docker / OCI: the registry API is always at the host root.
location /v2/ {
    proxy_pass http://127.0.0.1:8080;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
    client_max_body_size 0;
    proxy_request_buffering off;
}
```

设置前缀之后:

- Web UI、它的 API 调用、可安装的应用和 API 参考都位于 `https://example.com/artifacts/` 之下。
- 会话和 CSRF cookie 的作用域是 `/artifacts`,所以浏览器不会把它们发给主机上的其他应用。
- 包客户端 URL 和 UI 中的设置片段都带前缀(`https://example.com/artifacts/repos/NAME/...`)。
- Docker 镜像名以前缀开头:先 `docker login example.com`,再 `docker pull example.com/artifacts/REPO/IMAGE:TAG`。服务端会从镜像名里去掉前缀,所以 `REPO` 就是仓库。主机上只有一个应用能拥有 `/v2/`。与前缀同名(`artifacts`)的 Docker 仓库此后只能用 `example.com/artifacts/artifacts/...` 访问:设置前缀之前先给它改名。
- Terraform 和 OpenTofu 在主机根路径查找 `/.well-known/terraform.json`。要在前缀下使用 Terraform 仓库,也要把该路径转发给 OpenArtifact。

## 把 Web UI 安装成应用

Web UI 是一个可安装的应用(PWA):它在独立窗口里打开,没有浏览器边框,并在桌面、启动器或主屏幕上出现图标。安装需要一个安全来源:通过 HTTPS 提供 OpenArtifact(见上文),或在 `localhost` 上打开它。在其他主机上用纯 `http://` 时,浏览器不提供安装,也不运行 Service Worker;UI 本身在标签页里照常工作。

| 平台 | 方法 |
|---|---|
| 桌面 Chrome / Edge | 点击地址栏最右端的安装图标,或用户菜单里的**安装应用**(仅在浏览器提供安装时显示)。 |
| Android(Chrome) | 菜单 → **安装应用**(或**添加到主屏幕**),或用户菜单里的**安装应用**项。 |
| iOS / iPadOS(Safari) | 分享 → **添加到主屏幕**。Safari 不触发安装事件,所以没有应用内按钮。 |

安装后的应用做什么、不做什么:

- 它是同一个 UI,由同一个服务端提供,登录方式与浏览器标签页一样:没有单独的登录模式,会话、令牌和权限都不变。
- Service Worker(`/sw.js`)只缓存构建产物和静态应用外壳(离线页面、图标、manifest)。API、仓库(`/repos/`)、OCI 仓库(`/v2/`)、`/metrics`、`/health`、登录和 SSO 响应从不缓存,也绝不被 Service Worker 触碰,所以不会从前一个会话提供数据。没有发布标记构建的服务端(版本 `dev`,直接 `go build`)是开发实例:UI 不在那里注册 Service Worker,并会移除早前访问留下的那一个,所以重新构建绝不会提示更新。
- 没有网络连接时,打开页面会显示一个小的"你处于离线状态"页面,带**重试**链接,而不是浏览器的错误页。
- 升级后 UI 会显示**有新版本可用**提示,带**重新加载**按钮。页面绝不会自行重新加载,所以正在填写的表单不会丢失;点击它(或重新打开应用)后才使用新版本。
- 反向代理必须原样转发 `/sw.js` 和 `/manifest.webmanifest` 及其 `Cache-Control: no-cache` 请求头,否则升级会被很晚才察觉。要移除该应用,像任何其他应用一样从浏览器或操作系统卸载它。
