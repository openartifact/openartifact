<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 47e4362dea9061c217b1493735db1bc240c4e91cc0d59f308584283e63d2c695 -->

# 客户端配置

> 简体中文 · [English](../../formats/client-setup.md)

复制这些配置客户端并发布软件包的命令,把服务端 URL 和仓库名换成你自己的。仓库的 Web UI 连接面板会显示同样的命令。

凭据一律是占位符 `<TOKEN>`。[创建一个 API 令牌](../security/authentication.md)并填到它的位置上。

<ClientSnippets />

空的托管仓库会在它的 **软件包** 标签页里显示同样的发布和使用命令,并带一个创建访问令牌的链接。

在 GitHub 上这一页不显示片段,因为文档站点 <https://openartifact.github.io/> 会渲染它们。在 GitHub 上,请在 Web UI 里打开一个仓库,或阅读[格式矩阵](README.md)里的各格式页面。
