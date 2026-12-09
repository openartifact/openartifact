<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 802f926eabb504d4c52b2c9e649173f3a8ead95dd5f2711015f204e78f7f5c95 -->

# Conda

> 简体中文 · [English](../../formats/conda.md)

把 Conda 仓库当作 `conda`、`mamba`、`micromamba` 和 `pixi` 的频道。托管你自己的软件包,用代理仓库镜像 conda-forge 之类的上游频道,或在组合仓库里合并两者。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/REPO`(索引在 `HOST/repos/REPO/<platform>/repodata.json`) |
| 格式 id | `conda` |
| 仓库类型 | 托管、代理、组合。见[托管、代理、组合](../repositories/hosted-proxy-group.md) |
| 默认上游(代理) | 无;必须设置 `upstream_url`,例如 `https://conda.anaconda.org/conda-forge` |

## 配置客户端

添加频道,然后用令牌上传。Web UI 的连接面板会用你自己的地址显示同样的命令。

```sh
conda config --add channels HOST/repos/REPO
curl -u <USERNAME>:<TOKEN> -H "X-Filename: my-package-1.0-0.conda" --data-binary @my-package-1.0-0.conda HOST/repos/REPO/linux-64
```

凭据用 Basic,令牌作为密码;见[认证](../security/authentication.md)。

私有仓库要把凭据写进频道 URL:

```sh
conda create -n demo --override-channels -c http://<USERNAME>:<TOKEN>@HOST/repos/REPO tzdata
```

`conda`、`mamba`、`micromamba` 和 `pixi` 都接受这种写法。该 URL 会落在 `.condarc` 或 `pixi.toml` 里,请保护好这些文件。

## 发布

<a id="upload"></a>

把软件包上传到托管仓库,路径相对 `HOST/repos/REPO`:

| 请求 | 行为 |
|---|---|
| `POST /<platform>` | 上传;`<platform>` 是路径段,例如 `linux-64`、`osx-arm64` 或 `noarch` |

把文件名放在 `X-Filename` 头里:

```sh
curl -u <USERNAME>:<TOKEN> -H "X-Filename: scikit-learn-1.0-py39_0.tar.bz2" \
  --data-binary @scikit-learn-1.0-py39_0.tar.bz2 HOST/repos/REPO/linux-64
```

