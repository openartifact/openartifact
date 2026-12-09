<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# 翻译文档

`docs/zh/` 是 `docs/` 的简体中文译本,目录结构与英文完全镜像:英文的 `docs/formats/npm.md`
对应 `docs/zh/formats/npm.md`。改英文页时请同步改中文页,否则中文页会逐渐过期。

## 页面骨架

每页开头固定以下几行,再接标题和语言切换行。第三行(SPDX 头之后的空行再下一行)是记录
英文原页 sha256 的标记,由 `make docs-sources` 写入;不要手写,改了英文页就同步中文页并重新生成:

```
<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: <英文原页的 sha256> -->

# <中文标题>

> 简体中文 · [English](<回到英文原页的相对路径>)
```

## 与英文原页同步

英文页是权威版本。改动英文页后,请在同一处改动里同步对应的中文页,然后运行 `make docs-sources`
把标记里的 sha256 更新为新的英文内容。`make docs-check` 会在某个中文页记录的 sha256 与它
英文原页的当前内容不一致时打印一条警告,列出已经落后的页面。警告不会让检查失败——英文页可以先改,
中文页随后跟上——但它让这种滞后在 CI 里可见,而不是悄无声息。

## 不许改动的内容

- 围栏代码块内部原样保留(含 ``` 行上的语言标注),只译其中的解释性注释。
- 行内代码 `` `...` `` 的内容不译;`HOST`、`REPO`、`HOSTPORT`、`<TOKEN>` 等占位符原样保留。
- 相对链接的**目标路径**不改(目录结构镜像,链接天然有效),只译方括号里的文字。
- 配置键、环境变量名、CLI 旗标、API 路径、状态码、指标名、表名、版本号一律原样。
- `<ClientSnippets />` 之类 Vue 组件标签原样保留。

## 锚点

跨页链接的 `#anchor` 指向另一页的标题。英文锚点由英文标题生成,中文页的标题是中文,
所以锚点要写成中文标题的 GitHub slug:小写、空格换成 `-`、去掉标点、保留中文。

`make docs-check` 会校验每个相对链接的文件和锚点是否存在,也要求 `docs/zh/README.md`
链接中文树下的每个页面(和英文索引一样)。

## 术语表

| English | 中文 |
|---|---|
| artifact | 制品 |
| repository | 仓库 |
| package | 软件包 |
| hosted / proxy / group repository | 托管 / 代理 / 组合仓库 |
| upstream | 上游 |
| access token | 访问令牌 |
| service account | 服务账号 |
| permission target | 权限目标 |
| project | 项目 |
| user group | 用户组 |
| release bundle | 发布捆绑包 |
| promotion / promote | 晋级 |
| trash | 回收站 |
| cleanup policy | 清理策略 |
| quota | 配额 |
| stale | 陈旧(继续提供陈旧副本) |
| federation / peer | 联邦 / 对等节点 |
| quarantine | 隔离 |
| signing / fingerprint | 签名 / 指纹 |
| blob | blob(不译) |
| webhook | Webhook(不译) |

产品名与格式名一律保留英文原文:`OpenArtifact`、`oa`、`npm`、`Maven`、`Docker`、`Helm`、
`Terraform`、`Postgres`、`Prometheus` 等。界面里已有的用词以 `web/src/i18n/locales/zh-Hans/`
为准。

## 行文

- 操作步骤的主语用"你",描述产品行为用"OpenArtifact"或"服务端";现在时;不用"我们"。
- 标点用中文全角,中英文之间留一个半角空格。
- 一句一个论点,一个列表项不超过约 40 个汉字。
- 不概括、不删段、不合并小节:英文有多少内容,中文就有多少。

## 校验

提交前跑:

```sh
make docs-check   # 生成的参考文档、相对链接和锚点、索引条目
```

在文档站点仓库(openartifact.github.io)里,`zh/` 下的每个页面还必须在
`.vitepress/sidebar.ts` 的 `中文` 分组里有一条,否则站点 CI 失败。
