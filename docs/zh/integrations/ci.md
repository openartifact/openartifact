<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 05c53862087619990f9fdbe207e9774a182dc27d399d9baa1d7984baf584f8b1 -->

# CI 集成

> 简体中文 · [English](../../integrations/ci.md)

用这一页让 CI 作业把构建产物发布到 OpenArtifact,组成一个[发布捆绑包](../repositories/release-bundles.md),再把这个捆绑包晋级到下一阶段。作业只需要 `oa` CLI 和一个不是管理员的令牌。

有两套 CI 系统有插件。其他任何 CI 从 shell 步骤出发也是同样的做法。

| CI 系统 | 插件 |
|---|---|
| Jenkins | [openartifact-plugin](https://github.com/openartifact/openartifact-plugin):流水线步骤和一个 freestyle 构建步骤,每个作业一个徽章 |
| Drone 和 Woodpecker | [drone-openartifact](https://github.com/openartifact/drone-openartifact):一个带 `upload` 和 `promote` 模式的插件容器 |

插件从不调用 REST API。它们安装 `oa`,运行下面的命令,并解析它打印的 JSON。

## 发布并晋级一次构建

```sh
export OA_SERVER=https://oa.example.com
export OA_TOKEN=...            # a deploy token, see "Least-privilege CI token"

# 1. publish the build outputs and record which build produced them
oa --format json upload releases-dev 'dist/**' --target-path "builds/$BUILD_NUMBER/" \
   --build-name "$JOB_NAME" --build-number "$BUILD_NUMBER" --build-url "$BUILD_URL" \
   --vcs-revision "$GIT_COMMIT"

# 2. collect everything this build uploaded into a draft bundle
oa --format json bundle create shop "$VERSION" --pipeline release
oa --format json bundle add    shop "$VERSION" --from-build "$JOB_NAME/$BUILD_NUMBER"

# 3. freeze it, then promote it to the next stage
oa --format json bundle seal shop "$VERSION"
oa --format json promote     shop "$VERSION" --stage prod --notes "build $BUILD_NUMBER"
```

要在不真正执行的情况下看一次晋级会做什么,比如在拉取请求作业里,加上 `--dry-run`:`oa promote shop "$VERSION" --stage prod --dry-run`。它会检查目标里的阶段顺序、必需检查、权限和冲突,并打印会复制哪些内容。它不改变任何东西,并在真正晋级会失败时用同样的消息以 `1` 退出。

每个命令成功时以 `0` 退出,失败时以 `1` 退出。带 `--format json` 时它打印一个 JSON 文档。文档的形状、`upload` 的远程路径规则以及 `--from-build` 的含义见 [CLI 参考](cli.md#ci-命令)。

晋级会添加指向同一批 blob 的元数据行。1 KiB 的捆绑包和 10 GiB 的捆绑包开销相同([细节](../repositories/release-bundles.md#复制意味着什么))。

### 支持的格式

- `oa upload` 发布到托管的 `deb`、`ivy`、`maven`、`raw`、`rpm` 和 `sbt` 仓库。
- 对 `raw` 仓库,它发送每个文件的内容类型,仓库会存储并提供它:常见类型按扩展名(`.pdf`、`.html`、`.css`、`.js`、`.json`、`.xml`、`.svg`、`.wasm` 以及 PNG、JPEG、GIF、WebP 和 AVIF 图片),否则像服务端处理没有内容类型的上传那样从前 512 字节检测。同一个文件在每台机器上得到同一个类型。
- `bundle add` 解析同样这六种格式的制品。其他格式的条目通过[捆绑包 API](../repositories/release-bundles.md#捆绑包-api)添加。
- 其他每种格式都在作业里用原生客户端发布:`cargo publish`、`docker push`、`helm push`、`npm publish`、`twine upload`。
- Terraform 和 OpenTofu 没有发布命令。用 `curl` 调用[发布 API](../formats/terraform.md#发布)。

## 安装前检查依赖

在 `composer install`、`npm ci`、`uv sync`、`cargo build`、`bundle install` 或 `dotnet restore` 因某个版本被扣留或缺失而中途失败之前,`oa check` 会询问某个仓库是否会提供锁文件所固定的每个软件包版本。把它指向包管理器使用的仓库,通常是一个组合仓库:

```sh
oa check php --lockfile composer.lock
oa check npm-all --lockfile package-lock.json --no-dev
oa check npm-all --lockfile pnpm-lock.yaml
oa check pypi-all --lockfile uv.lock --no-dev
oa check crates --lockfile Cargo.lock
oa check gems --lockfile Gemfile.lock
```

```text
STATUS     PACKAGE            VERSION  FROM       REQUIRED BY    REASON
held       guzzlehttp/guzzle  6.5.8    php-proxy  -              blocked by repository curation: EOL, use 7.x
held       doctrine/cache     2.2.0    php-proxy  doctrine/dbal  blocked by repository curation: abandoned on Packagist
not_found  acme/internal      2.0.0    php        -              no member of the group has this version

84 dependencies: 81 available, 2 held, 1 not found, 0 unknown.
```

- **锁文件:** 它读取 `composer.lock`(一个 Composer 仓库);`package-lock.json`、`npm-shrinkwrap.json`、`pnpm-lock.yaml`(pnpm 7 及更高版本,包括其第一个文档可能记录的 config 依赖和 pnpm 版本)和 `yarn.lock`(Yarn 1 以及 Yarn 2 及更高版本)(一个 npm 仓库);`poetry.lock`、`uv.lock` 和 `pylock.toml`(PEP 751,即 `uv export` 和 `pip lock` 写出的形式)(一个 PyPI 仓库);`Cargo.lock`(一个 cargo 仓库);`Gemfile.lock`(一个 RubyGems 仓库);`packages.lock.json`(一个 NuGet 仓库,每个目标框架);`go.sum`(一个 Go 仓库,它列出的每个模块版本,也包括只以 `/go.mod` 列出的那些);`Package.resolved`(一个 Swift 仓库,仅 registry 固定的部分);`pubspec.lock`(一个 Pub 仓库,仅托管软件包);`renv.lock`(一个 CRAN 仓库,从仓库安装的软件包);以及 `Podfile.lock`(一个 CocoaPods 仓库,按 pod:`Firebase/Core` 即 `Firebase`),按文件名挑选。本地、链接、打包、工作区、打过补丁的依赖以及 git、path、file 或 URL 依赖会被跳过,SDK 软件包(`flutter`)、R 的 GitHub 和 Bioconductor 软件包以及 `EXTERNAL SOURCES` 下的 pod 也一样,因为没有 registry 提供它们。`--no-dev` 会略去仅用于开发的依赖(对 `uv.lock`,是只有依赖组需要的那些)。对 `pubspec.lock`,它们是 `dev_dependencies` 下的软件包;只有它们拉进来的那些记为传递依赖并保留。`yarn.lock`、`Cargo.lock`、`Gemfile.lock`、`packages.lock.json`、`pylock.toml`、`go.sum`、`Package.resolved`、`renv.lock`、`Podfile.lock` 以及 Poetry 1.5 到 1.8 的 `poetry.lock` 不记录哪些是,所以 `oa check` 对它们拒绝 `--no-dev`。
- **谁要求它:** 把某个依赖拉进来的那些已锁定软件包,这样你就知道该改自己的哪个依赖;没有任何已锁定软件包要求它时为 `-`,即项目自己要求它。锁文件不记录项目要求什么,所以一个列出要求者的依赖也可能是项目直接要求的。`pylock.toml` 通常完全不记录依赖(`uv export` 和 `pip lock` 都不写它们):这时该列被略去,`--format json` 报告 `"dependency_graph": false`。`go.sum` 也一样,它只列出模块版本(`go.mod` 说明项目自己要求哪些模块:没有 `// indirect`),`Package.resolved` 和 `pubspec.lock` 也一样,在 renv 1.0 之前写出的 `renv.lock` 也一样(没有 `Requirements`)。
- **全新的代理:** 代理只认识它取过的软件包,所以在新的代理上大多数答案是 `unknown`。`--fetch` 先像包管理器那样通过仓库请求每个软件包的元数据,让它背后的代理们缓存它,然后再检查。它只下载元数据,从不下载软件包。对 `renv.lock`,它请求源码索引和每个软件包的归档列表,CRAN 代理需要它们才能知道更旧的版本。
- **状态:** 每个依赖是 `available`、`held`(一条策展规则、最小发布时长、一次隔离或许可证策略,并附带原因)、`not_found`(托管仓库不存储这样的版本,代理缓存的元数据没有列出它,或者它的上游对软件包回答了 `404` 或 `410` 而代理还记得,就像 `--fetch` 询问了一个拼错或私有的名称时)或 `unknown`(代理没有缓存该软件包的元数据,也没有这样的回答;一次安装或一次 `--fetch` 就会填充缓存)。服务端自己从不询问上游:无法访问的上游会让该依赖保持 `unknown`。
- **漏洞:** `--vulnerabilities` 还会列出受服务端的[本地 OSV 镜像](../security/osv-mirror.md)某条公告影响的依赖,并带最高严重程度、公告 id 和修复它们的版本。该镜像覆盖 Cargo、Go、Maven、npm、NuGet、PyPI 和 RubyGems。对其他任何格式,或服务端的镜像关闭时,这些依赖被报告为未检查。服务端的 VEX 决策不会被应用。`--fail-on-vulnerable` 会打开它,并同时让作业失败。
- **退出状态:** 有依赖被扣留或未找到时为 `1`,加 `--fail-on-unknown` 时有一个 `unknown` 也为 `1`,加 `--fail-on-vulnerable` 时某条公告影响某个依赖或服务端无法检查也为 `1`,否则为 `0`。无论哪种情况都会打印结果;`--format json` 打印每个依赖以及一份汇总。
- **令牌:** 它只需要对仓库的读访问,所以只读令牌就够了。

组合仓库按它提供内容的方式回答,服务端从不询问上游:见[一次检查多个版本](../repositories/hosted-proxy-group.md#一次检查多个版本)。编码智能体通过 MCP 工具 `check_dependencies` 得到同样的检查。

## 从脚本配置包客户端

一个必须把 `npm`、`pip`、`docker` 或其他客户端指向某个仓库的作业,可以询问服务端,而不必硬编码 URL 和配置:

```sh
curl -sS -H "Authorization: Bearer $OA_TOKEN" \
  "$HOST/api/v1/repositories/web/client-setup?client=npm"
```

```json
{
  "repository": "web",
  "format": "npm",
  "type": "hosted",
  "base_url": "https://artifacts.example.com/repos/web",
  "auth": {"secret": "an API token ...", "username": "any non-empty name, for example oa"},
  "clients": [{
    "client": "npm",
    "configure": "npm config set registry https://artifacts.example.com/repos/web/\nnpm config set //artifacts.example.com/repos/web/:_authToken <TOKEN>",
    "publish": "npm publish --registry https://artifacts.example.com/repos/web/",
    "credentials": {
      "env": ["NPM_TOKEN"],
      "files": [".npmrc", "~/.npmrc"],
      "note": "Write //HOST/PATH/:_authToken=${NPM_TOKEN} in .npmrc: npm substitutes the variable, so the token stays out of the file."
    }
  }]
}
```

- **与 Web UI 相同的片段**,由服务端的公开地址构建(`BASE_URL`,否则是请求进来时的地址)。不带 `client` 时会返回该仓库格式的每个客户端;`client` 匹配时不区分大小写,格式没有的名称是 `404`。
- **不含密钥:** 片段里带字面的 `<USERNAME>` 和 `<TOKEN>` 占位符。`credentials` 指明客户端从中读取凭据的环境变量和文件,所以脚本可以从自己的密钥存储里填充它们。`OA_TOKEN` 代表客户端没有名字的一个变量。
- **令牌:** 它只需要对仓库的读访问。`oa setup` 在终端里打印同样的片段。

## 在作业里安装 `oa`

你需要 `oa` 0.10.0 或更高版本。从 [GitHub releases](https://github.com/openartifact/openartifact/releases) 下载 runner 对应的压缩包,并用 `SHA256SUMS` 校验它:

```sh
V=0.34.1 OS=linux ARCH=amd64
base=https://github.com/openartifact/openartifact/releases/download/v$V
curl -fsSLO "$base/oa_${V}_${OS}_${ARCH}.tar.gz"
curl -fsSL  "$base/SHA256SUMS" | grep "oa_${V}_${OS}_${ARCH}.tar.gz" | sha256sum -c -
tar -xzf "oa_${V}_${OS}_${ARCH}.tar.gz" oa
```

`oa --format json version` 打印 `{"version","go","os","arch"}`。签名校验和见[安装](../getting-started/installation.md#发布归档)和[签名](../security/signing.md)。

## 最小权限的 CI 令牌

CI 不需要管理员。运维人员一次性准备好以下内容:

1. **仓库。** 一个作业上传到的构建仓库(`releases-dev`)和一个发布仓库(`releases-prod`)。两个都是托管仓库。当捆绑包在它们之间晋级时,它们具有相同的格式。
2. **一条[流水线](../repositories/release-bundles.md#流水线-api)。** 把它的阶段绑定到那些仓库,例如 `dev` 绑定到 `releases-dev`,`prod` 绑定到 `releases-prod`。只有管理员创建流水线,所以流水线决定捆绑包能去哪里。
3. **一个 CI 用户、一个权限目标和一个部署令牌。**
   - 创建一个[权限目标](../security/rbac.md),让该用户恰好对那两个仓库有 `read` 和 `write`:`repository_filter: ^releases-(dev|prod)$`、`path_pattern: .*`、`actions: [read, write]`。
   - 为该用户创建一个**部署**[令牌](../security/authentication.md#api-令牌)。部署令牌永远得不到 `manage`。

有了那个令牌,作业就可以上传、设置属性,以及创建、填充、封存和晋级捆绑包。它不能创建或删除仓库、编辑流水线、列出所有捆绑包,也不能碰其他仓库。

| 步骤 | 需要 |
|---|---|
| `upload` | 对仓库的 `read` 和 `write` |
| `bundle create` | 对至少一个仓库的 `read` |
| `bundle add`、`seal` | 是捆绑包的创建者,以及对源仓库的 `read` |
| `promote` | 对源仓库的 `read` 以及对阶段仓库的 `write` |

捆绑包对其创建者私有。另一个 CI 用户只有在每个源仓库上都有 `read` 时才能看到它,并且只有在它创建了它时才能改动它。晋级不需要所有权,所以发布作业可以晋级构建作业创建的东西。完整的表在[捆绑包权限](../repositories/release-bundles.md#权限)。

要在封存时对清单签名,把 `--gpg-key` 的密钥 id 交给作业。列出密钥需要管理员。

## 免令牌 CI:OIDC 令牌交换

一个长期存在的 CI 密钥可能泄漏、比它所属的项目活得更久,而且不好轮换。用令牌交换,作业用它 CI 系统为它签发的 ID 令牌证明自己是谁。OpenArtifact 用它换一个最多存活一小时的访问令牌。CI 系统里不存储任何密钥。

```text
CI job ──ID token (aud = oa.example.com)──▶ POST /api/v1/auth/oidc/exchange
                                              │ verifies the signature against the issuer's keys,
                                              │ matches a trust policy, checks the claims
CI job ◀──access token (deploy, 15 min)───────┘ of the service account the policy maps to
```

### 配置它(管理员,一次)

**1. 创建一个服务账号**,用 `POST /api/v1/service-accounts` 或 **管理 > 服务账号**。

服务账号是一个非人类主体。它不能登录 Web UI,没有密码,并从用户列表中隐藏。像用户一样,它持有[全局角色](../security/rbac.md)、[项目角色](../security/projects.md)和用户组成员关系,并且可以拥有 API 令牌。给它恰好 CI 需要的东西,如[最小权限的 CI 令牌](#最小权限的-ci-令牌)。

**2. 创建一个信任策略**,用 `POST /api/v1/oidc-trust-policies` 或 **管理 > 服务账号 > 信任策略**。

| 字段 | 含义 |
|---|---|
| `name` | 唯一。作业可以把它作为 `policy` 发送来挑选这条策略(可选) |
| `issuer` | CI 系统的签发方 URL,见下文 |
| `audience` | 作业必须请求的 `aud` |
| `conditions` | 必须全部通过的 claim 检查,见下文 |
| `service_account_id` | 令牌承载其身份的服务账号 |
| `token_ttl_seconds` | 签发令牌的生命周期:60 到 3600,默认 900 |
| `enabled` | 停用的策略什么都不匹配 |
| `discovery` | 服务端如何获取签发方的签名密钥:`{"mode": "anonymous"}`(默认)、`static` 或 `serviceaccount`,见 [Kubernetes 与 Tekton 服务账号](#kubernetes-与-tekton-服务账号) |
| `allow_private_issuer` | 让这条策略的签发方解析到私有或集群内部地址(仅管理员),默认 `false` |
| `token_kind` | `deploy`(默认)或 `access`:交换所签发令牌的种类,见[能管理的令牌](#能管理的令牌)(仅管理员) |

**签发方。** GitHub Actions 用 `https://token.actions.githubusercontent.com`,GitLab CI 用 `https://gitlab.com`(或你自建 GitLab 的 URL)。签发方必须使用 `https`,并且必须能从服务端访问。唯一的例外是回环主机(`localhost`、`127.0.0.1` 或 `::1`),它可以使用 `http`,例如同一台机器上的测试签发方。

**受众。** 用你的服务器 URL 或你选的任何字符串。不要用另一个服务也接受的值。

**条件。** 一条策略接受 1 到 16 个条件,令牌必须全部通过:

```json
[{"claim": "repository", "patterns": ["acme/shop"]}, {"claim": "ref", "patterns": ["refs/tags/v*"]}]
```

- claim 匹配它的任一模式时,条件通过。
- `*` 匹配任意长度的字符,包括 `/`。`?` 匹配一个字符。
- 匹配区分大小写。缺失的 claim 永不匹配。
- 模式不能只有 `*`。
- claim 可以是指向嵌套 claim 的点分路径,例如 `kubernetes.io.namespace`。一个名字完全相同的字面顶层 claim 优先;否则就沿路径走,一个本身含点的 claim 名(如 `kubernetes.io`)会被找到。作为对象的 claim 永不匹配,只有字符串、数字、布尔值以及它们的列表才匹配。

**为共享签发方固定所有者。** GitHub Actions 和 gitlab.com 在同一个签发方下为每个客户的令牌签名。给它们的策略需要一个条件来固定作业属于谁,否则 OpenArtifact 会拒绝该策略:

- GitHub:`sub`、`repository`、`repository_id`、`repository_owner` 或 `repository_owner_id`。
- GitLab:`sub`、`project_path`、`project_id`、`namespace_path` 或 `namespace_id`。

该条件的每个模式都必须在第一个通配符之前写出完整的所有者。在 `repository`(GitHub)或 `project_path`(GitLab)上,`acme/*` 可以,`*/shop` 和 `acme*` 不行。在 `sub` 上,所有者写在前缀之后:`repo:acme/*`(GitHub)和 `project_path:acme/*`(GitLab)可以,`acme/*` 和 `repo:*` 不行。在此规则之前保存的策略仍会签发令牌,服务器日志中会有一条警告,直到你修改其签发方或条件。自建签发方只属于你,没有这样的规则,但它仍然需要至少一个条件。

### 能管理的令牌

默认情况下,策略签发的是**部署**令牌:它读写其服务账号可用的仓库,无论账号拥有什么,都够不到管理 API(`/api/v1/**`)。这正是构建和发布作业所需要的。

管理 OpenArtifact 本身的控制器或流水线,例如 [Crossplane provider](https://github.com/openartifact/provider-openartifact) 或运行 `oa apply` 的作业,需要管理 API。在它的策略上设置 `"token_kind": "access"`,交换就会改为签发该服务账号的**访问**令牌(`oa_pat_...`)。它拥有账号的权限:只有当账号有带 `manage` 操作的权限目标时才能管理,其余不变。

```json
{"name": "crossplane", "issuer": "https://kubernetes.default.svc", "audience": "https://oa.example.com",
 "service_account_id": "...", "token_kind": "access", "token_ttl_seconds": 600,
 "conditions": [{"claim": "sub", "patterns": ["system:serviceaccount:crossplane-system:provider-openartifact-*"]}]}
```

- 和策略的每个字段一样,只有管理员能创建策略或更改它的 `token_kind`。默认是 `deploy`;早于该设置的策略仍然签发部署令牌。
- 把这样的策略当作其服务账号的密码:给它一个专用账号,只授予作业需要的权限目标,在条件里锁定确切的身份(用完整的 `sub` 而不是通配符),并让 `token_ttl_seconds` 保持很短。
- 创建带 `access` 令牌的策略以及每次更改其种类,都会记入 `oidc_policy.*` 事件的审计;每次交换会在 `auth.oidc_exchange` 中写明它签发的令牌种类。
- 令牌的寿命按策略所说(最长一小时),并且[可以自行撤销](#撤销访问)。

### GitHub Actions

允许作业用 `permissions: id-token: write` 请求一个 ID 令牌,请求这条策略的受众并交换它:

```yaml
jobs:
  publish:
    runs-on: ubuntu-latest
    permissions:
      id-token: write
      contents: read
    steps:
      - uses: actions/checkout@v4
      - name: Get an OpenArtifact token
        run: |
          set -euo pipefail
          OA_SERVER=https://oa.example.com
          ID_TOKEN=$(curl -fsS -H "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
            "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=$OA_SERVER" | jq -r .value)
          OA_TOKEN=$(curl -fsS -X POST "$OA_SERVER/api/v1/auth/oidc/exchange" \
            -H 'Content-Type: application/json' \
            --data "$(jq -n --arg token "$ID_TOKEN" '{token: $token}')" | jq -r .access_token)
          echo "::add-mask::$OA_TOKEN"
          echo "OA_TOKEN=$OA_TOKEN" >> "$GITHUB_ENV"
      - run: oa upload releases-dev 'dist/**' --target-path "builds/$GITHUB_RUN_NUMBER/"
        env:
          OA_SERVER: https://oa.example.com
```

匹配的策略:签发方 `https://token.actions.githubusercontent.com`,受众 `https://oa.example.com`,条件 `repository` = `acme/shop` 和 `ref` = `refs/tags/v*`(只从发布标签发布),或当作业使用[部署环境](https://docs.github.com/en/actions/deployment/targeting-different-environments)时 `environment` = `production`。

### GitLab CI

用该受众声明一个 ID 令牌;GitLab 把它放进你命名的变量:

```yaml
publish:
  image: alpine:3
  id_tokens:
    OA_ID_TOKEN:
      aud: https://oa.example.com
  script:
    - apk add --no-cache curl jq
    - |
      OA_TOKEN=$(curl -fsS -X POST https://oa.example.com/api/v1/auth/oidc/exchange \
        -H 'Content-Type: application/json' \
        --data "$(jq -n --arg token "$OA_ID_TOKEN" '{token: $token}')" | jq -r .access_token)
    - curl -fsS -H "Authorization: Bearer $OA_TOKEN" -T app.tar.gz https://oa.example.com/repos/raw/releases-dev/app.tar.gz
```

匹配的策略:签发方 `https://gitlab.com`,受众 `https://oa.example.com`,条件 `project_path` = `acme/shop` 和 `ref_protected` = `true`。

### 调用交换 API

`POST /api/v1/auth/oidc/exchange` 不需要凭据。请求体是 `{"token": "<ID token>", "policy": "<name>"}`。

`policy` 可选。只在一个签发方有多条策略接受同一个令牌时才发送它。否则最旧的匹配策略胜出。

回答是:

```json
{"id": "6f1c2f0e-3b52-4c1e-9a8e-0a7d5d3e2b11", "access_token": "oa_dep_...", "token_type": "Bearer", "expires_in": 900, "expires_at": "2026-11-01T12:15:00Z", "token_kind": "deploy"}
```

把访问令牌用在任何放令牌的地方:`Authorization: Bearer`、`OA_TOKEN`,或作为原生客户端的密码。`id` 是令牌的 id,正如审计日志和令牌列表显示的那样;作业结束后[撤销它](#撤销访问)。令牌过期后,`GET /api/v1/users/{id}/tokens` 不再返回该令牌。

### Kubernetes 与 Tekton 服务账号

Pod 可以用一个**投影的服务账号令牌**证明自己是谁:一个 kubelet 挂载进 Pod 的短期 JWT,由集群的 API 服务器签名,受众由你选择。Tekton `TaskRun` Pod、Konflux 构建流水线以及任何其他 Pod 都能用它,所以流水线可以在不存储密钥的情况下发布到 OpenArtifact。

**1. 用信任策略的受众投影一个令牌。** kubelet 会在它过期前轮换该文件:

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: publish
  namespace: team-a
spec:
  serviceAccountName: build-pipeline
  containers:
    - name: publish
      image: alpine:3
      volumeMounts:
        - name: oa-token
          mountPath: /var/run/secrets/oa
          readOnly: true
  volumes:
    - name: oa-token
      projected:
        sources:
          - serviceAccountToken:
              audience: https://oa.example.com
              expirationSeconds: 600
              path: token
```

在一个 Tekton `Task` 里,把同一个卷声明在 `spec.volumes` 下,并在步骤里挂载它。不要复用 Pod 的默认令牌:它是给 API 服务器的,带有 API 服务器的受众。

**2. 在步骤里把该文件换成 OpenArtifact 令牌:**

```sh
OA_TOKEN=$(curl -fsS -X POST https://oa.example.com/api/v1/auth/oidc/exchange \
  -H 'Content-Type: application/json' \
  --data "$(jq -n --rawfile token /var/run/secrets/oa/token '{token: ($token | rtrimstr("\n"))}')" | jq -r .access_token)
```

**3. 创建信任策略。** 签发方是集群的服务账号签发方,即这些令牌的 `iss` claim(`kubectl get --raw /.well-known/openid-configuration | jq -r .issuer` 会打印它)。用 `sub` claim,`system:serviceaccount:<namespace>:<name>`,固定命名空间和服务账号,需要更多就加嵌套 claim:

```json
{
  "name": "tekton-team-a",
  "issuer": "https://kubernetes.default.svc",
  "audience": "https://oa.example.com",
  "service_account_id": "<service account id>",
  "discovery": {"mode": "serviceaccount"},
  "allow_private_issuer": true,
  "conditions": [
    {"claim": "sub", "patterns": ["system:serviceaccount:team-a:build-pipeline-*"]},
    {"claim": "kubernetes.io.namespace", "patterns": ["team-a"]},
    {"claim": "kubernetes.io.pod.name", "patterns": ["build-*"]}
  ]
}
```

一个 Kubernetes 令牌把它的细节放在 `kubernetes.io` claim 下:`kubernetes.io.namespace`、`kubernetes.io.serviceaccount.name`、`kubernetes.io.serviceaccount.uid`、`kubernetes.io.pod.name` 和 `kubernetes.io.pod.uid`。许多集群使用相同的默认签发方名 `https://kubernetes.default.svc`,所以在它上面的策略必须固定命名空间,而且 OpenArtifact 信任的每个集群都需要自己的服务账号签发方(API 服务器的 `--service-account-issuer`)。

**发现模式。** `discovery.mode` 决定 OpenArtifact 如何找到验证签发方令牌的密钥:

| 模式 | 服务端做什么 | 何时使用 |
|---|---|---|
| `anonymous` | 不带凭据地读取 `{issuer}/.well-known/openid-configuration` 和它指名的 `jwks_uri` | 签发方是公开的:GitHub、GitLab、某个云的 OIDC 端点 |
| `serviceaccount` | 用 OpenArtifact 自己的投影服务账号令牌作为 `Authorization: Bearer` 读取同样这两份文档,并在系统根证书之外信任集群 CA(它 Pod 的 `ca.crt`) | OpenArtifact 运行在签发这些令牌的集群里,且 API 服务器不向匿名客户端提供发现 |
| `static` | 依据存在策略上的公开 JWK Set 验证,从不联系签发方 | 服务端无法访问该签发方,或你想固定密钥。密钥轮换意味着更新策略 |

- `static` 策略接受 `"discovery": {"mode": "static", "jwks": {"keys": [...]}}`:1 到 32 个公开的非对称密钥(RSA、EC、Ed25519),最大 64 KiB。私钥、对称密钥以及 RS/PS/ES/EdDSA 之外的算法会被拒绝。用 `kubectl get --raw /openid/v1/jwks` 导出该集合。`iss` claim 仍然必须等于 `issuer`。`allow_private_issuer` 在那里没有意义,会被拒绝。
- `serviceaccount` 和 `anonymous` 保留[服务端强制执行什么](#服务端强制执行什么)里描述的缓存,以及遇到未知 `kid` 时的那次刷新。bearer 令牌在每次请求时都从其文件读取,所以轮换过的令牌会被取到,并且它只通过 `https` 发送。
- 编辑 `discovery` 会替换整个对象:再次发送 `jwks`,或省略它以清除。

**私有签发方。** 集群 API 服务器(`https://kubernetes.default.svc`、`https://10.96.0.1`)解析到私有地址,出站请求保护会拒绝它。`allow_private_issuer` 为这一条策略解除该限制,对该签发方及其 `jwks_uri` 都有效。只有管理员能设置它。它不会动 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS`,也不会解封链路本地和云元数据地址。仍然要求 `https`(纯 `http` 仅限回环主机)。

**签发方发现的 RBAC。** Kubernetes 把 `/.well-known/openid-configuration` 和 `/openid/v1/jwks` 提供给 `system:service-account-issuer-discovery` 集群角色。默认情况下它绑定到 `system:serviceaccounts`,其中包含 OpenArtifact 的 Pod;如果你的集群限制了它,把它绑定到 OpenArtifact 运行所用的服务账号:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: openartifact-oidc-discovery
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: system:service-account-issuer-discovery
subjects:
  - kind: ServiceAccount
    name: openartifact
    namespace: openartifact
```

OpenArtifact 从 Pod 内路径 `/var/run/secrets/kubernetes.io/serviceaccount/token` 和 `.../ca.crt` 读取它的令牌和 CA。用 `OPENARTIFACT_OIDC_SERVICEACCOUNT_TOKEN_FILE` 和 `OPENARTIFACT_OIDC_SERVICEACCOUNT_CA_FILE`(YAML `auth.oidcServiceAccountTokenFile`、`auth.oidcServiceAccountCaFile`)更改它们,例如使用一个带 API 服务器期望的受众(`https://kubernetes.default.svc`)的投影令牌。`serviceaccount` 模式向失败关闭:没有可读的令牌文件时交换回答 `401`,服务端日志会带上原因。

用 [`oa apply`](declarative.md),上面的策略是一个 `OIDCTrustPolicy`;见 `examples/declarative/ci-oidc.yaml`。

### 服务端强制执行什么

- **签名。** 服务端依据签发方发布的密钥验证它。只接受非对称算法。服务端只联系已启用策略指名的签发方。
- **私有网络。** 服务端用与代理上游相同的出站请求保护获取签发方的密钥。`OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS` 也管辖私有网络上的自建签发方;策略可以单独用 `allow_private_issuer` 选择加入(见 [Kubernetes 与 Tekton 服务账号](#kubernetes-与-tekton-服务账号))。`static` 策略不获取任何东西。
- **Claim。** `iss`、`aud`(对照策略)、`exp`、`nbf` 和 `iat` 会在一分钟时钟偏差内检查。没有 `exp` 或 `iat` 的令牌会被拒绝。
- **密钥缓存。** 服务端把签发方的发现文档和密钥缓存一小时。未知的 `kid` 触发一次刷新,每个签发方最多每 30 秒一次。密钥轮换不需要重启。
- **令牌种类。** 除非管理员把策略的 `token_kind` 设为 `access`([能管理的令牌](#能管理的令牌)),否则令牌是**部署**令牌。部署令牌可以读取、写入和删除服务账号角色允许的内容,并且永远得不到 `manage`。访问令牌得到账号的权限目标所给予的一切,包括 `manage`。
- **速率限制。** 每个客户端地址每分钟 60 次交换。在代理后面,设置 `trustedProxies`。超出的调用得到 `429` 和 `Retry-After`。

### 撤销访问

- **让作业撤销它自己的令牌。** 令牌用 `DELETE /api/v1/auth/tokens/self` 并以该令牌作为 bearer 来撤销自身。令牌立即停止工作,而不是一直活到过期。它回答 `204`,第二次调用回答 `401`,因为令牌已经没了。该调用不能指名另一个令牌,所以作业只能结束自己的访问,永远不能结束别人的。把它作为最后一步运行,作业失败时也一样:

  ```sh
  curl -fsS -X DELETE -H "Authorization: Bearer $OA_TOKEN" "$OA_SERVER/api/v1/auth/tokens/self"
  ```

  撤销被审计为 `auth.token_revoked`,以令牌为资源,也以令牌为操作者。任何 API 令牌都能做,交换来的或个人的都行。按 id 撤销令牌,即 `DELETE /api/v1/auth/tokens/{id}`,仍然需要登录会话。
- **停用服务账号。** 服务端拒绝为它做新的交换。它已经签发的令牌也停止工作,因为每次令牌请求都会检查令牌背后的账号仍然启用。
- **停用或删除策略。** 通过该策略的新交换会停止。它已经签发的令牌在过期前继续工作,在其 TTL 内(默认 900 秒,最多 3600)。要更早停止它们,请停用服务账号。

### 审计与错误

每次拒绝都是同一个 `401 invalid_token`("token not accepted"),无论原因是什么:签名错误、过期、受众不对、签发方未知、没有策略匹配或账号被停用。该端点不告诉调用者任何关于你策略的信息。服务端日志和审计日志会带上原因。

- 每签发一个令牌就记录 `auth.oidc_exchange`,带上策略、服务账号、签发方和 subject;事件携带令牌 id。
- 对一个签名有效但没有策略接受的令牌记录 `auth.oidc_exchange_failed`。它表明某个仓库尝试过并失败了。无法验证的令牌只被记录,所以垃圾填充不了审计日志。
- 创建、更改和删除服务账号与策略会审计为 `service_account.*` 和 `oidc_policy.*`。

你也可以用 [`oa apply`](declarative.md)管理这两者。

## 排错

| 消息 | 原因 |
|---|---|
| `HTTP 401` | 令牌缺失、错误或被撤销;`OA_SERVER` 指向别处 |
| `HTTP 403 forbidden` | 令牌缺少对仓库的 `read`/`write`,或该路由是管理性的(列出捆绑包、流水线、仓库管理) |
| `HTTP 404 bundle not found` | 捆绑包不存在,或令牌无法读取每个源仓库 |
| `format not supported by oa upload` | 仓库不是 deb、ivy、maven、raw、rpm 或 sbt |
| `no artifact carries build.name=... and build.number=...` | 没有任何东西以那些 `--build-name` / `--build-number` 值上传,或上传到了令牌无法读取的仓库;名称是 `--from-build` 最后一个 `/` 之前的全部内容 |
| `can only promote sealed bundles` | 先运行 `bundle seal` |
| `target_repo is required` | 流水线阶段没有绑定到仓库:传入 `--target-repo` |
| 交换时的 `HTTP 401 token not accepted` | ID 令牌无效、过期或面向另一个受众,或它的签发方没有已启用且匹配其 claim 的信任策略,或服务账号被停用;检查作业请求的受众和策略的条件,以及服务端日志里的原因 |
