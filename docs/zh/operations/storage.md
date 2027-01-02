<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 516dad8ddfeec553cd41fea833e52e497d1d01fb5da4f75b960cac8ed8512f7c -->

# 存储

> 简体中文 · [English](../../operations/storage.md)

制品字节存放在每个服务端进程的一个 blob 存储里,元数据存放在 PostgreSQL。本页说明如何选择并配置 blob 存储、blob 如何命名与删除、预签名传输如何绕过服务端,以及已存机密如何得到保护。

## 选择后端

用 `STORAGE_BACKEND`(或 `storage.type`)选择其中一个。`STORAGE_TYPE` 可作为回退被接受。未知取值会在启动时让服务端停止(`unknown storage type`)。

| `STORAGE_BACKEND` | 实现 |
|---|---|
| `filesystem`(或留空,默认值) | `STORAGE_PATH` 指向的本地目录 |
| `s3` | AWS S3 或任何兼容 S3 的端点(Ceph、MinIO 等) |
| `garage`、`seaweedfs` | 强制开启路径风格寻址的 S3 后端 |
| `gcs` | 通过其兼容 S3 的 XML API(`https://storage.googleapis.com`)加 HMAC 密钥使用 Google Cloud Storage |
| `azure` | 用账号的共享密钥调用 Azure Blob Storage REST API |
| `oci` | 当作 blob 存储使用的 OCI 仓库(Distribution 规范 v1.1) |
| `github-actions` | 面向短生命周期 CI 服务器的 GitHub Actions Cache v2;见[配置与限制](github-actions-cache.md) |

优先级依次是默认值、YAML、环境变量,详见[配置](../getting-started/configuration.md)。完整选项列表见 [`.env.example`](../../../.env.example) 和 [`openartifact.example.yaml`](../../../openartifact.example.yaml)。

新的上传总是落在本页配置的后端上。要把冷 blob 留在更便宜的存储上,就注册额外的后端,并用年龄、空闲时间或大小策略把它们映射到具名分层:[存储分层](storage-tiering.md)。要为灾难恢复保留第二份副本,见[复制](replication.md)。

### 示例

Garage 需要路径风格寻址。`STORAGE_BACKEND=garage` 会替你设置;用 `s3` 时需要自己设置:

```sh
STORAGE_BACKEND=s3
STORAGE_ENDPOINT=http://localhost:3900
STORAGE_BUCKET=openartifact
STORAGE_REGION=garage
STORAGE_ACCESS_KEY=GK...        # from `garage key create`
STORAGE_SECRET_KEY=<SECRET>
STORAGE_S3_FORCE_PATH_STYLE=true
```

同样的 Garage 配置写成 YAML:

```yaml
storage:
  type: s3
  endpoint: http://localhost:3900
  bucket: openartifact
  region: garage
  accessKey: GK...
  secretKey: <SECRET>
  forcePathStyle: true
```

使用 IAM 角色的 AWS S3(不带密钥):

```sh
STORAGE_BACKEND=s3
STORAGE_BUCKET=openartifact
STORAGE_REGION=eu-west-1
```

## 设置

默认值:类型 `filesystem`、存储桶 `artifacts`、区域 `us-east-1`、路径 `/var/lib/artifacts`。

