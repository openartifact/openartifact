<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ee910ed1d1a88bb91326d33560ff594c935ba43869d719b9b6c76c0484126359 -->

# 发布捆绑包与晋升流水线

> 简体中文 · [English](../../repositories/release-bundles.md)

发布捆绑包是一组有名称、带版本的制品(通过 SHA-256 引用):它先作为草稿组装,封存后内容被冻结,退役时归档。晋升流水线定义了捆绑包应当依次经过的有序阶段。

不借助捆绑包单独复制某个版本,见[复制和移动](copy-and-move.md)。晋升已封存的捆绑包,会把它的制品复制到下一个流水线阶段的仓库([晋升捆绑包](#晋升捆绑包))。封存时可以附加 GPG 签名(见[签名](#签名捆绑包))。所有操作在 [Web UI](#web-ui) 里也都可以完成。

所有路由都在 `/api/v1` 下。管理员可以做任何事;其他已认证调用方(包括 CI 的[部署令牌](../security/authentication.md#api-令牌))受[权限](#权限)限制。列出捆绑包以及流水线的所有路由仅限管理员(否则返回 `403 forbidden`)。`oa` 能为 CI 驱动整个流程:见 [CI 集成](../integrations/ci.md)。名称和版本为 1-255 字节、合法的 UTF-8,且不含 `/`、`\` 或控制字符。

## Web UI

管理员可以在主导航中找到 **发布捆绑包**(`/bundles`)。这些页面需要管理员身份,而 API 和 `oa` 也服务于非管理员调用方([权限](#权限))。

- **列表**:按名称搜索,按状态筛选(全部、草稿、已封存、已归档)。每行显示状态、捆绑包是否已签名、当前阶段以及创建者。**新建捆绑包**会打开一个抽屉来创建草稿(名称、版本、描述、可选的流水线);**流水线**列出各流水线及其阶段,并可定义新流水线(有序阶段,每个阶段可选择性地绑定到一个仓库)。
- **详情**(`/bundles/{name}/{version}`):一条轨迹显示捆绑包所处的位置:创建、封存、签名,然后是其流水线的每个阶段以及到达该阶段的时间和操作人。上方的一条提示会说明是什么挡住了下一步(例如没有条目的草稿)。页面一次只有一个主操作,更多操作(下载、*归档*、*删除草稿*)在 **更多** 菜单里。标签页:
  - **条目**:路径、源仓库、格式、SHA-256 和大小。
  - **晋升**:晋升历史,含状态、操作人、条目数量和备注。
  - **安全**:源仓库的漏洞扫描汇总,可链接到已筛选的[安全发现项](../security/findings.md)。
  - **SBOM**:[附加的 SBOM](#附加的-sbom)(草稿上可附加、替换和移除,随时可下载),以及最近一次[推送到 Dependency-Track](../security/dependency-track.md#发布捆绑包)和*立即推送*按钮。
  - **验证**:签名密钥、封存和归档捆绑包的人及时间,以及清单的下载,已签名的捆绑包还可下载签名。
- **草稿**:*添加条目*会在你有读取权限的已存储文件中搜索(按名称,或按 `sha256:<digest>`),并添加勾选的条目;移除条目可以在通知里撤销。主操作是*封存并签名*:它要求至少有一个条目,并提供已注册的 GPG 密钥(全局启用的那个会预先选中;*不签名*则不附带签名地封存,之后无法再补加)。封存无法撤销。
- **已封存**:主操作是*晋升到*下一个阶段。抽屉会显示源仓库中未处理的发现项(它们不阻止晋升)、目标阶段、目标仓库(若阶段绑定了仓库则固定为该仓库)、备注,以及*替换冲突内容(强制)*,它会发送 `?force=true`(见[晋升捆绑包](#晋升捆绑包))。一旦没有下一个阶段,或捆绑包没有流水线,*归档*会取代它的位置;在那之前它位于 **更多** 菜单里。

## 生命周期

```
draft --seal--> sealed --archive--> archived
```

| 状态 | 允许的操作 |
|---|---|
| `draft` | 添加和移除条目、删除捆绑包、封存。 |
| `sealed` | 冻结:不能改条目,不能删除。可归档,或沿流水线各阶段晋升。 |
| `archived` | 只读。 |

状态不匹配的操作返回 `409 conflict`。封存空捆绑包返回 `400 validation_failed`。捆绑包以 `(name, version)` 唯一(重复时返回 `409`)。

## 捆绑包 API

| 方法与路径 | 用途 |
|---|---|
| `GET /api/v1/bundles?name=&state=&page=&limit=` | 列出(`limit` 为 1-100,默认 25),返回 `{total, page, limit, bundles}`。 |
| `POST /api/v1/bundles` | 创建草稿:`{"name","version","description","pipeline_id"}`,或用 `"pipeline": "<name>"` 代替 `pipeline_id`(两者都可选、互斥;流水线必须已存在)。调用方成为捆绑包的创建者。`201`。 |
| `GET /api/v1/bundles/{name}/{version}` | 单个捆绑包:`id, name, version, description, state, pipeline_id, current_stage, created_by, sealed_at, sealed_by, archived_at, archived_by, gpg_key_id, gpg_signature, created_at, updated_at`。 |
| `DELETE /api/v1/bundles/{name}/{version}` | 删除;仅限草稿。`204`。 |
| `GET /api/v1/bundles/{name}/{version}/items` | `{"items": [...]}`。 |
| `POST /api/v1/bundles/{name}/{version}/items` | 原子地添加 1-500 个条目(仅限草稿);`201` 并返回已存储的条目。 |
| `DELETE /api/v1/bundles/{name}/{version}/items/{sha256}` | 移除一个条目(仅限草稿)。`204`。 |
| `POST /api/v1/bundles/{name}/{version}/seal` | 把草稿变为已封存;记录 `sealed_at`/`sealed_by`。可选的请求体 `{"gpg_key_id"}` 会为清单签名。 |
| `GET /api/v1/bundles/{name}/{version}/manifest` | 签名所覆盖的规范 JSON 清单(任何能看到该捆绑包的人都能看到)。 |
| `GET /api/v1/bundles/{name}/{version}/manifest.asc` | ASCII 封装(armored)形式的分离签名(可见性相同);捆绑包未用密钥封存时返回 `404`。 |
| `POST /api/v1/bundles/{name}/{version}/archive` | 把已封存变为已归档;记录 `archived_at`/`archived_by`。 |
| `POST /api/v1/bundles/{name}/{version}/promote` | 把捆绑包复制到某个阶段的仓库([详情](#晋升捆绑包))。 |
| `GET /api/v1/bundles/{name}/{version}/promotions` | `{"promotions": [...]}`:晋升历史,最新的在前。 |
| `POST /api/v1/bundles/{name}/{version}/checks` | 上报一项检查结果([详情](#必需检查))。 |
| `GET /api/v1/bundles/{name}/{version}/checks` | `{"checks": [...]}`:已上报的检查,按名称排序。 |

每个条目:

| 字段 | 必填 | 说明 |
|---|---|---|
| `source_repo_id` | 是 | 已有仓库的 UUID(`GET /api/v1/repository/{repo}` 的 `id`)。 |
| `sha256` | 是 | 64 个十六进制字符(不区分大小写,以小写存储);在捆绑包内唯一。 |
| `artifact_path` | 是 | 制品的路径(最多 1024 字节):它在源仓库中的路径或文件名(即软件包列表和搜索所显示的内容)、它的仓库 URL 路径(Ivy 和 sbt 为 `com/example/lib/1.0/lib-1.0.jar`,其 group 以点号存储),可以带前导 `/` 或 `repos/<repository>/` 前缀,也可以是它的文件 id,或对 docker 而言是它的摘要、镜像、标签或发行版名称。以另一个仓库的 `repos/<name>/` 开头的路径永不匹配。 |
| `format` | 否 | 默认为源仓库的格式;其他任何值都会返回 `400`。 |
| `size_bytes` | 否 | 非负。 |
| `component_id` | 否 | 随条目一起存储的可选 id。 |

服务端会检查源仓库是否存在,以及它是否存有以 `sha256` 存储、并由 `artifact_path` 定位的有效制品(晋升用同样的规则定位条目,所以被接受的条目总能选中它当初被接受时所对应的制品);否则请求返回 `400 validation_failed`,且不会添加任何内容。因此已签名的清单只声明仓库真正支持的内容。

```sh
curl -X POST HOST/api/v1/bundles -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"shop","version":"2.4.0","description":"Release 2.4.0"}'

curl -X POST HOST/api/v1/bundles/shop/2.4.0/items -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"items":[{"source_repo_id":"<REPO_UUID>","sha256":"<SHA256>",
                 "artifact_path":"com/acme/shop/2.4.0/shop-2.4.0.jar","size_bytes":1048576}]}'

curl -X POST HOST/api/v1/bundles/shop/2.4.0/seal -H "Authorization: Bearer <TOKEN>"
```

### 签名捆绑包

对 `POST .../seal` 传入 `{"gpg_key_id": "<key id | fingerprint | config>"}`(来自 [`GET /api/v1/admin/gpg/keys`](../security/signing.md#管理密钥) 的已存储密钥),会在封存前为捆绑包清单签名。选择密钥需要全局 `manage` 权限,或为该用户和该密钥授予的 `gpg.bundleSigners`([签名](../security/signing.md#给发布捆绑包签名));其他人会得到 `403`。`gpg.keyPath` 密钥(`config`)用于为软件包元数据签名,从不用于捆绑包(`403`)。清单是确定性的 JSON(`schema: openartifact.release-bundle/v1`,包含名称、版本、描述、按 SHA-256 排序的条目),因此随时可以重新获取并校验:

```sh
curl -X POST HOST/api/v1/bundles/shop/2.4.0/seal -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' -d '{"gpg_key_id":"<KEY_ID>"}'
curl -H "Authorization: Bearer <TOKEN>" -o manifest.json     HOST/api/v1/bundles/shop/2.4.0/manifest
curl -H "Authorization: Bearer <TOKEN>" -o manifest.json.asc HOST/api/v1/bundles/shop/2.4.0/manifest.asc
gpg --verify manifest.json.asc manifest.json
```

捆绑包的 `gpg_key_id` 是签名者的指纹(密钥删除后它仍有意义),`gpg_signature` 是 armored 形式的签名。`GET /api/v1/bundles/signing-keys` 会列出调用方可以使用的密钥(Web 封存对话框提供的正是这些):管理员可使用每个已存储密钥,其他人只能使用通过 `gpg.bundleSigners` 授予的密钥,而 `gpg.keyPath` 密钥从不列出。调用方无权使用的密钥、`gpg.keyPath` 密钥,以及(对非管理员而言)未知的密钥,都会返回 `403` 和错误码 `signer_forbidden`;管理员指定未知密钥会得到 `400 validation_failed`。无论哪种情况,捆绑包都保持草稿状态。如果清单签名期间有条目发生变化,封存会以 `409` 失败。

### 附加的 SBOM

草稿可以携带一个描述整个发布的 CycloneDX JSON 文档(规范版本 1.2 到 1.6,最多 32 MiB)。只检查其结构,不按模式校验。

```sh
oa bundle sbom attach shop 2.4.0 bom.cdx.json
curl -X PUT HOST/api/v1/bundles/shop/2.4.0/bom -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/vnd.cyclonedx+json' --data-binary @bom.cdx.json
```

| 方法与路径 | 用途 |
|---|---|
| `GET /api/v1/bundles/{name}/{version}/bom` | 原样返回该文档。需要对每个源仓库有 `read`。 |
| `PUT /api/v1/bundles/{name}/{version}/bom` | 附加或替换(仅限草稿;所有者或管理员)。 |
| `DELETE /api/v1/bundles/{name}/{version}/bom` | 移除(仅限草稿;所有者或管理员)。 |
| `GET /api/v1/bundles/{name}/{version}/dependency-track` | 最近一次[推送到 Dependency-Track](../security/dependency-track.md#发布捆绑包)。 |
| `POST /api/v1/bundles/{name}/{version}/dependency-track/push` | 推送已封存的捆绑包(所有者或管理员,且对每个源仓库有 `read`)。 |

捆绑包封存时该文档即被冻结。捆绑包的 `bom` 字段给出其 `sha256`,清单以 `bom_sha256` 携带它,因此签名覆盖它。附加、移除和请求推送都是审计事件(`bundle.bom_attached`、`bundle.bom_removed`、`bundle.dependency_track_push`)。备份和恢复日志包含该文档。它不计入配额。

## 权限

捆绑包涉及多个仓库(条目的来源仓库和晋升的目标仓库),因此中间件放行任何已认证用户或令牌(项目服务账号和匿名调用方会被拒绝),再由各个处理程序根据涉及的仓库做判断。仓库相关的检查使用调用方在仓库层级(空路径)上的[权限目标](../security/rbac.md)。

| 操作 | 需要 |
|---|---|
| 创建草稿 | 管理员,或对至少一个仓库有 `read`。调用方成为捆绑包的所有者。 |
| 查看捆绑包、其条目、晋升和清单 | 所有者或管理员,或对捆绑包的每个源仓库都有 `read`(且至少有一个条目)。其他人会得到 `404`。 |
| 添加或移除条目 | 所有者或管理员,并且对每个被添加的源仓库有 `read`。 |
| 封存、归档、删除 | 所有者或管理员;封存还需对每个源仓库有 `read`。 |
| 晋升 | 对每个源仓库有 `read`,并对目标仓库有 `write`。不需要所有权,所以发布工程师可以晋升构建任务创建的捆绑包。`?force=true` 仍然仅限管理员。 |
| 上报检查、读取检查 | 管理员,或对捆绑包的每个源仓库都有 `write`(且至少有一个条目)。读取也对任何能看到该捆绑包的人开放。所有权在这里不起作用,所以所有者无法为自己捆绑包所受的关卡背书。对你可见但你无权上报的捆绑包返回 `403`;你看不到的返回 `404`。 |
| 列出所有捆绑包(`GET /api/v1/bundles`)、所有 `/api/v1/pipelines` 路由 | 管理员。 |

流水线是运维人员设置的关卡:只有当捆绑包拥有管理员定义的流水线和阶段时,才能被晋升。CI 令牌可以按名称挂接流水线(创建时的 `pipeline`),但不允许列出或编辑流水线。封存时签名(`gpg_key_id`)仅限管理员,以及在该密钥的 `gpg.bundleSigners` 中被指定的用户;需要签名的 CI 任务必须获得这样一项授权。所有权按用户 id 判定,不看用户名。创建、封存(含签名指纹)和归档捆绑包都是审计事件(`bundle.created`、`bundle.sealed`、`bundle.archived`)。

因此,只要部署令牌对构建仓库和发布仓库有 `read` 和 `write`,就足以让 CI 任务完成上传、组装、封存和晋升;见 [CI 集成](../integrations/ci.md#最小权限的-ci-令牌)。

## 流水线 API

流水线是一个有名称的有序阶段列表;每个阶段有一个 `name`、一个可选的 `repo_id`(该阶段必须晋升到的已有仓库的 UUID)以及一个可选的 `required_checks` 列表(晋升进入该阶段前必须通过的[检查](#必需检查)名称;最多 20 个、互不重复、每个最多 64 个字符)。响应始终包含 `required_checks`,没有时为 `[]`。

| 方法与路径 | 用途 |
|---|---|
| `GET /api/v1/pipelines` | `{"pipelines": [...]}`。 |
| `POST /api/v1/pipelines` | `{"name","description","stages":[{"name":"qa","repo_id":"<UUID>"},{"name":"prod","required_checks":["conforma"]}]}`;最多 50 个阶段,阶段名称唯一。名称已存在时返回 `409`。 |
| `GET /api/v1/pipelines/{name}` | 单个流水线。 |
| `PATCH /api/v1/pipelines/{name}` | 更新 `description`,和/或替换 `stages`。 |
| `DELETE /api/v1/pipelines/{name}` | 删除(引用它的捆绑包仍然存在,只是没有流水线)。`204`。 |

## 必需检查

外部系统(Tekton 或 Konflux 流水线、策略引擎、人工审核工具)可以通过上报一项具名检查来为捆绑包背书,而流水线阶段可以在它通过之前拒绝晋升。把名称列在阶段的 `required_checks` 里。

```bash
curl -X POST HOST/api/v1/bundles/shop/2.4.0/checks -H "Authorization: Bearer <TOKEN>" \
  -d '{"name":"conforma","status":"success","summary":"all rules passed","details_url":"https://ci.example.com/run/1","expires_at":"2026-12-31T00:00:00Z"}'
```

请求体接受 `name`(必填,最多 64 个字符)、`status`(必填:`pending`、`success`、`failure` 或 `error`)、`summary`(最多 2000 个字符)、`details_url`(绝对的 http 或 https URL)以及 `expires_at`(RFC 3339,必须在未来)。每个名称在捆绑包中只保留一份结果:再次上报同名检查会替换之前那条。响应为 `200`,包含 `name`、`status`、`summary`、`details_url`、`reported_by`、`updated_at` 和 `expires_at`。错误:`400 validation_failed`、[权限](#权限)中所述的 `403`/`404`,以及对已归档捆绑包的 `409`。

只要部署令牌对构建仓库有 `write` 就够了,包括来自流水线运行的 [OIDC 交换](../integrations/ci.md#免令牌-cioidc-令牌交换)的令牌,因此构建制品的流水线无需管理员权限就能为它们上报。上报是审计事件(`bundle.check_reported`),并触发 [`bundle.check_updated` Webhook 事件](../operations/webhooks.md)。

晋升进入带 `required_checks` 的阶段时,除非每项必需检查都是 `success` 且未过期,否则会被拒绝并返回 `422` 和错误码 `CHECKS_REQUIRED`。消息会列出缺失(从未上报)、失败(`failure` 或 `error`)、待处理或已过期的名称。不会复制任何内容;上报该检查后重试。阶段未要求的检查从不阻止晋升,可选的失败检查会显示但被忽略。检查在每次晋升时都重新评估,因此在两个阶段之间过期的检查必须在下一次之前重新上报。`force` 不能覆盖它。

检查只对上报时的内容有效。对草稿添加或移除条目,或者附加、替换或移除它的 SBOM 时,该草稿的检查会被删除,必须重新上报。当时已经在运行的检查仍可能在之后上报结果。请先封存捆绑包,再检查已封存的捆绑包:它的内容不能再改变。

## 晋升捆绑包

`POST /api/v1/bundles/{name}/{version}/promote` 传入 `{"to_stage","target_repo","notes"}`,会把已封存捆绑包的每个条目复制到 `target_repo`。

在复制任何内容之前会做检查:捆绑包已封存且有流水线;该阶段的[必需检查](#必需检查)已满足(`422 CHECKS_REQUIRED`);`to_stage` 是它的某个阶段,且排在捆绑包的 `current_stage` 之后;`target_repo`(仓库名称)存在,并在该阶段设置了 `repo_id` 时与之匹配。当阶段有 `repo_id` 时可以省略 `target_repo`:该仓库就是目标。没有绑定仓库的阶段则需要 `target_repo`(否则返回 `400 validation_failed`)。目标必须是托管仓库(不是代理仓库或组合仓库)、未被删除、与每个条目的源仓库格式相同,且与它不同。

一次晋升就是一个数据库事务。要么每个条目都被复制、写入 `bundle_promotions` 记录并把 `current_stage` 移到 `to_stage`,要么什么都不变:失败的晋升不留任何行、不产生配额计费、也不留历史记录,直接重试即可。同一捆绑包的并发晋升会被串行化;失败的一方得到 `409 conflict`。

### 复制意味着什么

制品字节按内容寻址并只存储一份。晋升只是在目标中新增引用**同一个 blob** 的元数据行;不读取、不写入、也不复制任何字节,晋升的开销与制品大小无关。每个条目在源仓库中按 SHA-256 定位(`artifact_path` 只在多个制品共享内容时用于缩小匹配范围),并复制整个逻辑制品,因此目标可以像直接上传那样提供它:

| 格式 | 为一个条目复制的内容 |
|---|---|
| apk | 软件包行;目标目录的 `APKINDEX.tar.gz` 会重新生成,并用目标仓库的密钥签名。 |
| cargo, conda, helm, ivy, maven, nuget, pypi, raw, rubygems, sbt | 制品行(文件、坐标、元数据)。 |
| conan | 该文件所属的整个 recipe 修订版:recipe 文件及其下每个二进制软件包修订版。复制过去后成为目标中最新的修订版。 |
| deb | 软件包,以及它所需的发行版、组件和架构行;Packages/Release 索引会重新生成。 |
| docker | 清单、它的配置和层引用、清单的标签;对于镜像索引,还有每个子清单;以及该镜像(和每个子镜像)的签名、证明和 referrer 及其 cosign 标签([详情](../formats/docker.md#签名证明与引用者))。目标已持有的 blob 不会再次计费。 |
| go | 模块版本:zip、`go.mod` 和 `.info`。条目可以是 zip 或 `go.mod` blob。 |
| npm | 该版本(连同其清单)以及指向它的源 dist-tag;目标软件包不存在时会创建,没有 `latest` 标签时会加上,并重新生成它的 packument。 |
| rpm | 软件包;仓库的元数据被标记为陈旧并重新生成。源仓库的签名密钥从不复制。 |
| terraform | 模块版本,或某个 provider 平台的 zip,作为引用同一 blob 的一行。请晋升一个 provider 版本的全部平台:仓库会用它所持有的平台来提供该版本。 |

客户端从数据库读取的索引(cargo、conan、conda、docker、go、helm、maven、nuget、pypi、rubygems)无需重新生成;带有生成式索引文件的格式(deb、maven 元数据、npm packument、rpm)会在晋升提交后立即由其后台工作进程刷新。

### 目标仓库中应用的规则

- **冲突。** 晋升从不覆盖。已存在且内容相同的条目会被跳过,因此重复晋升是安全的(响应中的 `existing`)。坐标相同但内容不同时返回 `409 artifact_conflict`;当目标启用了[不可变发布](../operations/trash.md#不可变发布)且该版本属于发布版本时,返回 `409 immutable_release`。管理员可以发送 `?force=true` 来替换这类内容,包括不可变仓库的已发布版本(与[删除和覆盖](../operations/trash.md#不可变发布)使用的是同一个覆盖开关):冲突的目标行会被移到目标的[回收站](../operations/trash.md),在保留期到期前可恢复,晋升过来的行则取而代之。它们会列在响应的 `replaced` 中,并计入审计条目和 Webhook。
- **回收站。** 目标回收站中的条目不计算在内:会在它们旁边创建一个有效副本。
- **配额。** 新的制品和字节计入目标仓库的[配额](cleanup-and-quotas.md);放不下时返回 `507 quota_exceeded`。已存在的条目和已由目标引用的 blob 不计费。
- **许可证策略。** 目标的[许可证策略](../security/scanning.md#阻止许可证)会针对被复制的软件包进行评估;`block` 策略会返回 `403 LICENSE_BLOCKED`。
- **隔离。** 在源仓库中被隔离的条目会被拒绝,返回 `403 ARTIFACT_QUARANTINED`。
- 已不存在的源制品(自捆绑包构建以来被删除、移入回收站或彻底清除)返回 `409 artifact_missing`。

层引用尚未建立索引的 docker 镜像(由仓库的 GC 记录),或在晋升期间标签发生变化的镜像,会返回 `409 conflict`:请稍后重试。错误体会指出有问题的条目(`sha256` 和路径)。不支持或不匹配的格式返回 `400 validation_failed`。

### 试运行

在请求里加上 `"dry_run": true`(或运行 `oa promote --dry-run`),就能在实际执行前了解一次晋升会产生什么结果。服务端会走完整个晋升流程,然后回滚:阶段顺序、该阶段的[必需检查](#必需检查)、你的权限、目标中的冲突和不可变发布、隔离、许可证策略以及配额。它会以真实晋升会给出的错误失败(例如 `409 artifact_conflict`),否则返回 `200`,带 `"dry_run": true` 以及一次晋升的计数和逐条目列表。不复制、不记录、不计配额、不审计、也不发 Webhook,捆绑包停留在原阶段。此时 `promotion` 只列出会记录的内容(`bundle_id`、`from_stage`、`to_stage`、`target_repo_id`、`item_count`),没有 id、状态或时间。

试运行需要与晋升相同的权限。配额检查仅供参考:在真正晋升之前可能有另一次上传填满仓库;`?force=true` 会照常生效,因此管理员能看到强制晋升会替换掉哪些内容。

### 响应与副作用

返回 `200`,内容为 `{"promotion": {...}, "copied": N, "existing": N, "replaced": N, "items": [...]}`。`copied` 和 `existing` 统计的是制品数量(一个条目可能对应多个,例如一个 npm 版本或一个 docker 镜像);`items` 的每一项都带 `sha256`、`artifact_path`、`format` 以及 `copied`、`existing`、`replaced` 三个制品列表(`name`、`version`、`path`、`sha256`、`size`)。同一条记录会由 `GET .../promotions` 列出(`status: success`、`completed_at`、`item_count`、`notes`)。

创建、封存和归档捆绑包会以 `bundle.created`、`bundle.sealed`(详情中会写 `unsigned`,或标明为清单签名的 GPG 密钥指纹)和 `bundle.archived` 写入[审计日志](../operations/monitoring.md#审计日志)。成功的晋升会以 `bundle.promoted` 写入[审计日志](../operations/monitoring.md)(仓库:目标),并向目标仓库的和全局的 Webhook 发出 [`bundle.promoted` Webhook 事件](../operations/webhooks.md)。

```sh
curl -X POST HOST/api/v1/bundles/shop/2.4.0/promote -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"to_stage":"prod","target_repo":"releases","notes":"Release 2.4.0"}'
```

先在请求体里加上 `"dry_run":true` 检查一遍。

## 对其他功能的影响

- [清理策略](cleanup-and-quotas.md)会跳过 blob 被任一捆绑包条目引用(按 SHA-256)的软件包,不论捆绑包处于什么状态。
- 作为捆绑包条目来源(或晋升记录目标)的仓库无法删除:`DELETE /api/v1/repository/{repo}` 返回 `409`。请先删除草稿捆绑包或移除该条目;已封存和已归档的捆绑包不能删除或编辑,因此这样的仓库将一直无法删除。
