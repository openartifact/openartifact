<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: b74e7341e2e712d2c1b2db76e61d8897f7bee6190e9fafe2766338a3db55ebe4 -->

# 制品属性

> 简体中文 · [English](../../repositories/properties.md)

属性是附加到制品上的自由形式字符串键/值对。可以通过 REST API 和 `oa props` 读取、替换、修补、删除它们,并按精确的键和值搜索。

## 模型

- 一个属性属于一个仓库的一个制品。制品由 `artifact_id` 标识,这是最多 1024 字节的字符串(合法 UTF-8,无控制字符),在路径中做 URL 转义。Web UI 和 `oa import` 使用软件包列表中显示的 id,也就是版本第一个文件的 id,或者 docker 镜像标签的 id(或上传返回的 id:Maven `PUT` 上的 `X-OA-Artifact-Id` 响应头,Debian、raw 和 RPM 上传的 JSON 体中的 `id`)。服务端不检查该 id 是否指名一个已存在的软件包;属性按 `(repository, artifact_id)` 存储,并随仓库一起删除。
- 键:1-255 字节,合法 UTF-8,无控制字符。值:最多 4096 字节的字符串,合法 UTF-8,无 NUL。每个请求最多 100 个属性。非字符串值返回 `400 bad_request`。
- 请求体是一个扁平的 JSON 字符串映射,或用 `{"properties": {...}}` 包装的同一个映射(Web UI 发送的形状)。
- 权限是仓库的权限,而不是全局 `manage` 权限:读取属性和搜索需要仓库上的 `read`,设置、替换和移除它们需要仓库上的 `annotate` 或 `write`(任一即可)。`annotate` 只允许修改属性,绝不能上传或删除软件包,所以带 `read` 和 `annotate` 的目标适合在已有制品上记录元数据(包括下面的许可证键)的进程。部署令牌可以使用它们,`oa upload` 就是这样从 CI 记录构建属性的。见 [RBAC](../security/rbac.md)。

## API

| 方法与路径 | 效果 |
|---|---|
| `GET /api/v1/repositories/{repo}/artifacts/{artifact_id}/properties` | 返回所有属性的扁平映射(没有时返回 `{}`)。 |
| `PUT /api/v1/repositories/{repo}/artifacts/{artifact_id}/properties` | 原子地替换所有属性(请求体中不存在的键会被移除)。返回新的映射。 |
| `PATCH /api/v1/repositories/{repo}/artifacts/{artifact_id}/properties` | upsert 给定的键,保留其他键。返回完整的映射。 |
| `DELETE /api/v1/repositories/{repo}/artifacts/{artifact_id}/properties/{key}` | 移除一个键;返回 `204`,键不存在时也返回 `204`。 |
| `GET /api/v1/repositories/{repo}/artifacts/search?key=K&value=V` | 属性 `K` 精确等于 `V` 的制品:`{"artifact_ids": [...], "artifacts": [...]}`,已排序并去重。两个参数都必填。见[搜索结果](#搜索结果)。 |

```sh
AID=<ARTIFACT_ID>

curl -X PATCH HOST/api/v1/repositories/REPO/artifacts/$AID/properties \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"build.name":"nightly","build.number":"482","vcs.revision":"9fceb02"}'

curl HOST/api/v1/repositories/REPO/artifacts/$AID/properties -H "Authorization: Bearer <TOKEN>"

curl "HOST/api/v1/repositories/REPO/artifacts/search?key=build.name&value=nightly" \
  -H "Authorization: Bearer <TOKEN>"

curl -X DELETE HOST/api/v1/repositories/REPO/artifacts/$AID/properties/vcs.revision \
  -H "Authorization: Bearer <TOKEN>"
```

要跨你能读取的每个仓库按属性查找制品,请在 `GET /api/v1/search` 中使用 `prop:KEY=VALUE`(或可重复的 `prop` 参数,用于带空格的值);见 [REST API](../integrations/api.md)。

### 搜索结果

`artifact_ids` 列出匹配的 id。`artifacts` 按相同顺序列出相同的 id,并在能够时说明每个 id 是什么:

```json
{
  "artifact_ids": ["0b7e5c2a-3f1d-4c8e-9a6b-1d2e3f4a5b6c", "build-482"],
  "artifacts": [
    {"artifact_id": "0b7e5c2a-3f1d-4c8e-9a6b-1d2e3f4a5b6c", "name": "landing/v2/index.html", "version": "", "format": "raw"},
    {"artifact_id": "build-482"}
  ]
}
```

- 一个 id 如果是在同一仓库中存储的文件的 id,也就是 Web UI 和 `oa` 使用的 id,则带有该文件所属软件包版本的 `name`、`version` 和 `format`。Raw 文件的 `version` 为空。
- 一个 id 如果是同一仓库中 docker 镜像标签的 id,也就是 Web UI 为镜像使用的 id,则带有软件包列表显示时的镜像名称(`REPO/IMAGE`)、作为 `version` 的标签,以及作为 `format` 的 `docker`。
- 任何其他 id 只带有 `artifact_id`:外部工具写入的 id、已删除文件和标签的 id,以及其他仓库的 id。

## CLI

```sh
oa props list REPO ARTIFACT_ID
oa props set REPO ARTIFACT_ID KEY VALUE      # PATCH: one key
oa props delete REPO ARTIFACT_ID KEY
oa props search REPO KEY VALUE               # ids of the artifacts whose KEY equals VALUE
```

`oa props search` 打印一张匹配制品 id 的表,并附上每个 id 指名的软件包名称(`NAME`,当该 id 不指名任何已存储文件或 docker 标签时为空),或用 `--format json` 打印 id 的 JSON 数组。所有旗标见 [CLI 参考](../../reference/cli.md#oa-props-search)。

## 其他功能读取的属性

针对某个制品 id 的许可证检测和 SBOM 生成会从它存储的属性中读取这些键(而不是请求数据):

| 键 | 用途 |
|---|---|
| `license`、`License`、`spdx_id`、`spdxId` | 许可证检测。会加到已存储软件包文件声明的许可证之上([许可证元数据](../security/licenses.md));属性无法隐藏它们。 |
| `licenses`、`Licenses` | 逗号分隔的许可证列表。 |
| `dependencies` | `{"name","version"}` 对象的 JSON 数组:SBOM 组件,会加到从软件包文件读取的依赖之上([SBOM](../security/sbom.md#从软件包文件读取的组件))。 |

通过 `PUT` 或 `PATCH` 设置或修改某个许可证键时,还会把该制品与该仓库的[许可证策略](../security/scanning.md#上传后隔离)比对:许可证违反的 `block` 策略会隔离该制品,只有管理员批准才能解除隔离。扫描端点见[扫描](../security/scanning.md)。[`oa import`](../migration/nexus-artifactory.md) 会把 Artifactory 属性(默认是 `deb.*`、`rpm.*`、`build.name`、`build.number`、`vcs.*`)复制到导入软件包的属性中。
