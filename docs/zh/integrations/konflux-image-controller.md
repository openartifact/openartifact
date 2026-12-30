<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 326fefb822631dff9fc8ce367c2c3909c2f76a3a1cff833aead91010ce51c189 -->

# Konflux image-controller

> 简体中文 · [English](../../integrations/konflux-image-controller.md)

让未改动的 Konflux image-controller 在 OpenArtifact 中创建你组件的镜像仓库、拉取和推送凭据与权限。OpenArtifact 应答 controller 所用的那部分 Quay API,所以 controller 以为自己在跟一个 Quay 仓库通信。

当你运行 Konflux 并想让它的构建推送到 OpenArtifact 而不是 Quay 时,就用它。Konflux 里除了 `quaytoken` Secret,什么都不用改。

## 启用 API

1. 设置一个机密加密密钥。该 API 会在请求时再次交出机器人账号的令牌,所以服务端把机器人令牌密封存储,并且没有 `OPENARTIFACT_SECRET_KEY` 就拒绝启动。
2. 创建一个托管 docker 仓库。它扮演 Quay 组织的角色,例如 `konflux`。
3. 打开该 API,并可选地限制客户端可以使用的仓库:

```bash
export OPENARTIFACT_SECRET_KEY=<LONG-RANDOM-STRING>
export OPENARTIFACT_QUAY_API_ENABLED=true
export OPENARTIFACT_QUAY_API_ORGANIZATIONS=konflux
```

该 API 随后在 `/quay/api/v1` 提供服务。这些键列在 [Quay 兼容 API](../getting-started/configuration.md#quay-兼容-apiquayapi) 下。

## 让 image-controller 指向 OpenArtifact

创建一个带全局 `manage` 权限的访问令牌(见[认证](../security/authentication.md#api-令牌)),并把它放进 image-controller 读取的 Secret:

```bash
kubectl -n image-controller create secret generic quaytoken \
  --from-literal=quaytoken=<TOKEN> \
  --from-literal=organization=konflux \
  --from-literal=quayapiurl=https://openartifact.example.com/quay/api/v1
```

把 controller 上的 `QUAY_IMAGE_DEFAULT_VISIBILITY` 设为与该仓库一致(见[可见性属于组织](#可见性属于组织))。环境变量 `QUAY_API_URL`、`QUAY_ORG` 和 `QUAY_TOKEN` 的作用与 Secret 键相同,`QUAY_ADDITIONAL_CA` 在 OpenArtifact 使用私有证书时携带一个 CA 包。

组件随后推送到 `openartifact.example.com/konflux/<NAMESPACE>/<COMPONENT>`。每个 `ImageRepository` 在 `konflux` 仓库中创建镜像 `<NAMESPACE>/<COMPONENT>`。

## controller 能做什么

| Quay 调用 | OpenArtifact 做什么 |
|---|---|
| 创建仓库 | 记录该镜像。创建一个已存在的仓库返回 `Repository already exists`,controller 把它当作成功 |
| 获取、列出、删除仓库 | 读取、列出和移除镜像记录 |
| 创建、获取、列出、删除机器人账号 | 机器人是一个带部署令牌的服务账号。读取机器人会返回它的令牌,与 Quay 一样 |
| 重新生成机器人令牌 | 吊销机器人的令牌并签发一个新的 |
| 设置或移除机器人或用户的权限 | 在那一个镜像上授予读,或读和写 |
| 创建、列出和删除团队、成员及团队权限 | 团队就是一个用户组;它的权限在那一个镜像上授予 |
| 列出和删除标签 | 列出镜像的标签;删除会经过[回收站](../operations/trash.md) |
| 创建、列出、更新和删除通知 | 存储并返回,但从不投递。见[限制](#限制) |

错误使用 Quay 的形状,`{"error_message": "..."}`,并在 controller 读取的 `message` 中放入同样的文本。

## 机器人能触达什么

机器人的令牌是一个部署令牌。它只对它被授予的那些镜像触达仓库:

- `read` 允许拉取那个镜像。
- `write` 允许拉取和推送那个镜像。它从不允许删除标签或清单。
- 管理 API 会拒绝它:部署令牌永远没有 `manage` 权限,所以机器人也无法使用 `/quay/api/v1`。

驱动该 API 的令牌更强大。它可以创建机器人,并把它们授予允许仓库中任意镜像的访问权,所以请把它当作管理员凭据,只交给 image-controller。设置 `OPENARTIFACT_QUAY_API_ORGANIZATIONS` 把它限制在你打算使用的仓库上。

删除机器人会移除它的服务账号、令牌和授权。

删除组织对应的托管仓库会移除它的机器人账号及其令牌、它的团队和镜像权限。仓库在[回收站](../operations/trash.md)中时这些会保留,以便恢复时一并找回;清除仓库时才移除它们。

## 可见性属于组织

Quay 按镜像设置可见性。OpenArtifact 按托管仓库设置,通过仓库的 `public` 设置。该 API 为每个镜像报告仓库的值作为 `is_public`。

一个创建仓库请求如果它的 `visibility` 与仓库不同,会以点名该不一致的 `400` 被拒绝,改成另一个值的变更可见性请求也一样。相同值则成功。请让仓库的可见性和 `QUAY_IMAGE_DEFAULT_VISIBILITY` 保持一致。

## 删除镜像

通过 API 删除仓库会先按删除标签的方式删除它的每个标签,然后移除镜像记录、它的权限和它的通知。只要仓库保留[回收站](../operations/trash.md),标签就进入回收站。启用[不可变发布](../operations/trash.md#不可变发布)时,仍带有标签的镜像会以 `409` 拒绝,且不移除任何内容;管理员可以用 `?force=true` 覆盖。清单和层不在这里删除:docker [垃圾回收](../formats/docker.md#垃圾回收)会在没有任何东西引用它们、且宽限期(`OPENARTIFACT_DOCKER_GC_GRACE_PERIOD`,默认 `24h`)过去之后回收它们。

## 限制

- **通知不会投递。** Quay 的 `repo_push` 载荷无法映射到 OpenArtifact 的事件格式,所以该 API 只存储 controller 发送的内容。请在仓库上使用 [Webhook](../operations/webhooks.md) 来响应推送。
- **没有 `admin` 角色。** 权限是 `read` 或 `write`;任何其他角色都以 `400` 被拒绝。
- **组织就是仓库。** `organization` 值必须指名一个托管 docker 仓库。代理仓库和组合仓库会被拒绝。
- **团队角色未建模。** 每个团队成员都是普通成员;创建团队请求中的角色会被忽略。
- **Quay 表面积不在 OpenAPI 文档中。** 它遵循 Quay API,而不是 OpenArtifact 的约定(snake_case 信封、`{error, code}` 错误),所以它在这里以及 Quay 自己的参考中描述,而不是在 [REST API](api.md) 中。
- **更改机密密钥会让已存储的机器人令牌不可读。** 读取这样的机器人返回 `500`;请重新生成它的令牌。
