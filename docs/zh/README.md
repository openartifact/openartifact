<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 5bef0a83b502d5d05a6b83f704a1d08b71cff0994d1075667dfc2e74037658ea -->

# OpenArtifact 文档

支持多种包格式的自托管制品仓库。想先看个大概,读[项目 README](../../README.md);细节都在这里。

> 简体中文 · [English](../README.md)

这些页面也会按版本发布在 <https://openartifact.github.io/>,带搜索和版本切换;markdown 在 GitHub 上依然可读。`latest` 是最新发布版;`dev` 跟随 `main`,可能描述尚未发布的功能。

中文文档只覆盖面向使用者的部分。`reference/`(由 `make docs-gen` 从代码生成)和 `development/`(开发者内部流程)只有英文。

## 入门

| 页面 | 内容 |
|---|---|
| [安装](getting-started/installation.md) | Docker Compose、Helm、用 Terraform 部署到 AWS、发布二进制和源码构建;首次登录与重置密码;把 Web UI 装成应用(PWA) |
| [第一个仓库](getting-started/first-repository.md) | 创建托管仓库、创建访问令牌、发布并安装一个软件包 |
| [Web UI](getting-started/web-ui.md) | 七个区域、Ctrl/Cmd+K 命令面板、设置中心、制品页面,以及旧 URL 去哪了 |
| [配置](getting-started/configuration.md) | 设置的加载方式,以及常见设置的环境变量、YAML 键和默认值;完整列表见生成的[配置参考](../reference/config.md)(英文) |
| [语言](getting-started/language.md) | 选择界面语言:浏览器默认值、用户菜单和登录页上的切换器、选择存在哪里、哪些内容跟随它 |
| [升级](getting-started/upgrading.md) | 只向前的迁移、镜像标签、各部署方式的升级步骤、必须保留的机密、回滚 |

## 包格式

| 页面 | 内容 |
|---|---|
| [格式矩阵](formats/README.md) | 客户端 URL、托管/代理/组合支持、上传方式、认证 |
| [客户端设置](formats/client-setup.md) | 每种客户端的配置与发布命令,与 Web UI 由同一份来源生成 |
| [Ansible](formats/ansible.md) · [Alpine (apk)](formats/apk.md) · [Cargo](formats/cargo.md) · [Composer](formats/composer.md) · [Conan](formats/conan.md) · [Conda](formats/conda.md) · [CRAN (R)](formats/cran.md) · [Debian](formats/debian.md) | 客户端设置与发布 |
| [CocoaPods](formats/cocoapods.md) · [Docker/OCI](formats/docker.md) · [Git LFS](formats/gitlfs.md) · [Go](formats/go.md) · [Helm](formats/helm.md) · [Hugging Face](formats/huggingface.md) · [Ivy 与 sbt](formats/ivy-sbt.md) · [Maven](formats/maven.md) · [Nix](formats/nix.md) · [Eclipse p2](formats/p2.md) · [Pub](formats/pub.md) | 客户端设置与发布 |
| [npm](formats/npm.md) · [NuGet](formats/nuget.md) · [Arch Linux](formats/pacman.md) · [PyPI](formats/pypi.md) · [Raw](formats/raw.md) · [RPM](formats/rpm.md) | 客户端设置与发布 |
| [RubyGems](formats/rubygems.md) · [Swift](formats/swift.md) · [Terraform/OpenTofu](formats/terraform.md) · [Void Linux (xbps)](formats/xbps.md) | 客户端设置与发布 |

## 仓库

| 页面 | 内容 |
|---|---|
| [托管、代理与组合](repositories/hosted-proxy-group.md) | 仓库类型、代理缓存与陈旧副本、组合仓库、公开标志 |
| [清理与配额](repositories/cleanup-and-quotas.md) | 清理策略、按仓库和按项目的存储配额、项目默认清理策略 |
| [属性](repositories/properties.md) | 制品键值属性:API、限制、搜索 |
| [发布捆绑包](repositories/release-bundles.md) | 发布捆绑包与晋级流水线 |
| [复制与移动](repositories/copy-and-move.md) | 在托管仓库之间复制或移动软件包版本:CLI、Web UI、API、权限 |

## 迁移

| 页面 | 内容 |
|---|---|
| [从 Nexus / Artifactory 迁移](migration/nexus-artifactory.md) | `oa import`:旗标、重试、保留了什么 |
| [从 Harbor 迁移容器镜像](migration/harbor.md) | `oa import harbor`:项目作为 Docker 仓库、摘要与 referrer |
| [从 OpenArtifact 0.14 升级](migration/openartifact.md) | `oa import openartifact` 与 `oa import config`:0.14 到 0.15 的操作手册,只有还在跑 0.14 才需要 |

