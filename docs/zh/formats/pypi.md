<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: f20c6339f332725c7f6f853e67304e753c5eb399ae031b9db244e67acdf01ea5 -->

# PyPI

> 简体中文 · [English](../../formats/pypi.md)

用 PyPI 仓库把 Python 软件包索引作为私有索引:用 `pip` 安装,用 `twine` 上传。它可以是托管仓库,也可以是 pypi.org 之类上游索引的代理仓库,或两者的组合仓库。它提供 simple 索引(PEP 503,即 pip 读取的标准 HTML 索引)、同一索引的 JSON 形式(PEP 691)、旧版上传 API 和一个 JSON 软件包端点。

| 项 | 值 |
|---|---|
| 索引 URL | `HOST/repos/REPO/simple/` |
| 上传 URL | `HOST/repos/REPO/legacy/` |
| 格式 id | `pypi` |
| 仓库类型 | 托管、代理、组合 |
| 默认上游(代理) | `https://pypi.org/simple` |

## 配置客户端

Web UI 的连接面板会用你自己的地址显示同样的命令。

```sh
pip config set global.index-url HOST/repos/REPO/simple/
```

对私有仓库,pip 需要索引 URL 的凭据。把用户名和令牌(作为密码)放进 URL 的 userinfo,或为主机使用 `.netrc` 条目。服务端忽略用户名。

用 `twine` 上传:

```ini
# ~/.pypirc
[distutils]
index-servers = openartifact

[openartifact]
repository = HOST/repos/REPO/legacy/
username = <USERNAME>
password = <TOKEN>
```

```sh
twine upload --repository openartifact dist/*
```

上传 URL 必须以 `/legacy/` 结尾。

## 发布

`twine` 向 `POST /legacy/` 发送一个 multipart 表单。成功返回 `200`。

- `content` 是文件(wheel 或 sdist)。缺少该部分返回 `400 missing file`。文件按发送的样子存储,服务端计算它的 MD5 和 SHA-256。
- 读取的元数据字段:`name`、`version`、`filetype`、`pyversion`、`requires_python`、`summary`、`author`、`author_email`、`license`、`keywords`、`classifiers`(换行分隔)。
- `name` 和 `version` 必须存在,否则返回 `400`。
- 文件名必须属于它们:`<dist>-<version>.tar.gz`,或 `<dist>-<version>-<tags>.whl`,版本里的 `-` 写成 `_`。否则返回 `400`。
- 项目名会被规范化:连续的 `-`、`_` 和 `.` 折叠成一个 `-`,名称转为小写。`My_Package` 和 `my-package` 是同一个项目。
- PEP 440 视为相等的版本是同一个发布版本。项目已有 `1.0` 时,以 `1.0.0` 上传的文件加入 `1.0` 这个发布版本,并按该拼写列出。
- 仓库里已存在的文件名返回 `409 file already exists`。发行包不可变:请提升版本号。
- `409` 也覆盖另一种名称和版本对已占用的文件名。`foo-1-2.tar.gz` 既是 `foo` `1-2`,也是 `foo-1` `2`。下载一个已有歧义的文件名返回 `409`。

限制:

- 请求体最多是 512 MiB 文件加上 1 MiB 表单字段(超出返回 `413`)。
- 服务端把整个文件读进内存来计算它的 SHA-256。
- 会强制执行仓库的[存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)(超出配额返回 `507`)。

用 `DELETE /files/<filename>` 删除一个发行包(`200`)。

## 安装与使用

端点相对于 `HOST/repos/REPO`:

| 请求 | 行为 |
|---|---|
| `GET /simple/` | 所有项目名的 HTML 索引 |
| `GET /simple/<package>/` | HTML 文件列表 |
| `GET /files/<filename>` | 下载一个发行包 |
| `GET /json/<package>` | 带 `info` 和 `releases` 的 JSON |

- simple 页面的链接是相对的:`../../files/<project>/<file>#sha256=<digest>`。根页面链接 `<project>/`。JSON 形式(PEP 691)携带同样的数据。
- 上传设置了 `requires-python` 时就带上 `data-requires-python`。
- `/json/<package>` 里的 `info` 包含名称、版本、summary、author、author_email 和 license,取自第一个存储的文件。
- `releases` 按文件列出文件名、`url` 和摘要。`url` 是请求来源上的绝对地址,设置了 `BASE_URL` 时则在其上。
- 对被隔离文件的下载会被拒绝。

## 代理

用 `repo_type: "proxy"` 创建代理。省略 `upstream_url` 时默认是 `https://pypi.org/simple`。代理不是路径镜像:`upstream_url` 就是 simple 索引。把公共索引作为裸来源(`https://pypi.org`)给出会补全为 `https://pypi.org/simple`;其他索引(私有镜像)的 URL 按你给的样子存储,所以要带上它的索引路径,否则每个项目都返回 `404`。

```sh
curl -X POST HOST/api/v1/repositories -H "Authorization: Bearer <TOKEN>" \
  -H 'Content-Type: application/json' \
  -d '{"name":"pypi-org","format":"pypi","repo_type":"proxy"}'
```

```sh
pip install --index-url HOST/repos/PROXY/simple/ <package>
```

