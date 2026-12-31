<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 0e757296d50920fb652fe9506c5b86f44695ecdd74d0afa1a74b18638a296eb7 -->

# Web UI

> 简体中文 · [English](../../getting-started/web-ui.md)

本页是 Web UI 的地图:七个区域、命令面板、仓库和制品页面、安全收件箱,以及设置中心。每个页面都显示面包屑导航,每个筛选、选项卡和页面都是 URL 的一部分,所以从地址栏复制来的链接会打开同一个视图。离开分页列表后,该列表迟到的响应不会改变你已打开视图的页码。

## 外壳

侧边栏有七个区域。所需权限超过你所拥有的区域仍然可见,只是带一条 "需要管理员" 说明,而不是消失。

| 区域 | URL | 用途 |
|---|---|---|
| 主页 | `/` | 健康栏、需要注意的事项、带名字的最近活动和少量统计 |
| 仓库 | `/repos` | 仓库列表;单个仓库是 `/repos/NAME` |
| 软件包 | `/packages` | 在你可读的每个仓库中搜索 |
| 项目 | `/projects` | 项目列表和 `/projects/NAME` |
| 捆绑包 | `/bundles` | [发布捆绑包](../repositories/release-bundles.md);仅限管理员 |
| 安全 | `/security` | 漏洞、许可证、机密和 AI 发现项的统一收件箱 |
| 设置 | `/settings` | 你的账户;对管理员则是实例上一切可配置的内容 |

细节:

- **主页**列出严重发现项、故障服务和接近配额的仓库。它只显示 API 报告的内容。
- **仓库:** **新建仓库**(或 `/repos?new=1`)打开创建抽屉。
- **软件包:** 按格式、仓库和项目筛选,**与我共享**保留你是查看者的项目(`?project=NAME&shared=1`)。项目筛选适用于按名称搜索,不适用于校验和查找。
- **项目:** 列表接受 `?scope=mine` 或 `?scope=all`。项目有概览、仓库、成员、活动、用量和设置这些选项卡。
- **安全:** 见[安全发现项](../security/findings.md)。

页头放着命令面板的触发入口和用户菜单:个人资料、访问令牌、主题、[语言](language.md)、浏览器提供时的**安装应用**、关于和退出登录。

## 命令面板

在任意位置按 **Ctrl+K**(macOS 上是 **Cmd+K**),或使用页头里的搜索框。方向键移动,Enter 打开,Esc 关闭。先输入 `>` 则只列出操作。

### 搜索什么

