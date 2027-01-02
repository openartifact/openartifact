<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 12002bdc95fc8dcdd4938c85e3ddd70db0039a946ee145e7ab21cb914f51e378 -->

# Ivy 与 sbt

> 简体中文 · [English](../../formats/ivy-sbt.md)

发布和解析 Ivy 与 sbt 制品。用托管仓库存放你自己的制品,用代理缓存上游的 Ivy 或 Maven 布局仓库,用组合把若干个放到一个 URL 之后。Ivy 和 sbt 是两个格式,URL 前缀不同、行为相同。

| 项 | Ivy | sbt |
|---|---|---|
| 仓库 URL | `HOST/repos/ivy/REPO` | `HOST/repos/sbt/REPO` |
| 格式 id | `ivy` | `sbt` |
| 仓库类型 | 托管、代理、组合 | 托管、代理、组合 |
| 默认上游(代理) | 无 | 无 |

仓库类型见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

## 配置客户端

仓库的 Web UI 连接面板会用你自己的 URL 显示同样的命令。

```scala
// build.sbt
resolvers += "REPO" at "HOST/repos/sbt/REPO"
credentials += Credentials("openartifact", "HOST", "<USERNAME>", "<TOKEN>")
ThisBuild / publishTo := Some("REPO" at "HOST/repos/sbt/REPO")  // then: sbt publish
```

使用纯 http 时,sbt 还要求在 resolver 和 `publishTo` 上加 `.withAllowInsecureProtocol(true)`:`("REPO" at "http://HOST/repos/sbt/REPO").withAllowInsecureProtocol(true)`。

```xml
<!-- ivysettings.xml -->
<ibiblio name="REPO" m2compatible="true" root="HOST/repos/ivy/REPO"/>
<!-- publish -->
<ivy:publish resolver="REPO" pubrevision="1.0" overwrite="true">
  <artifacts pattern="dist/[artifact]-[revision].[ext]"/>
</ivy:publish>
```

- `Credentials` 行里的 `HOST` 是服务端不带端口的主机名。sbt 只按主机匹配凭据,所以 `host:port` 找不到任何凭据。
- 凭据是 Basic,密码用令牌。
- realm 必须正好是 `openartifact`,即服务端 `WWW-Authenticate` 质询的 realm。换成其他 realm,sbt 不发送凭据,发布随后以 `401` 失败。

## 发布

按上面的方式运行 `sbt publish` 或 `ivy:publish`。两个处理器都在各自前缀下的 `/*` 上注册 `GET`、`HEAD`、`PUT` 和 `DELETE`。

