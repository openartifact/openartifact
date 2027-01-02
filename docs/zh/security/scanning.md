<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 653f7e698a4b51cf7ea2892b50af9712a45144f9556c0639b34363056f298deb -->

# 扫描、许可证与隔离

> 简体中文 · [English](../../security/scanning.md)

用这一页扫描软件包里的漏洞、机密和许可证,导出结果,并阻止被标记制品的下载。扫描器和本地 OSV 镜像各有自己的页面:[扫描器设置](scanner-setup.md)和 [OSV 镜像](osv-mirror.md)。

## 运行第一次扫描

`osv` 扫描器无需设置,只需到 `api.osv.dev` 的出站 HTTPS。你需要一个管理员令牌([RBAC](rbac.md))。

1. 启动一次扫描。服务端立刻返回 `scan_status: "scanning"`。

   ```sh
   curl -sS -X POST HOST/api/v1/repositories/REPO/vuln/scan \
     -H 'Authorization: Bearer <TOKEN>' -H 'Content-Type: application/json' \
     -d '{"artifact_id":"lodash@4.17.20","package_name":"lodash","package_version":"4.17.20","ecosystem":"npm","scanner":"osv"}'
   ```

2. 用响应里的 `id` 读取结果。重复直到 `scan_status` 为 `completed`、`partial` 或 `failed`。

   ```sh
   curl -sS -H 'Authorization: Bearer <TOKEN>' HOST/api/v1/repositories/REPO/vuln/scans/ID
   ```

3. 列出发现了内容的扫描。

   ```sh
   curl -sS -H 'Authorization: Bearer <TOKEN>' 'HOST/api/v1/repositories/REPO/vuln/scans?vulnerable=true'
   ```

