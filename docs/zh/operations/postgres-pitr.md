<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 7f9c36036136f7425335be9cd48bee7733a5ffeaef9677ae9fd2ee5aa52bc446 -->

# PostgreSQL 时间点恢复

> 简体中文 · [English](../../operations/postgres-pitr.md)

OpenArtifact 把每一条记录(仓库、软件包、用户、令牌、权限、设置)都保存在 PostgreSQL 里,字节则保存在 [blob 存储](storage.md)。数据库是每字节价值最高的部分,也是唯一原地变化的部分,所以要持续保护:归档它的预写式日志(WAL)、做基础备份,就能把它恢复到归档范围内的任意时刻,例如某人删除某个项目之前的那一分钟。

本页为 Kubernetes 上由 [CloudNativePG](https://cloudnative-pg.io)(CNPG) 托管的数据库配置这套方案,官方 Helm chart 可以通过 `cnpg.enabled=true` 提供这样的数据库,同时说明其他 PostgreSQL 该怎么做。整套流程是[灾难恢复运行手册](disaster-recovery.md)的一部分。

时间点恢复(PITR)覆盖与不覆盖的内容:

| 覆盖 | 不覆盖 |
|---|---|
| 所有表,精确到秒:[回收站](trash.md)内容、用户、令牌、权限目标、Webhook、SSO 提供方、仓库设置 | blob 存储。恢复目标之后被删除的字节(回收站清理、清理策略、孤儿扫描)仍是删除状态,恢复后指向它们的记录会返回 `404`。参见[一次恢复会留下什么](#一次恢复会留下什么) |
| 用户、会话和 API 令牌,[从存储重建](rebuild-from-storage.md)无法恢复这些 | `OPENARTIFACT_SECRET_KEY`,它加密保存的凭据,并且存在于 Kubernetes Secret 中,而不是数据库里 |

## 版本

下面的清单已对照 CloudNativePG 1.30.1 与 Barman Cloud plugin 0.15.1 的自定义资源定义做过校验(见[本页的测试方式](#本页的测试方式))。CloudNativePG 在 1.26 中弃用了内置的对象存储备份(`barmanObjectStore`),改用 [Barman Cloud plugin](https://cloudnative-pg.io/plugin-barman-cloud/),所以本页全部使用该插件。它需要在集群里安装 operator、[cert-manager](https://cert-manager.io) 和该插件;请按其[安装指南](https://cloudnative-pg.io/plugin-barman-cloud/docs/installation/)操作。

## 备份存到哪里

使用一个不存放 blob 的对象存储,最好在另一个账号、区域或提供方:归档的意义就在于其他一切都丢失时它仍然存在。先创建凭据,再创建 `ObjectStore`:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: openartifact-db-backup-s3
  namespace: openartifact
type: Opaque
stringData:
  ACCESS_KEY_ID: <ACCESS_KEY_ID>
  ACCESS_SECRET_KEY: <SECRET_ACCESS_KEY>
---
apiVersion: barmancloud.cnpg.io/v1
kind: ObjectStore
metadata:
  name: openartifact-db
  namespace: openartifact
spec:
  # Base backups and WAL older than this are deleted by the plugin.
  retentionPolicy: "30d"
  configuration:
    destinationPath: s3://openartifact-db-backups/
    # endpointURL: https://s3.example.com   # S3-compatible stores (Garage, SeaweedFS, MinIO...)
    s3Credentials:
      accessKeyId:
        name: openartifact-db-backup-s3
        key: ACCESS_KEY_ID
      secretAccessKey:
        name: openartifact-db-backup-s3
        key: ACCESS_SECRET_KEY
    wal:
      compression: gzip
      maxParallel: 4
    data:
      compression: gzip
```

`retentionPolicy` 是恢复窗口:你可以恢复到从最早保留的基础备份到最新归档 WAL 之间的任意时刻。Azure 和 GCS 存储使用各自的凭据块,见插件的[对象存储提供方](https://cloudnative-pg.io/plugin-barman-cloud/docs/object_stores/)。把 `spec.configuration.serverName` 留空:归档名在集群上设置(见下文)。

## 归档 WAL 并做基础备份

### 使用 Helm chart

chart 会渲染 CNPG 的 `Cluster`,并把 `cnpg.extraSpec` 合并进它的 `spec`,所以配置 WAL 归档器只是改一下 values:

```yaml
cnpg:
  enabled: true
  instances: 3
  extraSpec:
    plugins:
      - name: barman-cloud.cloudnative-pg.io
        isWALArchiver: true
        parameters:
          barmanObjectName: openartifact-db
```

release 名为 `openartifact` 时,集群名为 `openartifact-db`(`<release>-db`,截断到 50 个字符),其读写服务为 `openartifact-db-rw`,应用凭据在 Secret `openartifact-db-app` 中。下文使用的名字由此而来;如果你的 release 不同,请替换。

chart 没有针对 `ObjectStore`、其凭据或 `ScheduledBackup` 的模板:请自己在 release 旁边应用它们:

```yaml
apiVersion: postgresql.cnpg.io/v1
kind: ScheduledBackup
metadata:
  name: openartifact-db-daily
  namespace: openartifact
spec:
  # Six fields, the first is seconds: every day at 03:00:00.
  schedule: "0 0 3 * * *"
  immediate: true
  backupOwnerReference: self
  method: plugin
  pluginConfiguration:
    name: barman-cloud.cloudnative-pg.io
  cluster:
    name: openartifact-db
```

基础备份是热备份且为全量(在对象存储上没有增量副本);通常每天一次到每周一次,这个间隔决定了[恢复时间](#rpo-与-rto)的上限。按需备份:

```sh
kubectl cnpg backup openartifact-db -n openartifact \
  --method=plugin --plugin-name=barman-cloud.cloudnative-pg.io
```

### 检查是否生效

配置完成后做一次,并把同样的检查放进监控:

```sh
# WAL is being archived, and the last backup worked
kubectl -n openartifact get cluster openartifact-db \
  -o jsonpath='{range .status.conditions[?(@.type=="ContinuousArchiving")]}{.type}={.status} ({.reason}){"\n"}{end}{range .status.conditions[?(@.type=="LastBackupSucceeded")]}{.type}={.status}{"\n"}{end}'

# the window you can recover to: first point, and newest base backup
kubectl -n openartifact get cluster openartifact-db \
  -o jsonpath='first recoverability point: {.status.firstRecoverabilityPoint}{"\n"}last successful backup: {.status.lastSuccessfulBackup}{"\n"}'

kubectl -n openartifact get backup
kubectl cnpg status openartifact-db -n openartifact
```

`ContinuousArchiving=True` 且 `firstRecoverabilityPoint` 不为空,是归档正常的标志。`firstRecoverabilityPoint` 为空说明还没有基础备份:只有 WAL 无法恢复任何东西。

## 恢复

CNPG 中的恢复从来不是原地恢复:它会从归档创建一个新集群。对应用所用的那个集群来说,这意味着:停止向旧集群写入、删除它,再创建一个同名集群并从归档引导,这样 chart 的 Deployment 所用的服务和 Secret 名字仍然有效。

1. **选择目标时间。** 一个 UTC 的 RFC 3339 时间(`2026-10-21T09:00:00Z`),严格早于事故,且不早于 `firstRecoverabilityPoint`。恢复会在目标时间之后提交的第一个事务之前停下,如果归档里没有这样的事务则失败,所以目标时间必须早于最新的已归档 WAL;省略 `recoveryTarget` 则重放到最后一个已归档 WAL 为止。其他目标形式有 `targetLSN`、`targetXID`(配合 `backupID`)、`targetName` 和 `targetImmediate`。
2. **停止应用,** 这样就没有东西会写入你即将替换的数据库:

   ```sh
   kubectl -n openartifact scale deployment/openartifact --replicas=0
   ```

3. **删除受损的集群。** 这会删除它的卷;对象存储中的归档不受影响。

   ```sh
   kubectl -n openartifact delete cluster openartifact-db
   ```

4. **创建恢复后的集群。** 有两种方式,结果相同:

   - [使用 chart](#用-helm-chart-恢复)(Helm 3,或带 `--server-side=false` 的 Helm 4)。
   - [使用独立的 Cluster](#用独立-cluster-恢复),任何 Helm 版本都可用。

5. **等待** 恢复任务完成、集群变为健康,然后启动应用:

   ```sh
   kubectl -n openartifact get cluster openartifact-db -w      # "Cluster in healthy state"
   kubectl -n openartifact rollout restart deployment/openartifact
   kubectl -n openartifact scale deployment/openartifact --replicas=<N>
   ```

   operator 会为恢复后的集群创建一个新的 `openartifact-db-app` Secret,所以要重启 Pod,而不是等它们自己发现。
6. **验证**,使用[下面的检查](#验证恢复后的实例)。
7. **立刻做一次基础备份**(命令见上):恢复后的集群会用新的 `serverName` 归档,而它还没有基础备份。

恢复后的集群不得写入它恢复时所用的归档路径:operator 会拒绝启动它(`WAL archive check failed ... Expected empty archive`),绕过这项检查可能毁掉归档。因此恢复后的集群的 `plugins` 块里写的是一个**新的** `serverName`(`openartifact-db-r1`),而 `externalClusters` 指向旧的(`openartifact-db`)。每次恢复都用一个新的后缀(`-r2` 等),并把最新那个作为下一次恢复的源。

### 用 Helm chart 恢复

`cnpg.extraSpec` 会合并到渲染出的 spec 之上,而后者包含 `bootstrap.initdb`。一个集群只能有一种引导方式,所以要去掉 chart 的 `initdb`:把它设为 `null`。

```yaml
# values-restore.yaml
cnpg:
  enabled: true
  instances: 3
  extraSpec:
    bootstrap:
      initdb: null            # drop the chart's initdb, recovery replaces it
      recovery:
        source: origin
        database: openartifact
        owner: openartifact
        recoveryTarget:
          targetTime: "2026-10-21T09:00:00Z"   # omit recoveryTarget to replay to the end of the archive
    externalClusters:
      - name: origin
        plugin:
          name: barman-cloud.cloudnative-pg.io
          parameters:
            barmanObjectName: openartifact-db
            serverName: openartifact-db        # the cluster that wrote the archive
    plugins:
      - name: barman-cloud.cloudnative-pg.io
        isWALArchiver: true
        parameters:
          barmanObjectName: openartifact-db
          serverName: openartifact-db-r1       # new name: the restored cluster must not write into the old archive
```

```sh
helm upgrade openartifact <chart> -n openartifact -f values.yaml -f values-restore.yaml --server-side=false
```

`database` 和 `owner` 必须是 chart 所用的值(`cnpg.database`、`cnpg.owner`,默认都是 `openartifact`);它们保持 Deployment 连接时使用的库名和用户。

`initdb: null` 在 Helm 3 下可用;在 Helm 4 下只在客户端应用(`--server-side=false`)时可用。Helm 4 默认在服务端应用,API 服务器会以 `spec.bootstrap.initdb ... must be of type object: "null"` 拒绝该清单。如果无法传这个旗标,就用下面的独立集群。chart 应该增加一个设置来省略 `initdb`(见 [chart 的缺口](#chart-的缺口))。

恢复成功后,把 `plugins` 块(带新的 `serverName`)留在你日常的 values 里,不再传 `values-restore.yaml`:operator 只在创建集群时读取 `bootstrap`。

### 用独立 Cluster 恢复

把 release 切换为外部托管的数据库,然后自己应用恢复用的 `Cluster`。Deployment 会继续连接同一个服务和 Secret。

```yaml
# values.yaml (changed once)
cnpg:
  enabled: false           # the Cluster is managed outside the chart
database:
  sslMode: require
  external:
    host: openartifact-db-rw
    name: openartifact
    user: openartifact
    existingSecret: openartifact-db-app
    existingSecretPasswordKey: password
```

```yaml
# cluster-restore.yaml
apiVersion: postgresql.cnpg.io/v1
kind: Cluster
metadata:
  name: openartifact-db
  namespace: openartifact
spec:
  instances: 3
  storage:
    size: 8Gi
  bootstrap:
    recovery:
      source: origin
      database: openartifact
      owner: openartifact
      recoveryTarget:
        targetTime: "2026-10-21T09:00:00Z"
  externalClusters:
    - name: origin
      plugin:
        name: barman-cloud.cloudnative-pg.io
        parameters:
          barmanObjectName: openartifact-db
          serverName: openartifact-db
  plugins:
    - name: barman-cloud.cloudnative-pg.io
      isWALArchiver: true
      parameters:
        barmanObjectName: openartifact-db
        serverName: openartifact-db-r1
```

```sh
helm upgrade openartifact <chart> -n openartifact -f values.yaml     # removes the chart-managed Cluster, if any is left
kubectl -n openartifact apply -f cluster-restore.yaml
```

从此这个 `Cluster` 归你管理:大小、实例数、资源和参数都在你的清单里,而不在 chart values 里。

### 验证恢复后的实例

```sh
# the database came out of recovery and is at the time you asked for
kubectl -n openartifact exec openartifact-db-1 -c postgres -- \
  psql -U postgres -d openartifact -Atc "select pg_is_in_recovery(), now()"
kubectl -n openartifact logs openartifact-db-1 -c postgres | grep -E "recovery stopping|redo done"

# the application sees it
curl -fsS HOST/ready
oa system info                    # database and storage status
oa repo list
curl -fsS -H "Authorization: Bearer <TOKEN>" "HOST/repos/raw/<REPO>/<KNOWN FILE>" | sha256sum
```

日志行 `recovery stopping before commit of transaction ..., time ...` 给出了被跳过的第一个事务,它应当紧跟在你的目标时间之后。把一次下载的结果与你先前记录的校验和对比,并查看每个重要仓库里最新的软件包:它能告诉你恢复漏掉了最后这几分钟里的多少内容。

## RPO 与 RTO

| | 取值 | 由什么决定 |
|---|---|---|
| RPO | 5 分钟以内(CloudNativePG 在配置 WAL 归档时给出的文档值) | PostgreSQL 会归档每一个写满的 WAL 段,并每隔 `archive_timeout` 强制切换一次段,CNPG 将其设为 5 分钟;繁忙的服务器会更早写满段。想收紧这个上限,可以通过 `cnpg.extraSpec.postgresql.parameters` 调低它,代价是文件更多、更小。尚未归档的事务只有在所有实例及其卷都丢失时才会丢失 |
| RTO | 基础备份恢复加上 WAL 重放,再加上启动 | 目标时间之前最新基础备份的大小,以及该备份到目标时间之间的 WAL 量。更频繁的基础备份会缩短重放;`ObjectStore` 上的 `wal.maxParallel` 会并行拉取 WAL。数据库只保存元数据,所以相比 blob 很小;用[恢复演练](#恢复演练)实测,而不是凭猜测 |

一个健康的多实例集群(`instances: 3`)在丢失一个节点时无需任何恢复即可存活;它无法防范误删除、错误的迁移或损坏的卷,这些会复制到每一个实例。归档就是为了应对这些。

## 一次恢复会留下什么

从恢复目标到真正执行恢复之间,blob 存储和数据库会出现偏差:

- **目标时间之后的上传**在 blob 存储里以字节形式存在,但没有对应记录。它们不出现在任何列表里,在你清理之前会一直占用空间。如果开启了[从存储重建](rebuild-from-storage.md),`openartifact rebuild` 会从边车记录重建它们的行;否则重新发布它们(发布相同的字节只会存储一份)。
- **目标时间之后的删除**(回收站清理、[清理策略](../repositories/cleanup-and-quotas.md#清理策略)、保留期为 `0` 的仓库删除)会移除记录,它们的字节会在[删除宽限期](storage.md#延迟删除-blob)(默认 24 小时)过后被一并删除。在该期限内做恢复,字节仍然还在;期限过后,恢复出来的记录指向的字节已经不存在,下载这样的条目会失败。请从存储桶版本控制或 blob 存储桶的快照中恢复字节,或者重新发布该制品。一旦删除宽限期(默认 24 小时)过去,[副本](replication.md)也帮不上忙,因为副本同样会执行删除。选择靠近事故时间的目标,并尽快恢复,可以把这段窗口缩到最小。
- **软删除的记录**会按目标时间点的原样恢复,无论是否在回收站里。

应用一恢复,服务端自身的后台工作(回收站清理、清理策略、孤儿 blob 收集器)就会从恢复出来的记录开始,可能删掉更多字节。当目标时间离得很远,或者你不确定丢失了多少时,先恢复到一个临时集群(换个名字,应用缩容到零,如同[恢复演练](#恢复演练)),与 blob 存储比对,最后再切换。

## 恢复演练

没测过的备份只是希望。每季度一次,以及每次改动备份配置之后:

1. 把最新的归档恢复到一个临时命名空间,使用与上面类似的 `Cluster`(换个名字,`recoveryTarget` 设为几分钟之前),不要 `plugins` 块,这样它不会归档。
2. 计时从 `kubectl apply` 到 `Cluster in healthy state`:这就是当前数据库大小下实测的 RTO。
3. 让一个一次性的 OpenArtifact 指向它(`DB_HOST=<scratch>-rw`,可拷贝 blob 存储,也可以没有),并运行验证检查。
4. 删除该命名空间。

## 不用 CloudNativePG

任何 PostgreSQL 都能用适合你所处平台的工具做到同样的事:[pgBackRest](https://pgbackrest.org)、[WAL-G](https://github.com/wal-g/wal-g)、[Barman](https://pgbarman.org)、托管服务自带的时间点恢复(RDS、Cloud SQL、Azure Database for PostgreSQL),或者朴素的 `archive_command` 加 `pg_basebackup`。要求相同:`wal_level = replica` 或更高,`archive_mode = on` 且有可用的 `archive_command`,一份基础备份,以及一个不属于数据库服务器的存放位置。

在 Docker Compose 上使用自带的 `postgres` 服务时,如果每夜一次的转储就够了(一天的 RPO),逻辑备份无需额外配置:

```sh
# dump
docker compose -f docker/docker-compose.yml exec -T postgres \
  pg_dump -U postgres -Fc artifact_repo > artifact_repo-$(date +%F).dump

# restore into an empty database, with the application stopped
docker compose -f docker/docker-compose.yml stop openartifact
docker compose -f docker/docker-compose.yml exec -T postgres dropdb   -U postgres --if-exists artifact_repo
docker compose -f docker/docker-compose.yml exec -T postgres createdb -U postgres artifact_repo
docker compose -f docker/docker-compose.yml exec -T postgres \
  pg_restore -U postgres -d artifact_repo --no-owner --exit-on-error < artifact_repo-2026-10-21.dump
docker compose -f docker/docker-compose.yml start openartifact
```

把转储复制到主机之外。转储是一个快照:此后写入的内容都会丢失,除非你用[从存储重建](rebuild-from-storage.md)来填补空缺。要在 Compose 上做连续归档,可以挂载一个归档目录,或者把 WAL 工具作为第二个容器运行;这里适用与[测试脚本](#本页的测试方式)相同的 `archive_command`/`restore_command` 机制。

应用自带的[备份](backup.md)是第三种选择,取舍不同:它可以在不同 PostgreSQL 版本和存储后端之间移植,并且走应用的创建路径,但它会重新生成记录 ID,略过回收站里的数据、审计日志和其他少数几张表,而且没有时间点。

## 本页的测试方式

`scripts/pitr-smoke.sh` 用 CloudNativePG 在其 Pod 里运行的同一批工具,对真实的二进制做恢复:PostgreSQL 来自 CloudNativePG 的 operand 镜像,WAL 归档用 `barman-cloud-wal-archive`,基础备份用 `barman-cloud-backup`,一个 S3 对象存储(Garage),恢复则用 `barman-cloud-restore`、调用 `barman-cloud-wal-restore` 的 `restore_command`,以及 `recovery_target_time`。其间它会在该数据库上运行一个真实的 OpenArtifact 服务端:

1. 启动服务端,创建一个令牌、一个仓库和一个制品,做一次基础备份,再上传第二个制品;
2. 记下时间,然后从数据库里清空所有仓库(`truncate repositories cascade`),切换 WAL 段并等它被归档,再销毁数据库;
3. 用目标时间恢复到一个全新的实例,在上面启动服务端,并检查仓库回来了、令牌仍能授权请求、两个制品都能以原始 SHA-256 下载。

```sh
go build -o /tmp/openartifact ./cmd/server
OA_BIN=/tmp/openartifact scripts/pitr-smoke.sh
```

它需要容器引擎、`curl`、`jq` 和 `openssl`,并会拉取两个镜像。它不运行 Kubernetes:`Cluster`、`ObjectStore` 和 `ScheduledBackup` 资源只是 operator 对这些命令的封装,而在没有集群的情况下能验证的部分用另一种方式验证过了:本页的清单以严格字段校验应用到了装有 CloudNativePG 与插件 CRD 的 Kubernetes API 服务器上,并用 `helm` 针对它渲染和安装了 chart,备份与恢复两种配置都做了。在真实集群上配合 operator 和插件的完整演练,就是上面的[恢复演练](#恢复演练)。

## chart 的缺口

官方 chart 只提供 `Cluster`。以下内容缺失或比较脆弱,必须按上文所述在 chart 之外处理:

| 缺失 | 现状 |
|---|---|
| 一个能省略 `initdb` 的引导开关(`initdb` 或 `recovery`) | 通过 `cnpg.extraSpec` 设置 `bootstrap.initdb: null`,Helm 4 默认的服务端应用会拒绝它 |
| `externalClusters` 和恢复目标值 | `cnpg.extraSpec` |
| 一个 `ObjectStore`、它的凭据 Secret 和 `plugins` 条目 | 手工应用;只有 `plugins` 条目能放进 `cnpg.extraSpec` |
| 一个 `ScheduledBackup` | 手工应用 |
| 额外的清单(`extraObjects`) | 不可用,所以以上各项都无法随 release 一起交付 |
| `cnpg.superuserSecret`、`cnpg.enableSuperuserAccess` 以及一个显式的应用凭据 Secret,以便密码在恢复前后保持不变 | `cnpg.extraSpec` |
