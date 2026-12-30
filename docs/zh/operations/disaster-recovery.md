<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 9944902268205cd70a2ee84037c4a730a5d93aedb0f520a6614da1eeeb29ba91 -->

# 灾难恢复

> 简体中文 · [English](../../operations/disaster-recovery.md)

这是一份运行手册:说明什么保护什么,针对每种数据丢失方式给出处理步骤、各方案的恢复点目标(RPO)与恢复时间目标(RTO),以及验证恢复成功的命令。现在先读前两节,其余的在发生事故时再读。

## 会丢失什么

OpenArtifact 安装把状态保存在四个地方,每个地方的保护方式都不同:

| 状态 | 保存内容 | 保护方式 |
|---|---|---|
| PostgreSQL | 仓库、软件包记录、用户、令牌、权限、项目、Webhook、SSO 提供方、设置、[回收站](trash.md) | [时间点恢复](postgres-pitr.md)(连续),以及 [备份](backup.md) 或 `pg_dump`(周期性) |
| blob 存储 | 每个制品的字节,以及可用于重建数据库的[边车记录](rebuild-from-storage.md) | [复制](replication.md)到第二个后端、存储桶级版本控制或快照 |
| 密钥与配置 | `OPENARTIFACT_SECRET_KEY`、`AUTH_HMAC_KEY`、SAML 密钥对、存储凭据、`BASE_URL`、GPG 密钥口令 | 你的密钥管理器;见[需要保留的密钥](../getting-started/upgrading.md#必须保留的机密) |
| 声明式配置 | 用户、用户组、项目、仓库、权限目标、SSO 提供方、Webhook、分层 | `oa export` 到 Git,再用 `oa apply` 恢复([声明式配置](../integrations/declarative.md)) |

没有 `OPENARTIFACT_SECRET_KEY`,恢复后的数据库仍会保留加密值(上游密码、Webhook 密钥、SSO 客户端密钥、存储凭据),但无法读取它们。请把它与数据库和 blob 存储分开保存,否则其他备份都无法使用。

## 灾难前要准备什么

| 准备项 | 可防范 | RPO | RTO | 成本 |
|---|---|---|---|---|
| WAL 归档与基础备份([postgres-pitr.md](postgres-pitr.md)) | 数据库丢失、损坏,或被错误变更破坏 | 5 分钟以内 | 基础备份恢复加 WAL 重放:对元数据规模的数据库是几分钟,由[演练](postgres-pitr.md#恢复演练)测得 | 一个对象存储;一个 `ScheduledBackup` |
| 每夜的 `pg_dump` 或 [OpenArtifact 备份](backup.md) | 数据库丢失 | 备份间隔,每夜任务为 24 小时 | 转储的恢复时间 | 一个 cron 任务和异地副本 |
| 边车记录与 `openartifact rebuild`([rebuild-from-storage.md](rebuild-from-storage.md)) | 数据库丢失且没有可用的数据库备份,或备份比数据旧 | 日志滞后(`GET /api/v1/admin/recovery/status` 的 `oldest_dirty_age_seconds`),默认为 10 秒加上排队时间 | 对 blob 存储做一遍扫描:随对象数量增长 | 日志为每条软件包记录写入一个小 blob |
| blob 复制([replication.md](replication.md)) | blob 存储丢失、单个 blob 丢失、对象损坏 | 复制滞后(一个指标),通常是几秒 | 读取立即完成(服务端回退到副本);主存储的修复在后台进行 | 第二个后端及其出流量 |
| blob 存储的存储桶版本控制或提供方快照 | 被删除或被覆盖的对象,包括应用自身造成的 | 快照间隔,开启版本控制时为 0 | 取决于提供方 | 存放旧版本的存储空间 |
| [回收站](trash.md)(默认开启,7 天) | 被人或清理策略删除的仓库、软件包或版本 | 保留期结束前为 0 | 几秒 | 清除前的空间占用 |
| `oa export` 到 Git | 配置丢失 | 最后一次提交 | `oa apply` 需要几秒 | 无 |

第一张表的每一行至少要选一项。不留单点故障的最省组合是:PostgreSQL 用 PITR,blob 存储用复制,Git 里放 `oa export`,密钥放进管理器。

恢复失败通常是因为某项保护已经失效,所以要为每一项报警([监控](monitoring.md)):

| 保护 | 报警条件 |
|---|---|
| WAL 归档 | 归档器的 `failed_count` 升高,或超过 `archive_timeout` 加几分钟仍没有新的 `last_archived_wal`([postgres-pitr.md](postgres-pitr.md#检查是否生效)) |
| 边车日志 | `openartifact_recovery_oldest_dirty_age_seconds` 远高于 `recovery.journal.interval`,或 `openartifact_recovery_journal_backlog` 不再下降 |
| 复制 | `openartifact_replication_oldest_pending_age_seconds` 增长,`openartifact_replication_failures_total` 上升,`GET /api/v1/admin/storage/replication` 里的 `failing` 大于零 |

这些方案可以组合使用。恢复较旧的数据库之后,`rebuild` 会从边车记录把之后写入的内容补回来;主 blob 存储丢失之后,副本在读取时先顶上,同时把主存储重新填满。

## 第一步:查清丢了什么

```sh
curl -sS HOST/ready                        # 503 "database unavailable" or "storage unavailable" names the layer
curl -sS HOST/health | jq .                # per-component status: database, storage
oa system info                             # version, database and storage status
oa trash list                              # anything recently deleted that is still restorable (admin)
oa audit list --action artifact.purged --limit 20     # something purged for good?
```

然后选择处理步骤:

| 发生了什么 | 处理步骤 |
|---|---|
| 仓库、版本或文件被删除 | [仓库或软件包被删除](#仓库或软件包被删除) |
| PostgreSQL 丢失,或内容有误 | [数据库丢失或损坏](#数据库丢失或损坏) |
| blob 存储丢失对象,或整个不见了 | [blob 存储丢失或损坏](#blob-存储丢失或损坏) |
| 两者都丢了,或整个站点都没了 | [一切都没了](#一切都没了) |
| 升级出问题 | [回滚](../getting-started/upgrading.md#回滚):恢复升级前取的数据库,或时间点恢复到升级前的瞬间 |

在改动任何东西之前,先停掉会让情况更糟的写入方:如果应用正在提供错误数据,或正在执行你不信任的清除或清理,就把应用缩容到零,并暂停 CI 发布。在恢复验证通过之前,保留损坏的数据库和卷(重命名或做快照),除非你必须腾出空间。

## 仓库或软件包被删除

删除一个条目、一个版本、一个 Docker 标签或整个仓库,会把它移入[回收站](trash.md),保留到保留期结束(默认 7 天,按仓库可用 `trash_retention_days` 设置)。它对所有客户端隐藏,但记录和字节原封不动,所以恢复是精确的。

**处理步骤(在保留期内):**

```sh
oa trash list                                  # admin: every trashed item, repositories included
oa trash list --repo releases --kind maven_artifact
oa trash restore repository <id>               # a whole repository (admin)
oa trash restore maven_artifact <id> --repo releases
```

同样的恢复操作用 `POST /api/v1/trash/{kind}/{id}/restore`(管理员)或 `POST /api/v1/repositories/{name}/trash/{kind}/{id}/restore`(需要该仓库的 `delete` 权限),UI 里也有一个按钮。`409 trash_conflict` 表示这个路径或版本在此期间又被发布了;先删除或移动新的副本。`409 repository_in_trash` 表示要先恢复仓库。见[恢复冲突](trash.md#恢复)。

**验证:**

```sh
oa repo list | grep releases                                    # the repository is back
curl -fsS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer <TOKEN>" HOST/repos/raw/releases/<KNOWN FILE>   # 200
oa trash list --repo releases                                   # the item left the trash
```

恢复时会重建生成的索引(Debian 的 `Packages`、Helm 的 `index.yaml`、Maven metadata、npm packument、RPM repodata);请求其中一个,检查它是否列出了该版本。

| | RPO | RTO |
|---|---|---|
| 回收站恢复 | 0 | 几秒 |

**测试覆盖:** 集成测试通过 API 删除一个仓库,验证它被隐藏且名称被保留,以管理员身份恢复它并重新下载其中的文件;还会删除并恢复 Maven、npm 和 Debian 条目,检查协议提供的文件和生成的元数据。

**回收站里也没有它**的情况包括:保留期已过、仓库设置了 `trash_retention_days: 0`,或有人把它清除了([审计日志](monitoring.md#审计日志)里的 `artifact.purged` 或 `repository.purged`)。清除会删掉记录以及没有其他引用的字节,所以恢复需要把两者都找回来:

1. **仍包含它的 OpenArtifact [备份](backup.md)归档**。`full` 归档同时带有行和字节。用 [`oa backup restore <archive-file>`](backup.md#恢复) 或上传路由把它恢复到运行中的实例:已存在的仓库名会带警告被跳过,并计入失败,其下的行也一样,所以只会创建缺失的仓库及其软件包,记录 ID 是新的。服务端日志里会出现 `restore completed with failures`,请读这些失败项:它们应只提到从未丢失的仓库。备份运行时只在回收站里的仓库不在归档中,因为[备份会略过回收站里的数据](backup.md#归档里有什么)。
2. **时间点恢复加字节,通过一个临时实例完成。** 把数据库恢复到一个临时集群,时间点选在清除之前(一次[恢复演练](postgres-pitr.md#恢复演练));让一个临时 OpenArtifact 指向它,并指向一份仍含这些字节的 blob 存储副本,在那里取一个 `full` 备份(`oa backup create --type full`),再按方案 1 把该归档恢复到生产环境。被清除的软件包的字节会留在 blob 存储里,主存储和副本上都是,直到[删除宽限期](storage.md#延迟删除-blob)结束(`blobDeletion.grace`,默认 24 小时);之后你需要提供方快照或清除之前的某个带版本副本。要在宽限期结束前复制该存储,并给临时实例它自己的副本,而不是生产存储桶。这套流程耗时较长,但只用到现有工具,而且在最后一步之前不碰生产环境。想为下次争取更大的窗口,就调高 `OPENARTIFACT_BLOB_DELETION_GRACE`(代价是这段时长内一直占用被删数据的空间)。
3. **重新发布**。从构建系统重新发布,它是托管制品的唯一事实来源。代理仓库按需从上游重新填充,组合仓库只是配置(`oa apply`)。

这里[副本](replication.md)帮不上忙:它也会在删除宽限期之后复制删除操作。

## 数据库丢失或损坏

blob 存储完好,PostgreSQL 丢失、不可达,或保存了错误的数据(误删、错误的迁移、卷损坏)。方案按优先级排列,最优的在前:

| 方案 | 可恢复内容 | RPO | RTO |
|---|---|---|---|
| **A. 时间点恢复** | 全部内容,精确到秒:用户、令牌、权限、设置、回收站 | 5 分钟以内 | 基础备份大小加上自其之后的 WAL |
| **B. 恢复转储或 OpenArtifact 备份,再 `rebuild`** | 转储中的全部内容;`rebuild` 补上之后写入的软件包 | 配置和用户是转储间隔;软件包是日志滞后 | 转储恢复时间加上一遍 `rebuild` |
| **C. 只跑 `rebuild`** | 对[边车记录](rebuild-from-storage.md)覆盖的每种格式,恢复仓库、软件包和发布捆绑包 | 日志滞后 | 对 blob 存储做一遍扫描 |

### A. 时间点恢复

按照 [postgres-pitr.md](postgres-pitr.md#恢复) 操作:选一个刚好在损坏之前的目标时间点,停掉应用,创建恢复后的集群,启动应用,验证,再取一份新的基础备份。

然后让 blob 存储与恢复后的数据库对齐([恢复会留下什么](postgres-pitr.md#一次恢复会留下什么))。如果目标时间点比事故早了数分钟或更久,这期间上传的软件包只有字节没有行:[运行 rebuild](#运行-rebuild)(仅合并,它补上缺失的行,不碰任何已有的行)并读取其报告。

### B. 恢复转储或备份,再重建

1. 用相同的 `OPENARTIFACT_SECRET_KEY` 和相同的 blob 存储启动 PostgreSQL 和应用。对于 `pg_dump`:停掉应用,`pg_restore` 到一个空数据库([命令](postgres-pitr.md#不用-cloudnativepg)),再启动。对于 OpenArtifact 归档:启动一个新实例并上传归档([恢复](backup.md#恢复));它会重新生成大部分记录 ID,并略过[回收站数据、项目令牌、GPG 密钥、会话和审计日志](backup.md#归档里有什么)。
2. [运行 rebuild](#运行-rebuild),补上转储里没有的内容。它仅合并:恢复后数据库中已存在的行永不更新,所以转储之后改动过的软件包会保持旧状态,而丢失前不到一个日志间隔删除的记录可能回来([限制](rebuild-from-storage.md#限制))。正式运行前先读一次演练报告。
3. 重新录入任何备份都没有的内容(Webhook 签名密钥、SSO 客户端密钥、存储凭据、代理上游密码);见[归档中的密钥](backup.md#归档里的机密)。

### C. 仅从存储重建

在没有可用的数据库备份时使用。它只能恢复 blob 存储自述的内容,别的都不行:每种格式的软件包记录,来自服务端写在 blob 旁边的[边车记录](rebuild-from-storage.md#工作原理)。[不会恢复的内容](rebuild-from-storage.md#不会恢复的内容):用户、角色、权限、令牌、会话、审计日志、Webhook、清理和许可证策略、上游密码、下载计数、签名密钥分配。

1. 停掉所有指向已丢失数据库的服务端,并准备一个空的 PostgreSQL。保持**相同的 blob 存储配置和相同的 `OPENARTIFACT_SECRET_KEY`**。
2. [运行 rebuild](#运行-rebuild)。rebuild 会自行应用迁移。
3. 启动服务端。users 表是空的,于是它会创建引导用的 `admin`,并[打印一次随机密码](../getting-started/installation.md#首次登录)。登录后设置新密码。
4. 用声明式配置重建只存在于数据库里的内容:对用户、用户组、项目、权限目标、SSO 提供方、Webhook 和分层执行 `oa apply -f exported/ -R`。要在 rebuild 之后运行:rebuild 会把仓库连同原始 ID 一起恢复,而 `apply` 按名称[接管](../integrations/declarative.md#归属接管与清理)它们。`User` 清单没有密码字段,所以本地用户需要新密码(或通过 SSO 登录)。令牌、会话、GPG 密钥、审计日志和 Webhook 投递历史都没了:重新签发令牌,重新导入 GPG 密钥,重新录入密钥。
5. 把报告与你预期的情况比对;报告里列为无法恢复的内容必须重新发布。

### 运行 rebuild

在停掉所有服务端的前提下(rebuild 不能与活跃的日志并发运行),对目标数据库和服务端所见的那份 blob 存储执行:

```sh
# binary or shell-less image: /app/openartifact; Docker Compose, from the checkout:
docker compose -f docker/docker-compose.yml run --rm openartifact /app/openartifact rebuild --dry-run
docker compose -f docker/docker-compose.yml run --rm openartifact /app/openartifact rebuild --report /tmp/rebuild-report.json
```

`--dry-run` 不写任何行(仍会应用迁移),并打印正式运行会插入什么、以及哪些无法恢复。运行是幂等的:可以随意多次运行。退出状态为 `0` 表示找到的全部恢复成功,`1` 表示有失败(边车无效、数据库拒绝的行),`2` 表示已完成但有些行无法恢复(它们的 blob 字节不在存储里,其父行没有边车)。旗标(`--deep`、`--accept-unsigned`、`--prune-superseded`、`--json`、`--concurrency`)见[从存储重建](rebuild-from-storage.md#旗标)。`--deep` 跳过没有有效[签名](rebuild-from-storage.md#签名)的对象时退出状态也是 `2`(`--accept-unsigned` 会应用它们)。

在 Kubernetes 上,把 Deployment 缩容到零,用 Deployment 自身的 pod spec 构造一个 Job 来运行同样的命令,这样它能拿到相同的环境、Secret 和卷:

```sh
kubectl -n openartifact scale deployment/openartifact --replicas=0
kubectl -n openartifact get deployment openartifact -o json | jq '{
  apiVersion: "batch/v1", kind: "Job", metadata: {name: "openartifact-rebuild"},
  spec: {backoffLimit: 0, template: {spec: (.spec.template.spec
    | .restartPolicy = "Never" | del(.initContainers)
    | .containers[0] |= (del(.livenessProbe, .readinessProbe, .startupProbe)
        | .command = ["/app/openartifact", "rebuild"]))}}}' | kubectl -n openartifact apply -f -
kubectl -n openartifact wait --for=condition=complete job/openartifact-rebuild --timeout=6h
kubectl -n openartifact logs job/openartifact-rebuild
```

第一遍运行时在命令里加上 `"--dry-run"`,两次运行之间删除 Job(`kubectl delete job openartifact-rebuild`)。Job 在退出状态为 1 或 2 时失败;无论哪种情况,日志里都有报告。完成后把 Deployment 扩容回去。

### 验证(三种方案都一样)

```sh
curl -fsS HOST/ready && echo ready
oa system info                                    # database and storage "ok"
oa repo list | wc -l                              # the number of repositories you expect
oa search --limit 5 <a package name you know>
for f in <KNOWN FILE 1> <KNOWN FILE 2>; do       # a known artifact per important format, compared with a recorded checksum
  curl -fsS -H "Authorization: Bearer <TOKEN>" "HOST/repos/raw/<REPO>/$f" | sha256sum
done
```

然后用每种重要格式的原生客户端试试:`apt-get update`、`docker pull`、`mvn dependency:get`、`npm view <package> versions`。提供的元数据(`Packages`、`maven-metadata.xml`、packument)由数据行重新生成,所以必须列出与之前相同的版本;如果你有保存的副本,就对比一下。检查应用日志里的 `restore completed`(备份)或 rebuild 报告(重建),并看 [Prometheus 指标](monitoring.md)中错误率是否上升。

## blob 存储丢失或损坏

数据库完好,但对象缺失(存储桶被删、磁盘故障、对象损坏)。受影响文件的下载会失败,`/ready` 可能报告 `storage unavailable`。

| 方案 | 可恢复内容 | RPO | RTO |
|---|---|---|---|
| **A. 副本**(`storage.replica`) | 所有已复制过的内容 | 复制滞后 | 读取立即完成;完整修复按复制速度进行 |
| **B. 存储桶版本控制、快照或提供方备份** | 快照中保存的内容 | 快照间隔 | 提供方的恢复时间 |
| **C. 重新发布** | 从 CI 重新发布托管制品;代理仓库会自行从上游重新填充 | CI 能重建的内容 | 取决于流水线 |

### A. 副本

配置了[复制](replication.md)之后,服务端本来就会从副本提供缺失的对象(`readFallback: notfound` 覆盖对象或存储桶丢失,`error` 还覆盖服务中断),而且客户端每次从副本读取的 blob 都会被复制回主存储。把主存储恢复起来,并修复全部内容,而不只是客户端碰巧读到的那些:

1. 把主存储指向一个新的空位置(新的存储桶或目录),`storage.replica` 保持不变;键是内容哈希,所以数据库里什么都不用改。如果主存储彻底没了,就反过来把副本变成主存储([主存储丢失后的恢复](replication.md#主存储丢失后的恢复))。
2. 启动一遍校验与修复,并读取结果:

   ```sh
   curl -fsS -X POST -H "Authorization: Bearer <ADMIN_TOKEN>" HOST/api/v1/admin/storage/replication/verify   # 202; 409 if one is already running
   curl -fsS -H "Authorization: Bearer <ADMIN_TOKEN>" HOST/api/v1/admin/storage/replication | jq '{backlog_copy, backlog_delete, oldest_pending_age_seconds, failing, verify_running, last_verify}'
   ```

   `last_verify` 统计它检查过的 blob 数、在任一侧发现缺失的 blob 数(`missing_primary`、`missing_replica`)、`repaired` 和 `lost`。
3. 等到 `verify_running` 为 false、积压为空,且 `last_verify.missing_primary` 等于 `last_verify.repaired`。

数据库引用了但两侧都没有的 blob 会计入 `lost`:这个文件只能靠方案 B 或 C 找回来。删除也会被复制,在[删除宽限期](storage.md#延迟删除-blob)之后(默认 24 小时),所以副本只是第二份拷贝,不是从误删中恢复的途径。

### B. 版本控制、快照或提供方备份

把存储桶(或文件系统卷)恢复到最新的快照,重启应用,然后运行复制校验(如果你有副本)或下面的检查,找出快照缺了什么。快照之后上传的对象会缺失:它们的行还在,字节没了。重新发布这些制品。

### C. 重新发布

先查清有哪些制品受影响,再重新发布它们。在此之前,字节已丢失的行会返回错误。如果该格式拒绝发布已存在的版本,就先删除损坏的条目:它会移入[回收站](trash.md),而旧副本还在时,允许发布相同的坐标。之后清除损坏的副本(`oa trash purge <kind> <id> --yes`),因为以后再恢复它会冲突。配置了 `immutable_releases` 的仓库会拒绝删除或覆盖已发布的版本,除非管理员传入 `?force=true`([不可变发布](trash.md#不可变发布))。

### 验证

```sh
curl -fsS HOST/ready && echo ready
oa system info
curl -fsS -H "Authorization: Bearer <TOKEN>" HOST/repos/raw/<REPO>/<KNOWN FILE> | sha256sum   # compare with a recorded checksum
curl -fsS -H "Authorization: Bearer <ADMIN_TOKEN>" HOST/api/v1/admin/storage/replication | jq '{enabled, backlog_copy, backlog_delete, oldest_pending_age_seconds, failing, last_verify}'
```

如果开启了复制,还要看 `openartifact_replication_*` 指标:积压和失败次数应为零。

## 一切都没了

站点、集群和卷都没了。能留下来的只有你保存在异地的东西。按以下顺序重建,遇到第一个失败的步骤就停下:

1. **密钥与配置:** `OPENARTIFACT_SECRET_KEY`、`AUTH_HMAC_KEY`、SAML 密钥对、存储凭据、`BASE_URL`、你的 Helm values 或 compose 文件。没有该密钥,恢复后数据库里的加密值无法读取。
2. **blob 存储:** 从副本后端恢复(把它变成新的主存储:按[复制](replication.md#主存储丢失后的恢复)所述交换 `storage` 配置块;每个后端的布局都相同),或从提供方快照恢复。验证存储桶能打开并含有对象。边车记录和其他对象一样也是 blob,所以副本上也有。
3. **数据库:** 从归档对象存储[时间点恢复](postgres-pitr.md)到新集群,或使用最新的转储或备份。如果都没有,就用你刚恢复的 blob 存储[从存储重建](#c-仅从存储重建)。
4. **应用:** 部署与备份相同的版本(或更新:迁移只向前),使用相同的 `BASE_URL`,然后运行上面的检查。
5. **声明式配置:** 如果数据库没把配置带回来,执行 `oa apply -f exported/ -R`。

RTO 是各步骤之和,主要由数据复制决定;恢复点取数据库副本和 blob 存储副本中较旧的那个,而两者之间的差距适用[恢复会留下什么](postgres-pitr.md#一次恢复会留下什么)。

## 演练

从未跑过的恢复流程等于不存在。每季度一次,以及备份或存储有任何改动之后:

| 演练 | 做法 | 通过标准 |
|---|---|---|
| 数据库 | 向一个临时集群做一次[恢复演练](postgres-pitr.md#恢复演练) | 集群健康,已知的仓库和软件包都在;所花时间就是你实测的 RTO |
| 重建 | 对 blob 存储的副本和一个空数据库执行 `openartifact rebuild --dry-run` | 报告中的仓库数和软件包数与生产环境一致 |
| 副本 | 从预发布实例的主存储里删掉一个对象,下载它,运行校验 | 下载成功,且校验修复了主存储 |
| 回收站 | 删除一个测试仓库,再恢复它 | 其中的文件能重新下载 |

## 测试覆盖的内容

| 结论 | 测试 |
|---|---|
| WAL 归档、基础备份和 OpenArtifact 数据库的时间点恢复能把仓库、基础备份之后写入的行以及令牌恢复回来,制品下载后的校验和与原来一致 | `scripts/pitr-smoke.sh`([postgres-pitr.md](postgres-pitr.md#本页的测试方式)) |
| 删除的仓库能从回收站连同内容一起恢复 | `TestTrashPolicies_RepositoryDeleteConfirmationAndTrash`、`TestTrashRepositoryHidesAndRestores` |
| 数据库被清空后从 blob 存储重建,能为每种覆盖到的格式恢复仓库和软件包,且提供的 Debian `Packages`、Maven metadata 和 npm packument 与清空前一致 | [从存储重建](rebuild-from-storage.md) 的集成测试 |
| 一次上传会到达副本,主存储缺失的 blob 由副本提供并经校验修复,失败的复制会重试 | [复制](replication.md) 的集成测试 |