- 文件名放在 `X-Filename` 头或 `filename` 查询参数里。两者都没有时返回 `400 filename required`。
- 文件名必须是 `<name>-<version>-<build>.tar.bz2` 或 `<name>-<version>-<build>.conda`。
- 名称从右往左拆:最后一个 `-` 之后是构建号,之前是版本号,剩下的是名称。`scikit-learn` 这类带连字符的名称也能用。
- 其他扩展名、少于三段、有一段为空或含路径分隔符,都返回 `400 invalid filename format`。某一段超出上限也一样:名称 255、版本 100、构建号 255。
- 同一名称、版本、构建号和平台下的 `.tar.bz2` 与 `.conda` 是两个独立文件。两者都可以上传。
- 上传已存在的文件返回 `409 package file already exists`,且不做任何改动。要替换请先删除它。
- 请求体上限 500 MiB。成功返回 `201` 和 `{id, name, version, sha256}`。
- 超出[配额](../repositories/cleanup-and-quotas.md#计入配额的内容)返回 `507`。

用 `DELETE /<platform>/<filename>` 删除文件。

服务端从软件包中读取 `info/index.json`(`.conda` 则取自其 `info-*.tar.zst` 成员),用于许可证策略和 repodata 字段。如果在[上限](#限制与行为)内找不到或解析不了该文件,软件包仍会被接受,只是 `depends` 为空、构建号为 `0`、没有时间戳。

## 安装与使用

客户端像用其他频道一样使用它:

```sh
conda create -n demo --override-channels -c HOST/repos/REPO tzdata
micromamba create -n demo --override-channels -c HOST/repos/REPO tzdata
pixi init --channel HOST/repos/REPO && pixi add tzdata
```

路径相对 `HOST/repos/REPO`:

| 方法与路径 | 用途 |
|---|---|
| `GET /<platform>/repodata.json` | 该平台的索引 |
| `GET /<platform>/<filename>` | 软件包下载 |

<a id="repodatajson"></a>

### repodata.json

`info.subdir` 是平台。`.tar.bz2` 文件列在 `packages` 下,`.conda` 文件列在 `packages.conda` 下,以文件名为键。每个条目包含:

| 字段 | 来源 |
|---|---|
| `name`, `version`, `build` | 文件名 |
| `build_number` | `info/index.json`(缺失时为 `0`) |
| `depends` | `info/index.json`(缺失时为 `[]`) |
| `subdir` | 上传该文件时所用的平台 |
| `sha256`, `md5`, `size` | 上传时计算 |
| `timestamp` | `info/index.json`,以毫秒为单位;软件包未声明时省略 |
| `constrains`, `license`, `license_family`, `noarch`, `arch`, `platform`, `features`, `track_features` | `info/index.json`,存在时按原样复制 |

在这些字段开始保留之前存储的软件包,列出时 `depends` 为空,也没有 `md5` 或 `timestamp`。删除后重新上传即可刷新。见[升级](../getting-started/upgrading.md)。

## 代理

<a id="proxy-and-group-repositories"></a>

创建代理仓库时设 `repo_type: "proxy"`,并把 `upstream_url` 设为一个频道 URL。此格式没有默认值。客户端使用它和托管频道完全一样。代理仓库和组合仓库是只读的:上传和删除都返回 `405`。

### 代理提供什么

只应答下面这些路径。其他一律 `404`,客户端会退回到已提供的内容。

| 路径 | 说明 |
|---|---|
| `<subdir>/repodata.json`, `.json.zst`, `.json.bz2` | 上游文件,逐字节相同 |
| `<subdir>/current_repodata.json`, `.json.zst`, `.json.bz2` | 上游文件,逐字节相同 |
| `<subdir>/<name>-<version>-<build>.conda` / `.tar.bz2` | 软件包,已校验 |
| `channeldata.json` | 上游文件,逐字节相同 |

开启最小发布时长或策展后,repodata 改为重建,`.json.bz2` 返回 `404`(见下文)。

增量更新(`repodata.jlap`)和分片 repodata(`repodata_shards.msgpack.zst`)不提供。`conda`、`mamba` 和 `pixi` 会退回到完整的 `repodata.json.zst`,它也是传输量最小的文件。repodata 里的软件包 URL 相对频道,所以下载会经过代理。

- **缓存。** repodata 或 channeldata 文件按仓库的 `cache_ttl_seconds` 缓存,之后整体重新下载。没有条件式重新校验,所以要按频道需要多新鲜来选 TTL。Conda 客户端会按自己的节奏对代理的 `ETag` 重新校验。
- **上游宕机。** 已缓存的副本继续提供,最长到 `max_stale_seconds`。未列出的名称会按 `negative_cache_ttl_seconds` 记住。
- **大索引。** 索引文件在下载时即校验,并存储到磁盘,绝不整份读进内存。上限为 2 GiB,按下载后和解压后计算都算。
- **被拒绝的索引。** 不是带 `packages` 或 `packages.conda` 的 JSON 对象时,索引会被拒绝,返回 `502` 且不缓存。带 `info.base_url` 的索引同样被拒绝,因为它会把客户端引到别的主机。
- **软件包校验。** 只有上游 `repodata.json.zst`(没有则用 `repodata.json`)列出该软件包,且下载到的字节与列出的 `sha256` 一致时,才提供它。条目没有 `sha256` 时改用 `md5` 和 `size` 校验。
- **不匹配。** 不匹配返回 `502`,且不缓存任何东西。repodata 未列出的文件返回 `404`。
- **缓存寿命。** 校验通过的软件包按不可变缓存。条目完全没有摘要的软件包只按仓库 TTL 缓存。

凭据、隔离与扫描、RBAC 和大小限制与其他所有代理一样;见[代理仓库](../repositories/hosted-proxy-group.md#代理仓库)和[扫描](../security/scanning.md)。

### 最小发布时长与策展

两者都适用于 Conda。通用规则见[最小发布时长](../repositories/hosted-proxy-group.md#最短发布时长)和[软件包策展](../repositories/hosted-proxy-group.md#软件包策展)。Conda 特有的部分:

- **最小发布时长。** repodata 条目的 `timestamp` 比 `min_age_hours` 更年轻的软件包会被隐藏。没有时间戳的条目不隐藏。
- **策展。** 规则匹配 repodata 条目的 `name`(小写,与 conda 的写法一致)和它的 `version`。`channeldata.json` 按上游原样提供。
- **索引。** `repodata.json`、`current_repodata.json` 及其 `.zst` 副本重建时会去掉被隐藏的条目。每次重建消耗的 CPU 与索引大小成正比。
- **重建后的形式。** 重建出的文档只含 `info.subdir`、`packages` 和 `packages.conda`。`removed` 及其他顶层键会被丢弃。
- **`.bz2`。** 开启最小发布时长或策展期间,`.json.bz2` 返回 `404`。客户端退回到 `.zst` 或未压缩版。
- **下载。** 下载被隐藏的软件包返回 `403`。在最小发布时长下,如果已缓存则允许下载。在策展下,即使已缓存也拒绝。

## 组合

由 Conda 仓库组成的组合仓库(托管成员和代理成员)是只读的。像用托管频道一样用它。

| 路径 | 行为 |
|---|---|
| `<subdir>/repodata.json`, `.json.zst`, `current_repodata.json`, `.json.zst` | 在所有可读成员上合并 |
| `<subdir>/<file>` | 按[托管成员优先](../repositories/hosted-proxy-group.md#托管成员优先获得软件包名称)找到的第一个持有该软件包的成员 |

对组合仓库来说,`repodata.json.bz2`、`repodata.jlap`、分片 repodata 和 `channeldata.json` 都返回 `404`。

- **合并。** 各成员的 `packages` 和 `packages.conda` 按文件名取并集。两个成员都列出的名称由靠前的成员胜出。
- **合并后的形式。** 结果含 `info.subdir` 和 `repodata_version: 1`。`removed` 被丢弃。
- **来源。** 代理成员通过它们的 `.zst` 读取,失败则退回未压缩文件。托管成员渲染自己的 `repodata.json`。组合仓库的 `current_repodata.json` 把代理的 `current_repodata.json` 与托管成员的完整 `repodata.json` 合并。
- **托管成员优先。** 除非组合仓库设了 `merge_proxy_versions`,否则当托管成员持有同名的软件包时,代理成员的条目不纳入。名称在所有平台上按大小写不敏感比较。
- **例子。** 一个内部的 `noarch` 软件包会隐藏同名的公开 `linux-64` 软件包。
- **下载。** 下载适用同一规则:托管成员持有某个名称时,该名称的代理文件返回 `404`。
- **失败。** 如果读不到托管成员的名称,请求以 `502` 失败,而不是提供本该被隐藏的内容。
- **校验值。** 组合仓库的 `ETag` 来自各成员为其 repodata 报告的校验值,以及托管名称的集合。没有变化的重新校验直接返回 `304`,不读取也不合并任何内容。
- **部分应答。** 有成员失败,或给不出校验值,应答即为部分应答。它以 `Cache-Control: no-store` 提供,且不带 `ETag`。没有成员贡献内容时返回 `404`;有成员失败时返回 `502`。
- **开销。** 每次完整请求都会构建合并文档。它占用 `TMPDIR` 下约等于未压缩合并文档大小的临时磁盘空间,且同一时刻最多运行两个合并。`.zst` 应答按默认级别即时压缩,所以比上游的文件更大。

## 限制与行为

- **上传大小。** 每个软件包 500 MiB。
- **读取 `info/index.json`。** 最多读取 1 MiB 的 `info/index.json`、256 MiB 的解压后归档和 100000 个归档条目。对 `.conda`,zstd 窗口上限为 64 MiB。
- **索引大小。** 代理索引最大 2 GiB,按下载后和解压后计算都算。
- **配额。** 上传时强制(`507`),文件被彻底删除时释放。
- **状态码。** `400` 名称非法或缺少文件名,`409` 文件已存在,`405` 向代理或组合仓库写入,`403` 被隐藏或被策展的软件包,`502` 校验不匹配或上游索引被拒绝。
- **缓存。** repodata 和软件包都带 `ETag`。匿名读取公开仓库时 Cache-Control 为 `public, max-age=N`,否则为 `private, no-cache`。

## 排错

| 现象 | 原因与修复 |
|---|---|
| 上传时返回 `400 filename required` | 没有 `X-Filename` 头或 `filename` 参数。补上一个。 |
| 返回 `400 invalid filename format` | 名称不是 `<name>-<version>-<build>.tar.bz2` 或 `.conda`,或某段过长。重命名文件。 |
| 返回 `409 package file already exists` | 同一个文件已存储。要替换请先删除它。 |
| 上传时返回 `405` | 仓库是代理或组合仓库。请上传到托管仓库。 |
| 软件包显示 `depends` 为空或构建号 `0` | `info/index.json` 缺失、无法读取或超出上限。重建软件包后重新上传。 |
| 从代理下载返回 `502` | 字节与上游列出的摘要不一致,或上游索引被拒绝。稍后重试;检查上游。 |
| 从代理下载返回 `404` | 上游 repodata 没有列出该文件,或请求了 `.bz2` 或 `.jlap`。请改用 `.zst` 或未压缩版。 |
| 从代理下载返回 `403` | 软件包比 `min_age_hours` 年轻,或被策展阻止。 |
| 组合仓库缺少某个公开软件包 | 有托管成员持有同名软件包。把 `merge_proxy_versions` 设为 `true` 即可合并,但要承担依赖混淆风险。 |
