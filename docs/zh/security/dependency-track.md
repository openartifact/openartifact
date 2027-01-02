<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 005e89047d63b494b1b85530e3cc7ed18b99c459e5fcd4148c1ccf26e3d41742 -->

# Dependency-Track

> 简体中文 · [English](../../security/dependency-track.md)

用本页把制品的 SBOM 和 VEX 决策自动发送到 [OWASP Dependency-Track](https://dependencytrack.org)(DT)。该集成在你配置之前是关闭的,只有管理员能管理它。它已针对 DT 4.14(`dependencytrack/bundled`)测试。

工作方式:

1. 制品上传时,以及每次漏洞扫描之后,OpenArtifact 推送该制品的 CycloneDX **BOM**。
2. DT 用它自己的分析器(内部、NVD、GitHub 公告、OSV 等)分析它。
3. DT 完成后,OpenArtifact 推送管理员记录的 **VEX 决策**([VEX](sbom.md#vex))。DT 把它们应用到自己的发现项上(`NOT_AFFECTED`、`RESOLVED` 等)。

要设置它,请看[配置](#配置)。

## 流程

对一个制品(`name@version`),一次推送按顺序做:

1. 完全像 [`format=cyclonedx`](sbom.md#sbom) 那样构建 CycloneDX 1.5 SBOM,但**不带 `vulnerabilities` 区块**:DT 不导入它,而它自己的分析才是 VEX 的匹配对象。
2. 用 `autoCreate=true`、项目名和版本(见下)`POST /api/v1/bom`,并等待 DT 处理完返回的*处理令牌*(`GET /api/v1/event/token/{token}`,轮询直到 `processing` 为 `false`,最多五分钟)。处理链包含 DT 的漏洞分析。
3. 查找该项目(`/api/v1/project/lookup`)并读取它的发现项。
4. 为 DT 找到的漏洞构建一份只含**管理员记录的决策**的 CycloneDX VEX(OpenArtifact 从扫描推导的状态,如 `fixed_in`,不发送:DT 自己决定那些),并用 `POST /api/v1/vex` 上传它。它也等待那个令牌。
5. 再次读取发现项,统计有多少条带分析:那就是 UI 和 API 中显示的 `vex_applied` 数字。

推送在后台排队,按制品去重(连续多次上传或扫描合并成一次推送;一次推送运行期间到达的请求会在它之后再触发一次),并且从不拖延上传。每个制品最后一次推送的结果(`queued`、`running`、`done`、`skipped`、`failed`,带一个经过净化的原因、DT 项目和计数)被保留,并显示在 Dependency-Track 设置中,以及通过 `GET /api/v1/repositories/{name}/dependency-track/pushes` 或 `oa dtrack pushes REPO`。

### 容器镜像

docker 镜像推送时使用它自己的 SBOM 中的软件包,即为其 manifest digest [接收](sbom.md#容器镜像-sbom)的那份(SPDX 或 CycloneDX)。没有 SBOM 时,软件包来自镜像的 `dependencies` 属性(如果已设置)。

- **每个标签一个项目。** SBOM 和扫描属于 manifest digest,因此它们会推送指向该 digest 的每个标签。没有标签的 digest 有自己的项目,除非设置了[过滤器](#选择推送内容)。
- **没有软件包就没有项目。** 既没有 SBOM 也没有 `dependencies` 属性时,推送记为 `skipped`,原因是 `the image has no SBOM`。SBOM 之后到达时,镜像会再次推送。已存在的项目保持不变。
- **上传时不推送**:cosign 标签(`sha256-<hex>.sig`、`.att`、`.sbom`)以及按 digest 上传的 manifest,例如证明和多平台镜像的各个平台。

对于多平台镜像,请把 SBOM 附加到标签指向的索引上。附加到某个平台的 SBOM 会推送到该平台 digest 的项目。

### VEX 如何匹配

DT 只在 VEX 声明的漏洞来源和 id 与它自己的记录匹配时才应用该声明。一个 CVE 在 DT 里可能被识别为 `NVD`、`GITHUB`(一个 `GHSA-...` id,以该 CVE 为别名)或 `INTERNAL`。

所以 OpenArtifact 不发送它自己持有的 id:

- 它在 DT 发现项的 id 和别名中查找被决策的 id。
- 它发送 DT 自己的 id 和来源。
- 对 DT 没有在该项目上报告的漏洞的决策会被略去。推送详情随后读作*没有 VEX 决策匹配 Dependency-Track 报告的漏洞*。
- 每条声明影响该项目自己的组件,DT 把它应用给项目中每个匹配的受影响组件。

API 密钥和文档只发往已配置的 URL。重定向到另一个源(主机、端口或协议)会被拒绝,推送失败。

如果 DT 的分析器之后发现了什么,下一次推送会把决策应用到它。下一次推送就是下一次扫描,或 `POST …/push`。

## 配置

管理员 UI:**设置 > Dependency-Track**(`/settings/dependency-track`)。通过 API 做同样的事:

```sh
curl -sS -X PUT HOST/api/v1/admin/dependency-track -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{
    "enabled": true,
    "base_url": "https://dtrack.example.com",
    "api_key": "odt_xxxxxxxx",
    "project_name": "{repo}/{name}",
    "project_version": "{version}",
    "auto_push": true,
    "push_vex": true
  }'
curl -sS -X POST HOST/api/v1/admin/dependency-track/test -H 'Authorization: Bearer <TOKEN>'
```

| 字段 | |
|---|---|
| `enabled` | 总开关;需要 `base_url` 和 `api_key` |
| `base_url` | DT 的基础 URL(API 是 `…/api/v1`,所以指向 API 服务器,不是前端)。位于私有或回环地址上的 DT 需要 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。云元数据地址一律被拒绝 |
| `api_key` | 一个 DT 团队 API 密钥。**只写**:加密存储(`OPENARTIFACT_SECRET_KEY`,见[配置](../getting-started/configuration.md)),从不返回(`api_key_set` 说明是否存在);更新时省略它以保留,发送 `""` 以移除 |
| `project_name`、`project_version` | 模板,见下 |
| `auto_push` | 上传时和每次扫描后推送;关闭时仍允许手动推送 |
| `push_vex` | 在 BOM 之后也推送 VEX 决策 |
| `releases_only`、`name_pattern`、`version_pattern` | 限制自动推送,见[选择推送内容](#选择推送内容) |

**测试连接**调用 `/api/version` 和 `/api/v1/team/self`,并列出密钥的权限以及已启用功能所缺的权限。密钥所属团队需要:

| 权限 | 用于 |
|---|---|
| `BOM_UPLOAD`、`PROJECT_CREATION_UPLOAD`、`VIEW_PORTFOLIO` | 推送 BOM 和创建项目 |
| `VIEW_VULNERABILITY`、`VULNERABILITY_ANALYSIS` | `push_vex`:读取发现项并应用 VEX |

`PORTFOLIO_MANAGEMENT` 覆盖以上全部。

### 选择推送内容

默认情况下 `auto_push` 会发送每个制品。三个过滤器可以缩小范围。制品必须通过所有已设置的过滤器。

| 字段 | 只推送 |
|---|---|
| `releases_only` | 正式版本,按每种格式与[不可变发布](../operations/trash.md#不可变发布)相同的规则判断:例如不推送 Maven 的 `-SNAPSHOT` 版本,也不推送 npm 或 Helm 的预发布版本 |
| `name_pattern` | 名称匹配的制品。留空匹配全部 |
| `version_pattern` | 版本匹配的制品。留空匹配全部 |

- 匹配模式与[软件包策展规则](../repositories/hosted-proxy-group.md#软件包策展)相同:`*` 是任意文本,`?` 是一个字符,并且必须匹配整个值。名称按策展规则的方式比较(例如 npm 忽略大小写)。版本区分大小写。
- 名称是制品的名称:Maven 为 `group:artifact`,npm 为 `@scope/name`,docker 为镜像名(不含仓库名)。docker 仓库的默认镜像名称为空,只有 `*` 能匹配。
- **Docker:每个标签都算正式版本**,因此 `releases_only` 也会保留 `1.1-rc1`。在 docker 仓库中请使用 `version_pattern`。
- Docker 的扫描和 SBOM 属于某个 digest。过滤器会应用到该 digest 的每个标签上。设置了任一过滤器时,没有标签的 digest 不会被推送;等它获得一个能通过过滤的标签后才会推送。
- 手动推送忽略过滤器。
- 过滤不会删除 Dependency-Track 中已存在的项目。

```sh
curl -sS -X PUT HOST/api/v1/repositories/REPO/dependency-track -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' -d '{"enabled": true, "releases_only": true, "version_pattern": "2.*"}'
```

### 项目命名

DT 项目是 `project_name` + `project_version`,按制品从占位符 `{repo}`(仓库名)、`{name}` 和 `{version}`(制品 id 在最后一个 `@` 处拆分)、`{artifact_id}` 和 `{format}` 渲染。在 Web 界面启动的扫描用内部 id 指代软件包文件;推送在这里和筛选器中改用该软件包的 `name@version`。默认值:`{repo}/{name}` 和 `{version}`,所以 `libs/left-pad`、`1.3.0`。未知占位符在保存时被拒绝;`unknown` 版本渲染为空版本;渲染为空的名称会跳过推送。相同的名称和版本始终指向同一个 DT 项目,所以重复推送会更新它。

### 按仓库

一个仓库可以覆盖其中任何一项(UI:Dependency-Track 设置中的*按仓库覆盖*;API:`PUT /api/v1/repositories/{name}/dependency-track`;`DELETE` 移除覆盖):它自己的 URL 和密钥(一个仓库可以喂给另一个 DT)、名称和版本模板,名称和版本匹配模式,以及 `auto_push` / `push_vex` / `releases_only` 的*继承*、开或关。匹配模式留空则继承全局值;要在某个仓库中匹配全部,请用 `*`。覆盖显式生效,且它的 `enabled` 标志胜出,所以一个仓库可以在全局集成关闭时选择加入,或在它开启时选择退出。空字符串和未设置的布尔值继承全局值。`GET` 返回覆盖和**生效**配置(绝不是密钥)。

用 `{"artifact_id":"my-lib@1.2.3"}`(`oa dtrack push REPO --artifact-id my-lib@1.2.3`)调用 `POST /api/v1/repositories/{name}/dependency-track/push` 会立即推送一个制品。

## 发布捆绑包

[发布捆绑包](../repositories/release-bundles.md)可以作为**一个**项目推送:项目名是捆绑包名,版本是捆绑包版本。它与制品推送相互独立,因此在 `auto_push` 关闭时也能使用,并且只使用全局配置(按仓库覆盖不适用)。所有设置默认关闭:

| 字段 | |
|---|---|
| `bundle_push` | 封存捆绑包时推送。关闭时仍可用 `POST …/dependency-track/push` |
| `bundle_latest` | 把捆绑包**最近封存**版本的项目标记为 latest。之后重新推送旧版本不会夺走该标记 |
| `bundle_parent_name`、`bundle_parent_version` | 在此项目下创建捆绑包项目,该项目必须已存在 |
| `bundle_tags` | 捆绑包项目的标签(最多 20 个) |

Dependency-Track 仅在推送**创建**项目时应用父项目和 latest 标记;重新推送已有版本不会改变它们。`bundle_latest` 和 `bundle_tags` 需要 Dependency-Track 4.12 或更高版本(旧服务器会忽略),修改已有项目的标签需要 `PORTFOLIO_MANAGEMENT`。

**发送内容。** [附加到捆绑包](../repositories/release-bundles.md#附加的-sbom)的 CycloneDX 文档,原样发送。没有附加时,合并所有条目的 SBOM:每个 purl 一个组件,并保留每个条目的依赖。镜像需要附加的 SBOM(或 `dependencies` 属性),软件包需要其格式声明了依赖的文件(或该属性)。只要有条目两者皆无,就不发送任何内容,推送失败并指出该条目。多平台镜像使用附加到其索引上的 SBOM;索引没有时,合并其所有平台镜像的 SBOM(忽略证明 manifest 和未知平台)。如果只有部分平台有 SBOM,推送失败,并指出该镜像和缺少 SBOM 的平台。

推送在后台运行:即使 Dependency-Track 不可用,封存也会成功,推送记录为 `failed`。不会自动重试;请用 `POST /api/v1/bundles/{name}/{version}/dependency-track/push` 或 `oa bundle dtrack push NAME VERSION` 再次推送。`GET /api/v1/bundles/{name}/{version}/dependency-track`、`oa bundle dtrack status NAME VERSION` 和捆绑包的 **SBOM** 标签页显示最近一次推送。

捆绑包项目仅以捆绑包名命名,因此在 `bundle_push` 开启时,任何可以创建并封存捆绑包的人都能创建同名的 Dependency-Track 项目或为其添加版本。

## 失败

失败的推送记录一个经过净化的原因,并不影响导致它的上传或扫描:`rejected the API key or it lacks permissions (HTTP 401/403)`、`timed out waiting for dependency-track`、`dependency-track project not found after upload`,或一条通用消息,详情在服务端日志里。DT 的响应体、URL 和密钥从不被复制进推送状态或 API。

## 手动推送

脚本可以推送 API 提供的同样文档。生成并下载 SBOM,然后上传到 DT:

```sh
oa sbom generate REPO --artifact-id my-lib@1.2.3
oa sbom download REPO <ID> bom.json
curl -sS -X POST https://dtrack.example.com/api/v1/bom -H "X-Api-Key: $DT_KEY" \
  -F projectName=my-lib -F projectVersion=1.2.3 -F autoCreate=true -F bom=@bom.json
```

DT 不导入 BOM 的 `vulnerabilities` 区块。见 [SBOM 与 VEX](sbom.md#dependency-track)。

要改为通过 OpenArtifact 推送一个制品,请使用 `oa dtrack push REPO --artifact-id my-lib@1.2.3`。