- 仓库、软件包(每个软件包一条命中)、项目、捆绑包、设置分区和用户,都在一个列表里。
- 软件包按名称查找;当输入的文字等于某个标签时,也按其 [AI 分析](../integrations/ai-analysis.md#按标签搜索)的标签查找。
- 32、40 或 64 个字符的十六进制字符串会提供**在软件包中查找校验和**。
- 匹配的软件包过多时,会要求你用 `name:`、`format:`、`repo:` 或 `project:` 细化查询。
- 你无权打开的设置会带着 "需要管理员" 列出。

### 操作

命令面板可以完全用键盘运行这些操作:

- **创建仓库**、**创建项目**、**创建访问令牌**、**创建用户**和**创建发布捆绑包**。
- **切换到深色/浅色主题**和**更改语言为 …**。
- **退出登录**。

输入的文字匹配某个仓库名时,列表里会多出两个操作:

- **打开 NAME 的设置**。
- **复制 NAME 的安装命令**:第一个客户端的配置片段,用你正在使用的地址生成。凭据保持 `<USERNAME>` 和 `<TOKEN>` 占位符。

你无法运行的操作不会显示:

- 创建仓库需要管理员,或在项目中拥有维护者或所有者角色。
- 创建项目需要管理员,或允许自助创建项目。
- 用户和捆绑包需要管理员。
- 仓库的设置需要管理员,或在其项目中拥有维护者或所有者角色。

你运行过的操作(退出登录和更改语言除外)会在你下次以空输入打开命令面板时出现在**最近**下面。

## 仓库

`/repos` 列出仓库及其大小、最近发布、安全计数和配额。它按名称、格式、类型和状态(有发现项、接近配额、未扫描)筛选。**新建仓库**打开抽屉:先选格式,再选类型(托管、代理或组合)及其字段。

仓库页面(`/repos/NAME`)有这些选项卡,用 `?tab=` 选择。你无权使用的选项卡会隐藏。

| 选项卡 | 内容 | 谁可见 |
|---|---|---|
| 成员 | 有序的成员仓库 | 组合仓库;维护者和管理员 |
| 软件包(代理仓库为缓存项) | 软件包列表,按软件包分组,带搜索和排序 | 托管和代理仓库 |
| 活动 | 为仓库记录的事件 | 每个能读取它的人 |
| 安全 | 扫描计数和仓库的扫描 | 每个能读取它的人 |
| 回收站 | 已删除的项目、谁删除的、何时清除;恢复 | 可在仓库中删除的用户 |
| 设置 | 仓库的配置,见下文 | 维护者和管理员 |

读者在**活动**里只看到制品事件;维护者和管理员看到全部,并有更多筛选([项目活动](../security/projects.md#项目活动))。

### 代理设置

代理仓库在选项卡上方显示它的上游和缓存设置。维护者和管理员可以打开**编辑代理设置**:

- **上游:** URL、可选用户名和密码(保留、替换或移除)。
- **缓存 TTL**、**负缓存 TTL** 和**过期后继续提供**:见[缓存 TTL](../repositories/hosted-proxy-group.md#缓存-ttl)和[继续提供陈旧副本](../repositories/hosted-proxy-group.md#上游故障与继续提供陈旧副本)。
- **最小发布时长**: 客户端能看到某版本之前它必须达到的时长(小时);`0` 表示禁用。见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)。
- **已封锁**: 拒绝每个请求。只有管理员可以更改。

### 仓库设置

**设置**选项卡是一页,包含这些分区:

- **常规:** 描述和与创建抽屉相同的字段。
- **配额:** 用量和存储上限。
- **密钥面板:** 托管的 APK 和 Nix 仓库在这里显示它们的签名密钥。
- **策展:** 代理仓库,面向维护者和管理员。选择**关闭**、**拒绝列表**或**允许列表**,然后添加规则,阻止或允许某个软件包模式和可选的版本模式。匹配的允许规则还会跳过最小发布时长。见[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。
- **清理策略:** 见[清理策略与配额](../repositories/cleanup-and-quotas.md)。
- **联邦:** 仅限管理员,用于支持联邦的格式。
- **危险区域:** 删除仓库。

仓库设置保存在仓库上;**设置**区域只关于实例和你的账户。

## 制品页面

每种格式一页:`/repos/REPO/packages/NAME` 是最新版本,`/repos/REPO/packages/NAME/versions/VERSION` 是特定版本。名称可以含斜杠(Docker 镜像路径、Go 模块、npm 作用域),在路径里仍然可读。版本切换器保持当前选项卡。选项卡用 `?tab=` 选择:

| 选项卡 | 内容 | 谁可见 |
|---|---|---|
| 概览 | 该格式的安装命令和版本的元数据;[属性](../repositories/properties.md)在抽屉里打开 | 所有人 |
| 版本 | 所有版本及其安全状态 | 所有人 |
| 文件 | 版本的文件,带下载和校验和 | 所有人 |
| 依赖 | 软件包文件声明的依赖和依赖图 | 所有人 |
| 安全 | 版本的漏洞、许可证、机密、隔离和 [VEX 决策](../security/sbom.md#在-web-ui-中) | 所有人 |
| SBOM | 生成、查看和下载 SBOM 文档 | 管理员 |
| 活动 | 此软件包的事件 | 维护者和管理员 |

### 被代理的软件包的版本

在代理仓库上,页面列出已缓存的上游元数据中提到的每个版本,最新的在前:

- **可用:** 客户端可以安装它。
- **已扣留:** 仓库不把它给客户端,例如通过最小发布时长或策展。该行显示它何时开放,或为什么被扣留,策展规则会链接到规则。
- **已缓存:** 此版本的文件已存储在仓库中。它显示在可用或已扣留旁边。

每个可用的行都能复制它的安装命令。

## 安全收件箱

`/security` 列出你可见的所有仓库的发现项,最严重的在前。用 `?type=vuln`、`license`、`secret` 或 `ai` 切换类型,并按 `severity`、`status`(open、quarantined、suppressed)和 `repo` 缩小范围。

- 顶部的摘要栏在你点击时会应用筛选。
- 一条提示显示尚未就绪的扫描器。
- **导出**把当前选择下载为 CSV、JSON 或 VEX。

管理员看到全部。项目维护者和所有者看到其项目仓库的发现项,所以安全也在他们的导航里。其他人只在仓库和制品页面看到按仓库计的数量。

## 设置中心

`/settings` 是一个可搜索的中心(按你想更改的内容搜索,例如 "retention" 或 "s3 bucket"),有七个组。非管理员只看到自己的账户分区:个人资料、密码和他们的访问令牌。一个分区是 `/settings/SECTION`。

| 组 | 分区(id) |
|---|---|
| 你的账户 | 个人资料(`profile`)、密码(`password`) |
| 访问 | 访问令牌(`tokens`)、用户(`users`)、服务账号(`service-accounts`)、用户组(`groups`)、权限(`permissions`)、单点登录(`sso`)、项目创建策略(`project-policy`) |
| 存储 | 存储后端(`backends`)、存储层级(`tiers`)、配额(`quotas`)、清理策略(`cleanup`)、回收站(`trash`)、备份和恢复(`backup`)、恢复(`recovery`) |
| 安全 | 扫描器(`scanners`)、策略(`policies`)、GPG 和签名(`signing`)、Dependency-Track(`dependency-track`)、证明(`attestation`)、扫描门禁(`scan-gate`) |
| 集成 | Webhook(`webhooks`)、联邦(`federation`)、AI 分析(`ai`) |
| 外观 | 品牌定制(`branding`) |
| 系统 | 审计日志(`audit`)、声明式配置(`declarative`)、系统健康状况(`health`) |

不包含 AI 分析的服务端构建不列出 AI 分析。除了你的账户分区和访问令牌,每个分区都需要管理员。

**访问令牌**是唯一的凭据列表:个人令牌、[项目令牌](../security/projects.md#项目令牌)和联邦令牌,用 `?type=personal`、`project` 或 `federation` 筛选,带过期和最近使用。管理员看到每个令牌,项目维护者看到其项目的令牌。每个人都看到自己的个人令牌。用户菜单在 `/settings/tokens?type=personal` 打开你自己的令牌。

有独立指南的页面:

- **服务账号:** 非人类主体和用于 CI 的 OIDC 信任策略;见 [CI](../integrations/ci.md)。
- **声明式配置:** 审查并应用 YAML,或下载当前配置;见[声明式配置](../integrations/declarative.md)。
- **恢复:** 行日志健康状况和重建命令;见[从存储重建](../operations/rebuild-from-storage.md)。
- **证明:** 见[已签名的 SBOM 和 VEX 证明](../security/sbom.md#已签名的-sbom-与-vex-证明)。
- **扫描门禁:** 见[利用信号](../security/exploit-signals.md)。

## 旧 URL 去了哪里

早期版本的每个 URL 仍然可用:它重定向到新位置并保留查询字符串,所以书签和文档里的链接都能继续用。

| 旧 | 新 |
|---|---|
| `/stats` | `/` |
| `/search?q=...` | `/packages?q=...` |
| `/profile` | `/settings/profile` |
| `/repos/new` | `/repos?new=1` |
| `/repos/NAME/edit`, `/repos/NAME/settings` | `/repos/NAME?tab=settings` |
| `/repos/NAME/browse`, `/repos/NAME/graph` | `/repos/NAME?tab=packages` |
| `/repos/NAME/trash` | `/repos/NAME?tab=trash` |
| `/repos/NAME/packages/FORMAT/PACKAGE?version=V` | `/repos/NAME/packages/PACKAGE/versions/V` |
| `/security/vulns`, `/security/licenses`, `/security/secrets`, `/security/ai-analysis` | `/security?type=vuln`, `license`, `secret`, `ai` |
| `/admin` | `/settings` |
| `/admin/users`, `groups`, `permissions`, `sso`, `webhooks`, `backup`, `ai`, `branding`, `audit`, `dependency-track`, `trash` | `/settings/` 加上相同的名称 |
| `/admin/system` | `/settings/health` |
| `/admin/gpg` | `/settings/signing` |
| `/admin/storage`, `/admin/storage/tiers` | `/settings/backends`, `/settings/tiers` |
| `/admin/tokens` | `/settings/tokens?type=all` |
| `/admin/projects` | `/projects?scope=all`(创建策略是 `/settings/project-policy`) |
