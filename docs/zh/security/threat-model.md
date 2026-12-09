<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 1ad147f14ce555813e1888a093d03db24f9ccb1cddedad114ddf61a1e5e3140f -->

# 威胁模型与安全设计

> 简体中文 · [English](../../security/threat-model.md)

用这一页看清 OpenArtifact 保护什么、信任边界在哪里,以及每类威胁由哪些控制措施应对。

## 资产与信任边界

| 资产 | 位置 | 边界 |
|---|---|---|
| 制品(软件包、镜像) | 对象存储,元数据在 PostgreSQL | 客户端只能通过 HTTP API 触达它们 |
| 凭据(密码、API 令牌、单点登录(SSO)会话) | PostgreSQL | 已哈希(argon2id)或用 `OPENARTIFACT_SECRET_KEY` 下的 AES-256-GCM 密封 |
| 签名密钥(GPG) | PostgreSQL,密封存储 | 绝不由 API 返回 |
| 上游代理 | 出站 HTTP(S) | 内容不可信;URL 经过校验,响应有大小限制 |

信任边界:互联网到服务端(由反向代理或服务端终止 TLS),服务端到 PostgreSQL 和对象存储(可信网络),服务端到上游仓库和 Webhook(不可信)。

## 威胁与缓解

| 威胁 | 缓解 |
|---|---|
| 未经授权的软件包读写 | 每条写入路径都要求认证;按仓库和项目的 RBAC([rbac](rbac.md)、[项目](projects.md)) |
| 从数据库中窃取凭据 | argon2id 密码哈希、哈希后的 API 令牌、密封存储的机密 |
| 路径穿越和恶意归档文件名 | 存储前校验路径和归档条目 |
| 经由代理仓库和 Webhook 的 SSRF | 目标校验、重定向和大小限制 |
| 恶意或有漏洞的软件包 | 漏洞扫描、许可证策略、隔离([扫描](scanning.md)) |
| 被篡改的发布 | 校验和、无密钥 cosign 签名、构建来源证明([签名](signing.md)) |
| 有漏洞的依赖 | Dependabot、`govulncheck`、CI 中的 OSV 和 Trivy,以及一次定时扫描 |
| CI 被攻陷 | 固定的 action SHA、最小化的 workflow 权限、zizmor 和 CodeQL |

## 采用的可靠设计原则

最小权限(最小化的 workflow 和角色权限)、授权出错时默认拒绝、在 HTTP 边界做输入校验、纵深防御(RBAC 加审计日志)、机制经济(一个二进制配 PostgreSQL 和 S3 存储)、安全默认值,以及复用经过检验的库而不是自研密码学。密码学使用 Go 标准库和 `golang.org/x/crypto`(argon2);密码从不以可逆形式存储,TLS 校验默认开启,随机值来自 `crypto/rand`。

## 保障论证

上面的安全要求由自动化测试套件(包括每个格式的授权测试)、静态分析(`golangci-lint`、CodeQL)、每次拉取请求上的依赖和镜像扫描,以及 [SECURITY.md](../../../SECURITY.md) 中处理报告流程来验证。
