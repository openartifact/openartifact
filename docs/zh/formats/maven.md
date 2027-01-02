<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 584324aaa170bc350d4817e546bb383979fe687b382b3bd5daf16ffe430a630b -->

# Maven

> 简体中文 · [English](../../formats/maven.md)

用 Maven 2 布局的仓库,配合 `mvn` 和其他 Maven 协议客户端部署与解析制品。它可以是托管仓库、上游仓库的代理,或两者的组合仓库。服务端生成 `maven-metadata.xml` 和所有校验和。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/maven/REPO` |
| 格式 id | `maven` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | 无:`upstream_url` 必填 |

## 配置客户端

Web UI 的连接面板会用你自己的 URL 显示同样的命令。用令牌作为密码:

```xml
<!-- ~/.m2/settings.xml -->
<settings>
  <servers>
    <server>
      <id>REPO</id>
      <username><USERNAME></username>
      <password><TOKEN></password>
    </server>
  </servers>
</settings>
```

部署:

```sh
mvn deploy -DaltDeploymentRepository=REPO::default::HOST/repos/maven/REPO
```

要解析依赖,把仓库加进 `pom.xml`。需要凭据时,`id` 必须与 `<server>` 的 id 一致:

```xml
<repositories>
  <repository>
    <id>REPO</id>
    <url>HOST/repos/maven/REPO</url>
  </repository>
</repositories>
```

## 发布

发布就是普通的 Maven 线路协议:每个文件一个请求。没有单独的 REST 上传端点。

```text
PUT /repos/maven/REPO/<group/path>/<artifactId>/<version>/<file>
```

| 请求 | 行为 |
|---|---|
| `PUT <path>` | 存储文件;新增返回 `201`,替换或相同返回 `200` |
| `PUT <file>.md5`、`.sha1`、`.sha256`、`.sha512` | 应答 `200` 并丢弃;服务端在接收文件时计算 SHA-256 和 SHA-1,在被请求时通过对已存储文件做哈希来提供 `.md5` 和 `.sha512` |
| `PUT .../maven-metadata.xml` | 应答 `200` 并丢弃;元数据始终由服务端生成 |
| `DELETE <path>` | 删除一个文件,`204`;以 `/` 结尾的路径返回 `405` |
| `MKCOL` | 对 WebDAV 客户端应答 `200` |

响应头 `X-Oa-Artifact-Id` 带有 [properties API](../repositories/properties.md) 所用的软件包 id。

`PUT` 时的检查规则:

- 路径必须能解析为 `group/artifactId/version/filename`,否则返回 `400 invalid maven repository path`。
- 文件名以 `<artifactId>-<version>` 开头,然后是可选的 `-<classifier>` 和扩展名。否则返回 `400`。
- 带时间戳的快照使用 `<artifactId>-<base>-<yyyyMMdd.HHmmss>-<build>`。
- 扩展名可以包含点(`tar.gz`、`jar.asc`)。`.asc` 这类签名文件作为普通文件存储。
- `-SNAPSHOT` 版本可以覆盖。
- 重新发布内容完全相同的发布版本返回 `200`。
- 用不同内容覆盖发布版本,在任何仓库上都返回 `409`:`{"error": "release artifact already exists with different content"}`。

限制:

| 限制 | 值 |
|---|---|
| 文件请求体 | 1 GiB(超出返回 `413`) |
| `.pom` 文件 | 4 MiB(超出返回 `413`) |
| 配额 | 强制执行,见[配额](../repositories/cleanup-and-quotas.md) |

代理仓库和组合仓库对 `PUT` 和 `DELETE` 返回 `405`(`Allow: GET, HEAD`)。

## 安装与使用

客户端按路径读取文件。`HEAD` 的应答与 `GET` 一样(同样的状态码、`ETag`、隔离规则和真实的 `Content-Length`),只是没有响应体。

- 托管制品文件带 `Content-Length` 发送,所以中断的传输在客户端是错误,绝不会变成一个更短的文件。`Range` 返回 `206`;文件已变更时,`If-Range` 改为返回整个文件:恢复的下载会接着继续,而不是从头开始。
- 校验和请求(`<file>.md5`、`.sha1`、`.sha256`、`.sha512`)返回 `<hash>  <filename>`,取自上传时存储的值。
- 对 `<artifact>-<version>-SNAPSHOT[-<classifier>].<ext>`(或其校验和)的请求会解析到该 classifier 和扩展名最新的带时间戳构建。未知 classifier 返回 `404`。

`maven-metadata.xml` 在两个层级生成:

| 路径 | 内容 |
|---|---|
| `group/path/artifactId/maven-metadata.xml` | 按 Maven 版本顺序排列的 `versions`、`latest`、`release`(最新的非快照)、`lastUpdated` |
| `group/path/artifactId/<version>-SNAPSHOT/maven-metadata.xml` | 当前的 `timestamp` 和 `buildNumber`,以及每个扩展名和 classifier 最新的 `snapshotVersion` |

一个后台 worker 在每次上传或删除后约 500 ms 重新生成元数据,所以它可能比刚完成的部署慢一拍。客户端发来的 `maven-metadata.xml` 绝不会被存储。

## 代理

用 `repo_type: "proxy"` 创建代理,并把上游仓库作为 `upstream_url`:

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"maven-central","format":"maven","repo_type":"proxy","upstream_url":"https://repo.maven.apache.org/maven2"}'
```

