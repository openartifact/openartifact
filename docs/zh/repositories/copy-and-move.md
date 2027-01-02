<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 5d08bc9c991d137807aa3f9f7fa778300b5c7ea653b487e9102f574fd81ac9bc -->

# 在仓库之间复制和移动制品

> 简体中文 · [English](../../repositories/copy-and-move.md)

把一个软件包版本,或一个制品,从托管仓库复制到另一个同格式的托管仓库,或移动它。不会复制任何字节:两个仓库引用同一个已存储文件。

用它把构建从暂存仓库发布到发布仓库,或纠正一次上传到了错误仓库的失误。对于一整组带审批的封闭制品,请改用[发布捆绑包晋级](release-bundles.md#晋升捆绑包)。

## 用 CLI 复制和移动

把 `com.acme:core` 1.4.0 从 `staging` 复制到 `releases`:

```bash
oa cp staging releases com.acme:core@1.4.0
```

先查看会发生什么。不会写入任何内容:

```bash
oa cp staging releases com.acme:core@1.4.0 --dry-run
```

移动它:先做复制,然后源文件进入 `staging` 的回收站:

```bash
oa mv staging releases com.acme:core@1.4.0
```

在一条命令里指定多个版本。它们要么全部成功,要么全部失败。用 `--sha256` 按内容选择某个制品(而不是按版本),当多个制品的摘要相同时再用 `--path`:

```bash
oa cp staging releases --sha256 <HEX_DIGEST> --path com/acme/core/1.4.0/core-1.4.0.jar
```

对 Docker 仓库请给出清单摘要。`--path` 可以指名一个标签,在共享该摘要的镜像之间挑选。所选清单的每个标签都会被复制。

`--format json` 打印报告。旗标见 [CLI 参考](../../reference/cli.md)。

## 在 Web UI 里复制和移动

在托管仓库中打开一个软件包版本,然后在 **更多操作** 菜单里选择 **复制到…** 或 **移动到…**。对话框列出同格式、你有写权限的托管仓库。选中一个会显示试运行结果。确认后才会执行。**移动到…** 需要源上的删除权限。

## 从 AI 智能体复制和移动

通过 [MCP](../integrations/mcp.md#复制和移动) 连接的智能体用 `copy_artifacts` 和 `move_artifacts` 工具复制和移动。除非智能体明确要求写入,它们会先做试运行,所以智能体可以先给你看报告。它们不能强制。智能体的令牌需要下面的权限。

## 会复制什么

- 该版本的每个存活文件,以及格式为它保留的元数据。
- 制品的[属性](properties.md)。
- Docker 镜像:清单和指向它的标签。多架构索引还会带上它的子清单。

不复制:

- 扫描结果。目标仓库把复制当作一次上传:它的 Webhook 会触发,它的上传扫描和许可证策略会运行。目标的阻塞性许可证策略拒绝的复制不会执行。
- 创建时间。复制的时间就是它被创建的时间。

目标仓库生成的元数据(软件包索引、packument、repodata)会在后台刷新。

## 当目标仓库已经有该内容时

| 目标仓库持有 | 结果 |
|---|---|
| 这些坐标下什么都没有 | `copied` |
| 相同的内容 | `existing`,不写入任何内容 |
| 不同的内容 | `409 conflict`,不改变任何东西 |

管理员可以传 `--force`(API 中为 `"force": true`)来替换冲突的内容。被替换的文件进入目标仓库的回收站,可以恢复。`--force` 还允许一次移动把发布从带有[不可变发布](../operations/trash.md)的源仓库中取走。

## 一次移动会做什么

一次移动就是一次复制,接着在一个事务里把源文件移入源仓库的[回收站](../operations/trash.md)。在保留期内可以从那里恢复它们;它们的属性也会随它们一起回来。

以下情况下移动会以 `409` 被拒绝:

- 一个已封存的[发布捆绑包](release-bundles.md)持有该文件,因为捆绑包会失去它的内容;
- 该版本是一个发布,而源有不可变发布(除非强制);

被隔离的源制品在复制和移动时都以 `403` 被拒绝。请求被拒绝时,不改变任何东西。

对 Docker,一次移动会把你指名的清单及其标签移入回收站。索引的子清单和 blob 会留在源仓库,直到它的垃圾回收发现它们未被使用。

## 权限

| 操作 | 需要 |
|---|---|
| 复制 | 源上的 `read` 和目标上的 `write` |
| 移动 | 相同,加上源上的 `delete` |
| `force` | 管理员 |

权限按每个制品在源仓库中的路径检查。对 Docker,这就是注册表使用的路径:`<image>/manifests/<digest>`,不带仓库名称。项目角色也通过每个仓库的项目生效。无法读取源或目标的调用方得到 `404`。带受限范围的令牌也受到同样的限制。代理仓库和组合仓库,以及其他格式的目标,都以 `400` 被拒绝。

## 使用 API

`POST /api/v1/repositories/{source}/copy` 和 `POST /api/v1/repositories/{source}/move` 接受相同的请求体:

```json
{
  "target": "releases",
  "items": [
    {"package": "com.acme:core", "version": "1.4.0"},
    {"sha256": "<HEX_DIGEST>", "path": "com/acme/other/2.0/other-2.0.jar"}
  ],
  "dry_run": false,
  "force": false
}
```

一个条目是一个软件包加版本(该版本的每个存活文件),或一个 `sha256` 加可选的 `path`。一次请求携带 1 到 500 个条目。响应统计 `copied`、`existing` 和 `replaced` 的制品,并按条目列出它们。试运行返回相同的报告,且不写入任何内容。端点见 [REST API 参考](../../reference/api/repositories.md)。

## 审计与 Webhook

- 一条 `artifact.copied` 或 `artifact.moved` 审计事件记录源、目标和条目。每个被复制的制品还会在目标得到一条 `artifact.uploaded` 事件,每个被移动的制品还会在源得到一条 `artifact.deleted` 事件。
- [Webhook](../operations/webhooks.md) `artifact.uploaded`(目标)以及移动时的 `artifact.deleted`(源)会按制品触发。
- 目标仓库的配额会计入这些复制。

## 不支持

- 代理缓存制品无法转为托管仓库所有。
- 复制绝不改变格式。
- 没有整个仓库或路径前缀的复制:请指名各个版本。