- **页面:** `GET /simple/` 和 `GET /simple/<project>/` 从上游获取(优先 PEP 691 JSON,接受 HTML),按 `cache_ttl_seconds` 缓存。上游不可用时继续提供陈旧副本。规范化后不是纯 `[a-z0-9-]` 的项目名返回 `404`。
- **格式协商:** 客户端按它的 `Accept` 头得到 HTML 或 JSON,不管上游说的是哪种。没有偏好时得到 HTML。两者都不接受时答案是 `406`。
- **链接重写:** 每个文件链接都指向代理,即 `../../files/<project>/<filename>`。哈希、`requires-python`、核心元数据链接、yank 状态、大小和上传时间都保留。真实的上游 URL 绝不暴露。
- **下载:** 代理在缓存的项目页面里解析文件名,所以只有上游列出的文件才能获取。名字不安全的文件从页面里剔除。GPG 签名(`.asc`)不做镜像。
- **校验:** 发行包在首次下载时获取,并与索引声明的 sha256 比对。`.metadata` 文件与元数据哈希比对。不匹配返回 `502`,且不存储任何内容。
- **缓存后不可变:** 校验通过的文件。再次安装在上游不可用时也能工作。索引里没有 sha256 的文件未经校验就缓存,只按仓库 TTL 保留。
- **凭据:** 上游的 Basic 凭据只发往上游自己的来源。其他来源上的文件,例如 `files.pythonhosted.org`,在获取时不带它们。
- 向代理上传(`twine upload`)返回 `405`。

### 最小发布时长与策展

通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。PyPI 特有的部分:

- **拼写:** 规则按规范化后的名称(小写,连续的 `-`、`_`、`.` 视为一个 `-`)指名项目。它们按文件名拼写的版本来指名发布版本,例如 `requests-2.32.0.tar.gz` 和 `requests-2.32.0-py3-none-any.whl` 对应 `2.32.0`。
- **时长来源:** 上游 JSON 页面的 `upload-time` 字段(来自 JSON 索引扩展 PEP 700)。代理先向上游索要 JSON。只提供 HTML 的上游不声明任何时间,所以什么都不隐藏。
- **发布版本时长:** 一个发布版本是一个版本的文件集合。它的最早文件上传时算作已发布。给旧发布版本后加的 wheel 不会隐藏它。所有文件都没有 `upload-time` 的发布版本通过。
- **被隐藏的发布版本:** 它的文件从 simple 页面(HTML 与 JSON)里剔除。下载其中一个返回 `403`,它的 `.metadata` 也一样。在策展下,即使对已缓存文件也成立。在最小发布时长下,已缓存的文件照旧提供。
- **不剩任何发布版本:** 项目页面返回 `404`,就像未知项目一样。代理绝不重新发布上游 PEP 700 的 `versions` 列表,所以被隐藏的发布版本不会在任何地方被指名。
- 匹配的允许规则让一个发布版本免于最小发布时长。
- 时长超过阈值的发布版本会在几分钟内出现。

## 组合

组合仓库是托管成员和 PyPI 代理成员组成的有序列表。

- `simple/` 和 `simple/<project>/` 在各成员之间合并。文件列表是按文件名的并集。多个成员列出同一文件名时,第一个成员胜出。
- 链接重写为组合仓库上的 `../../files/<project>/<filename>`。
- 下载来自条目被列出的那个成员。
- 托管成员先赢得项目名。见[托管成员优先赢得软件包名](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)。
- 代理成员的最小发布时长和策展通过组合仓库生效。
- 组合仓库像代理一样按 `Accept` 应答 HTML 或 JSON。
- 某个成员失败而另一个有贡献时,失败成员被忽略,但部分页面以 `Cache-Control: no-store` 提供。没有贡献者时组合仓库返回 `404`;若有成员失败则返回 `502`。
- 组合仓库是只读的。使用 `--index-url HOST/repos/GROUP/simple/`。

## 限制与行为

- 发行包不可变。上传限制为每个文件 512 MiB。
- simple 页面带 `ETag`。匿名读取公开仓库时 `Cache-Control` 是 `public, max-age=60`,其他情况是 `private, no-cache`。
- PyPI 仓库没有仓库签名。客户端校验每个文件链接上的 `sha256` 片段。GPG 签名只覆盖 Debian 和 RPM([签名](../security/signing.md))。

## 排错

| 现象 | 原因 | 修复 |
|---|---|---|
| `409 file already exists` | 发行包不可变,或文件名有歧义 | 提升版本号 |
| 上传时返回 `400` | 缺少名称或版本,或文件名与它们不匹配 | 重新构建发行包 |
| `400 missing file` | `content` 部分缺失 | 使用 `twine` 并检查 `dist/*` |
| 上传时返回 `413` | 文件超过 512 MiB | 上传更小的文件 |
| 上传时返回 `405` | 仓库是代理仓库或组合仓库 | 上传到托管仓库 |
| pip 从私有索引收到 `401` 或 `403` | 索引 URL 没有凭据 | 把令牌放进 URL 或 `.netrc` 条目 |
| 通过代理取文件返回 `502` | 下载与索引 sha256 不匹配 | 重试,然后检查上游 |
| 文件返回 `403`,或版本从页面消失 | 最小发布时长或策展扣留了该发布版本 | 见[最小发布时长与策展](#最小发布时长与策展) |
| 代理页面返回 `406` | 客户端既接受不了 HTML 也接受不了 JSON | 发送 HTML 或 JSON 的 `Accept` 头 |
