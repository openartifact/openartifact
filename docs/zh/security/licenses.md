<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: cce355b12ffc703f800439de5bee22fc2b2012ff84fb5f6f4ddf98319a3889d7 -->

# 许可证元数据

> 简体中文 · [English](../../security/licenses.md)

OpenArtifact 如何找出软件包的许可证，以及它如何处置无法解析的许可证。策略、隔离与扫描端点见[扫描](scanning.md#许可证扫描与策略)。

## 包文件才是事实来源

上传请求带有对软件包的声明：twine 的表单字段、npm 的发布 JSON、Cargo 的发布元数据。一个什么都不发（`curl`、极简工具）或发假信息的客户端，本会决定[许可证策略](scanning.md#阻止许可证)看到什么。因此 OpenArtifact 从上传的文件本身读取许可证：

- **上传**时，在存入任何东西之前，`block` 策略执行依据的就是读取结果；
- **许可证扫描**时，以及许可证**属性**变更时，从存储在 blob 存储里的文件读取。

请求自身的字段只是**回退**，只在文件可读、但没有声明任何许可证时使用。它们绝不被合并进文件声明的许可证，也绝不覆盖文件声明的许可证。一个许可证完全读不出来的文件是另一种情况，见[下文](#许可证读不出来的文件)。

## 每种格式读什么

| 格式 | 读取的文件 | 顺序 |
|---|---|---|
| Cargo | `.crate` 的 `Cargo.toml` | `package.license`；旧的 `MIT/Apache-2.0` 按 `MIT OR Apache-2.0` 读取。只写 `license-file` 不声明任何东西。回退：发布元数据里的 `license` |
| Helm | chart 的 `Chart.yaml`（只读根 chart，不含子 chart） | `artifacthub.io/license` 注解：Chart.yaml 没有 license 字段 |
| Ivy | 存储的模块描述符，`ivy.xml` 或 `ivy-<revision>.xml`（扫描会读它；上传按[扫描](scanning.md#阻止许可证)中的方式检查） | `<info>` 的每个 `<license name>`；某个许可证没有 name 且 URL 是规范 URL 时，用 `url`。模块的其他文件（jar、校验和、`ivysettings.xml`）都通过该描述符判定 |
| Maven | 上传的 `.pom`，或已存储 `.jar` 里内嵌的 `META-INF/maven/**/pom.xml` | 每个 `<license><name>`；某个许可证没有 name 且 URL 是规范 URL 时，用 `<url>` |
| npm | tarball 的 `package.json`（深度为一：`package/package.json`） | `license`（字符串，或 `{"type": …}`），否则旧的 `licenses` 数组。回退：发布 JSON 里的版本清单 |
| NuGet | `.nupkg` 根部的 `.nuspec` | `<license type="expression">`，否则一个能指认某一种许可证的 `<licenseUrl>`（`https://licenses.nuget.org/<expression>`，或 canonical 的 apache.org、opensource.org、gnu.org URL）。其他任何 URL 都不指认任何许可证。`<license type="file">` 不声明任何东西 |
| PyPI | wheel：`*.dist-info/METADATA`；sdist：`.tar.gz` 或 `.zip` 的 `PKG-INFO` | `License-Expression`（[PEP 639](https://peps.python.org/pep-0639/)）；否则一个短的、单行的 `License:`（最多 100 个字符，不是 `UNKNOWN`：更长的取值是许可证正文）；否则指认某一种许可证的 `License ::` 分类器。第一个给出结果的步骤胜出。表单回退：`license_expression`、`license`、`classifiers` |
| RubyGems | `.gem` 的 `metadata.gz` | gemspec 的 `licenses` |

其他格式保留各自的读取器（Conda、Debian、Docker、RPM；见[扫描](scanning.md#阻止许可证)）；Conan、Go、raw 和 Terraform 软件包不声明许可证，请改用[属性](../repositories/properties.md)。

## 不是 SPDX 的名称

许可证按软件包写下的样子保留，然后归一化：一个 trove 分类器、一个 Maven 名称，或一个恰好指认某一种许可证的常见别名，会变成它的 SPDX id（`License :: OSI Approved :: MIT License` → `MIT`，`The Apache Software License, Version 2.0` → `Apache-2.0`）。不指认某一种许可证的名称**不**猜测：`BSD`、分类器 `BSD License`（2、3 还是 4 条款？）、`GNU General Public License (GPL)`（哪个版本？）、`Artistic License`、`Public Domain` 都保持原样。

经过这一步之后仍不是已知标识符构成的合法 SPDX 表达式的许可证是**无法解析的**：

- 扫描把它列在 `unresolved_licenses` 里，Web UI 把它标出来；
- 它按写下的样子求值：一个拒绝列表条目或允许列表条目只要拼写与之相同（不区分大小写）就会匹配它，别的一概不匹配。例如 Django 3.0 的 wheel 声明 `License: BSD`；拒绝 `BSD` 的策略匹配它，拒绝 `BSD-3-Clause` 的不匹配；
- 在允许列表下，无法解析的许可证不被允许，除非列表点名了它。

## 许可证读不出来的文件

客户端可能发来一个本服务端读不了、但它自己的工具读得了的文件（PyPI 的 `.egg` 或 `.exe`、损坏的归档、没有 `METADATA` 的 wheel、解析不了的 `.pom`）。若为此相信请求的字段，那些字段就会覆盖真正的许可证，所以结果取决于仓库的策略：

| 仓库有启用中、动作为 `block` 的策略 | 上传 | 扫描、许可证属性变更 |
|---|---|---|
| 是 | 拒绝：`422`，代码 `LICENSE_METADATA_UNREADABLE`，不存储任何东西 | 拒绝：`422 unreadable_artifact`；属性变更会被保存但不求值 |
| 否 | 按客户端字段接纳 | 按制品的许可证属性求值 |

这适用于 Cargo 包文件、已存储的 Ivy 描述符、Maven `.pom` 文件，以及 Helm、npm、NuGet、PyPI 和 RubyGems 的包文件（扫描）；Maven jar、校验和或 `maven-metadata.xml` 则通过它的 `.pom` 判定。一个可读、只是没声明许可证的文件不会被拒绝：它藏不住许可证，而客户端字段照旧是回退。要在阻塞策略下发布这样的文件，请以本服务端能读取的形式把许可证加进包元数据。

每个许可证扫描结果都会在 `license_source` 里说明它的许可证来自哪里：

- `artifact`：许可证里包含从已存储包文件读出的；
- `client_declared`：它们只来自客户端声明的东西（制品的[许可证属性](../repositories/properties.md)），因为文件没声明许可证、在没有阻塞策略时读不出来，或属于没有许可证元数据的格式（raw、Go、Conan、Terraform）。扫描页面会给这类结果打标签。

在这个字段出现之前存储的结果都是 `client_declared`。

## 晋级

[晋级发布捆绑包](../../reference/api/bundles.md)会针对被复制内容的许可证检查目标仓库的许可证策略：

- Cargo、Composer、npm、PyPI、RubyGems、Ansible、Conda、apk、Pacman、Debian 和 RPM 在各自存储的行里保留上传时随文件一起写下的许可证（上传时从包文件读取），晋级判定的就是它。
- Helm、NuGet、Maven、sbt 和 Ivy 从已存储的包文件读取，与许可证扫描的读法完全一致（Maven jar 通过其版本的 `.pom` 判定，并解析父 pom）。该文件的[许可证属性](../repositories/properties.md)也计入，与扫描时一样。

如果这样的文件读不出来，或者读起来不安全，而目标有阻塞策略，晋级会像上传一样被拒绝，返回 `422` 和代码 `LICENSE_METADATA_UNREADABLE`；不复制任何东西。没有阻塞策略时，它按该文件的许可证属性继续。

## Maven 父 pom

一个没声明 `<licenses>` 的 pom 会像 Maven 那样从它的 `<parent>` 继承：声明了许可证的 pom 保留自己的，否则沿链条向上，套用父 pom 的。

- 父 pom 按其 `groupId:artifactId:version` 查找，先在 pom 自己所属的仓库里找，然后在仓库所属的每一个[组合仓库](../repositories/hosted-proxy-group.md)的其他成员里、按各组合仓库的优先级顺序找：托管成员贡献它存储的 pom，代理成员贡献它**已经缓存**的 pom（来自 Maven Central 的父 pom 通常如此，例如 `spring-boot-starter-parent`，只要有一次构建通过组合仓库解析过它）。上传或扫描时不会向上游抓取任何东西，所以代理尚未缓存的父 pom 就是无法解析的。
- 链条最多向上追 10 层，遇到环（一个 pom 直接或间接是自己的祖先）就停止。
- 版本是属性（`${revision}`）的父 pom 无法解析。
- 继承适用于上传检查（阻塞策略能看到继承来的许可证）、pom 的许可证扫描，以及 SBOM（它读取存储的扫描结果）。

当父 pom（还）不可得时，该 pom 被接纳，其扫描结果记录为无许可证（「无法解析」）。每次上传递交一个 `<packaging>pom</packaging>` 的 pom，该仓库以及与之同属一个组合仓库的托管仓库里那些无法解析的 pom 都会被重新解析（每个仓库、每次上传最多 500 个）：链条如今能触达许可证的那些，其扫描结果会被重写；违反阻塞策略的那个会连同身边存储的文件一起被隔离。落到**代理缓存**里的父 pom 不会触发这一过程；请重新扫描该 pom（`POST /api/v1/repositories/REPO/license/scan`），它会以同样的方式查找父 pom。像 Maven reactor 那样先部署父 pom 再部署子 pom，或者先通过组合仓库构建让代理缓存住父 pom，都能避免无法解析的状态。

另一个组合成员里父 pom 的许可证，对任何能扫描该 pom 的人都可见：它们只会以该 pom 自身许可证的形式出现。

## 恶意文件

包文件不可信。读取它们从不写磁盘，而且有上限：

- 每个元数据文件限制为 1 MiB（pom 为 4 MiB），解压后的流限制为 512 MiB；
- 只查看固定的成员路径；含 `..`、以 `/` 开头或含反斜杠的名称永不匹配，所以遍历路径无法冒充元数据文件；
- 归档里同一个元数据文件有**两**个候选（两个 `METADATA`、两个 `package.json`、两个 `.nuspec`）会被拒绝，因为各家安装器读哪一个并不一致。

超出这些上限的上传返回 `422` 和代码 `LICENSE_METADATA_UNSAFE`，不存储任何东西。扫描或属性变更返回 `422 unsafe_artifact`。仅仅格式有问题的文件（不是 zip、无法解析的 `Cargo.toml`）按没声明任何东西处理，回退照旧适用。

## 局限

- Maven 父 pom 只在 pom 自己的仓库及其所属组合仓库的成员里查找（已存储或已被代理缓存）；不会向上游抓取任何东西。见 [Maven 父 pom](#maven-父-pom)。
- 没有阻塞策略时，读不出来的文件按客户端字段判定（标记为 `client_declared`）。
- Conda、Debian、Docker、Helm 和 RPM 保留各自的读取器，Ivy 和 sbt 的上传（上传的 `ivy.xml` 和 `.pom`）也一样：它们都不受 `LICENSE_METADATA_UNREADABLE` 约束，那里的描述符解析不了就等于没声明许可证。重新扫描一个已存储、但解析不了的 Ivy 描述符，会和任何其他文件一样在阻塞策略下被拒绝。
- 仓库**对外提供**的元数据（Cargo 索引、npm packument、PyPI JSON）仍然是客户端的。只有许可证策略判定和许可证扫描使用文件的许可证。
- 已有的许可证扫描结果不会被重写：重新扫描制品，才能取用该文件的许可证。