## 安全

| 页面 | 内容 |
|---|---|
| [认证](security/authentication.md) | 本地登录、会话、CSRF、API 令牌、服务账号与 OIDC 令牌交换、旧版密钥、匿名访问、IP 与速率限制 |
| [单点登录](security/sso.md) | OIDC 与 SAML 提供商、账号预置、用户组映射 |
| [RBAC](security/rbac.md) | 用户、用户组、权限目标、请求到动作的映射、项目(仓库归属、成员与用户组访问) |
| [项目](security/projects.md) | 项目角色、成员与用户组自助、谁能创建项目、审计事件、API |
| [扫描](security/scanning.md) | 漏洞、机密和许可证扫描,隔离 |
| [扫描器安装](security/scanner-setup.md) | 安装 Trivy 和 Grype:镜像构建参数、运行时安装、出网、离线模式、镜像站 |
| [OSV 镜像](security/osv-mirror.md) | 用本地镜像运行 OSV 漏洞库,供气隙或受限网络使用 |
| [在野利用信号](security/exploit-signals.md) | 漏洞发现上的 CISA KEV 与 FIRST EPSS:优先级、筛选、CI 门禁、数据源状态、指标、气隙镜像、数据条款 |
| [安全问题汇总](security/findings.md) | 所有仓库的发现集中在一个列表(漏洞、许可证、机密、AI)、汇总、导出、扫描器健康状态和按仓库的计数 |
| [SBOM 与 VEX](security/sbom.md) | CycloneDX / SPDX 2.3 与 3.0 SBOM、OpenVEX / CycloneDX VEX、签名证明(cosign)、Trivy、Grype |
| [镜像证明](security/attestations.md) | cosign 和 Tekton Chains 推送的签名、SLSA 来源证明和 SBOM:按仓库配置信任(密钥、Fulcio 身份)、校验、证明 API 和 `require_verified_provenance` 晋级门禁 |
| [厂商 VEX 数据源](security/vex-feeds.md) | 导入厂商 CSAF VEX 声明:添加数据源、签名校验、产品匹配、来源、API |
| [Dependency-Track](security/dependency-track.md) | 在上传和扫描时推送 BOM、分析后推送 VEX;项目命名、权限、按仓库覆盖 |
| [许可证元数据](security/licenses.md) | 如何从包文件中读取许可证:各格式的优先级、无法识别的许可证、限制与局限 |
| [威胁模型](security/threat-model.md) | OpenArtifact 保护什么、假定谁是攻击者、已有哪些控制 |
| [签名](security/signing.md) | GPG 密钥管理与 APT/RPM 元数据、发布捆绑包的签名;校验发布归档和镜像 |

## 运维

| 页面 | 内容 |
|---|---|
| [存储](operations/storage.md) | Blob 后端及其设置、内容寻址、去重 |
| [GitHub Actions 缓存](operations/github-actions-cache.md) | 面向短生命周期 CI 服务器的 `github-actions` 存储后端:读取与发布任务、`publishMode`、缓存上限、原生缓存工作流 |
| [存储分层](operations/storage-tiering.md) | 跨多个后端的命名分层、生命周期策略、崩溃安全的搬运器、读取时晋级、试运行 |
| [回收站](operations/trash.md) | 软删除:保留期、恢复、彻底清除、不可变发布、删除仓库的确认 |
| [Blob 复制](operations/replication.md) | 每个 Blob 在另一个后端上的异步副本、读取回退、校验与修复、主存储丢失 |
| [备份](operations/backup.md) | 记录和 Blob 的备份与恢复 |
| [联邦](operations/federation.md) | 实例之间托管仓库的点对点复制:配置、冲突、重新同步、监控 |
| [灾难恢复](operations/disaster-recovery.md) | 操作手册:数据库丢失、存储丢失、某个仓库被删;各方案的 RPO 与 RTO、校验命令 |
| [PostgreSQL 时间点恢复](operations/postgres-pitr.md) | 用 CloudNativePG 和 Helm chart 做 WAL 归档、基础备份和恢复到指定时间点 |
| [从存储重建](operations/rebuild-from-storage.md) | Blob 存储里的行日志 sidecar 和 `openartifact rebuild`:从存储重建空数据库的索引 |
| [扩缩容与角色](operations/scaling.md) | 用 `server.role` 拆分 `web` 与 `worker` 进程:各自运行什么、如何通过 PostgreSQL 交接工作、部署形态 |
| [监控](operations/monitoring.md) | 健康检查、Prometheus 指标、审计日志、日志 |
| [审计日志保留期](operations/audit-retention.md) | 分批删除超过 N 天的审计条目,每次一个副本;先导出 |
| [白标品牌](operations/branding.md) | 产品名、Logo、favicon、主色调、登录提示和支持链接:配置、管理界面、API、SVG 净化、始终保留的源代码署名 |
| [Webhook](operations/webhooks.md) | 事件、HMAC 签名、重试、投递日志 |
| [性能](operations/performance.md) | 基准测试、负载测试、pprof、认证缓存和其他调优 |

