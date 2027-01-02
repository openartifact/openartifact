<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 90457f9c90925eb009889f0aade63d2187d31e7cf2158017ec8ad9dc0670637a -->

# AI 分析

> 简体中文 · [English](../../integrations/ai-analysis.md)

用 AI 分析把软件包的清单发给 LLM，并把摘要、搜索标签、许可证判定、安全备注和隔离建议存在制品旁边。默认关闭。服务端从已存储的软件包本身读取清单（见[清单提取](#清单提取)）。

## 运行你的第一次分析

1. 用 `AI_ENABLED=true`、`AI_API_KEY` 启用它，如有需要再用 `AI_PROVIDER` 和 `AI_MODEL`（见[设置](#设置)）。管理员也可以用 **设置 > AI 分析**。
2. 为一个软件包触发分析。你需要一个管理员令牌。`ARTIFACT_ID` 是软件包列表里的软件包 ID。

   ```sh
   curl -sS -X POST "HOST/api/v1/repositories/REPO/ai-analysis/ARTIFACT_ID/trigger" \
     -H "Authorization: Bearer <TOKEN>"
   ```

3. 读取结果。

   ```sh
   curl -sS -H "Authorization: Bearer <TOKEN>" "HOST/api/v1/repositories/REPO/ai-analysis/ARTIFACT_ID"
   ```

在 Web UI 里，管理员在制品页面的**安全**标签页上能看到某个版本最新的分析，无论其结局如何（状态、摘要、标签、许可证判定、安全备注、错误），并可以在那里重跑。仓库的 **AI 分析**标签页列出它的所有分析，可按状态筛选。你也可以通过 [MCP](mcp.md) 触发它。

标签可被搜索：见[按标签搜索](#按标签搜索)。

两条要知道的规则：

- 结果是建议性的。`quarantine_recommended: true` 被记录下来供人工复核，从不会隔离任何东西，因为清单是模型面对的、由攻击者控制的输入。
- 除你打开 `ai.autoAnalyze`（默认关闭）外，上传时不会开始分析。

## 按标签搜索

分析的标签可被搜索。`GET /api/v1/search?q=TERM`（以及 Web UI 的搜索框）会返回 AI 分析中有某个标签等于该词的制品，排在名称包含它的软件包旁边：

```sh
curl -sS -H "Authorization: Bearer <TOKEN>" "HOST/api/v1/search?q=cryptography"
```

- `q` 的整段文本必须等于一个标签。大小写无关（`Cryptography` 能找到标签 `cryptography`），但一部分不行：`crypto` 找不到标签 `cryptography`。多个词是一个标签（`web framework`）。
- 只有标签被索引。摘要、安全备注和许可证名称不会被搜索。
- 一个结果是运行该分析所针对的已存储文件或 docker 镜像标签，所以 `format`、`repo`、`project` 和 `group=package` 与其他命中一样适用。`name:` 限定符只匹配名称，从不匹配标签。
- 搜索遵循通常的读取范围：你只能找到你能读的仓库里的制品，其他仓库的标签绝不会被泄露。不需要管理员令牌。
- 一次 `pending`、`processing` 或 `failed` 的重分析保留最后一次 `completed` 运行的标签（见[处理](#处理)），所以它们保持可搜索，直到一次新的已完成运行替换它们。从未成功分析过的制品没有标签。

迁移 `030` 增加了服务这次查询的索引（`idx_ai_results_tags_lower`，用 `CREATE INDEX CONCURRENTLY` 构建，所以不会阻塞写入）。

## 设置

| YAML 键 | 环境变量 | 默认值 | 说明 |
|---|---|---|---|
| `ai.enabled` | `AI_ENABLED` | `false` | 打开该功能 |
| `ai.autoAnalyze` | `AI_AUTO_ANALYZE` | `false` | 每次上传存储完就马上分析它（需要 `ai.enabled`） |
| `ai.provider` | `AI_PROVIDER` | `openai` | `openai`、`azure`、`ollama` 或 `custom` |
| `ai.baseUrl` | `AI_BASE_URL` | 空 | 端点覆盖；`azure` 和 `custom` 必填 |
| `ai.apiKey` | `AI_API_KEY` | 空 | `openai`/`azure` 必填，本地 Ollama 为空 |
| `ai.model` | `AI_MODEL` | `gpt-6-luna` | 必须在提供商上存在 |
| `ai.maxTokens` | `AI_MAX_TOKENS` | `4096` | 每次请求的最大补全 token 数；推理模型把它们的推理 token 也计入其中（见[请求字段](#请求字段)） |
| `ai.timeoutSecs` | `AI_TIMEOUT_SECS` | `30` | 提供商调用的 HTTP 超时（`0` 表示 30） |
| `ai.systemPrompt` | `AI_SYSTEM_PROMPT` | 空 | 为空使用内置提示词 |

完整参考：[`.env.example`](../../../.env.example)、[`openartifact.example.yaml`](../../../openartifact.example.yaml)、[配置](../getting-started/configuration.md)。

### 提供商行为

所有提供商都用 OpenAI chat-completions 协议：分析用 `POST <base>/chat/completions`，模型列表用 `GET <base>/models`，设置了密钥时带 `Authorization: Bearer <key>`。无法解密（`OPENARTIFACT_SECRET_KEY` 被改过或删掉）的已存储密钥绝不会被发送：在重新输入密钥之前，分析和模型列表都会失败。提供商只改变默认基础地址：

| 提供商 | 默认基础地址 | 示例 |
|---|---|---|
| `openai` | `https://api.openai.com/v1` | 通过 `AI_BASE_URL` 指向任何兼容 OpenAI 的端点 |
| `ollama` | `http://localhost:11434/v1` | 私有和回环端点被阻止；设置 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` 才能使用本地 Ollama |
| `azure` | 无，设置 `AI_BASE_URL` | `https://<resource>.openai.azure.com/openai/deployments/<deployment>` |
| `custom` | 无，设置 `AI_BASE_URL` | vLLM、LiteLLM、LM Studio 或任何其他兼容 OpenAI 的服务器；没有基础地址时管理 API 拒绝 `custom` |

没有实现其他提供商（不支持 `vertex`，管理 API 会拒绝它）。

#### 请求字段

提供商还决定补全上限和采样温度如何放进 chat-completions 请求体：

| 提供商 | 上限字段 | `temperature` |
|---|---|---|
| `openai` | `max_completion_tokens` | 省略 |
| `azure` | `max_tokens` | `0.1` |
| `ollama`、`custom` | `max_tokens` | `0.1` |

- `openai` 使用 OpenAI 当前 chat 模型接受的字段。推理模型拒绝 `max_tokens` 和任何非默认的 `temperature`，所以上限放进 `max_completion_tokens`，也不发送温度。
- `ollama` 和 `custom` 保留 `max_tokens` 和 `temperature: 0.1`，因为许多兼容 OpenAI 的服务器（vLLM、LiteLLM、LM Studio、Ollama）只认识 `max_tokens`。这也适用于通过 `provider: openai` 加 `ai.baseUrl` 访问的兼容 OpenAI 的服务器；这类服务器请用 `custom`。
- `azure` 保留 `max_tokens` 和 `temperature: 0.1`。客户端不向端点添加 `api-version`，而 API 版本早于 `2024-09-01-preview` 的部署会拒绝 `max_completion_tokens`，所以每个现有部署都接受的那种形态得以保留。推理模型的 Azure 部署会拒绝 `max_tokens`，不受支持。

推理 token 计入上限。`ai.maxTokens` 默认的 `4096` 在 JSON 答案之前为它们留出空间。当模型把整个上限都用在推理上、不返回任何内容时，分析会以 `llm hit the completion token limit before finishing its answer` 失败；调高 `ai.maxTokens`。

### 运行时修改设置

管理员可以在 **设置 > AI 分析**（`/settings/ai`）或通过 `PUT /api/v1/admin/ai/config` 配置 AI。这些值存在数据库里。API 密钥用 `OPENARTIFACT_SECRET_KEY` 加密存储，绝不返回；读取时显示一个掩码和 `has_api_key`。

已保存的设置如何与环境变量和 YAML 结合：

- 一旦 `ai.enabled` 被保存过，就由数据库决定 `enabled`。其他每个字段在它非空时用存储的值，否则用环境变量或 YAML 的值。
- 来自环境变量或 YAML 的 API 密钥只会发往环境变量或 YAML 里的端点。保存另一个提供商或基础地址而不带密钥时，发往它的请求不带密钥。
- 没有已保存的设置时，环境变量和 YAML 生效。
- `auto_analyze` 存为 `ai.auto_analyze`，只要被保存过就优先于 `AI_AUTO_ANALYZE`，与 `ai.enabled` 无关。
- `GET /api/v1/admin/ai/config` 返回生效的设置，所以通过环境变量或 YAML 启用的 AI 会显示为已启用。

更改何时生效：

- 在 UI 或 API 里保存立即生效。已经在跑的分析用旧设置跑完。
- 其他进程（API 副本、`worker` [角色](../operations/scaling.md)）在 30 秒内取到已存储的设置，无需重启。
- 读取失败时，正在使用的设置保持不变。
- 环境变量和 YAML 的改动需要重启。

已存储的密钥只会发往它被保存时对应的端点。改变提供商或基础地址的 `PUT` 必须同时带上新的 `api_key`（或用 `""` 清除）。否则它返回 `400 api_key_required`，且什么都不保存。

校验：

- `provider` 是 `openai`、`azure`、`ollama` 或 `custom`。
- `base_url` 是一个绝对的 http(s) URL。
- `max_tokens` 是 0 到 200000，`timeout_secs` 是 0 到 600。
- `system_prompt` 最多 16 KiB。`model`、`base_url` 和 `api_key` 最多 2048 个字符。
- 省略的字段保持不变；空字符串会清除某个字段。

## API

通过 REST 调用时，这些都需要全局 `manage` 权限（管理员）；见 [REST API](api.md)。

| 路由 | 用途 |
|---|---|
| `GET /api/v1/repositories/{name}/ai-analysis?status=&limit=&offset=` | 列出分析；`status` 是 `pending`、`processing`、`completed` 或 `failed`；`limit` 默认 20，最大 100 |
| `GET /api/v1/repositories/{name}/ai-analysis/{artifactID}` | 一个分析，没有则 `404 not_found` |
| `POST /api/v1/repositories/{name}/ai-analysis/{artifactID}/trigger` | 排队一次分析，返回 `202 {"status":"queued"}` |
| `GET /api/v1/admin/ai/config`、`PUT /api/v1/admin/ai/config` | 读取 / 更新运行时设置 |
| `POST /api/v1/admin/ai/test` | 从提供商列出模型；可选的请求体带与 `PUT` 相同的字段，用于测试未保存的设置（掩码或空的密钥表示用已存的，但仅在提供商和基础地址解析到已存端点时；测试另一个端点需要在请求里带它的密钥，或为无密钥的端点显式写 `"api_key": ""`，否则返回 `400 api_key_required`）。返回 `{"ok":true,"models":[...]}` 或 `{"ok":false,"error":"..."}` |
| `GET /api/v1/admin/ai/models` | 从已存储的设置列出模型；失败时 `502 upstream_error` |

```sh
curl -sS -X POST "HOST/api/v1/repositories/REPO/ai-analysis/<ARTIFACT_ID>/trigger" \
  -H "Authorization: Bearer <TOKEN>" -H 'Content-Type: application/json' \
  -d '{"artifact_format":"npm","artifact_name":"left-pad","artifact_version":"1.3.0",
       "manifest_text":"{\"name\":\"left-pad\",\"version\":\"1.3.0\",\"license\":\"MIT\"}"}'

curl -sS -H "Authorization: Bearer <TOKEN>" \
  "HOST/api/v1/repositories/REPO/ai-analysis?status=completed&limit=20"
```

触发请求体（所有字段可选）：`manifest_text`（最大 256 KiB；只有前 64 KiB 到达模型）、`artifact_format`（仓库格式之一）、`artifact_name` 和 `artifact_version`（各最大 512 个字符）；后三个默认取已存储软件包的值。`artifactID` 是软件包列表里的软件包（组件）ID。

没有 `manifest_text` 时，服务端从已存储的软件包读取清单，所以当该软件包不在仓库里时请求返回 `404 not_found`，而对无法从中读取清单的种类（docker 镜像、raw 文件）返回 `422 unsupported_artifact`。AI 关闭时返回 `503 ai_disabled`。提取时发现的问题（软件包没有清单、归档无法读取）会让分析以 `failed` 结束，并在 `error_message` 里给出一个固定的原因。UI 的重新分析按钮不发送清单，所以它能用。

### 清单提取

清单从已存储的 blob 读取，采用流式且有限制（最多 64 KiB 文本，归档单次读取并带解压上限）：

| 格式 | 发送给模型的文本 |
|---|---|
| cargo | crate 的 `Cargo.toml` |
| conan | 配方的 `conanfile.py` / `conandata.yml`（不使用二进制软件包的 `conaninfo.txt`） |
| conda | `info/index.json` 和 `info/about.json`（`.tar.bz2` 和 `.conda`） |
| deb | 控制字段（package、version、depends、description 等） |
| docker、raw | 有意不支持：镜像和任意文件绝不发给外部模型；改为提供 `manifest_text` |
| go | `go.mod`（`.mod` 文件，或在模块 `.zip` 里） |
| helm | `Chart.yaml` 和 `requirements.yaml` |
| ivy、maven、sbt | 已存储的 `.pom` / `ivy.xml`；对 `.jar`，则是 `META-INF/maven/*/pom.xml` 和 `META-INF/MANIFEST.MF` |
| npm | tarball 的 `package.json` |
| nuget | `.nuspec` |
| pypi | wheel/egg 的 `METADATA`，sdist 的 `PKG-INFO`（描述正文截到 2 KiB） |
| rpm | 头部摘要：name、version、license、summary、requires/provides |
| rubygems | gem 的 `metadata.gz` |

打开自动分析时，ivy、maven 和 sbt 只分析它们的 `.pom` / `ivy.xml` 文件，不分析每个 `.jar`、sources 或 javadoc 制品。

### 自动分析

打开 `ai.autoAnalyze` 后，每种格式的每次上传都会排队分析，且不阻塞客户端。代理的（已缓存的）软件包不会被自动分析。

- 同一个软件包在 2 秒内的重复上传会合并为一次分析。
- 队列容纳 500 个条目。满了以后，新请求会被丢弃并记一条日志警告。
- 已排队的工作在重启时丢失，手动触发也是如此。

相关 MCP 工具（按仓库的 `read` 或 `write` 权限，而不是全局 `manage`；它们接收仓库 UUID）：`list_ai_analyses`、`get_artifact_analysis` 和 `trigger_ai_analysis`（可选的 `manifest_text`，最大 64 KiB）。见 [MCP](mcp.md)。

## 处理

1. 一次触发在每个仓库和制品上等待 2 s，所以重复触发会合并为一次。然后它进入一个 500 条目的队列，逐条处理。队列满时请求被丢弃并记一条日志警告，已排队的工作在重启时丢失。
2. 记录变为 `processing`，然后是 `completed` 或 `failed`。每次分析有 60 s 的限制。
3. 一次处于 `processing` 或 `failed` 的重分析保留最后一次 `completed` 运行的结果字段。只有状态和错误消息是新的。一次新的 `completed` 运行会替换它们。
4. AI 关闭时触发被拒绝，返回 `503`。在 AI 被关掉时已经排队的请求保持 `pending`，且不会向任何地方发送任何东西。
5. 提供商或解析失败会存一条通用的 `failed` 消息（`ai analysis failed; see server logs`）。细节只进服务端日志。

## 发送给提供方的数据

每次分析向配置的端点（OpenAI 云、Azure，或你的 Ollama/兼容主机）发一个请求，包含：

- 系统提示词（内置，或 `AI_SYSTEM_PROMPT`），
- 清单（从软件包提取，或你提交的 `manifest_text`），截到 64 KiB，作为用户消息，
- 模型名称、`max_tokens`、`temperature: 0.1`，以及作为 bearer token 的 API 密钥。

不发送：软件包的其他文件、软件包名称/版本/格式（只在本地存储）、仓库名、用户名。但清单本身（`package.json`、`pom.xml`、`go.mod`、依赖列表、内部仓库 URL，偶尔有留在文件里的凭据）正是端点为外部时离开你网络的东西。把 `AI_BASE_URL` 指向自托管的 Ollama 或兼容服务器以留在内部；如果你的软件包是私有的，就关掉 `ai.autoAnalyze` 或使用你信任的提供商：打开它时，每次上传的清单都会被发送，无人复核。

提供商的回复上限为 64 KiB，且必须是一个 JSON 对象（代码围栏会被剥掉）。它是不可信输入，存储前会做规范化。

## 存储了什么

Postgres，每个仓库和制品一条记录（重分析会覆盖它）：

| 字段 | 说明 |
|---|---|
| `status`、`error_message` | 上文的生命周期 |
| `summary` | 最大 2000 字节 |
| `tags` | 最多 10 个，每个 64 字节 |
| `license_status`、`license_name` | `SAFE`、`REVIEW_REQUIRED` 或 `UNKNOWN`（任何其他值都存为 `UNKNOWN`）；名称最大 200 字节 |
| `security_notes` | 最大 4000 字节 |
| `quarantine_recommended` | 建议性标志 |
| `prompt_tokens`、`completion_tokens` | 提供商报告的用量 |
| `model_used` | 提供商为该请求报告的模型名称（回退到配置的模型） |
| `artifact_format`、`artifact_name`、`artifact_version` | 来自触发，否则来自已存储的软件包 |
| `created_at`、`updated_at` | |

清单文本本身不存储。REST API 返回所有字段；MCP 工具省略 `error_message` 和 token 计数。
