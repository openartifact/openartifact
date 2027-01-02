<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 160b7e1ba61b063c85372fc175384e442529318367fda3aecdbb4be484337b20 -->

# 安全问题汇总

> 简体中文 · [English](../../security/findings.md)

用这一页,在一个列表里查看你的[扫描](scanning.md)在所有仓库中发现的内容,涵盖全部四种发现项:漏洞、许可证、机密和 AI 分析。本页还介绍面向管理员的健康状态汇总,以及按仓库的仅计数汇总。这些路由读取已存储的扫描结果,从不启动扫描。

```sh
curl -sS -H 'Authorization: Bearer <TOKEN>' \
  'HOST/api/v1/security/findings?type=vuln&severity=critical&limit=20'
```

| 路由 | 谁能看 | 返回 |
|---|---|---|
| `GET /api/v1/security/findings` | 全局管理员、项目维护者和所有者、`security_read` 持有者 | [发现项列表](#发现项列表) |
| `GET /api/v1/security/findings/summary` | 同上 | 相同范围内按类型的计数 |
| `GET /api/v1/security/findings/export` | 同上 | [CSV、JSON 或 VEX](#导出) |
| `GET /api/v1/security/health` | 全局管理员 | [扫描器与集成的健康状态](#健康状态) |
| `GET /api/v1/repositories/{name}/security/summary` | 任何能读取该仓库的人 | [仅计数](#仓库汇总) |

## 谁能看到什么

- **全局管理员**能看到每个仓库的发现项。
- **项目维护者和所有者**能看到他们持有其中某个角色的项目下、各仓库的发现项,除此之外没有别的。这里说的是生效角色:已记录的所有权、成员关系和用户组授权。
- **[`security_read`](rbac.md#读取安全结果) 权限操作的持有者**能看到其目标匹配的仓库的发现项，再加上他们维护的仓库。范围限定到此类目标的令牌同样可用。
- 没有 `security_read` 的**开发者、查看者、没有项目角色的用户、匿名调用者、部署令牌和项目令牌服务账号**，以及范围中不含它的受限令牌，在发现项路由上得到 `403 forbidden`。他们可以通过[仓库汇总](#仓库汇总)读取自己有读权限仓库的计数。
- `/security/health` 需要全局 `manage` 权限;维护者会得到 `403`。

范围在查询内部应用。`repo` 和 `project` 筛选器只能收窄它,绝不会放宽它:请求范围外的仓库会返回空列表,而不是错误。

## 什么算一个发现项

一个发现项是**每一条已存储的扫描结果一行**,也就是每个软件包版本和每种类型一行,而不是每个 CVE 一行。要查看各个漏洞,请打开该行的扫描(`GET …/vuln/scans/{id}` 及等同的路由)。没有报告任何内容的结果不算发现项,不会被列出或计数,除非其制品已被隔离。

客户端已无法获取的制品,其发现项同样不会被列出或计数:回收站中的软件包文件、已被清除的文件、摘要下已没有存活标签或清单的 Docker 镜像(标签已移除、清单已被垃圾回收)。已存储的扫描结果会保留以供审计,从回收站恢复制品后其发现项会重新出现。若发现项的制品是无法与已存储文件核对的 `name@version` 坐标,则仍会列出。

| 类型 | 什么情况下算发现项 | 计数 |
|---|---|---|
| `vuln` | 扫描发现至少一个漏洞,或该制品的任何一次漏洞扫描处于隔离状态 | 已存储的 critical、high、medium 和 low 计数。只有制品最新的一次扫描才计数:一个被多组扫描器扫描过的制品只算一个发现项 |
| `license` | 阻断性的[许可证策略](scanning.md#阻止许可证)隔离了它,或管理员在这种隔离之后批准了它,或它的许可证不是 SPDX 表达式 | 一次阻断性隔离算一个 high;每个未解决的许可证算一个 low |
| `secret` | 扫描发现至少一个机密,或它被隔离 | 每个机密按其严重程度计一个;未知严重程度按 low 计 |
| `ai` | 分析建议隔离,或需要许可证审查 | 一条建议隔离算一个 high,一次许可证审查算一个 medium |

该行的 `severity` 是它最严重的非零计数(`critical`、`high`、`medium`、`low`);当所有计数都为零时是 `none`。`counts` 携带全部四个数字。

`status` 是以下之一:

- `quarantined`:结果的隔离标记已置位。对漏洞发现项,只要该制品的任意一次扫描被隔离即为此状态,因为每一次都会阻止下载,即使其他扫描器之后的扫描没有问题。AI 发现项永远不会是 `quarantined`:AI 建议不会隔离任何东西。
- `suppressed`:一个漏洞结果,其每一个漏洞都有 [VEX](sbom.md) 决策 `not_affected` 或 `fixed`;或是管理员批准过的许可证结果。
- `open`:其他所有情况。

从[供应商 VEX 数据源](vex-feeds.md)导入、或从[联邦对等节点](../operations/federation.md#共享-vex-决策)接管的声明,与管理员决策同样计数。因此供应商的 `not_affected` 也会抑制该发现项。声明的[来源](sbom.md#决策的来源)说明它是哪一种。

`vex_status` 出现在有 VEX 决策的漏洞发现项上。它是最不接近解决的那个:`affected`、`under_investigation`、`fixed` 或 `not_affected`。

## 发现项列表

`GET /api/v1/security/findings` 返回 `{findings, has_more, next_cursor}`。

一个发现项有这些字段:

- `id`、`type`、`repository`、`format`、`artifact_id`
- `package_name` 和 `package_version`
- `path`:代理仓库缓存的文件在列表中的路径
- `severity` 和 `counts`(`critical`、`high`、`medium`、`low`)
- `title`、`scanner`、`status`、`quarantined`、`scanned_at`
- `vex_status`,设置时出现
- `metadata_only`:代理缓存的版本只有元数据文件时为 `true`([见下](#仅元数据的版本与缓存来源));其他类型始终为 `false`
- `untagged`:没有标签指向的 Docker 镜像的发现项为 `true`([见下](#无标签镜像));其他格式始终为 `false`

字段说明:

- Docker 镜像的发现项用指向所扫描摘要的标签来显示:`repository/image` 和标签。当不再有任何标签指向该摘要时(例如 `latest` 被再次推送),`package_version` 是摘要,`package_name` 是该清单推送到的镜像。收件箱会缩短摘要,并链接到该镜像。
- 从软件包页面启动的扫描会把软件包行 id 记为 `artifact_id`。列表会把它解析为软件包的名称和版本。如果软件包已不存在,两者都为空。id 永远不会被当作名称返回。
- 代理仓库按路径(`pool/main/c/curl/curl_7.88.1-10_amd64.deb`)列出缓存的文件,且不带版本。`path` 指明该文件,收件箱会链接到它的页面。`package_name` 和 `package_version` 保持扫描所记录的值。如果扫描只记录了缓存文件的 id,则 `package_name` 是该路径,`package_version` 为空。
- `title` 说明发现了什么:最严重漏洞的 id、未解决的许可证(否则是许可证)、最严重机密的描述,或 AI 备注的第一行(至多 160 个字符)。

| 查询 | 含义 |
|---|---|
| `type` | 以逗号分隔的 `vuln`、`license`、`secret`、`ai` 列表;默认全部四种 |
| `repo` | 仅此仓库(按名称) |
| `project` | 仅此项目的仓库(按名称) |
| `severity` | `critical`、`high`、`medium` 或 `low`:最严重程度**正好**是该值的发现项,所以数字与[汇总](#汇总)一致 |
| `status` | `open`、`quarantined` 或 `suppressed` |
| `q` | 与 `name@version` 和仓库名称匹配的文本(至多 255 个字符) |
| `sort` | `severity`(默认)或 `priority`:[利用优先级](exploit-signals.md#优先级)在前,然后是通常顺序 |
| `kev` | `true`:带 KEV 漏洞的漏洞发现项;`false`:没有 |
| `epss_min` | 0 到 1:最高 EPSS 评分至少为该值的发现项 |
| `priority` | `kev`、`epss`、`critical`、`high`、`medium` 或 `low`:优先级正好是该值的发现项 |
| `limit` | 页大小,默认 50,至多 200 |
| `cursor` | 上一页的 `next_cursor`;发送时要带上相同的筛选条件 |

发现项还带有 `kev_count`、`max_epss` 和 `priority`([利用信号](exploit-signals.md#字段));对于不是漏洞的发现项,它们分别是 `0`、`null` 和该严重程度。`GET /api/v1/security/exploit-feeds` 报告[数据源状态](exploit-signals.md#数据源状态)。

默认顺序是最严重程度在前,然后是最新扫描,最后是 id。把 `next_cursor` 作为 `cursor`、带上相同的筛选条件即可取下一页。未知的类型、严重程度或状态,过长的值,或格式错误的游标,都返回 `400 validation_failed`。

`severity` 筛选器是精确匹配,不同于[漏洞总览](scanning.md#跨仓库总览)的 `severity` 筛选器,后者表示"至少"。

加上 `metadata_only=true` 只列出仅元数据版本的发现项,`metadata_only=false` 则排除它们。导出和 `GET /api/v1/vuln/scans` 接受同一个参数。收件箱里有对应的"缓存内容"筛选器,并显示"仅元数据"徽标。

## 托管软件包的依赖

对于 Maven,收件箱可以把你自己的软件包所依赖的发现项,与代理缓存的其他内容区分开。当从托管仓库中的某个软件包出发、沿声明的依赖链可以到达某个版本时,该版本即被**引入**。加上 `pulled_in=true` 只列出这些发现项,`pulled_in=false` 列出其余全部(所有非 Maven 发现项都在其中);`pulled_in_by=group:artifact` 列出某个托管软件包引入的内容。两者适用于列表和导出。收件箱里有对应的筛选器。

列出的发现项可能带有 `pulled_in_by`(`repository`、`name`、`version`、`scope`、`optional`、`resolved`):引入该版本的一个托管软件包。列表上的 `pulled_in_truncated: true` 表示 `pulled_in_by` 指定软件包的依赖过多,未能完整遍历。

这是 pom 所声明的内容,而不是解析后的构建依赖树:不应用版本仲裁、排除和版本范围。版本如何解析见[依赖方](../formats/maven.md#依赖方)。不会沿经过你无法读取的仓库的链继续查找,因此某个发现项可能被你看不到的软件包引入。`pulled_in` 筛选器读取预先计算的表:新上传的内容约一分钟内出现,删除最长可能需要一小时才反映。

## 无标签镜像

没有任何标签指向的镜像就是无标签镜像:它的最后一个标签被再次推送或删除,或者它只按摘要推送过。它会留在仓库中,直到[清理](../repositories/cleanup-and-quotas.md)将其移除,客户端仍可通过摘要拉取它。它的发现项仍会列出,并带有 `untagged: true`。仍有其他标签的镜像不算无标签;只要有标签指向某个多平台镜像,它的各平台镜像就算作有标签。

加上 `untagged=false` 可排除这些发现项,`untagged=true` 则只列出它们。该参数适用于列表、汇总和导出。不带它时,API 两者都返回。

收件箱默认在列表、严重程度卡片和导出中排除无标签镜像,仪表盘的数字也是如此。卡片下方的一行文字会说明隐藏了多少条发现项。如果你按摘要部署镜像,请在"镜像标签"筛选器中选择"有标签和无标签的镜像":正在使用的镜像可能没有标签。收件箱用"无标签"徽标标记这些发现项。

## 仅元数据的版本与缓存来源

代理仓库的 OSV 重新匹配基于代理已缓存的文件。Maven 代理可能只缓存了某个版本的 `.pom`,例如构建只解析了父 POM 或 BOM,或者依赖解析器只读取了描述文件而从未获取 jar。这类版本的发现项来自描述文件:存在漏洞的代码可能从未被下载。这些发现项带有 `metadata_only: true`(有 jar 或 `.pom` 之外任何文件的版本为 `false`)。该标志跟随缓存:jar 到达后,下一次重新匹配会清除它。目前只有 Maven 版本可能是仅元数据的;完全没有 jar 的父 POM 或 BOM 也会被标记。

在代理仓库上设置 `skip_metadata_only_findings`("跳过仅含元数据的发现"设置)后,这类版本完全不记录发现项。打开它会关闭仅元数据版本的现有发现项,不产生审计条目或 webhook;关闭它则恢复这些发现项;任何一次更改都会为该仓库的生态系统安排一次完整的重新匹配。有 jar 的版本保留其发现项。

代理还会记录是谁填充了它的缓存,以便把发现项追溯到拉取该包的构建。来源是缓存条目首次填充时的信息:时间(`filled_at`)、执行者(`actor_type` 为 `user`、`token`、`anonymous`,或在没有请求时为 `system`,并带有 `username`,令牌还有 `token_id`)、`client_ip` 和 `user_agent`(最多 512 个字符)。仅当请求经过受信任的代理时才采用 `X-Forwarded-For`。之后的命中以及条目过期后的重新获取都不会改变它。在记录来源之前缓存的文件,其 `filled_at` 和 `actor_type` 为 `null`。`last_downloaded_at` 是文件最近一次被提供的时间,最多每小时刷新一次。

来源以 `cache_origin` 返回,出现在 `GET /api/v1/repositories/{name}/packages/{id}`(仅限仓库管理员)和 `GET /api/v1/repositories/{name}/vuln/scans/{id}`(管理员)中。它包含用户名和地址,所以列表和导出从不携带它。Web 界面在包的侧栏和发现项抽屉中显示它。

## 汇总

`GET /api/v1/security/findings/summary`(可选的 `repo`、`project` 和 `untagged`)返回:

```json
{
  "by_type": {
    "vuln":    {"total": 9, "critical": 1, "high": 2, "medium": 3, "low": 3, "quarantined": 4, "untagged": 2},
    "license": {"total": 0, "critical": 0, "high": 0, "medium": 0, "low": 0, "quarantined": 0, "untagged": 0},
    "secret":  {"total": 0, "critical": 0, "high": 0, "medium": 0, "low": 0, "quarantined": 0, "untagged": 0},
    "ai":      {"total": 0, "critical": 0, "high": 0, "medium": 0, "low": 0, "quarantined": 0, "untagged": 0}
  },
  "scanned_repositories": 5,
  "total_repositories": 7,
  "last_scan_at": "2026-05-06T07:08:09Z"
}
```

按类型,`critical`、`high`、`medium` 和 `low` 按最严重程度统计发现项,所以它们加起来等于 `total` 减去严重程度为 `none` 的发现项,例如最新扫描没有问题但仍被隔离的制品。`quarantined` 统计带隔离标记的发现项。`untagged` 统计[无标签镜像](#无标签镜像)的发现项,即使 `untagged` 筛选器已把它们排除在其他数字之外。每种类型都会出现,零值也会出现。

`total_repositories` 统计范围内存有制品的仓库,不包括组合仓库和空仓库。当某个仓库的至少一个制品完成(也包括部分完成)过一次漏洞、许可证、机密或 AI 扫描时,该仓库就是**已扫描**;其余的是**未扫描**。`last_scan_at` 是最后一次此类扫描完成的时间,或 `null`。

## 导出

`GET /api/v1/security/findings/export?format=csv|json|vex` 接受列表的筛选器(`type`、`repo`、`project`、`severity`、`status`、`q`、`metadata_only`、`untagged` 等;`limit` 和 `cursor` 被忽略)以及相同的范围。响应为附件。默认格式是 `json`;其他任何值都是 `400 validation_failed`。

- **csv** 每条发现项一行,列为 `type, repository, format, package_name, package_version, artifact_id, severity, critical, high, medium, low, title, scanner, status, quarantined, vex_status, scanned_at, id`,其后是 `kev_count, max_epss, priority, metadata_only, untagged`。以 `=`、`+`、`-`、`@`、制表符或回车开头的单元格会加上 `'` 前缀,这样电子表格不会对它求值。
- **json** 是 `{"findings": [...], "truncated": false}`,包含列表的发现项对象。
- **vex** 是 **漏洞**发现项的 CycloneDX VEX 文档:每个选中制品的漏洞及其 VEX 决策。`type` 筛选器被强制为 `vuln`。筛选器挑选制品,而每个制品的文档包含它的全部漏洞。出现在多个仓库中的软件包(相同的 package URL)只列出一次。

csv 和 json 至多读取 10000 条发现项,vex 至多读取 500 个制品。更大的选择会被截断,设置 `X-Export-Truncated: true`,且对于 json,`truncated` 为 `true`。收窄筛选条件即可导出其余部分。

## 健康状态

`GET /api/v1/security/health`(全局管理员)返回:

```json
{
  "scanners": [
    {"name": "osv", "ready": true},
    {"name": "trivy", "ready": false, "message": "what to do to make it ready", "docs_url": "https://…"}
  ],
  "last_scan_at": "2026-05-06T07:08:09Z",
  "scans_pending": 3,
  "scans_failed_24h": 2,
  "dependency_track": {"enabled": true, "last_push_ok": false, "last_push_at": "2026-05-06T07:08:09Z"},
  "ai": {"enabled": true},
  "unscanned_repositories": 4
}
```

- `scanners` 每个漏洞扫描器一条(`osv`、`trivy`、`grype`;见[检查扫描器就绪状态](scanner-setup.md#检查扫描器就绪状态));未就绪时会带上 `message` 和 `docs_url`。
- `scans_pending` 统计待处理或正在运行的漏洞、许可证、机密和 AI 扫描;`scans_failed_24h` 统计过去 24 小时内失败的那些。
- `last_scan_at` 是最后一次扫描完成的时间(第一次之前为 `null`),`unscanned_repositories` 是没有已完成扫描的仓库数量,如[上文所定义](#汇总)。
- `dependency_track.enabled` 是全局 [Dependency-Track](dependency-track.md) 开关。`last_push_ok` 和 `last_push_at` 描述最近一次已完成的推送(`done` 或 `failed`),在有推送之前不出现。
- `ai.enabled` 表示 [AI 分析](../integrations/ai-analysis.md)是否开启,存储设置优先于环境变量。

## 仓库汇总

`GET /api/v1/repositories/{name}/security/summary` 需要对仓库的读权限,其中包括每一个项目角色。可选的 `package_name` 把它收窄到一个软件包,`version`(仅在带 `package_name` 时有效)收窄到一个版本。`package_name` 至多 1024 字节,`version` 至多 255 字节。对于代理仓库缓存的文件,把它的路径作为 `package_name` 传入,并省略 `version`。未知仓库返回 `404`。

```json
{
  "scanned_at": "2026-05-06T07:08:09Z",
  "vuln": {"critical": 1, "high": 2, "medium": 3, "low": 4},
  "license": {"violations": 5},
  "secret": {"count": 6},
  "ai": {"quarantine_recommended": 7, "review_required": 8},
  "quarantined": true
}
```

它**只携带数字、一个时间和一个标志**:没有软件包名称,没有漏洞 id,没有标题,所以查看者不看发现项也能了解仓库的状况。`vuln` 汇总该仓库各结果的计数;`license.violations` 统计许可证发现项,`secret.count` 统计机密发现项,`ai` 统计两种 AI 结果。选择中至少有一个结果被隔离时,`quarantined` 为 `true`。`scanned_at` 是选择中最后一次完成的扫描,没有扫描过任何内容时为 `null`。

匿名调用者可以对公开仓库读取它,与仓库本身适用的规则相同。
