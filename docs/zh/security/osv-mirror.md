<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ee6fbca336657ba7a738f9526d4ccb7b76f356b90c4a0021e08066284803aaa5 -->

# 本地 OSV 镜像

> 简体中文 · [English](../../security/osv-mirror.md)

用本地 OSV 镜像把 [OSV](https://osv.dev) 公告留在你的数据库里。当某条公告发布或变更时,OpenArtifact 把它与你已存储的软件包版本匹配,所以无需任何人发起扫描就会出现发现项。该镜像默认关闭。

没有镜像时,`osv` 扫描器在你扫描每个软件包时向 `api.osv.dev` 询问。有了镜像,一个生态在它的首次导入完成后就在本地作答。

## 启用它

```yaml
osvMirror:
  enabled: true
```

或者 `OPENARTIFACT_OSV_MIRROR_ENABLED=true`。首次导入会下载每个已启用的生态;npm 和 PyPI 的归档最大,所以给 `tempDir` 留出磁盘空间,并耐心等上几分钟。在 Web UI 里 **安全** 顶部的卡片查看进度,也可用 [`GET /api/v1/vuln/osv-mirror`](#状态端点)或[指标](#osv-镜像指标)。

| YAML 键(`osvMirror`) | 环境变量(`OPENARTIFACT_OSV_MIRROR_`) | 默认值 | |
|---|---|---|---|
| `enabled` | `ENABLED` | `false` | 打开镜像 |
| `baseUrl` | `BASE_URL` | `https://osv-vulnerabilities.storage.googleapis.com` | 归档从 `<baseUrl>/<Ecosystem>/all.zip` 获取。允许私有主机 |
| `ecosystems` | `ECOSYSTEMS` | 全部受支持的 | OSV 生态名的逗号列表 |
| `interval` | `INTERVAL` | `24h` | 两次导入之间的 Go 时长,至少 `1h` |
| `tempDir` | `TEMP_DIR` | 操作系统临时目录 | 导入期间归档暂存的位置 |
| `maxArchiveBytes` | `MAX_ARCHIVE_BYTES` | 2 GiB | 更大的下载会中止;解压后超过它 32 倍的归档也一样 |

## 工作原理

- **下载**:每个 `interval`,OpenArtifact 下载每个已启用生态的导出 `<baseUrl>/<Ecosystem>/all.zip` 并导入它。有多个副本时,同一时间只有一个在导入。
- **未变化的导出**:条件请求意味着未变化的导出只花费一次请求。
- **大小限制**:大于 `maxArchiveBytes` 的下载会中止,解压后超过它 32 倍的归档也一样。大于 16 MiB 的公告记录被跳过。归档暂存到 `tempDir`,不留在内存里。
- **完整性**:当导出来自 Google Cloud Storage(默认)时,会校验它的 CRC32C 校验和,不匹配则导入失败。这只捕获损坏的传输。OSV 不对它的导出签名,所以该校验并不能证明它是谁产出的。不带该头的导出不做校验直接导入。
- **增量导入**:只有当记录尚未存储、或比已存储的副本更新时才写入,因此导出中较晚列出的公告仍会被导入。中断的导入从它停止的地方继续。
- **重新匹配**:一次导入之后,被变更公告点名的每个已存储软件包版本都会重新匹配,连同自上次重新匹配以来存储的版本。这覆盖托管仓库和代理缓存。
- **被移除的公告**:不再出现在导出里的公告是在源头被移除的。导入会删除它,重新匹配它影响过的软件包,并关闭它导致的发现项。空的导出永远不会清空镜像。
- **被撤回的公告**:被撤回但仍列出的公告保持存储,并停止匹配。
- **新生态**:当你把一个生态加进 `ecosystems`,已为另一个生态存储的公告会在下次导入时对它再次应用。

### 你会看到什么

- 结果像一次手动 `osv` 扫描那样存储,所以[安全收件箱](findings.md)、[VEX 决策](sbom.md#vex)、[导出](scanning.md#导出发现项sarifcsvjson)和[隔离策略](scanning.md#隔离)照旧工作。
- 镜像从不改变软件包的隔离标志。
- 当不再有公告影响某个版本时,它的结果显示 0 个漏洞。
- 镜像写入软件包最新的一次 `osv` 扫描,所以收件箱里镜像结果可以替换同一软件包较早的一次手动扫描。
- 一个生态的首次导入是静默基线。发现项会被创建,但不产生逐发现项的 Webhook 或审计条目;只记录一行摘要。如果服务器在所有软件包匹配完之前停止,下一轮仍属于基线。
- 此后,每个带有新公告的软件包版本会得到一次 [`vulnerability.new` Webhook](../operations/webhooks.md)(最多列出 50 条公告)和一条 `scan.vuln_detected` 审计条目。
- 被撤回或不再影响某个版本的公告记录为 `scan.vuln_resolved`(仅审计,无 Webhook)。见[审计日志](../operations/monitoring.md#审计日志)。
- 发现项 id 就是 OSV id。CVE 别名被保留,发现项把它们作为 `aliases` 携带。[KEV 与 EPSS 信号](exploit-signals.md)用它们为只存了 GHSA id 的发现项找出 CVE。

## 气隙环境安装

把 `baseUrl` 指向一个内部 HTTP(S) 服务器,它提供与公共存储桶相同的布局:每个生态在 `<Ecosystem>/` 下有一个 `all.zip`,用 OSV 生态名作为目录名(`Alpine`、`crates.io`、`Go`、`Maven`、`npm`、`NuGet`、`PyPI`、`RubyGems`)。任何静态文件服务器都可以;它应发送 `ETag` 或 `Last-Modified`,这样未变化的文件不会被再次下载。

在一台联网主机上构建这份副本并搬过去,然后按你想要的任何时间表重复以获得更新:

```sh
for eco in Alpine crates.io Go Maven npm NuGet PyPI RubyGems; do
  mkdir -p /srv/osv/$eco
  curl -fsSL -o /srv/osv/$eco/all.zip "https://osv-vulnerabilities.storage.googleapis.com/$eco/all.zip"
done
# serve /srv/osv with nginx, Caddy or object storage, then:
#   OPENARTIFACT_OSV_MIRROR_BASE_URL=https://osv.internal.example
```

镜像填充好之后,`osv` 扫描器对它覆盖的生态不需要出站访问。镜像不覆盖的生态(见下)做手动扫描时仍需要 `api.osv.dev`。

## 支持的生态与匹配

| OSV 生态 | 仓库格式 |
|---|---|
| `Alpine` | apk |
| `crates.io` | cargo |
| `Go` | go |
| `Maven` | maven |
| `npm` | npm |
| `NuGet` | nuget |
| `PyPI` | pypi |
| `RubyGems` | rubygems |

不镜像:`deb`、`rpm` 及其他按发行版划分的生态(Debian、Rocky、Ubuntu 等)、没有 OSV 生态的格式(conda、Helm),以及受影响范围是 `GIT` 范围或 `ecosystem_specific` 范围的公告。在线 API 仍通过手动扫描提供这些。

`Alpine` 是一个包含所有发行版公告的导出文件;已存储的软件包只按源软件包与其自身发行版的公告匹配(见 [Alpine 软件包](scanning.md#alpine-软件包))。如果你自己列出了 `ecosystems`,请把 `Alpine` 加进去。

匹配按每个生态的排序规则处理 `SEMVER` 和 `ECOSYSTEM` 范围(crates.io、Go 和 npm 用语义化版本;apk、Maven、NuGet、PyPI 和 RubyGems 用各自的原生排序),外加精确的 `versions` 列表。软件包名在比较前按生态归一化(Maven 和 NuGet 不区分大小写;PyPI 按 PEP 503;等等)。

## 状态端点

`GET /api/v1/vuln/osv-mirror`(管理员)返回 `enabled`、`source_url`、`interval_seconds`、一个 `ecosystems` 列表(`ecosystem`、`populated`、`advisories`、`high_water`、`last_checked_at`、`last_imported_at`、`last_import_seconds`、`last_rematch_seconds`、`last_error`、`rematch_pending`)以及 `attribution`。镜像被禁用(`enabled: false`)时它也能工作。

## OSV 镜像指标

| 指标 | 类型 | 标签 |
|---|---|---|
| `openartifact_osv_mirror_last_import_timestamp_seconds` | gauge | `ecosystem` |
| `openartifact_osv_mirror_advisories` | gauge | `ecosystem` |
| `openartifact_osv_mirror_imports_total` | counter | `ecosystem`、`result`(`imported`、`unchanged`、`error`) |
| `openartifact_osv_mirror_rematch_duration_seconds` | histogram | |
| `openartifact_osv_mirror_findings_total` | counter | `change`(`new`、`updated`、`resolved`) |

详情见[监控](../operations/monitoring.md#指标家族)。与 `last_import_timestamp_seconds` 的差距越来越大,或 `imports_total{result="error"}` 增长,说明导出不可达。

## 归属与许可证

公告数据来自 [OSV](https://osv.dev),按 [CC-BY 4.0](https://creativecommons.org/licenses/by/4.0/) 许可。Web UI 在镜像状态旁边显示归属信息,来自它的发现项在你重新发布时应保留该归属。每条公告的来源和条款见 [OSV 数据文档](https://google.github.io/osv.dev/data/)。