## 集成

| 页面 | 内容 |
|---|---|
| [CLI](integrations/cli.md) | `oa` 命令(含 `trash` 和删除仓库的确认)、登录与配置 |
| [CI 集成](integrations/ci.md) | 从 Jenkins、Drone、Woodpecker 或任何有 `oa` 的 shell 上传、打包和晋级;最小权限的 CI 令牌、用 GitHub Actions 或 GitLab OIDC 免令牌登录 |
| [Konflux](integrations/konflux.md) | 面向 Konflux CI 的仓库、密闭构建的包代理、Conforma、重建 Webhook 和发布 |
| [Tekton catalog](integrations/tekton.md) | 用 `oa` 发布、把关和晋级的 StepAction、Task 与 Pipeline;签名的 Tekton bundle |
| [声明式配置](integrations/declarative.md) | `oa apply`、`oa diff` 和 `oa export`:用 YAML 清单管理用户、仓库、权限等,GitOps 用法 |
| [MCP 服务器](integrations/mcp.md) | 工具、权限、客户端配置(Claude、Cursor、VS Code、Codex、omp)以及 Claude Code 和 Cursor 的 agent 插件 |
| [REST API](integrations/api.md) | OpenAPI 规范、可交互的 API 参考、认证、约定 |
| [AI 分析](integrations/ai-analysis.md) | 可选的软件包清单 LLM 分析 |
| [yap](integrations/yap.md) | 用 yap 构建 deb/rpm 包,发布它并从客户端安装 |
| [Kairos](integrations/kairos.md) | 通过 `quay.io` 代理提供 Kairos 镜像和 luet 软件包,从 GitHub 获取 ISO,并为物理隔离的站点建立托管镜像 |
| [Konflux image-controller](integrations/konflux-image-controller.md) | 让未改动的 Konflux image-controller 通过 Quay 兼容 API 创建仓库、机器人账号和权限 |

## 参考(仅英文)

由 `make docs-gen` 从代码生成,绝不手工编辑。

| 页面 | 内容 |
|---|---|
| [总览](../reference/README.md) | 生成了什么、怎么生成 |
| [配置键](../reference/config.md) | 每个 YAML 键及其环境变量、类型、默认值和描述 |
| [指标](../reference/metrics.md) | 每个 Prometheus 指标及其类型、标签和帮助文本 |
| [CLI 命令](../reference/cli.md) | `oa` 命令与旗标参考 |
| [REST API](../reference/api/README.md) | 按标签分组的端点及其参数、请求体和响应,由 `openapi.json` 渲染 |

## 开发(仅英文)

| 页面 | 内容 |
|---|---|
| [开发指南](../development/README.md) | 工具链、构建、测试、lint 和 generate 命令、约定 |
| [Dev container](../development/devcontainer.md) | 包含 CI 工具链、内置 Docker 守护进程、镜像站设置和集成测试服务的开发容器 |
| [新增包格式](../development/adding-a-format.md) | 新格式插件的步骤和一个完整示例 |
| [测试](../development/testing.md) | 测试套件、e2e、视觉测试和 monkey 测试,以及如何运行 |
| [模糊测试](../development/fuzzing.md) | Fuzz target、种子与语料库、本地运行 |
| [CI 与发布](../development/ci-and-releases.md) | CI 任务、客户端矩阵和发布流水线 |
| [文档风格](../development/docs-style.md) | 每次文档改动都要遵守的写作规则 |
| [翻译 Web UI](../development/translations.md) | 目录结构、添加界面文案、`i18n:check` 规则、新增语言、用 PR 修正译文 |
| [架构](../development/architecture.md) | 代码布局、请求流程、路由不变量、存储与数据库的划分 |
| [设计:格式插件](design/format-plugins.md) | 格式插件注册表和格式声明的内容 |
| [设计:联邦仓库](design/federation.md) | 多站点复制:单元日志、拉取协议、冲突规则、墓碑、对等节点认证、支持的格式 |

翻译约定与术语表:[翻译文档](TRANSLATING.md)。

贡献者规则:[CONTRIBUTING.md](../../CONTRIBUTING.md) 和 [AGENTS.md](../../AGENTS.md)。安全报告:[SECURITY.md](../../SECURITY.md)。