| 环境变量 | YAML 键(`storage:`) | 适用后端 | 说明 |
|---|---|---|---|
| `STORAGE_BACKEND` | `type` | 全部 | 见[选择后端](#选择后端) |
| `STORAGE_PATH` | `path` | filesystem | 目录,以 `0755` 模式创建 |
| `STORAGE_BUCKET` | `bucket` | s3、garage、seaweedfs | 存储桶名 |
| `STORAGE_BUCKET` | `bucket` | oci | 仓库内的 repository 名 |
| `STORAGE_REGION` | `region` | s3、garage、seaweedfs | |
| `STORAGE_ENDPOINT` | `endpoint` | s3、garage、seaweedfs、oci | S3 端点 URL;`oci` 时为仓库 URL |
| `STORAGE_ACCESS_KEY` | `accessKey` | s3、garage、seaweedfs | |
| `STORAGE_SECRET_KEY` | `secretKey` | s3、garage、seaweedfs | |
| `STORAGE_S3_FORCE_PATH_STYLE` | `forcePathStyle` | s3 | 默认 `false`;garage 和 seaweedfs 始终开启 |
| `OPENARTIFACT_GCS_BUCKET` | `gcsBucket` | gcs | 必填 |
| `OPENARTIFACT_GCS_HMAC_KEY` | `gcsHmacKey` | gcs | 必填 |
| `OPENARTIFACT_GCS_HMAC_SECRET` | `gcsHmacSecret` | gcs | 必填 |
| `OPENARTIFACT_AZURE_ACCOUNT_NAME` | `azureAccountName` | azure | 必填 |
| `OPENARTIFACT_AZURE_ACCOUNT_KEY` | `azureAccountKey` | azure | 必填,Azure 展示的 base64 |
| `OPENARTIFACT_AZURE_CONTAINER_NAME` | `azureContainerName` | azure | 必填 |
| `OPENARTIFACT_AZURE_ENDPOINT` | `azureEndpoint` | azure | Azurite 或主权云的 blob 服务 URL;留空表示 `https://<account>.blob.core.windows.net`。用 Azurite 时填 `http://host:10000/devstoreaccount1` |
| `STORAGE_OCI_USERNAME` | `ociUsername` | oci | Basic 认证,只发给仓库主机 |
| `STORAGE_OCI_PASSWORD` | `ociPassword` | oci | |
| `STORAGE_OCI_INSECURE` | `ociInsecure` | oci | 允许 `http://` 的仓库端点;不设置时,这样的端点在启动时被拒绝。它绝不禁用 TLS 校验 |
| `STORAGE_SPOOL_PATH` | `spoolPath` | s3、azure、oci | blob 在上传前校验期间暂存到的目录。服务端启动时会清理崩溃留下的残留。默认:系统临时目录(不清理) |
| `STORAGE_STAGING_PATH` | `stagingPath` | oci | [服务端中转的预签名上传](#预签名上传)的暂存目录。上传被中转时必填(请用持久目录),因为它还保存签名密钥 |
| `STORAGE_PRESIGN_*`、`STORAGE_S3_PRESIGN_TTL` | `presign*` | s3、gcs | 预签名 URL;见[预签名 URL 设置](#预签名-url-设置) |

Azure 和 OCI 客户端使用 30 秒的 HTTP 超时。

### 凭据

- **S3 系列。** 如果 `accessKey` 和 `secretKey` 都已设置,服务端把它们当作静态凭据使用。否则适用 AWS 默认凭据链:环境变量、共享配置、实例元数据或 IRSA。
- `STORAGE_*` 和 `storage:` 里的**静态凭据**只是普通的进程配置。服务端不会加密它们。请把它们放在环境变量或机密存储里。

### 条件请求

服务端先校验一次预签名上传,然后用条件请求(`If-Match`、`x-amz-copy-source-if-match`)把它晋级。因此,通过仍然有效的上传 URL 覆盖掉的字节无法被晋级。

忽略这些前置条件的后端(Garage 1.x 就是)仍然是安全的。读取后,服务端比较实际返回字节的 ETag。复制后,它重新读取源对象,而不是比较目标的 ETag:`CopyObject` 会把分片源变成单分片目标,即使复制正确,目标的 ETag 也可能与源的分片 ETag 不同(AWS S3 和 RustFS 都是这种行为)。源对象不再持有已校验的 ETag 时,副本会被丢弃。强制这些前置条件的后端(Garage 2.x、AWS S3、兼容 MinIO 的服务端)会直接拒绝请求。

## 内容寻址布局

每个 blob 都以内容的小写十六进制 SHA-256 命名(64 个字符;其他 ID 会被拒绝)。每种后端把该名字映射到一个位置:

| 后端 | 位置 |
|---|---|
| filesystem | `<STORAGE_PATH>/<sha[0:2]>/<sha[2:]>`,外加 `<blob>.meta`,一个带上传元数据、大小和计算出的摘要的 JSON 边车文件 |
| s3、garage、seaweedfs、gcs、azure | 对象键 `blobs/<sha[0:2]>/<sha[2:4]>/<sha>` |
| oci | `<registry>/v2/<repository>/blobs/sha256:<sha>` |

各后端的上传行为:

- **S3、Azure 和 OCI** 的上传必须携带摘要(`sha256` 元数据)。blob 已存在时,OCI 存储会跳过上传。
- **S3、Azure 和 OCI** 的上传先暂存到临时文件(见 `STORAGE_SPOOL_PATH`)。
- **S3** 上传使用分片上传,分片为 16 MiB,4 个分片并行。
- **Filesystem** 上传写入 `STORAGE_PATH` 里的一个 `blob-upload-*.tmp` 文件。服务端对它 fsync 后重命名到目标位置,所以 `STORAGE_PATH` 必须是同一个文件系统。服务端停止时,残留的 `.tmp` 文件可以安全删除。

## 去重与删除

相同的内容在所有仓库和格式之间只存一份。数据库行按摘要引用 blob,只有当没有任何东西引用某个 blob 时,服务端才会移除它。因为 blob 是共享的,删除一个仓库只释放没有其他仓库持有的内容所占的磁盘。

内容如何被删除:

- **回收站。** 使用默认的[回收站](trash.md)保留期时,删除一个制品只是把它的行标记为已删除。该行仍然引用它的 blob,所以在条目被清除之前(或者仓库保留期为 `0` 时)不会释放任何空间。
- **永久删除。** 服务端先删除制品的行。只有在不再有任何东西引用该 blob 时,它才移除 blob 记录,并把字节排入[延迟删除](#延迟删除-blob)。同一内容的并发上传不会丢失它的 blob,因为检查与移除在和上传所取的同一把锁下运行。这把锁是 PostgreSQL 咨询锁,由事务持有,并在操作运行期间保持空闲。该事务会为自己关掉 `idle_in_transaction_session_timeout`。如果它的会话仍然中断(故障切换、连接被杀),锁就没了,操作会以错误失败,而不是报告成功。
- **Docker。** 失去标签的 manifest 和层由[仓库垃圾回收](../formats/docker.md#垃圾回收)回收,它通过同一条路径释放 blob。
- **孤儿。** 清理工作进程还会收集超过 1 小时的未引用 blob,每批 500 个。它按 20 000 行为一个窗口扫描 blob 表,并从上一轮停止处继续,所以无法删除的 blob 永远不会让其余的挨饿。同一时间只有一个服务端副本运行它。回收站清除和仓库删除在完成后会运行同一套收集。三者各自在 blob 表里保留自己的位置,所以任何一次扫描都不会越过它还没检查的 blob。日志行里的计数是实际移除的 blob;期间又被引用上的 blob 会保留,也不计入。
- **生成的元数据。** 被取代的和成为孤儿的生成元数据 blob(Maven `maven-metadata.xml`)在被替换、或其仓库被删除或清除时释放。它们的字节走同一条延迟删除队列。

决定删除哪些制品的策略见[清理策略与配额](../repositories/cleanup-and-quotas.md)。

### 延迟删除 blob

删除一个 blob 的记录和删除它的字节是两个独立的步骤。未引用 blob 的字节会被排队,之后由 **blob 删除清扫器**移除。同一条队列也处理[在分层之间移动](storage-tiering.md#旧副本的延迟删除)的 blob 的旧副本。因此,正在运行的[备份](backup.md#无锁一致性)绝不会发现它快照里的某个 blob 不见了。

当以下条件全部成立时,清扫器才删除队列中的条目:

- 自入队起 `blobDeletion.grace` 已经过去。默认是 24 小时,`0` 表示其他条件一成立就移除它。
- 没有仍然可能列出该 blob 的快照持有有效的备份租约。崩溃的备份,其租约在 `backup.leaseTtl` 之后过期。
- 该 blob 仍然未被引用,并在按 blob 的锁之下检查:没有 blob 记录再次出现,也没有软件包、元数据或 delta 行引用它。对于某个层级的旧副本,该 blob 必须没有被放置在该后端上。

在宽限期内再次上传的 blob 会保留它的字节,该条目被丢弃。已经不存在的对象算作已删除。删除失败会让条目留在队列里,清扫器几分钟后重试。每个服务端副本都会运行清扫器,副本绝不会处理同一个条目两次。

| 环境变量 | YAML 键 | 默认值 | 含义 |
|---|---|---|---|
| `OPENARTIFACT_BLOB_DELETION_GRACE` | `blobDeletion.grace` | `24h` | 删除一个 blob 与移除它字节之间的最短时间;`0` 表示没有宽限期;不能为负 |
| `OPENARTIFACT_BLOB_DELETION_SWEEP_INTERVAL` | `blobDeletion.sweepInterval` | `1m` | 清扫器运行的频率;`0` 表示在该副本上禁用它 |
| `OPENARTIFACT_BLOB_DELETION_SWEEP_BATCH` | `blobDeletion.sweepBatch` | `200` | 每轮认领的条目数;必须为正 |

这对你意味着什么:

- 磁盘用量和存储桶大小会滞后于删除,滞后时间为宽限期。
- 仓库的[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)只统计软件包行,所以在删除时就释放。
- `openartifact_blob_deletions_pending` 导出队列长度，`openartifact_blob_deletions_pending_bytes` 导出其字节数([监控](monitoring.md#指标))。**设置 > 存储后端**和[存储 API](#管理员-api-里的主存储) 的 `pending_deletion` 字段按后端显示同样的数字，与被引用 blob 的用量分开。大小在条目入队时记录，所以在加入大小列之前已入队的条目按 0 字节计，已没有任何行引用的生成元数据 blob 也是如此。
- 没有任何行引用、也从未入队的字节(一次崩溃的上传)由孤儿收集器找到,并按同样的方式入队。

## 预签名 URL

使用对象存储后端时,OpenArtifact 可以把字节传输交给对象存储。它不再流式传输 blob,而是用 `307 Temporary Redirect` 和一个预签名 GET URL 应答,客户端直接从存储桶下载。这样大型制品不再流经服务端。该功能需显式开启,默认关闭。

预签名下载在 `s3`(包括 `garage` 和 `seaweedfs`)、`gcs`(通过其兼容 S3 的 HMAC API,走同一条代码路径)和 `azure`(只读的共享访问签名)上可用。`filesystem` 和 `oci` 没有下载预签名,所以下载仍然流式传输。[预签名上传](#预签名上传)在每个后端上都可用。

要为 S3 开启重定向下载,设置:

```sh
STORAGE_PRESIGN_DOWNLOADS=true
```

### 预签名 URL 设置

| 环境变量 | YAML 键(`storage:`) | 默认值 | 含义 |
|---|---|---|---|
| `STORAGE_PRESIGN_DOWNLOADS` | `presignDownloads` | `false` | 把 blob 下载重定向到预签名 URL |
| `STORAGE_PRESIGN_MIN_SIZE` | `presignMinSize` | `1048576`(1 MiB) | 小于该字节数的 blob 走流式传输。`0` 重定向所有内容。负值会让启动停止 |
| `STORAGE_S3_PRESIGN_TTL` | `presignTtl` | `5m` | 预签名 GET URL 的有效期,限制在 `1m`..`1h` |
| `STORAGE_PRESIGN_ENDPOINT` | `presignEndpoint` | 空 | 不含查询串和片段的绝对 `http(s)` URL,只用于签名;见[预签名端点](#预签名端点) |
| `STORAGE_PRESIGN_UPLOAD_TTL` | `presignUploadTtl` | `30m` | 预签名 PUT 上传 URL 的有效期,限制在 `1m`..`12h` |
| `STORAGE_PRESIGN_MAX_PENDING_UPLOADS` | `presignMaxPendingUploads` | `20` | 每个用户未完成(既未完成也未过期)的预签名上传上限;`0` 表示不限制。超出时返回 `429` 和 `Retry-After` |

### 按仓库覆盖

每个仓库都有一个 `presign_downloads` 字段。你可以在 `POST /api/v1/repositories` 和 `PATCH /api/v1/repository/{name}` 上设置它,`GET` 会返回它。

- `true` 始终重定向。
- `false` 始终流式传输。
- `null` 继承 `presignDownloads`。

在 PATCH 中省略该字段会保持它不变,`null` 会把它重置为继承。Web UI 在仓库的 Settings 标签页上以 “Direct downloads (presigned URLs)” 提供它,选项有服务器默认值、始终重定向和始终流式传输。`oa` CLI 没有对应的旗标。

### 重定向下载如何工作

```
client                OpenArtifact                      object store
  | GET /.../file.jar     |                                  |
  |---------------------->| authenticate + RBAC check        |
  |                       | blob >= presignMinSize?          |
  |                       | sign GET URL (presignTtl)        |
  |<-- 307 Location: URL -|                                  |
  | GET URL (no OpenArtifact credentials)                    |
  |--------------------------------------------------------->|
  |<----------------------------------------- bytes ---------|
```

- 授权始终在重定向之前进行。没有读权限的客户端绝不会收到 URL。
- 重定向响应带有 `Cache-Control: private, no-store`、`Referrer-Policy: no-referrer`,响应体为空。
- 签名 URL 要求对象存储用 `response-content-disposition`(`attachment; filename="..."`)和 `response-content-type` 应答,这样客户端拿到正确的文件名和类型。
- 服务端绝不记录该 URL,因为它的查询串是凭据。

### 什么会被重定向

一个共享的钩子覆盖所有格式的二进制下载。服务端只重定向 blob,绝不重定向元数据。

| 会被重定向 | 始终流式传输 |
|---|---|
| apk、conan、conda、ivy 和 sbt 制品;cargo crate;deb `pool/*.deb` 文件;OCI/Docker 层和 config;Go 模块 zip;Helm chart;Maven jar、pom 和其他制品;npm tarball;NuGet nupkg;PyPI 文件;raw 文件;rpm `*.rpm` 文件;RubyGems gem | `maven-metadata.xml`、校验和与 `.asc` 文件;Docker manifest;deb `Packages`、`Release`、`InRelease`;rpm `repodata`;其他任何索引或元数据响应 |

更多规则:

- `HEAD` 请求始终在本地应答。
- 组合仓库委托给提供该文件的成员。
- 代理仓库只在命中缓存且路径是 blob 时重定向,并先确认缓存的对象存在。上游宕机时提供的陈旧副本(它带有 `Warning` 头)走流式传输。
- 服务端在重定向之前递增下载计数(cargo、NuGet)。

### 服务端何时改为流式传输

只要满足以下任一条,服务端就改为流式传输 blob,下载仍然成功:

- 该功能关闭,无论是全局还是由仓库覆盖项关闭;
- 后端不支持预签名;
- blob 小于 `presignMinSize`;
- 请求不是 `GET`;
- 签名失败、仓库查询失败,或对象缺失。

### 指标

`openartifact_blob_downloads_total{mode, reason}` 统计 blob 下载。`HEAD` 和其他非 `GET` 请求不计入。见[监控](monitoring.md)。

| `mode` | `reason` | 含义 |
|---|---|---|
| `redirect` | `presigned` | 以 `307` 应答 |
| `stream` | `disabled` | 功能在全局或该仓库上关闭 |
| `stream` | `unsupported` | 后端无法预签名 |
| `stream` | `below_min_size` | blob 小于 `presignMinSize` |
| `stream` | `sign_failed` | 签名器返回错误 |
| `stream` | `repo_lookup_failed` | 读不到仓库覆盖项 |
| `stream` | `missing_object` | 找不到对象,或读不出它的大小 |

### 安全模型

- 授权检查(认证和 [RBAC](../security/rbac.md))在重定向之前执行。
- 预签名 URL 是一种持有者凭据。任何持有它的人都能在它过期前读取那一个 blob。请把 `presignTtl` 设短(默认 5 分钟),并让存储桶保持私有。预签名 URL 在私有存储桶上可用。
- 重定向响应被标记为 `no-store` 和 `no-referrer`,该 URL 绝不会写入日志。

### 预签名端点

服务端用 `endpoint` 做自己的读写。该地址可能是集群内部地址,客户端无法访问,例如 `http://otel-minio.observability.svc:9000`。这样签名 URL 会指向一个不可达的主机。把 `presignEndpoint` 设为公网地址,服务端只用它来签名:

```yaml
storage:
  type: s3
  endpoint: http://otel-minio.observability.svc:9000
  presignEndpoint: https://s3.example.com
  presignDownloads: true
```


- `presignEndpoint` 为空时,服务端用 `endpoint` 签名 URL。
- 签名覆盖 `Host` 头。公开 URL 必须以相同的 `Host` 和路径式寻址、在相同的区域、用相同的凭证到达同一个存储桶。
- 对象存储前面的反向代理不得改写 `Host`。
- 公开端点同样遵循 `forcePathStyle` 决定寻址方式。对主机名端点,AWS SDK 会回退到虚拟主机式寻址(`<bucket>.<host>`),只有 IP 地址才用路径。在 Garage、MinIO 或 SeaweedFS 上用 `https://s3.example.com` 这样的主机名时,保持 `forcePathStyle: true`(`garage` 和 `seaweedfs` 隐含开启)。否则签名后的 URL 会指向一个不存在的主机。

### 客户端兼容性

针对 Garage S3 的冒烟测试(服务端二进制,`presignEndpoint` 与 `endpoint` 的主机名不同)验证了下列客户端。`curl -L` 在 OCI 层和配置 blob、一个 Maven jar 和一个 pom,以及一个 raw 文件上都可用。从 Docker 仓库用 `podman pull` 拉取镜像时,配置和层 blob 都遵循了 `307`。

表中其余各项是根据客户端已文档化的重定向处理推断出的预期行为,尚未逐一验证。

| 客户端 | 状态 | 备注 |
|---|---|---|
| curl `-L` | 已测试 | |
| podman | 已测试 | `podman pull` 已完成,两个 blob 都来自对象存储 |
| Maven、Gradle | 预期可用 | Apache HttpClient 在 `GET` 上遵循 `307`;凭证限定在原主机上 |
| npm | 预期可用 | 跟随重定向并在跨主机时丢弃 `Authorization`;npm 依据 packument 校验完整性 |
| pip | 预期可用 | `requests` 跟随重定向并在主机变化时丢弃 `Authorization` |
| docker、containerd、skopeo | 预期可用 | 仓库规范允许 blob 重定向,distribution 的 S3 `redirect` 特性也是同样做法;仓库凭证不会转发到另一台主机 |
| Helm | 预期可用 | Go 的 `net/http` 在跨域重定向时剥离 `Authorization` |
| apt | 预期可用 | 除非 `Acquire::http::AllowRedirect=false`,否则跟随重定向;https 端点需要 `apt-transport-https`,并且 apt 可能拒绝从 https 到 http 的重定向 |
| dnf、yum | 预期可用 | librepo/libcurl 跟随重定向 |
| cargo、conan、conda、gem、`go`(GOPROXY)、NuGet | 预期可用 | 跟随重定向的标准 HTTP 栈 |
| ivy、sbt | 注意事项 | Java 的 `HttpURLConnection` 处理程序不跨协议跟随重定向,所以只有协议不变时重定向才有效 |

对 ivy 和 sbt,除非对象存储与 OpenArtifact 使用相同的协议,否则在这些仓库上把 `presign_downloads` 设为 `false`。

### 网络与 CORS 要求

- 客户端必须直接访问预签名端点主机,而不只是 OpenArtifact 服务端。
- OpenArtifact 通过 https 提供服务时,端点也要用 TLS。客户端和浏览器可能拦截从 https 到 http 的降级,浏览器还会拦截混合内容。
- 只有浏览器从 Web UI 用 XHR 或 `fetch` 获取制品时才需要存储桶 CORS。CLI 和包管理器客户端不需要。

下面这条 S3 JSON CORS 规则放行 UI 来源:

```json
[
  {
    "AllowedOrigins": ["https://artifacts.example.com"],
    "AllowedMethods": ["GET", "HEAD"],
    "AllowedHeaders": ["*"],
    "ExposeHeaders": ["ETag", "Content-Length", "Content-Disposition"],
    "MaxAgeSeconds": 3000
  }
]
```

只有基于浏览器的上传才需要把 `"PUT"` 加入 `AllowedMethods`。CLI 不需要。

## 预签名上传

托管 Raw 仓库接受绕过服务端 API 路径的上传。客户端把字节直接上传到后端。服务端随后把对象读回来(内部流量)做校验,并记录它。其他格式不支持。

最大 5 GiB 的文件用一次 `PUT`。更大的文件,最大 5 TiB,用[分片上传](#分片上传)。下表中的每个后端都支持两者。如果配置的存储无法暂存上传(例如主层级不在其中的分层存储),调用会返回 `501` 和代码 `presign_unsupported`,且不记录任何内容;改用普通 `PUT` 上传。

| 后端 | 上传 URL | 备注 |
|---|---|---|
| `s3`、`garage`、`seaweedfs` | 预签名 `PUT`(SigV4) | 通过 S3 `UploadPart` 分片;大于 5 MiB 的对象在存储桶内用分片复制(`UploadPartCopy`)晋级,更小的对象由服务端读取并写入 |
| `gcs` | 通过 S3 兼容 API 的预签名 `PUT` | 与 S3 相同的代码路径;这里的分片无法针对真实服务验证 |
| `azure` | 服务 SAS `PUT`(块 blob) | Azure 把单次 `PUT` 限制为 5000 MiB,所以更大的文件必须用分片(暂存块,在 `complete` 时提交)。`azureEndpoint` 指向 Azurite 或主权云 |
| `filesystem` | 由 OpenArtifact 自身提供的短时 HMAC 签名 URL | 该 URL 使用请求来源,所以客户端必须在它调用的地址上访问 OpenArtifact(显式的 `BASE_URL` 会覆盖它);暂存在 `<path>/staging` 下 |
| `oci`(仓库) | 同样的 HMAC 签名 URL | 暂存目录在 `stagingPath`(`STORAGE_STAGING_PATH`,必填:转发上传时缺少它会启动失败);校验后的 blob 随后被推送到仓库 |

OCI 仓库没有预认证的上传 URL。要用预签名 URL 搭配 Oracle Cloud Object Storage,就通过它的 S3 兼容端点把它配置为 `type: s3`。

### 用预签名 URL 上传文件

用 CLI 时,下面三步就是一条命令:

```sh
oa artifact upload --presigned [--path P] [--content-type T] <repo> <file>
```

用 API 时,步骤如下:

1. `POST /api/v1/repositories/{name}/uploads`,请求体为 `{"path": "...", "size": N, "sha256": "...", "content_type": "..."}`(`content_type` 可选)。你需要仓库上和路径上的写权限。它返回 `201`:

   ```json
   {"id": "...", "upload_url": "https://...", "method": "PUT", "headers": {"Content-Length": "..."}, "expires_at": "..."}
   ```

2. 用返回的 `headers` 把字节 `PUT` 到 `upload_url`,不带 OpenArtifact 的 `Authorization` 头。该 URL 的有效期为 `presignUploadTtl`。
3. `POST /api/v1/repositories/{name}/uploads/{id}/complete`。它返回 `201 {"id", "path", "sha256", "size"}`。

```sh
FILE=app.tar.gz
SHA=$(sha256sum "$FILE" | cut -d' ' -f1)
SIZE=$(stat -c %s "$FILE")

# 1. ask for an upload URL
curl -sS -X POST https://artifacts.example.com/api/v1/repositories/files/uploads \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d "{\"path\":\"$FILE\",\"size\":$SIZE,\"sha256\":\"$SHA\"}" > upload.json

# 2. PUT the bytes to the object store (no OpenArtifact credentials)
curl -sS -X PUT "$(jq -r .upload_url upload.json)" -H "Content-Length: $SIZE" --data-binary @"$FILE"

# 3. complete
curl -sS -X POST "https://artifacts.example.com/api/v1/repositories/files/uploads/$(jq -r .id upload.json)/complete" \
  -H "Authorization: Bearer $OA_TOKEN"
```

把返回的 `headers` 对象里的其他键作为 `-H` 选项加到第 2 步。

第 1 步的规则:

- 单次 `PUT` 的 `size` 最多 5 GiB。超过时,设置 `multipart`(见[分片上传](#分片上传))。
- `Content-Length` 会被签名进 URL,所以后端会拒绝任何其他大小。
- 响应带有 `Cache-Control: no-store`,因为 `upload_url` 是一种 bearer 凭证。
- 每个用户最多可以有 `presignMaxPendingUploads` 个未完成上传(默认 20,`0` 表示不限制)。未完成上传指尚未完成且未过期的上传。超过该限制时,调用返回 `429` 并带 `Retry-After` 头。

### `complete` 做什么

1. 检查暂存对象的大小。
2. 用声明的 sha256 重新哈希暂存对象(服务端与后端之间的内部流量)。
3. 在服务端把对象复制到它按内容寻址的键。
4. 完全像 raw `PUT` 一样记录制品:路径被覆盖,`artifact.uploaded` Webhook 触发,被替换的 blob 会被清理。
5. 删除暂存对象。

细节:

- 只有创建该上传的用户或管理员才能完成它(否则返回 `403`)。
- 校验和提交与 HTTP 请求分离运行,所以客户端断开或超时不会中止它们。它们的超时是 30 分钟加上每 20 MiB 声明大小一秒,最多 6 小时。
- `complete` 是幂等的。校验运行期间,另一个 `complete` 返回 `409`,代码为 `upload_in_progress`,并带 `Retry-After` 头。成功之后,重试返回 `200` 和相同的响应体(首次成功是 `201`)。
- 上传行会保留并标记为已完成,直到清理工作进程在 `expires_at` 之后移除它。
- `presignUploadTtl` 过期后,上传仍可在 1 小时宽限期内完成。
- 如果第二次 `PUT` 在校验期间或之后覆盖暂存对象,服务端会通过读取和复制上的 ETag 前置条件检测到。`complete` 返回 `409` `upload_changed`,删除暂存对象且不记录任何内容。
- 使用[存储分层](storage-tiering.md#与迁移竞争的写入)时,完成一个已放置在冷层级上的 blob 的上传,不会把它复制回主存储。

`complete` 的错误:

| 状态 | 原因 |
|---|---|
| `400` | 仓库不是 raw 托管仓库,或输入有误 |
| `403` | 调用者既不是上传的创建者也不是管理员 |
| `404` | 未知上传 |
| `409` | 见下面的代码 |
| `410` | 上传已过期 |
| `422` | 大小或 sha256 不匹配;服务端丢弃暂存对象和该上传,且不记录任何内容 |
| `501` | 后端无法完成 |

`409` 代码:

- `upload_missing`:尚未向暂存键上传任何内容。
- `upload_incomplete`:分片上传的某个分片缺失或大小不对。消息里会指出是哪些分片。上传它们并再次调用 `complete`。
- `upload_in_progress`:已有校验在运行。按 `Retry-After` 之后再重试。
- `upload_changed`:”暂存对象在校验期间发生变化”。

### filesystem 和 OCI 上传如何签名

对 filesystem 和 OCI 后端,URL 是 `<origin>/upload-relay/<id>/<part>?exp=<unix>&sig=<hex>`。

- `<origin>` 是创建该上传的请求的来源(协议和主机)。服务端只信任来自 `OPENARTIFACT_TRUSTED_PROXIES` 的 `X-Forwarded-*` 头。如果设置了 `BASE_URL`,它总是优先。
- HMAC-SHA256 签名覆盖上传 id、分片号、大小和到期时间。一个与暂存数据放在一起的随机密钥(`<staging>/.signing-key`)对它签名。共享卷上的多个服务端副本共用该密钥。
- 该路由不需要 `Authorization` 头。签名就是凭证,和预签名的存储桶 URL 完全一样。
- 新的 `PUT` 会替换已上传的分片。已定型的对象绝不会被覆盖。
- 一旦 `complete` 开始,或最后一个分片到达,上传就被封存。此后中继 `PUT` 返回 `409`,`complete` 会等待仍在写入的 `PUT`,发布的对象之后永不改变。因此被哈希的字节就是被晋级的字节。
- 在 filesystem 后端上,暂存目录必须属于一台服务端,或者属于那些共享该卷且文件锁可用的副本。

### 分片上传

对超过 5 GiB 的文件,或你选定的任何文件,最大 5 TiB,使用分片。分片大小是 5 MiB 到 4000 MiB,最多 10000 个分片。省略 `part_size` 时,服务端会在至少 64 MiB 中挑一个能让数量保持在限制内的值。服务端把分片大小随上传一起存储,所以计划不会在多次调用之间改变。

用 CLI 时,`oa artifact upload --presigned` 在超过 5 GiB 时自动切换到分片。`--multipart` 强制使用,`--part-size` 设置分片大小,`--parallel` 设置同时在传的分片数。每个分片都会带退避重试,当某个分片彻底失败时 CLI 会中止上传。见 [CLI 参考](../integrations/cli.md)。

用 API 时:

1. `POST /api/v1/repositories/{name}/uploads`,在请求体里加上 `"multipart": true`(可选再加 `"part_size": N`)。它返回 `201 {"id", "multipart": true, "part_size", "part_count", "expires_at"}`,不带 `upload_url`。超过 5 GiB 且未设 `multipart` 时返回 `400 invalid_size`。空文件不能分片。
2. `POST /api/v1/repositories/{name}/uploads/{id}/parts`,请求体为 `{"part_numbers": [1, 2, 3]}`(`part_count` 内的 1 到 100 个不重复的数字)。它返回 `200 {"parts": [{"part_number", "upload_url", "method": "PUT", "headers", "size"}], "expires_at"}`。除最后一个外,每个分片都正好是 `part_size` 字节,大小会被签名进 URL。要更多分片或重新签名某个分片就重复调用。每次调用都会把上传的截止时间延长为一个完整的 URL 生命周期加上宽限期,所以有进展的上传无论花多久都不会过期。
3. 按任意顺序并行 `PUT` 每个分片。失败的分片用一次新的 `PUT` 重试。你不需要记录返回的 `ETag`,因为 `complete` 会列出后端持有的分片。
4. 像单次 `PUT` 那样 `POST .../complete`。服务端先把各分片组装成暂存对象,若缺失某个分片就返回 `409 upload_incomplete`。然后运行相同的大小检查、sha256 重新哈希和晋级。服务端始终对组装后的字节计算 sha256,所以每个 blob 仍然正好持有与其哈希一致的字节。
5. `POST .../uploads/{id}/abort`(创建者或管理员,`204`)丢弃一个你不再完成的分片上传:未完成的分片、暂存对象和数据库行。用它,而不是等过期清扫器处理。

```sh
# 1. plan (SIZE above 5 GiB)
curl -sS -X POST https://artifacts.example.com/api/v1/repositories/files/uploads \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d "{\"path\":\"$FILE\",\"size\":$SIZE,\"sha256\":\"$SHA\",\"multipart\":true}" > upload.json
ID=$(jq -r .id upload.json); PS=$(jq -r .part_size upload.json); N=$(jq -r .part_count upload.json)

# 2-3. sign and upload part 1 (repeat for 2..N)
curl -sS -X POST "https://artifacts.example.com/api/v1/repositories/files/uploads/$ID/parts" \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d '{"part_numbers":[1]}' > part1.json
dd if="$FILE" bs="$PS" skip=0 count=1 iflag=fullblock status=none |
  curl -sS -X PUT "$(jq -r '.parts[0].upload_url' part1.json)" \
    -H "Content-Length: $(jq -r '.parts[0].size' part1.json)" --data-binary @-

# 4. complete
curl -sS -X POST "https://artifacts.example.com/api/v1/repositories/files/uploads/$ID/complete" \
  -H "Authorization: Bearer $OA_TOKEN"
```

服务端晋级大对象时要留意的对象存储限制:

- **S3 和 Garage** 把复制源限制在 5 GiB。服务端用 `UploadPartCopy` 分段复制更大的对象。
- **GCS** 没有 `UploadPartCopy`,而普通复制是一次同步请求,其耗时随对象增大。服务端改为组合暂存对象(一次单组件的 XML API `compose`,固定到校验过的 generation)。没有字节被重写,耗时也不依赖大小。

### 暂存与清理

上传落在存储桶里 `staging/<uuid>` 这个键前缀下(filesystem 上是 `<path>/staging`,OCI 上是暂存目录)。后端还会跟踪未完成的分片上传。在 S3 上,被遗弃的 `CreateMultipartUpload` 会话会为它们的分片计费。在 Azure 上,未提交的块会在一周后自行过期。

清理工作进程每 5 分钟运行一次。它会:

- 删除从未完成的上传(数据库行和暂存对象),时间点为过期加上宽限期之后;
- 在 `expires_at` 之后移除已完成上传的行;
- 清扫 `staging/` 前缀:比 `presignUploadTtl` 加上 1 小时宽限期更旧、且没有上传行的对象会被删除,例如清理后重新 `PUT`、发生不匹配、或仓库删除级联之后。

清扫和 abort 端点也会中止后端进行中的分片上传。作为纵深防御,再加一条存储桶生命周期规则,在 1 到 2 天后让 `staging/` 前缀过期,并为整个存储桶加一条 `AbortIncompleteMultipartUpload` 规则(`DaysAfterInitiation: 2`)。第二条规则也会清除服务端在晋级途中停止时留下的未完成分片复制。

### 配额、许可证与机密扫描

raw `PUT` 不会以内联方式运行许可证策略或机密扫描,因为它们是按需的扫描端点。预签名 raw 上传的行为相同。

两条路径都会强制[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容):

- raw `PUT` 在存储前预留配额。
- 预签名上传无法在字节落到存储桶之前检查。在那之前只有声明的 `size` 会被约束。服务端在 `complete` 时按校验过的大小预留配额。
- 超配额的完成返回 `507`,不记录任何内容,并让上传保持待处理。空间空出后再次完成它。否则它会像任何待处理上传一样过期。

### 为什么 OCI blob 上传不预签名

Docker 和 OCI 的推送留在仓库上。在 distribution 流程中(`POST /v2/<name>/blobs/uploads/`、`PATCH` 分块、`PUT ?digest=`),仓库持有上传会话并自行校验或计算摘要。

docker、containerd 和 skopeo 这类客户端把 `PATCH` 和 `PUT` 发到仓库返回的 `Location`,并带上仓库凭证。它们无法被指向对象存储的预签名 URL,原因有三:

- 任意分块的 `PATCH` 在对象存储里没有对应物。
- 最后的 `PUT` 必须携带仓库校验的摘要。
- 跨仓库挂载需要仓库状态。

blob 下载(拉取)会被重定向,和 distribution 的 S3 `redirect` 选项一样。

## 存储的密钥

服务端用 AES-256-GCM 加密保存在数据库里的凭据。密钥只来自环境变量 `OPENARTIFACT_SECRET_KEY`，不来自 YAML。它必须至少 16 字节。存储后的值形如 `enc:v2:<base64 nonce+ciphertext>`。

AES-256 密钥由 `OPENARTIFACT_SECRET_KEY` 经 HKDF-SHA256 派生（固定的 salt 与 context 字符串，所以同一个 `OPENARTIFACT_SECRET_KEY` 在每个副本上派生出同一把密钥）。HKDF 不会拖慢猜测，所以请用高熵的值，比如下面这条 `openssl` 命令生成的值，不要用人选的密码短语。更早版本写入的值带 `enc:v1:` 前缀（密钥 = 所设密钥值的普通 SHA-256）。它们无需迁移仍可读取，服务端会在每条记录下次保存时把它们改写成 `enc:v2:`。

**回滚：** 早于 `enc:v2:` 的版本无法读取 `enc:v2:` 的值。升级之后回滚到这样的版本，会让升级以来写入或重新保存过的每个密钥都无法读取，直到你重新输入它。升级前先做数据库备份，若可能会回滚就保留它。

生成一个密钥，并在每个副本上设置同一个值：

```sh
OPENARTIFACT_SECRET_KEY="$(openssl rand -base64 32)"
```

加密的字段：

| 字段 | 位置 |
|---|---|
| Webhook 签名密钥 | [Webhook](webhooks.md) |
| 代理仓库的上游密码 | [托管、代理、组合](../repositories/hosted-proxy-group.md) |
| 单点登录(SSO)客户端密钥 | [认证](../security/authentication.md) |
| AI 提供商的 API 密钥 | [AI 分析](../integrations/ai-analysis.md) |
| 在 **设置 > 存储后端**下创建的存储后端凭据 | 见[存储后端记录](#存储后端记录) |

规则：

- 没有该密钥时，服务端仍会启动，但把这些值以明文存储，并记录一条警告（`OPENARTIFACT_SECRET_KEY not set ...`）。密钥短于 16 字节会中止启动。
- API 会拒绝本身以 `enc:v1:` 或 `enc:v2:` 开头的凭据（`400 validation_failed`）。提交的值一律是明文，并且总会被加密保存，所以创建或更新无法回放已存储的密文把它读回来。
- 不带 `enc:v1:` 或 `enc:v2:` 前缀的值按明文读取。因此之后启用密钥时旧行仍然可用，服务端会在它们再次保存时重新加密这些值。
- 更改或丢失密钥会让已有的密文无法读取。请恢复原来的密钥，或重新输入这些密钥。

### 存储后端记录

具名的后端定义通过管理员 API（仅管理员）和 **设置 > 存储后端**（`/settings/backends`）维护：

- `GET /api/v1/admin/storage` 和 `POST /api/v1/admin/storage`
- `GET`、`PATCH` 和 `DELETE /api/v1/admin/storage/{name}`
- `POST /api/v1/admin/storage/{name}/test`

行为：

- `config` 里的凭据键（`access_key`、`secret_key`、`password`、`account_key`、`hmac_key`、`hmac_secret` 等）静态加密，永不返回。API 改为返回 `has_<key>` 标志；某次更新省略该键时，保留已存的值。
- `test` 对每种类型（`filesystem`、`s3`、`garage`、`seaweedfs`、`gcs`、`azure` 和 `oci`）检查连通性。对象存储用已存凭据做存储桶或容器检查。`test` 把状态记为 `healthy` 或 `unreachable`。
- 这些记录不参与流量路由。服务端读写 blob 始终走由 `STORAGE_*` 配置的那一个后端，外加把记录映射到放置目标的[分层](storage-tiering.md)。
- 记录没有"默认"标志。默认存储就是本页配置的那一个。

服务端对这些记录的端点做两次检查：

- 保存和测试调用会拒绝解析到环回、私有、链路本地或云元数据地址的端点。`OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` 放行私有地址，用于私有网络里的 MinIO 或 Garage。元数据地址仍然拦截。
- 之后存储客户端的每次连接都经过同一道防护，因此稍后解析结果发生变化的主机名（DNS 重绑定）也会被拒绝。

这覆盖 S3 系列、GCS、Azure（`endpoint`）和 OCI 后端。已配置的 `HTTP_PROXY` 或 `HTTPS_PROXY` 依然生效，并被当作出口策略。主存储（配置文件里的 `STORAGE_*`）由运维人员写入，不受限制地发起连接。

Azure 的 `account` 必须是真实的存储账号名（3-24 个小写字母和数字），因为它会成为 `https://<account>.blob.core.windows.net` 里的主机。配置有误时，GCS 和 Azure 的测试结果只给固定消息，原因只记入日志。

### 管理员 API 里的主存储

用 `STORAGE_*` 配置的存储不是一条记录，但 API 会显示它。`GET /api/v1/admin/storage` 把它作为 `primary` 对象返回，与 `items` 并列，它不属于 `items`，也不计入 `total`。`GET /api/v1/admin/storage/primary` 返回同一个对象：

```json
{
  "name": "primary", "kind": "s3", "source": "config",
  "location": {"endpoint": "https://s3.example.com", "bucket": "artifacts", "region": "eu-west-1"},
  "status": "healthy", "status_message": null, "last_checked_at": "2026-10-27T09:00:00Z",
  "usage": {"blob_count": 1204, "size_bytes": 3407872},
  "pending_deletion": {"blob_count": 12, "size_bytes": 52428800}
}
```

- `location` 是 blob 所在的位置：`path`，或 `endpoint`、`bucket` 和 `region`，或 `account` 和 `container`，或 `repository`，取决于类型。它绝不保存凭据。访问密钥和秘密密钥、HMAC 与账号密钥以及 OCI 密码都不在其中，端点 URL 也会丢掉它的用户信息、查询串和片段。
- `status` 是对服务每个请求的那个存储所做的实时健康检查：对 `filesystem` 写探测目录，对对象存储做存储桶或容器检查，对 `oci` 做 `GET /v2/`。取值是 `healthy`、`unreachable`（附固定的 `status_message`；原始错误只记入日志）或 `unknown`。读取会复用最近 10 秒内的那次探测结果。
- `usage` 统计放在主存储上的 blob，也就是没有被迁移到[分层](storage-tiering.md)的那些。
- `pending_deletion` 是[延迟删除队列](#延迟删除-blob)中属于主存储的部分：仍在等待的已删除 blob 数及其字节数。它与 `usage` 分开，`usage` 只统计数据库仍引用的 blob。队列不记录被删除的 blob 在哪个层级，所以“删除该 blob 的所有副本”的条目计在这里。`items` 里的每条记录（`GET /api/v1/admin/storage` 和 `/{name}`）也带同样的对象，其内容是该层级后端上排队等待删除的已退役副本。
- `POST /api/v1/admin/storage/primary/test` 立即探测，刷新状态，返回结果与记录的测试相同：`{"ok": true}`，或 `{"ok": false, "error": "connection_failed", "message": ...}`。
- 主存储是只读的。对 `/api/v1/admin/storage/primary` 的 `PATCH` 和 `DELETE` 返回 `405 read_only`。请改 `STORAGE_*` 并重启。
- `primary` 和 `replication` 是保留名，因为它们是 `/api/v1/admin/storage` 下的静态路径，优先于 `/{name}`。不能创建或重命名记录为这两个名字。

**设置 > 存储后端**把主存储列在第一位，并带一个 *配置*徽标。后端有待删除内容时，会在其已存储大小下方显示“待删除”的数量和字节数。

## 健康

`/health` 报告已配置存储的真实状态。`GET /api/v1/system/info` 的 `status` 和 `GET /api/v1/admin/system/info` 的 `storage_status` 也一样。检查内容取决于后端：

- 对 `s3`、`garage`、`seaweedfs` 和 `gcs` 做存储桶检查；
- 对 `azure` 做容器检查；
- 对 `oci` 做 `GET /v2/`；
- 对 `filesystem` 写探测 blob 目录。

探测结果缓存 10 秒，限时 3 秒。存储故障时响应里只显示 `"status":"error"`，没有任何细节，原因在服务端日志里。`/ready` 在每次调用时只探测 S3 系列存储。见[监控](monitoring.md)。

## 在后端之间迁移数据

没有内置的迁移命令。你有两种选择：

- **恢复完整备份。** 在任意后端上做的 `full` 备份都能恢复到配置了另一种后端的服务端。服务端把 blob 写入恢复时配置的那个后端。见[备份和恢复](backup.md#恢复)。
- **先复制，再切换。** [复制](replication.md)把 blob 复制到任意类型的副本后端。然后你可以[让副本成为新的主存储](replication.md#把副本变成新的主存储)。