用制品对外提供服务的标识符作为 `artifact_id`(最多 1024 个字符,不能有控制字符)。否则[隔离](#隔离)无法匹配它。

## 可以扫描哪些内容

扫描通过 API 启动,不在上传时运行。例外是[容器镜像 SBOM](#容器镜像):它到达时会启动一次镜像漏洞扫描。上传时唯一的检查是 action 为 `block` 的[许可证策略](#阻止许可证),它会拒绝软件包元数据声明了被阻止许可证的上传。所有扫描端点都位于 `/api/v1/repositories/{name}/…` 下,需要管理员,结果存入数据库。

| 扫描 | 输入 | 数据来源 |
|---|---|---|
| [漏洞](#漏洞扫描) | 软件包名称、版本、生态系统 | OSV,或 `trivy` / `grype` 程序([设置](scanner-setup.md)) |
| [机密](#机密扫描) | 你发送的文本或元数据 JSON | 内置规则 |
| [许可证](#许可证扫描与策略) | `artifact_id` | 已存储的软件包文件([方式](licenses.md))和制品的[属性](../repositories/properties.md) |
| [SBOM](sbom.md) | `artifact_id`、格式 | 已存储的软件包文件和 `dependencies` 属性 |
| [容器镜像](#容器镜像) | manifest 摘要 | 随镜像推送的 SBOM |

漏洞扫描按你传入的名称和版本查找。机密扫描只检查你传入的内容。

## 漏洞扫描

| 端点 | 用途 |
|---|---|
| `POST …/vuln/scan` | 启动一次扫描 |
| `GET …/vuln/scanners` | 显示哪些扫描器现在能运行、哪些不能及原因([就绪检查](scanner-setup.md#检查扫描器就绪状态)) |
| `GET …/vuln/scans` | [列出某个仓库的结果](#列出仓库的结果) |
| `GET /api/v1/vuln/scans` | 所有仓库的[总览](#跨仓库总览),最严重的在前 |
| `GET /api/v1/vuln/scans/summary` | 总览卡片用的计数 |
| `GET`、`DELETE …/vuln/scans/{id}` | 读取或删除一个结果 |
| `GET …/vuln/scans/{id}/export` | 单次扫描的发现项,格式为 [SARIF、CSV 或 JSON](#导出发现项sarifcsvjson) |
| `GET /api/v1/vuln/scans/export` | 总览筛选器选中的全部扫描的发现项 |
| `POST …/vuln/scans/{id}/quarantine` | 请求体 `{"quarantined":true}` 或 `false` |

`POST …/vuln/scan` 的请求体有以下字段:

- `artifact_id`、`package_name`、`package_version` 和 `ecosystem` 必填。
- `scanner` 为 `osv`(默认)、`trivy` 或 `grype`。
- `scanners` 是这些名字的列表,用于一次运行多个。
- 未知的扫描器名返回 `400 validation_failed`。
- 如果请求的扫描器都不[支持](#生态系统与扫描器)该 `ecosystem`,返回 `400 validation_failed`,不会存储任何扫描。只有部分扫描器支持时,扫描照常运行,并在 `failed_scanners` 中列出其余扫描器。至少一个扫描器成功时以 `partial` 结束,全部失败时以 `failed` 结束。

扫描如何运行:

- 扫描在后台运行,上限 120 秒。
- 每台服务端同时最多运行 4 次扫描。更多的请求返回 `429 too_many_scans`,带 `Retry-After: 10`。
- 结果有 `vulnerabilities`(id、摘要、严重程度、CVSS、修复版本、参考、发布日期)、计数 `vuln_count`、`critical_count`、`high_count`、`medium_count` 和 `low_count`、实际运行的 `scanner`,以及 `failed_scanners`。
- 已知的恶意软件包(id 或别名为 OSV `MAL-…` 公告)是 `CRITICAL`:这些公告本身不带严重程度。
- 升级后,第一轮 [OSV 镜像](osv-mirror.md)会为你的软件包重新评定已存储的 `osv` 发现项。
- 其他已存储的结果(没有启用镜像,或来自 `trivy`、`grype` 或导入)保持原来的严重程度,直到你重新扫描或导入。
- 多个扫描器运行时,`scanner` 会排序并用逗号连接列出它们,例如 `osv,trivy`。

### 列出仓库的结果

`GET …/vuln/scans` 返回一页结果,最新的在前,带 `page`、`per_page`、`total` 和 `has_more`。它接受这些查询参数:

- `artifact_id` 只保留某个制品的结果。多个制品就重复该参数,最多 100 个。
- `vulnerable=true` 只保留有发现项的结果。
- `page` 和 `per_page` 选择页:默认 50 条结果,最多 100 条。
- `include_vulnerabilities=true` 加上每个结果的 `vulnerabilities`。默认不包含它们,因为单个容器镜像的发现项就可能有数 MB。`GET …/vuln/scans/{id}` 始终返回它们。

### 生态系统与扫描器

`osv` 接受 `apk`(Alpine)、`cargo`、`composer`、`cran`、`deb`、`go`、`maven`、`npm`、`nuget`、`pub`、`pypi`、`rpm` 和 `rubygems`。`trivy` 和 `grype` 支持的更少:

| 扫描器 | 生态系统 |
|---|---|
| `trivy` | `cargo`、`composer`、`go`、`maven`、`npm`、`nuget`、`pub`、`pypi`、`rubygems`;Debian、Ubuntu、RHEL 和 Amazon Linux 发行版的 `deb` 和 `rpm`;Alpine 发行版的 `apk`;`helm` 用于检查 [chart 的设置](#helm-chart) |
| `grype` | `cargo`、`composer`、`go`、`maven`、`npm`、`nuget`、`pub`、`pypi`、`rubygems`;发行版已知时的 `deb` 和 `rpm`;Alpine 发行版的 `apk` |

发行版如何确定见 [Debian 与 RPM 软件包](#debian-与-rpm-软件包)。两个扫描器都只检查你指定的那一个软件包,不检查它的依赖。

`osv` 只需要到 `api.osv.dev` 的出站 HTTPS,除非启用了[本地 OSV 镜像](osv-mirror.md)且其中已有数据。发布镜像不含 `trivy` 或 `grype`;见[扫描器设置](scanner-setup.md)。选择了未安装、或还没有数据库的扫描器的扫描会记录为失败,并带一条 `scan_error` 告诉你该怎么做。

### Alpine 软件包

Alpine 按发行版和源软件包发布安全公告,因此无论用哪个扫描器,扫描 `apk` 软件包都需要这两项:

- **发行版**:`3.2` 到 `3.25`。容器镜像里是 Package URL 的 `distro` 限定符(`distro=3.20.3`、`distro=alpine-3.20.3`)。托管或代理的 `apk` 仓库里是路径的分支(`v3.20/main/x86_64` 中的 `v3.20`)。
- **源软件包**:`libssl3` 这样的子包,其公告记在 `openssl` 名下。镜像里取自 `upstream` 或 `origin` 限定符(Trivy 的源软件包声明也会读取),托管仓库里取自软件包元数据,代理里取自该目录缓存的 `APKINDEX.tar.gz`。

版本按 `apk` 的规则比较,包括 `-rN` 修订号。

下列软件包不被扫描,也绝不算作干净:发行版未知或不在覆盖范围内(`edge`、`latest-stable`、比上面列表更新的发行版、其他名称的分支)、代理缓存的索引不再列出该文件,或它不是 Alpine 软件包(Wolfi 和 Chainguard 软件包有自己的公告,OpenArtifact 不读取)。镜像扫描里这些软件包计入 `scan_error`;单独扫描这样的软件包会失败并说明原因。软件包只与其自身发行版的公告匹配。

手动扫描已存储的 `apk` 文件时,使用列表给出的 `artifact_id`、`package_name` 和 `package_version`(代理缓存的文件不列版本,请填文件名里的版本)。

### Helm chart

Helm chart 没有安全公告。生态系统为 `helm` 的扫描检查 chart 本身是否有不安全的设置,例如特权容器或权限过大的角色。只有 `trivy` 能做这项检查;请求中的其他扫描器会被忽略。

```bash
curl -X POST "$OA_URL/api/v1/repositories/charts/vuln/scan" \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d '{"ecosystem":"helm","artifact_id":"<listing id>","package_name":"cert-manager","package_version":"v1.14.2","scanners":["trivy"]}'
```

- `artifact_id` 是该 chart 在软件包列表中的 `id`,托管仓库和代理仓库都可以。id 与你指定的 chart 不符时返回 `400 validation_failed`。代理缓存的 chart 在列表中没有版本;请填写 chart 的名称和版本,或只填列表中的名称并省略 `package_version`。
- chart 用默认值渲染。只有其他值才会产生的设置不会被检查。
- 每个未通过的检查是一个发现项:检查 id(`KSV-0017`)、严重程度、修复方法以及未通过的模板:只列出前三个的名称,其余以数量表示(`and 2 more`)。它没有 CVSS 分数,也没有修复版本。
- 在严重程度计数、总览、导出和[门禁](#面向流水线的门禁)中,这些发现项与漏洞同样计数。许多 chart 都有未通过的 `HIGH` 或 `CRITICAL` 检查,因此设置门禁之前请先查看结果。
- 使用的是已安装的 `trivy` 内置的检查。扫描既不需要它的漏洞数据库,也不需要网络。
- 无法读取的 chart,或用默认值渲染不出任何内容的 chart(库 chart,或有必填值的 chart),记为扫描失败,绝不会记为干净。
- chart 部署的镜像不在此扫描范围内。请把它们作为[容器镜像](#容器镜像)扫描。

### 利用信号

每个漏洞和每个结果行还带有 CISA KEV 和 FIRST EPSS 信号(漏洞上的 `kev`、`epss`、`priority`,结果行上的 `kev_count`、`max_epss`),列表可以按它们排序和筛选。见[利用信号](exploit-signals.md)。

### Debian 与 RPM 软件包

一个 `deb` 或 `rpm` 软件包属于某个发行版,`grype` 和 `trivy` 按该发行版的安全公告来匹配它。没有发行版信息时,`grype` 完全不报告匹配,看起来就像一个干净的软件包。例如,`openssl 3.0.11-1~deb12u2` 在 `debian-12` 下得到 49 个匹配,没有发行版信息时为 0 个。

服务端会推算出发行版;请求不需要额外字段。它按顺序使用这些来源。

| 软件包 | 发行版来自 |
|---|---|
| `deb` | 版本里的发行版标记,其次是仓库发行版的名称 |
| `rpm` | release 里的发行版标记,从已存储的软件包读取 |

对一个 `deb`:

- Debian 的公告记在源软件包名下,例如 `libssl3` 的公告在 `openssl` 名下,因此每个扫描器都按源软件包及其版本查找。它们在镜像里取自 `upstream` 限定符(Trivy 的源软件包声明也会读取),在托管仓库里取自软件包的 `Source` 字段。没有这些信息时(例如代理缓存的文件),使用软件包自身的名称和版本,可能会漏掉公告。
- 版本里的发行版标记优先:`+deb12u1` 或 `~deb12u1` 是 Debian 12,`~bpo12+1` 是 Debian 12 backports,`ubuntu0.22.04.1` 或 `~22.04.1` 是 Ubuntu 22.04。
- 否则,当软件包所在的发行版是 `bookworm` 或 `jammy-security` 这类发行版代号时,以它为准。`artifact_id` 必须是该软件包的 id。
- 像 `stable`(也是上传时的默认值)这种名字,或你自己取的名字,不说明任何发行版信息。
- 已知的 Debian 代号:`stretch`、`buster`、`bullseye`、`bookworm`、`trixie`、`forky`。已知的 Ubuntu 代号:`trusty`、`xenial`、`bionic`、`focal`、`jammy`、`noble`、`plucky`、`questing`、`resolute`。

对一个 `rpm`:

- `.el9` 或 `.el9_2` 是 RHEL 9(CentOS、Rocky 和 AlmaLinux 的软件包也带它),`.fc39` 是 Fedora 39,`.amzn2` 和 `.amzn2023` 是 Amazon Linux。
- 当 `artifact_id` 是它的 id 时,release 和 epoch 来自已存储的软件包。
- 没有已存储的软件包时,把 `package_version` 传成 `[epoch:]version-release`。

保留 epoch。对 `openssl 3.0.7-24.el9` 来说,不带 `epoch=1` 时 `grype` 找到 97 个匹配,带上则找到 76 个;多出来的那些已经修复。`deb` 把 epoch 放在版本里(`2:9.0.1378-2`)。

发行版未知时:

- `grype` 和 `trivy` 由 `osv` 代替。扫描既不被拒绝,也不被报为干净。
- `osv` 在整个生态系统里按名称和版本匹配,所以它报告的漏洞可能比带发行版信息的扫描更多。
- `scanner` 字段指出真正运行的扫描器。请求 `grype` 得到 `osv`;请求 `grype` 和 `trivy` 得到 `osv,trivy`。
- 只请求 `osv` 的扫描不受影响。

`trivy` 不支持 Fedora。对 `trivy` 而言,`osv` 会代替 Fedora 的 rpm,而 `grype` 仍然扫描它。

已存储的扫描不保留它当时匹配的发行版。报告和导出用通用的 Package URL 来指代 deb 或 rpm,例如 `pkg:generic/openssl@3.0.11-1?ecosystem=deb`。

### 容器镜像

docker 仓库按镜像推送时附带的 SBOM 扫描,而不是按软件包名称:SBOM 如何被接收见[容器镜像 SBOM](sbom.md#容器镜像-sbom)。SBOM 到达时,OpenArtifact 会启动一次镜像扫描。

自动扫描使用 `osv`,除非你为整个服务器选择了其他扫描器:

```sh
OPENARTIFACT_IMAGE_SCANNERS=trivy   # osv(默认)、trivy、grype,或列表,例如 osv,trivy
```

对应的 YAML 键是 `scanners.image`。名称未知或列表为空时,服务器不会启动。`trivy` 和 `grype` 需要[扫描器设置](scanner-setup.md)。未就绪的扫描器不会由 `osv` 代替:它会记录为[扫描器失败](#扫描器失败)(`scanner_unavailable` 或 `scanner_db_unavailable`)。

如果 SBOM 没有表明某个 `deb` 或 `rpm` 的发行版(或 `trivy` 遇到 Fedora 的 rpm),则改由 `osv` 匹配,见 [Debian 与 RPM 软件包](#debian-与-rpm-软件包)。镜像扫描的 `scanner` 字段仍显示所选的扫描器,而 `scan_error` 会说明 `osv` 代替每个扫描器扫描了多少个软件包,扫描完成时也是如此:`scanned with osv instead (distribution release unknown or not supported): 12 trivy`。

你也可以用管理员自己启动一次扫描:

```sh
curl -sS -X POST -H 'Authorization: Bearer <TOKEN>' -H 'Content-Type: application/json' \
  HOST/api/v1/repositories/REPO/vuln/scan \
  -d '{"ecosystem":"docker","artifact_id":"sha256:<manifest digest>","scanners":["osv"]}'
```

`artifact_id` 是 manifest 摘要,也是[隔离](#隔离)阻止的东西。不使用 `package_name` 和 `package_version`。没有已接收 SBOM 的镜像返回 `422 no_sbom`。扫描会像扫描单个软件包那样,逐个查询 SBOM 里的每个软件包,并把发现项连同受影响的 `package`(`name@version`)一起存储。它像其他扫描一样结束:结果被存储,Webhook 事件触发(`scan.completed`、`vulnerability.found`),扫描钩子运行。

SBOM 的每个 Package URL 类型都会映射到一个生态系统:

| Package URL 类型 | 扫描为 | 说明 |
|---|---|---|
| `npm`、`pypi`、`maven`、`cargo`、`gem`、`nuget`、`golang` | npm、PyPI、Maven、crates.io、RubyGems、NuGet、Go | 启用[OSV 镜像](osv-mirror.md)时由它回答,否则由 `api.osv.dev` 回答 |
| `composer` | Packagist | 仅 OSV |
| `deb` | Debian | `distro` 限定符或版本里的发行版标记为 `grype` 和 `trivy` 选定发行版;`upstream` 指明源软件包;`osv` 按源软件包和版本匹配 |
| `rpm` | RPM | `distro` 限定符,或发行版的 `.elN` / `.fcN` / `.amznN` 标记;`epoch` 限定符 |
| `apk` | Alpine | `distro` 限定符选定发行版,`upstream` 或 `origin` 指明源软件包;[Wolfi、Chainguard、`edge`](#alpine-软件包)和未知发行版不扫描 |
| 其他所有类型 | 不扫描 | 导入能覆盖它的扫描器的结果(见下) |

未被扫描的组件绝不算作干净:扫描会在 `scan_error` 里列出它们(`not scanned (no scanner covers them): 12 apk, 3 none`,此处为 Wolfi 软件包;其中 `none` 是没有 Package URL 的组件)。当 SBOM 里没有任何软件包能被扫描时,扫描为 `failed`。镜像扫描在 20 分钟后超时。

### 导入扫描结果

在别处运行过的扫描器(CI 里的 Trivy 或 Grype、Konflux 的扫描任务)可以改为上报它的结果:

```sh
curl -sS -X POST -H 'Authorization: Bearer <TOKEN>' -H 'Content-Type: application/json' \
  HOST/api/v1/repositories/REPO/vuln/scans/import \
  -d '{"format":"sarif","digest":"sha256:<manifest digest>","scanner":"trivy","result":<the SARIF document>}'
```

该调用需要对仓库的 **write** 访问,所以部署令牌也能发起。`format` 是以下之一:

| 格式 | 输入 |
|---|---|
| `sarif` | SARIF 2.x。结果的严重程度取自结果或其规则的 `security-severity` 分数,其次是规则标签里的严重程度词,最后是 SARIF 的 `level`。规则帮助或消息里的 `Fixed Version: x` 行会变成 `fixed_in`。 |
| `osv-scanner` | `osv-scanner` 的 JSON 输出 |
| `oa` | `{"vulnerabilities":[{"id","severity","summary","cvss","fixed_in","package","references","aliases"}]}` |

请求体上限为 32 MiB、50 000 条发现项。某个列表(各 run 的规则或结果、软件包、漏洞)中条目超过 50 000,或 JSON 值超过 4 000 000 个的结果会被拒绝。结果按该摘要的一次已完成扫描存储,扫描器名为 `external:<scanner>`(不带 `scanner` 时为 `external:<format>`),所以门禁、隔离、导出和 Webhook 都把它当作本服务端的一次扫描。无法读取的文档返回 `422 invalid_scan_result`;不包含已完成扫描结果的文档也一样:缺少该格式的列表(`vulnerabilities`、`results`,或 `runs` 且每个 run 都有 `results`)、SARIF 的 run 带有 `executionSuccessful: false`,或者发现项没有 ID。没有发现任何问题的扫描应带有空列表。门禁使用该摘要已运行过的最新一次扫描(任一扫描器)。尚未运行的扫描(仍在进行的首次扫描,或在等待空闲扫描槽位的扫描)仅在该摘要没有其他扫描时才被采用。

### 面向流水线的门禁

两个只读端点向流水线给出通过或未通过。两者都只需对仓库的 **read** 访问,所以读令牌或对公开仓库的匿名调用都可以。

`GET /api/v1/repositories/{name}/vuln/scans/{id}/gate` 按[利用条件](exploit-signals.md)(`kev`、`epss_min`、`min_priority`;至少需要一个)检查一次已存储的扫描,返回 `pass`、`failed` 发现项、`reason`,以及 `checks` 里的一条记录。

`GET /api/v1/repositories/{name}/gate?digest=sha256:<hex>` 是对单个镜像的裁决:

```json
{"pass":false,"reason":"quarantine: the image is quarantined","digest":"sha256:...","scan_status":"completed",
 "scan_id":"...","checks":[{"name":"vulnerabilities","pass":true,"detail":"..."},{"name":"quarantine","pass":false,"detail":"..."}]}
```

| 检查项 | 通过条件 |
|---|---|
| `vulnerabilities` | 该摘要已运行过的最新一次扫描为 `completed`,且没有发现项满足条件;没有 `kev`、`epss_min` 或 `min_priority` 时,条件为 `min_priority=high` |
| `license` | SBOM 中没有任何软件包违反阻止型[许可证策略](#许可证扫描与策略);每个软件包按它自己的许可证检查,没有许可证的软件包不违反任何策略。`detail` 列出违反的软件包(最多 5 个);有阻止型策略但没有 SBOM 时该检查不通过 |
| `quarantine` | 该镜像未被[隔离](#隔离) |
| `attestations` | 该镜像至少有一个签名或证明,且没有一个验证失败;仅在证明索引可用时报告 |

在该摘要还没有任何扫描完成时,`vulnerabilities` 检查不通过:此时 `scan_status` 为 `pending`(等待空闲的扫描槽位)或 `scanning`。扫描为 `partial` 或 `failed` 时同样不通过。只有当镜像完全没有扫描时,`scan_status` 才为 `none`。

只有当每个检查都通过时 `pass` 才为 true,`reason` 指出第一个不通过的。门禁不通过时仍返回 HTTP 200。CLI 封装了这两个调用:当 `pass` 为 false 时,`oa gate REPO --digest sha256:<hex>` 以退出码 1 结束。

### 跨仓库总览

`GET /api/v1/vuln/scans`(管理员)列出每个仓库的扫描。筛选到漏洞的 **安全** 收件箱(`/security?type=vuln`)显示同样的数据。

行是不含发现项的摘要:仓库名称和格式、软件包、计数、状态、扫描器和隔离标记。用 `GET …/vuln/scans/{id}` 读取发现项。顺序是固定的:最严重的发现项在前,然后是高、中、低,最后按最新排序。

| 查询参数 | 含义 |
|---|---|
| `repo` | 仅这个仓库(按名称) |
| `severity` | `critical`、`high`、`medium` 或 `low`:至少有一个该严重程度**或更严重**发现项的扫描 |
| `status` | `completed`、`partial`、`failed` 或 `scanning`(待处理或运行中) |
| `scanner` | `osv`、`trivy` 或 `grype`;由多个扫描器运行的扫描每个都算匹配 |
| `quarantined` | `true` 或 `false` |
| `sort` | `severity`(默认)或 `priority`([利用优先级](exploit-signals.md#优先级)在前) |
| `kev` | `true`:存在 KEV 漏洞的扫描;`false`:没有 |
| `epss_min` | 0 到 1:最高 EPSS 评分至少为该值的扫描 |
| `priority` | `kev`、`epss`、`critical`、`high`、`medium` 或 `low`:优先级正好是该值的扫描 |
| `limit` | 每页大小,默认 25,最多 100 |
| `cursor` | 上一页的 `next_cursor`;随它一起发送相同的筛选条件(以及 `sort`) |

行还带有 `kev_count`、`max_epss` 和 `priority`;见[利用信号](exploit-signals.md#字段)。

响应为 `{scans, has_more, next_cursor}`。把 `next_cursor` 作为 `cursor`、带上相同的筛选条件即可取下一页。未知的筛选值或格式错误的游标返回 `400 validation_failed`。

`GET /api/v1/vuln/scans/summary[?repo=NAME]` 返回 `{total, completed, partial, failed, scanning, quarantined, severity_at_least: {critical, high, medium, low}}`。`severity_at_least.high` 统计有严重或高发现项的扫描,与 `severity` 筛选器相同。

### 扫描器失败

无法产出结果的扫描器绝不会被报成"没有漏洞"。先看 `scan_status`:

| `scan_status` | 含义 |
|---|---|
| `completed` | 每个请求的扫描器都运行了 |
| `partial` | 请求了多个扫描器,其中一些失败了 |
| `failed` | 没有扫描器产出结果 |

- `completed` 时,`vulnerabilities` 保存去重后的发现项。共享一个 id 或别名的发现项算作一个:OSV 的 `GHSA-…` id 和它列为别名的 `CVE-…` 是同一个发现项。
- 合并后的发现项保留第一个扫描器的 id,以及最高的严重程度和 CVSS 评分。其他 id 归入 `aliases`,参考和 CWE 合并。
- `partial` 时,`vulnerabilities` 保存已运行扫描器的发现项,`failed_scanners` 指出其余那些。
- `failed` 时,`vulnerabilities` 为空,计数为 0。那表示*未扫描*,不是*干净*。

对 `partial` 和 `failed` 结果,`scan_error` 把每个失败的扫描器列为 `<scanner>: <reason>`,用 `; ` 分隔。例如:`trivy: scanner is not available on the server (scanner_unavailable), setup guide: <url>; osv: scan timed out`。原因来自一个固定的集合。响应绝不包含命令行、路径、stderr 或上游响应体;那些只写入服务端日志。

| 原因 | `scan_error` 原因 |
|---|---|
| `trivy`/`grype` 未安装或无法启动 | `scanner is not available on the server (scanner_unavailable), setup guide: <url>` |
| `trivy`/`grype` 已安装但其漏洞数据库尚未下载,或 CLI 报告数据库缺失/损坏 | `scanner vulnerability database is not ready (scanner_db_unavailable), setup guide: <url>` |
| 达到 120 秒上限 | `scan timed out` |
| 扫描被取消 | `scan was canceled` |
| CLI 以错误退出 | `scanner exited with an error` |
| CLI 或 OSV 打印了不是有效 JSON 的内容 | `scanner output could not be parsed` |
| CLI 打印超过 32 MiB | `scanner output exceeded the size limit` |
| 该扫描器不认识的生态系统 | `ecosystem is not supported by this scanner` |
| Helm chart 无法读取,或渲染不出任何内容 | `not scanned: the chart cannot be read, or renders nothing with its default values` |
| OSV 无法访问或返回非 200 | `vulnerability database request failed` |
| 其他任何情况 | `scan failed` |

Web UI 把失败的扫描显示为 *未扫描*,部分完成的扫描显示为 *部分完成*,绝不显示为干净。

MCP 工具 `get_vulnerabilities` 汇总已存储的结果,并在 `failed_scans` 里统计 `failed` 和 `partial` 的扫描([MCP](../integrations/mcp.md))。

## 导出发现项(SARIF、CSV、JSON)

漏洞和机密扫描都可以下载给其他工具用。所有导出路由都需要管理员,接受 `?format=sarif|csv|json`(默认 `json`,其他值返回 `400 validation_failed`),并返回 `Content-Disposition: attachment`。**安全** 收件箱有一个 **导出** 菜单(CSV、JSON、VEX),导出其当前筛选条件选中的全部内容(所有页,而不只是已加载的行),见[安全发现项](findings.md#导出)。SARIF 导出是下面按扫描的 API 路由。

| 导出 | 路由 |
|---|---|
| 单次漏洞扫描 | `GET /api/v1/repositories/{name}/vuln/scans/{id}/export` |
| 跨仓库的漏洞扫描 | `GET /api/v1/vuln/scans/export`,带[总览](#跨仓库总览)的 `repo`、`severity`、`status`、`scanner` 和 `quarantined` 筛选器(`limit` 和 `cursor` 被忽略;最多读取 2000 次扫描) |
| 某仓库的机密扫描 | `GET /api/v1/repositories/{name}/secrets/scans/export[?flagged=true]` |
| 单次机密扫描 | `GET /api/v1/repositories/{name}/secrets/scans/{id}/export` |

**SARIF** 为 2.1.0(`application/sarif+json`),由一个 integration 标记的测试对照官方 `sarif-schema-2.1.0.json` 校验,该测试从 OASIS 仓库获取该 schema:

- 每个扫描器一个 **run**(`osv`、`trivy`、`grype`;机密导出只有一个 run,`openartifact-secrets`)。运行了多个扫描器的扫描只存储一份合并的发现项列表,它不说明哪个扫描器发现了什么,所以它会得到一个按所有扫描器命名的独立 run(`osv+trivy`),而不是在各 run 之间重复。`partial` 扫描把它的 run 标为 `executionSuccessful: false`;失败和待处理的扫描没有发现项,也不添加。没有任何可报告的内容时,文件容纳一个空的 run。
- 每个漏洞 id(CVE/GHSA/OSV id;`helpUri` 为 `https://osv.dev/vulnerability/<id>`)或每种机密类型一个 **rule**。严重程度是结果的 `level`(严重和高的为 `error`,中的为 `warning`,低的和未知的为 `note`)以及规则的 `security-severity` 属性,后者被 GitHub 转成它的 critical/high/medium/low 标签:扫描器给出 CVSS 评分时用该评分,否则用 9.5、8.0、5.5、3.0(未知时为 0.1)。
- 每个软件包和漏洞(或机密发现项)一个 **result**,位置由相对制品路径 `<repository>/<artifact_id>`(`artifactLocation.uri`,每段做百分号编码,第 1 行)给出,并以 Package URL 作为逻辑位置(`pkg:npm/lodash@4.17.20`;没有 Package URL 类型的生态系统用 `pkg:generic/...?ecosystem=deb`),另带 `partialFingerprints["openartifact/v1"]`,即仓库、制品、软件包和漏洞 id 的哈希,这样上传同一个发现项时会与先前的匹配。
- 遵守 GitHub 的限制:rule id 最多 255 个字符(更长的会被截断并加上哈希后缀),消息最多 1024,结果最多 25000 条。如果更多,**最不严重的会被丢弃**,受影响的 run 得到 `properties.truncated: true`,响应带有 `X-Export-Truncated: true`(跨仓库导出达到 2000 次扫描上限时也会设置)。
- 机密导出只包含机密类型、描述、严重程度和制品:没有值,连脱敏后的也没有,也没有 `line_hint`。

**CSV** 每条发现项一行:漏洞用 `repository, artifact_id, package_name, package_version, ecosystem, scanner, scan_id, scan_status, vulnerability_id, severity, cvss, fixed_in, summary, published_at, references`,机密用 `repository, artifact_id, scan_id, scan_status, type, description, severity`。每个以 `=`、`+`、`-`、`@`、制表符或回车开头的单元格都加上 `'` 前缀,这样电子表格不会把安全公告摘要当公式求值。

**JSON** 就是读取路由返回的扫描(`vulnerabilities` 包含在内);跨仓库导出为 `{"scans": [...], "truncated": false}`,每个扫描上带 `repository_name`,机密导出去掉 `redacted_value` 和 `line_hint`。

### 上传到 GitHub code scanning

```sh
curl -sS -H 'Authorization: Bearer <TOKEN>' \
  'HOST/api/v1/vuln/scans/export?format=sarif&severity=high' -o openartifact.sarif

gh api repos/OWNER/REPO/code-scanning/sarifs \
  -f commit_sha="$(git rev-parse HEAD)" -f ref=refs/heads/main \
  -f sarif="$(gzip -c openartifact.sarif | base64 -w0)"
```

该 API 接受 gzip 压缩、base64 编码的文件(压缩后最多 10 MB),需要一个有 `security_events` 写权限的令牌。在 Actions 里改用 `github/codeql-action/upload-sarif`,配 `sarif_file: openartifact.sarif`。GitHub 把每个 run 显示为各自的工具;制品路径不是 GitHub 仓库里的文件,所以警报出现在 Security 标签页里,没有源码行。

### 导入到 DefectDojo

把文件按扫描类型 **SARIF** 导入(UI:*Import Scan Results*,或 `POST /api/v2/import-scan/` 带 `scan_type=SARIF` 和 `file=@openartifact.sarif`)。每个结果的 `level`、`ruleId` 和制品路径成为发现项的严重程度、标题和文件路径;用 *Reimport* 让之后的上传更新同一批发现项。

## 机密扫描

```sh
curl -sS -X POST HOST/api/v1/repositories/REPO/secrets/scan -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' \
  -d '{"artifact_id":"app-1.0.tgz","content":"<text to inspect>","metadata":{"name":"app"}}'
```

| 端点 | |
|---|---|
| `POST …/secrets/scan` | 需要 `artifact_id`;扫描 `content`(文本)和/或 `metadata`(对象) |
| `GET …/secrets/scans[?flagged=true]` | 列表;`artifact_id` 只保留一个制品的扫描,多个制品可重复该参数,最多 100 个 |
| `GET/DELETE …/secrets/scans/{id}` | 读取 / 删除 |
| `GET …/secrets/scans/export[?flagged=true]`、`GET …/secrets/scans/{id}/export` | 仓库中全部(或已标记的)扫描、或单次扫描的发现项,格式为 [SARIF、CSV 或 JSON](#导出发现项sarifcsvjson);绝不含机密值 |
| `POST …/secrets/scans/{id}/quarantine` | `{"quarantined":true\|false}`;作用于该扫描的 `artifact_id` |

结果有 `scan_status`(`clean` 或 `flagged`)、`finding_count` 和 `findings`。发现项绝不含机密本身:`type`、`description`、`severity`、`redacted_value`(始终为 `****`:不含值的任何部分,也不含其长度)以及 `line_hint`,它只指出匹配起始的行号(`line 12`),不保留任何周围文本。早期版本存储的发现项,其 `line_hint` 为空。

一段文本或一个元数据对象各自最多产出 1000 条发现项:匹配更多时,扫描器先尝试的规则(`aws_access_key`、`aws_secret_key`、`github_token` 等,按内置顺序;同一规则内按文本顺序取最前面的匹配)的发现项会被报告,其余的被丢弃,服务端记录日志 `secret scan findings truncated`。修掉展示给你的机密,再次扫描就能看到其他的。扫描本身的耗时与文本大小成线性关系。

| 规则(`type`) | 严重程度 |
|---|---|
| `aws_access_key`、`aws_secret_key`、`stripe_key`、`private_key` | 严重 |
| `github_token`、`github_oauth`、`github_app_token`、`slack_token`、`google_api_key`、`npm_token`、`docker_hub_token` | 高 |
| `generic_api_key`、`generic_password`、`jwt_token` | 中 |

规则集是内置的,不可配置。

## 许可证扫描与策略

一次扫描评估两个来源,并同时使用两者:

1. **已存储的软件包文件**,当 `artifact_id` 是某个格式的已存储软件包的 id,且该格式的文件会声明许可证时(Cargo、Ivy 描述符、Maven、npm、NuGet、PyPI、RubyGems):即软件包在自己元数据里声明的许可证。读取哪些内容、按什么顺序,见[许可证元数据](licenses.md)。
2. **制品的属性**(用 properties API 设置,见[属性](../repositories/properties.md)):`license`、`License`、`spdx_id`、`spdxId`,或以逗号分隔的 `licenses` / `Licenses`。Conan、Go、raw、Terraform 和导入的制品,以及不是已存储软件包的 id,都用这种方式记录许可证。

属性可以添加一个许可证;它无法隐藏或替代软件包文件声明的那个:当文件声明了许可证时,属性可以触犯 `denied_licenses`,但不计入 `allowed_licenses`。这适用于许可证扫描、属性变更、提升、复制和发布包;提升和复制会把所复制的每个文件的属性与目标仓库的拒绝列表进行匹配。提升对每个软件包文件和版本声明分别判定,因此某一项的允许许可证不能覆盖另一项。常见名称会归一化为 SPDX id(例如 `MIT License` → `MIT`、`Apache 2.0` → `Apache-2.0`、`gpl-3.0` → `GPL-3.0-only`);其他的按原样保留。归一化后不是 SPDX 表达式的条目(裸的 `BSD`、分类器 `BSD License`、自由文本)会列在 `unresolved_licenses` 中,并在 Web UI 里被标记:它们按原样保留,因为它们没有指明某一个许可证,所以策略只能按这段原文精确匹配它们。每个结果都带 `license_source`(`artifact`,或许可证只来自属性时的 `client_declared`)。元数据过大或有歧义的软件包文件会让扫描返回 `422 unsafe_artifact`;有阻止型策略时,无法读取的软件包文件同样如此(`422 unreadable_artifact`)。包含 `metadata` 的请求会被拒绝。

| 端点 | |
|---|---|
| `POST …/license/scan` | 请求体 `{"artifact_id":"…"}`;返回许可证、`policy_violations`(始终是数组)、`quarantined` 和 `quarantine_approved` |
| `GET …/license/scans`、`GET …/license/scans/{id}` | 结果(带 `quarantined` / `quarantine_approved`;`policy_violations` 只由 `POST …/license/scan` 返回);列表接受 `artifact_id`,用法见[上文](#列出仓库的结果) |
| `POST …/license/scans/{id}/quarantine` | 请求体 `{"quarantined":true\|false}`;手工隔离一个制品或[批准](#上传后隔离)它 |
| `GET/POST …/license/policies`、`PUT/DELETE …/license/policies/{id}` | 此仓库的策略(列表也会显示全局策略) |
| `GET/POST /api/v1/admin/license/policies` | 全局策略(作用于每个仓库) |

策略字段:`name`(必填,最长 255)、`description`、`action`(`warn` 为默认值,另有 `block`、`allow`)、`allowed_licenses`、`denied_licenses`、`enabled`。创建时省略 `enabled` 则**默认为 `false`**,禁用的策略会被忽略。

评估:当许可证里的任一标识符在 `denied_licenses` 中时,它就是一个违规;如果设置了 `allowed_licenses`,当制品没有任何许可证被允许时会报一个违规。匹配不区分大小写,并把同一个许可证版本的写法视为相同:`GPL-3.0`、`GPL-3.0-only`、`GPL-3.0+`、`GPL-3.0-or-later` 和 `GPLv3` 都匹配同一个策略条目,所以用其中任一种写法写的策略条目涵盖其他写法(`GPL-3.0` 与 `GPL-2.0` 是不同条目)。SPDX 表达式按 SPDX 的优先级求值:`AND` 比 `OR` 结合得更紧,括号分组,所以 `A AND B` 需要每个标识符都被允许,`A OR B` 只需要一个分支被允许,而 `MIT AND (Apache-2.0 OR GPL-3.0-only)` 会被 `MIT` 和 `Apache-2.0` 的允许列表接纳。带例外声明的已弃用 id,例如 `GPL-2.0-with-classpath-exception`,会匹配它基础许可证(`GPL-2.0`)的条目。不是有效表达式的文本(`MIT GPL-3.0-only`、未闭合的括号)需要其中每个标识符都被允许。用 `/`(`MIT/Apache-2.0`,旧的 Cargo 写法)、`;`、`|` 或 `,` 连接许可证的软件包元数据也会在这些字符处拆分,并且因为这样的字符串没有说明哪个许可证适用,它被当作 `AND` 处理:每个标识符都必须被允许(`MIT/GPL-3.0` 会被 `MIT` 的允许列表拒绝,被 `MIT` 和 `GPL-3.0` 的允许列表接纳),任何被拒绝的标识符都是违规。每个违规都会带 `policy_id`、`policy_name`、`action` 和 `violation` 返回。**不声明任何许可证的制品绝不违反策略**,即使对允许列表也是如此:策略匹配许可证,但不要求必须有许可证。以对象形式给出的许可证字段(`{"type": "MIT"}`,旧的 npm 和 Maven 形态)按普通字符串读取。声明的名称如果不是已知别名或 SPDX 标识符,则按原样比较:它无法匹配拒绝条目,但也不在允许列表里。

`action` 做什么:

| `action` | 许可证扫描、属性变更 | 上传 |
|---|---|---|
| `allow` | 报告违规;不做其他事 | 不评估 |
| `warn` | 报告违规;不做其他事 | 记录违规,上传照常通过 |
| `block` | 制品被[隔离](#上传后隔离) | 以 `403 LICENSE_BLOCKED` 拒绝 |

只有启用的策略才算数,仓库自己的策略与全局策略一起生效。

### 阻止许可证

当仓库有 `action: "block"` 的已启用策略时,如果软件包文件本身声明的许可证在 `denied_licenses` 中,或设置了 `allowed_licenses` 而声明的许可证没有一个被允许,上传会被拒绝。检查在元数据读取并校验之后、任何内容存储之前运行,所以被拒绝的上传不会留下任何软件包:

```http
HTTP/1.1 403 Forbidden
{"error":"upload rejected: the package license is blocked by a license policy (license GPL-3.0-only is denied)",
 "code":"LICENSE_BLOCKED","licenses":["GPL-3.0-only"],
 "policies":[{"policy_id":"…","policy_name":"no copyleft","action":"block","violation":"license GPL-3.0-only is denied"}]}
```

`licenses` 列出从软件包读取并归一化后的许可证,`policies` 列出被违反的阻止型策略。如果策略无法读取,上传会被拒绝,而不是未经检查地放行:`500`,`code` 为 `LICENSE_POLICY_UNAVAILABLE`。

许可证从上传的软件包文件本身读取,而不是从客户端对它的说法读取(细节和优先级见[许可证元数据](licenses.md));客户端自己的字段只在文件没有声明许可证时作为回退。按格式:

| 格式 | 读取许可证的位置 |
|---|---|
| Cargo | `.crate` 内 `Cargo.toml` 的 `package.license`;发布元数据的 `license` 只是回退。crate 在重复版本检查之前读取 |
| Conan、Go、raw、Terraform | 上传不带许可证:上传时不检查。把许可证设为[属性](../repositories/properties.md),就走[上传后路径](#上传后隔离) |
| Conda | `info/index.json` 里的 `license`,`.tar.bz2` 和 `.conda` 两种都读 |
| Debian | 控制文件的 `License:` 字段(很少有 `.deb` 文件带它) |
| Docker / OCI | manifest 的 `org.opencontainers.image.licenses` 注解,或该 blob 已存储在仓库中时镜像配置里的同名标签。在 manifest 推送时检查;在此之前推送的层仍作为无引用 blob 保留 |
| Helm | chart 的 `artifacthub.io/license` 注解 |
| Ivy / sbt | 上传的 `ivy.xml` 的 `<license name>`,或 `.pom` 的 `<licenses>`;模块的其他文件不检查 |
| Maven | 上传的 `.pom` 的 `<licenses><license><name>`(许可证没有名称且 URL 是规范 URL 时用 `<url>`);许可证不从父 pom 继承。被拒绝的 `.pom` 还会隔离同一 group、artifact 和版本中已经上传的同级文件(尽力而为),因为 `mvn deploy` 先发送 jar |
| npm | 发布请求体中每个版本 tarball 内 `package.json` 的 `license`(字符串或 `{"type": …}`),否则是旧的 `licenses` 数组;发布 JSON 里的 manifest 只是回退。取消发布(`-rev`)请求不检查 |
| NuGet | 根 `.nuspec` 里的 `<license type="expression">`,否则是指明某一个许可证的 `licenseUrl`(`https://licenses.nuget.org/<expression>` 或 apache.org、opensource.org 这类规范 URL)。其他任何 `licenseUrl` 都不带标识符,不检查 |
| PyPI | wheel 的 `METADATA` 或 sdist 的 `PKG-INFO`(`.tar.gz`、`.zip`):`License-Expression`,否则是一行简短的 `License:`,否则是 `License ::` 分类器。表单字段 `license_expression`、`license` 和 `classifiers` 只对没有声明许可证、或不是 wheel 与 sdist 的文件作为回退 |
| RPM | 软件包头部的 `License` 标记 |
| RubyGems | gem 的 `metadata.gz` 里的 gemspec `licenses`。在重复版本检查之前检查,所以在阻止型策略下重新推送一个版本返回 403,而不是 409 |

当仓库有阻止型策略时,无法从其文件读取自身许可证的软件包(PyPI 的 `.egg`、损坏的压缩包、无法解析的 `.pom`)会以 `422` 和 code `LICENSE_METADATA_UNREADABLE` 被拒绝,因为阻止型策略不能由客户端自己的字段来定;没有阻止型策略时这些字段就是回退。自身元数据无法安全读取的软件包(元数据文件或解压流超过大小限制,或一个压缩包里有两个候选元数据文件)会以 `422` 和 code `LICENSE_METADATA_UNSAFE` 被拒绝。名称按上文所述归一化后比较。不是已知名称或 SPDX 标识符的自由文本(Maven 的 `<name>`,例如 `Our Company License`)无法匹配拒绝列表,所以只有允许列表会拒绝它。代理缓存填充和组合仓库不是上传路径,进入时不检查;通过代理取回的制品仍可能被许可证扫描或许可证属性隔离。创建或变更策略不会重新检查已存储的制品:重新扫描它们。

### 上传后隔离

上传之后才知道的许可证(许可证扫描,或通过 `PUT`/`PATCH` 变更制品的许可证[属性](../repositories/properties.md),后者也覆盖 raw、Go、Conan、Terraform 和导入的制品)无法再拒绝任何东西。取而代之的是,当 `block` 策略被违反时制品会被**隔离**:下载返回 `403 ARTIFACT_QUARANTINED`(见[隔离](#隔离)),直到管理员批准它。

- 被隔离的制品在重新扫描和编辑其许可证属性后仍保持隔离;把许可证改成允许的内容并不能绕过阻止。只有 `POST …/license/scans/{id}/quarantine` 带 `{"quarantined":false}` 才能解除它(`true` 则是手工再次隔离)。Web UI 在 **安全** 里的许可证发现项上也有同样的 Approve 和 Quarantine 按钮(`/security?type=license`)。
- 批准会连同它获批时对应的许可证一起存储(`quarantine_approved: true`)。重新扫描相同的许可证时它保持已批准;如果之后记录的许可证不同——包括批准 `GPL-3.0-only` 之后版本写法不同,例如 `GPL-3.0-or-later`——且违反了阻止型策略,制品会再次被隔离。
- 如果属性变更已保存但策略无法求值,请求返回 `500`("properties saved, but the license policy could not be evaluated"),制品在下次扫描前不会被隔离。
- 隔离按扫描的 `artifact_id` 匹配,与其他扫描类型完全一样,所以要用制品对外提供服务的标识符来扫描。
- [AI 分析](../integrations/ai-analysis.md)建议的许可证仅供参考,不会按策略评估。

## SBOM 与 VEX

SBOM 的生成、格式、下载和 VEX 文档见 [SBOM 与 VEX](sbom.md)。

## 隔离

隔离一个漏洞、机密或许可证扫描结果会让服务端拒绝该制品的下载。这在每种包格式、托管、代理缓存和 API 下载路径上都适用:

```http
HTTP/1.1 403 Forbidden
{"error":"artifact is quarantined","code":"ARTIFACT_QUARANTINED"}
```

代理或组合仓库改为返回[阻止原因约定](../repositories/hosted-proxy-group.md#被阻止的下载):`403`,响应头 `X-OA-Block-Reason: quarantine`(只有许可证结果持有该制品时为 `license`),以及响应体里的 `"code":"BLOCKED_BY_POLICY"`。Docker 代理保留仓库的 `DENIED` 错误。

要解除制品的隔离,把 `quarantined` 设回 `false`。制品的每组扫描器各有一次漏洞扫描,每个被隔离的扫描都会阻止下载:要全部解除(用 `GET …/vuln/scans?artifact_id=` 列出)。Web UI 的 **解除隔离** 会全部解除。对漏洞或机密扫描,你也可以删除结果。许可证结果无法删除;用 `POST …/license/scans/{id}/quarantine` 批准它们(见[上传后隔离](#上传后隔离))。

- `block` 许可证策略会自动隔离许可证结果。其他扫描类型只有在你设置 `quarantined` 时才被隔离。
- 如果隔离状态无法读取,请求以 `500` 失败,并视为阻止。
- 要撤回一个决定而不覆盖他人的决定,把该决定响应中的 `updated_at` 作为 `if_updated_at` 发送。如果此后该扫描又有新的决定或被重新扫描,则不做任何更改,并返回 `409 scan_changed`。Web UI 中的 **撤销** 就是这样工作的:只还原该操作更改过的扫描结果,并保留之后的决定。
- AI 分析可能会建议隔离,但从不自行执行。建议会被存下来供审核([AI 分析](../integrations/ai-analysis.md))。
- Web UI 在 **安全** 收件箱的发现项上,以及制品页的 **安全** 标签页上,都有同样的开关。

### 制品如何匹配

当扫描的 `artifact_id` 等于下载处理器认识该制品所用的某个标识符时,制品就匹配。开头的斜杠会被忽略。每种格式都按软件包列表返回的 id 认识一个软件包,也就是 Web UI 和 OSV 工作进程用来扫描的那个 id。记录在客户端从不请求的 id 下的扫描不会隔离任何东西。

| 格式 | 被隔离的 id 会阻止什么 |
|---|---|
| Docker | 标签指向的 manifest(按标签或摘要),以及它引用的配置和层 blob |
| Terraform | 下载;15 分钟的下载票据被兑换时会再次检查 |
| Conan | recipe revision 的每个文件和二进制软件包 |
| Go | 该版本的 `.zip`、`.mod` 和 `.info` |
| Maven、npm、raw | 还包括文件路径,例如 `com/acme/lib/1.0/lib-1.0.jar`、`name@version` 或 `name/-/<tarball>`,或 raw 的文件路径 |

对 Docker,blob 的 `GET` 和 `HEAD`、跨仓库挂载和晋级都会被阻止。与其他镜像共享的层在被隔离的镜像持有它期间对两者都被阻止。Docker 代理仓库以同样的方式阻止拉取该 manifest 及其 blob,被隔离的镜像索引所列出的镜像也一并阻止。为找出它们,代理会从上游获取尚未缓存的 manifest;上游没有或无法及时提供的 manifest 在能够读取之前不会阻止其他内容,并会记录一条警告。需要超过 256 次此类获取的拉取会返回 `500`,直到后续请求把它们全部读取完毕。