请求按路径从 `upstream_url` 镜像,缓存并记录在该仓库下。

- 已发布的制品一旦缓存就不可变。这涵盖它们的 `.md5`、`.sha1`、`.sha256`、`.sha512` 和 `.asc` 文件。
- `maven-metadata.xml`、`archetype-catalog.xml` 和 `-SNAPSHOT` 文件(及其校验和)在 `cache_ttl_seconds` 之后重新抓取。
- `.jar`、`.pom` 或 `.zip` 路径得到 HTML 应答(强制门户页面)时,以 `502` 拒绝且不缓存。
- 软件包的 `maven-metadata.xml` 缓存后,[可用性检查](../repositories/hosted-proxy-group.md#一次检查多个版本)就知道它有哪些版本。

负缓存、继续提供陈旧副本和上游凭据见[托管、代理、组合](../repositories/hosted-proxy-group.md)。

### 最小发布时长与策展

最小发布时长对 Maven 代理没有效果:上游元数据不给任何版本标注日期。`min_age_hours` 会被接受但被忽略。见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)。

[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)的可用性有以下差异:

- 规则把制品命名为 `group:artifact`,版本按版本目录所显示的写。
- 被阻止版本的文件返回 `403` 并附带原因,即使已被缓存也一样。这涵盖版本目录中的每个文件,无论它叫什么名字:`.jar`、`.pom`、`.module`、classifier 文件和归档。
- 制品的 `maven-metadata.xml` 不列出被阻止的版本,所以版本范围、Gradle 动态版本和更新工具会选择允许的版本。`latest` 和 `release` 指向允许的版本时保持不变。否则 `latest` 移到剩下的最新版本,`release` 移到剩下的最新非快照版本。`.md5`、`.sha1`、`.sha256` 和 `.sha512` 文件与所提供的文档一致。没有版本剩下时应答 `404`。
- `-SNAPSHOT` 版本的 `maven-metadata.xml` 按上游原样提供。
- 制品的校验和与签名文件不受管控。

## 组合

组合仓库是一个有序列表,由托管和代理 Maven 成员组成。第一个拥有文件的成员应答。每个成员都按调用者直接请求的方式鉴权。

- `maven-metadata.xml` 及其校验和在可读成员之间合并。版本取并集并排序,`latest`、`release` 和 `lastUpdated` 重新计算。旧的制品级元数据在顶层写有 `<version>` 时也一样:版本仍取并集。只有 `-SNAPSHOT` 版本的元数据整份取自 `lastUpdated` 最新的成员。只有一个成员贡献时,其文档原样提供。某个成员出错而有其他成员贡献时,它被忽略。
- 托管成员先赢得软件包名:若某个托管成员持有某条 `group/artifact` 路径,其元数据只由托管成员构建,文件也只来自托管成员。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。

客户端把 `HOST/repos/maven/GROUP` 用作仓库 URL。组合仓库是只读的。

## 依赖方

Maven 软件包的制品页有一个 **依赖方** 标签页:列出你可读取的所有托管和代理 Maven 仓库中,pom 声明依赖该软件包的软件包。列表上方显示从托管软件包出发的依赖链,例如 `app@1.0 → bar@2.0 → commons-collections`,其中 `bar` 可以是代理仓库缓存的库。安全收件箱的发现项抽屉为该发现项的软件包版本显示同样的内容。

