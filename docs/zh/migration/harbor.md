<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 6e5405bb4d69925006fd97de858f5f62d656ecbd42f44e2b80af199abe8b7db7 -->

<!-- English source sha256: x -->

# 从 Harbor 迁移容器镜像

> 简体中文 · [English](../../migration/harbor.md)

`oa import harbor` 把 Harbor 实例的项目作为 Docker 仓库复制到 OpenArtifact。清单和 blob 通过仓库 API 逐字节传输,所以每个镜像都保留自己的摘要,任何验证摘要的东西(cosign 签名、作为 referrer 附加的 SBOM)在迁移后依然有效。

共用的旗标、行为和校验和规则与 [Nexus 和 Artifactory 导入器](nexus-artifactory.md)相同;本页只讲 Harbor 特有的部分。

## 快速开始

1. 确保你有 OpenArtifact **管理员**访问令牌([要求](nexus-artifactory.md#要求))。
2. 先做计划。它列出将要传输的内容,不写入任何东西:

   ```sh
   oa import harbor --source-url https://harbor.example.com \
     --source-user admin --source-token-file ~/.harbor-token \
     --repo myproject:myproject --dry-run
   ```

3. 导入:

   ```sh
   oa import harbor --source-url https://harbor.example.com \
     --source-user admin --source-token-file ~/.harbor-token \
     --repo myproject:myproject --create-repos --state-file harbor-import.state
   ```

4. 重新运行同一条命令,只重试缺失的部分。

一次导入所有项目,每个沿用自己的名字:

```sh
oa import harbor --source-url https://harbor.example.com \
  --source-user admin --source-token-file ~/.harbor-token --all --state-file harbor.state
```

语法:`oa [global flags] import harbor --source-url URL (--repo SRC[:DST]... | --all) [flags]`。

## `--repo` 指什么

Harbor 源导入的是**项目**,而不是单个仓库。`--repo myproject` 复制整个项目 `myproject`;无法指定其下的某一个镜像,因为 Harbor 没有可供导入的单镜像对象。

Harbor 用完整名称 `<project>/<image>` 命名仓库——对代理项目来说就是上游的名字,例如项目 `docker.io` 中的 `docker.io/library/busybox`。OpenArtifact 保持同样的命名空间形态,所以:

- **项目**成为目标 Docker 仓库,
- 其下的**镜像**原样保留。

| Harbor 项目 | Harbor 仓库 | 导入为 |
|---|---|---|
| `docker.io` | `docker.io/library/busybox` | 仓库 `docker.io`,镜像 `library/busybox` |
| `myproject` | `myproject/team/app` | 仓库 `myproject`,镜像 `team/app` |

目标仓库必须是**托管**的(`repo_type: hosted`)。同名的代理或组合仓库会被拒绝;用 `--repo SRC:DST` 给目标改名,或先创建托管仓库,例如用 `--create-repos`。

## 复制什么

对每个项目,导入器读取 Harbor 管理 API(`/api/v2.0`)来列出它的仓库和制品,并用仓库 API(`/v2`)获取清单和 blob:

- 每个镜像的**每个标签**。索引的清单树先复制子项,再复制索引,最后是标签;摘要保持不变。
- **没有标签指向的清单**,即被移走的标签留下的那些。Harbor 通过它的管理 API 列出它们,仅靠仓库 API 做不到。
- **Referrer**——通过 OCI 1.1 `subject` 字段附加的签名、SBOM 和证明清单。它们通过仓库的 referrers 端点列出,并会继续跟进 referrer 的 referrer。仓库返回 404、405 或 400(Harbor 不提供该端点,或无法为代理项目转发它)不算错误,项目的其余部分仍会导入;其他任何失败——认证错误、服务器错误、重试耗尽——都会报告,所以签名或 SBOM 绝不会被悄悄丢掉。
- **Blob** 是共享的:被多个镜像使用的层在一次运行中只传输一次。

目标如何验证它收到的内容,见[签名与证明](../security/attestations.md)。

### 不复制什么

- **项目配置**:成员与角色、机器人账号、保留与标签不可变策略、CVE 白名单、标签、Webhook。请在 OpenArtifact 中重新创建(见 [RBAC](../security/rbac.md)、[清理策略](../repositories/cleanup-and-quotas.md)、[Webhook](../operations/webhooks.md))。
- **扫描报告**和 Harbor 一侧的其他历史。
- **外部层**(Windows 基础镜像):它们的字节在微软的服务器上,没有任何仓库存储它们,所以目标也不持有。

## 认证

- **目标**:OpenArtifact 管理员访问令牌(`--token`、`OA_TOKEN` 或 `oa auth login`)。导入器发送 `X-OA-Import-Created-At`,服务端只对拥有 `manage` 操作的主体采纳它。
- **源**:`--source-user` 和 `--source-token-file`(或 `$OA_IMPORT_SOURCE_USER` / `$OA_IMPORT_SOURCE_TOKEN`)。使用能读取你要复制的每个项目的 Harbor 账号或机器人账号。仓库 API 使用 Docker 令牌流程,由源自己应答;`auth_mode: db_auth` 的 Harbor 也直接接受以 HTTP Basic 传入的凭据。

除回环主机外,拒绝对源使用明文 HTTP。

## 创建时间

Harbor 的制品列表带有推送时间,导入器通过 `X-OA-Import-Created-At` 把它传过去,所以导入的镜像保留它的年龄,基于时间的[清理策略](../repositories/cleanup-and-quotas.md)看到的是原始日期而不是导入日期。只有 `manage` 主体可以设置它。

## 迁移后的客户端设置

OpenArtifact 的 Docker 仓库在主机根路径提供 OCI Distribution API。原来用 `harbor.example.com/<project>/<image>:<tag>` 的客户端改用 `OA_HOST/<project>/<image>:<tag>`——主机之后的路径不变,所以把 DNS 或 ingress 指向 OpenArtifact 无需改动镜像引用,只需改凭据:用[访问令牌或部署令牌](../formats/docker.md#认证)登录,而不是 Harbor 账号。

```sh
echo "$TOKEN" | docker login OA_HOST -u <anyname> --password-stdin
docker pull OA_HOST/docker.io/library/busybox:1.36.1
```