- 上传上限是 500 MiB。应答是 `201`,带 `{id, sha256}`。
- 发布一个已存在的文件就是覆盖。相同的字节是幂等的 `201`。不同的字节替换文件,一旦没有任何东西引用旧 blob,旧 blob 就被删除。
- 在带有[不可变发布](../operations/trash.md#不可变发布)的仓库中,对一个发布的不同上传以及删除一个发布都返回 `409`,除非管理员传入 `?force=true`。`-SNAPSHOT` 版本保持可变。
- [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)在发布时强制执行(超出配额返回 `507`)。覆盖会释放被替换的文件。
- 只有你 `PUT` 的文件会被存储。不会生成 `ivy.xml`、POM、`maven-metadata.xml` 或校验和文件。
- 文件按内容存储,每个文件一个 sha256。扩展名取自文件名。
- 隔离和 Webhook(`artifact.uploaded`、`artifact.deleted`)与其他格式一样适用。

如果你在较早的版本下把文件发布到了多段 group,见[升级](../getting-started/upgrading.md)。

## 安装与使用

按[配置客户端](#配置客户端)所示,把解析器指向仓库 URL。`HEAD` 的应答与 `GET` 一样,只是没有响应体(状态码、`Content-Type`、`Content-Length`)。解析器用它来在抓取文件之前探测文件。

### 路径与布局

路径是两种布局之一:

| 布局 | 路径 | 使用者 |
|---|---|---|
| Maven | `<group as directories>/<module>/<version>/<module>-<version>[-classifier].<ext>` | sbt 的默认发布、`m2compatible` 的 Ivy 解析器 |
| Ivy | `<org>/<module>/<revision>/<filename>` | Ivy 的默认模式 |

在 Ivy 布局中,文件名可以包含子目录(`jars/lib-1.0.jar`)。

- 当路径超过四段、且文件名以 `<module>-<version>` 开头时,按 Maven 布局识别。`-SNAPSHOT` 版本目录还存放以基础版本命名的带时间戳文件。
- 模块之前的一切都是 group,用点连接。`com/example/lib/1.0/lib-1.0.jar` 的 group 是 `com.example`,模块是 `lib`,版本是 `1.0`。把 group 写成一个带点的段(`com.example/lib/1.0/lib-1.0.jar`)是同一个坐标。
- 其他任何路径都按 Ivy 读取:前三段是 org、模块和修订,其余是文件名。
- 少于四段,或有空段,`PUT` 返回 `400 invalid path`,`GET`、`HEAD` 和 `DELETE` 返回 `404`。

不支持动态修订(`latest.integration`、`1.+`、版本范围)。它们需要目录列表,而代理和托管仓库都不提供。请固定版本,或者在上游发布了 `maven-metadata.xml` 的地方通过它来解析。

<a id="proxy-and-group"></a>
## 代理

Ivy 或 sbt 代理像 [Raw 或 Maven 代理](../repositories/hosted-proxy-group.md#代理仓库)那样按键路径镜像上游。`upstream_url` 是 Ivy 布局或 Maven 布局仓库的根。`HOST/repos/<format>/PROXY/<path>` 从 `<upstream_url>/<path>` 获取。没有默认上游。

两种布局都可用,所以同一个代理能服务 Ivy 解析器、sbt(包括插件解析)和 coursier。`https://repo.scala-sbt.org/scalasbt/sbt-plugin-releases` 是 sbt 插件仓库(Ivy 布局)。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"sbt-plugins","format":"sbt","repo_type":"proxy",
       "upstream_url":"https://repo.scala-sbt.org/scalasbt/sbt-plugin-releases"}'
```

```
# ~/.sbt/repositories (start sbt with -Dsbt.override.build.repos=true to use only these)
[repositories]
  local
  maven-central
  oa-plugins: HOST/repos/sbt/sbt-plugins/, [organization]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)[revision]/[type]s/[artifact](-[classifier]).[ext]
```

sbt 在构建定义里解析插件,所以私有仓库的凭据放在项目的构建定义里:

```scala
// project/credentials.sbt
credentials += Credentials("openartifact", "HOST", "<USERNAME>", "<TOKEN>")
```

Ivy 把同样的布局当作 `url` 解析器,配合 `m2compatible="false"` 和下面这个模式,位于 `HOST/repos/ivy/PROXY` 之下。Coursier 把它当作 `-r 'ivy:HOST/repos/sbt/PROXY/<pattern>'`。

```
[organisation]/[module]/(scala_[scalaVersion]/)(sbt_[sbtVersion]/)[revision]/[type]s/[artifact](-[classifier]).[ext]
```

向代理的上传(`PUT`、`DELETE`)返回 `405`。

- **校验和。** 一旦上游应答 `200`,代理就向它索取发布在文件旁边的校验和:先是 `.sha256`,然后是 `.sha1`,再是 `.md5`,取上游拥有的第一个。代理把它与文件的哈希比较。不匹配,或校验和请求的失败不是 `404` 或 `410`,都返回 `502`,且不缓存任何内容。
- **不可变文件。** 通过校验的发布文件一旦缓存就不可变:永不重新校验,上游宕机时也照样提供。校验和来自同一个上游,所以这检测的是损坏和截断的传输,而不是上游本身已被攻陷。
- **上游没有校验和。** 上游没有可用校验和的文件只按 `cache_ttl_seconds` 提供和缓存。缺失的文件只花一次上游请求,因为校验和是在文件存在之后才抓取的。
- **元数据文件。** 校验和、签名和元数据文件(`.md5`、`.sha1`、`.sha256`、`.sha512`、`.asc`、`maven-metadata*.xml`)和 `-SNAPSHOT` 文件按上游的样子镜像,并按 `cache_ttl_seconds` 缓存。
- **HTML 应答。** 对 `.jar`、`.pom`、`.xml`、`.zip`、`.war`、`.ear`、`.aar`、`.module`、`.gz`、`.tgz` 或校验和路径的 `200` HTML 应答(强制门户页面)以 `502` 拒绝。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。Ivy 和 sbt 特有的部分:

- **最小发布时长。** `min_age_hours` 没有效果:上游元数据不给任何版本标注日期。
- **策展。** 规则把模块命名为 `group:module`(group 带点,和 Maven 一样),版本按版本目录所显示的写。
- **sbt 插件。** 在 Maven 布局中,模块名是带后缀的目录名,例如 `com.example:my-plugin_2.12_1.0`,即使文件名省略了后缀也一样。在 Ivy 布局(`com.example/my-plugin/scala_2.12/sbt_1.0/1.0.0/`)中是 `com.example:my-plugin`。针对 `com.example:my-plugin*` 的规则涵盖两者。
- 被阻止版本的 jar、POM 和 `ivy.xml` 返回 `403` 并附带原因,即使已被缓存也一样。
- `maven-metadata.xml`、校验和与签名文件不受管控,所以解析器仍可能列出该版本。

## 组合

组合按成员顺序尝试,第一个拥有该文件的成员应答。组合仓库是只读的:`PUT` 和 `DELETE` 返回 `405`。

- 应答 `404` 的成员被跳过。没有成员拥有该文件时,某个成员失败会让组合作答 `502`。
- Ivy 和 sbt 组合仓库不合并 `maven-metadata.xml`:第一个拥有它的成员胜出。
- 托管成员优先赢得软件包名:当某个可读的托管成员持有请求路径的模块(组织或 group,以及模块名)时,代理成员不再为它应答,除非 `merge_proxy_versions` 为 `true`。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- 所有权按托管成员的记录、对路径的两种布局读法分别读取,所以把 group 写成带点或带斜杠的形式都不会绕过这条规则。
- 检查所有权时发生数据库错误,组合返回 `502`,而不是提供代理的文件。

## 限制与行为

| 限制或行为 | 值 |
|---|---|
| 上传请求体 | 500 MiB |
| 发布应答 | `201`,带 `{id, sha256}` |
| 删除应答 | `204` |
| 超出配额 | `507` |
| 在 `immutable_releases` 仓库中覆盖或删除一个发布 | 返回 `409`,除非管理员传入 `?force=true` |
| 写入代理或组合仓库 | `405` |

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `sbt publish` 以 `401` 失败 | realm 错误,或凭据的主机带了端口 | 用 realm `openartifact` 和单独的主机名 |
| 发布时返回 `400 invalid path` | 路径少于四段,或有空段 | 检查坐标和发布模式 |
| 你发布的文件返回 `404` | 路径按另一种布局读取,或坐标不同 | 检查上面的布局表 |
| 发布时返回 `409` | 该文件是 `immutable_releases` 仓库中的一个发布 | 发布一个新版本,或让管理员发送 `?force=true` |
| 发布时返回 `507` | 仓库配额已超出 | 释放空间或提高配额 |
| 发布时返回 `405` | 目标是代理或组合仓库 | 发布到托管仓库 |
| 通过代理下载返回 `502` | 校验和不匹配,或上游失败 | 重试;检查上游 |
| 通过代理请求 jar 或 POM 返回 `403` | 策展规则阻止了该版本 | 请管理员修改规则 |
| `latest.integration` 或 `1.+` 修订无法解析 | 不支持动态修订 | 固定版本 |