**这是 pom 所声明的内容,而不是构建解析出的依赖树。** 不应用 Maven 的版本仲裁、`exclusions` 和版本范围,也不读取 profile。列出的软件包只是需要检查的地方,并不证明该版本会进入它的构建;构建也可能引入任何依赖链都未显示的版本。

- pom 在上传到托管仓库、或被代理仓库缓存时读取。升级之前已存储或已缓存的 pom 由后台任务分批重新读取,因此升级后需要过一段时间才会显示。
- 版本只根据 OpenArtifact 中已存储的 pom 解析:属性、父 pom、`dependencyManagement` 和导入的 BOM。不会为此从上游获取任何内容。无法这样解析版本的依赖(父 pom 或 BOM 未存储,或版本是一个范围)会被列出并标记为**未解析**。之后到达的父 pom 或 BOM 会由后台任务处理。被删除的父 POM 或 BOM 大约在一小时内不再生效。
- 每一行带有 Maven 作用域(`compile`、`runtime`、`test`、`provided` 等)以及依赖是否可选。依赖链只沿非可选的 `compile` 和 `runtime` 依赖延伸;`test`、`provided` 和可选依赖仅在链起点处作为托管软件包自身的声明时计入。
- 依赖链最长 10 个软件包,最多返回 100 条(每个托管软件包版本一条),非常大的依赖图会被截断;此时响应会说明(`paths_truncated`)。
- 列表旁的过滤器(“声明”加当前版本号)保留声明该版本的依赖方,以及版本未解析的依赖方。
- 你无法读取的仓库绝不会出现:不以名称出现,不作为链中的一环,也不计入任何数量。仅限某些路径的角色在这里视为无访问权限。
- 格式错误或过大而无法完整读取的 pom 计入 `incomplete_sources`,标签页会说明这一点,而不是把列表当作完整的呈现。后台任务尚未读取的 pom 不计入。
- Gradle、sbt 和 Ivy 项目发布的 pom 以同样方式读取;`ivy.xml` 描述文件不会被读取。
- 其他格式不记录依赖图。它们的页面没有依赖方标签页,API 返回 `400`。

API 通过 `GET /api/v1/repositories/{name}/packages/{id}/dependents` 提供同样的列表,也可以按名称查询:`GET /api/v1/repositories/{name}/packages/dependents?package=group:artifact&version=1.0`;加上 `paths=true` 返回依赖链。见 [API 参考](../../reference/api/packages.md)。[发现项列表](../security/findings.md#托管软件包的依赖)可以按托管软件包引入的内容过滤。

## 限制与行为

- 文件带 `ETag: "<sha256>"` 提供。
- 公开仓库的匿名读取,`Cache-Control` 是 `public, max-age=300`;其他情况是 `private, no-cache`。
- 默认情况下,删除文件会把它移入[回收站](../operations/trash.md)。
- 仓库启用 `immutable_releases` 后,删除发布文件返回 `409`,除非管理员传入 `?force=true`。见[不可变发布](../operations/trash.md#不可变发布)。
- 某个制品的最后一个文件被删除后,它生成的 `maven-metadata.xml` 也在短暂的重新生成延迟之后被移除。
- Maven 仓库没有仓库级签名,也没有 `public.key`。为服务端配置的 GPG 密钥只签署 Debian 和 RPM 元数据([签名](../security/signing.md))。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `400 invalid maven repository path` | 路径不是 `group/artifactId/version/filename` | 修正部署 URL 或坐标 |
| 文件名返回 `400` | 文件名不以 `<artifactId>-<version>` 开头 | 检查文件名是否与路径一致 |
| `409 release artifact already exists with different content` | 同一路径已有内容不同的发布文件 | 发布一个新版本 |
| 删除时返回 `409` | 启用了 `immutable_releases` | 请管理员用 `?force=true` 删除 |
| `.pom` 返回 `413` | 文件大于 4 MiB | 缩小 POM |
| 部署返回 `405` | 仓库是代理仓库或组合仓库 | 部署到托管仓库 |
| `maven-metadata.xml` 缺少刚部署的版本 | 元数据在上传后不久重新生成 | 稍等片刻再重试 |
| 通过代理请求 `.jar` 返回 `502` | 上游返回了 HTML 页面 | 检查 `upstream_url` 和上游的网络访问 |
| 被阻止版本的文件返回 `403` | 策展规则阻止了它 | 修改规则,见[软件包策展](../repositories/hosted-proxy-group.md#软件包策展) |
