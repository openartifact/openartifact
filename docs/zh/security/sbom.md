<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: a5270116f922ea6156782f2131f35209b3178ce3527b974cc02b17d50027bcb2 -->

# SBOM 与 VEX

> 简体中文 · [English](../../security/sbom.md)

这一页让你为一个制品生成软件物料清单(SBOM)或漏洞可利用性声明(VEX),对它签名,再交给其他工具。SBOM 格式有 CycloneDX、SPDX 2.3 和 3.0。VEX 格式有 OpenVEX 和 CycloneDX VEX。

这些文档由 OpenArtifact 已经持有的数据构建:制品的属性、软件包列表、最近一次许可证扫描和最近一次漏洞扫描。你可以[像 in-toto 证明那样对它们签名](#已签名的-sbom-与-vex-证明),并[推送到 Dependency-Track](dependency-track.md)。

读取对全局管理员和仓库上 [`security_read`](rbac.md#读取安全结果) 的持有者开放；其他操作仅限管理员。生成是手动的:上传时不会存储任何内容。扫描如何运行见[扫描](scanning.md)。

## SBOM

```sh
curl -sS -X POST HOST/api/v1/repositories/REPO/sbom/generate -H 'Authorization: Bearer <TOKEN>' \
  -H 'Content-Type: application/json' \
  -d '{"artifact_id":"my-lib@1.2.3","format":"cyclonedx"}'
curl -sS -OJ -H 'Authorization: Bearer <TOKEN>' HOST/api/v1/repositories/REPO/sbom/<ID>/download
# or
oa sbom generate REPO --artifact-id my-lib@1.2.3 --format spdx-json
oa sbom download REPO <ID> sbom.json
```

| 端点 | |
|---|---|
| `POST …/sbom/generate` | `artifact_id`、`format`,可选的 `spec_version`;返回 201 |
| `GET …/sbom`、`GET …/sbom/{id}` | 列出 / 报告(格式、规范版本、内容类型、组件数、时间戳);在列表中,`artifact_id` 只保留一个制品的报告,多个制品可重复该参数,最多 100 个 |
| `GET …/sbom/{id}/download` | 该文档,以附件 `sbom.cdx.json`、`sbom.spdx.json`、`sbom.spdx3.json` 或 `sbom.spdx` 提供;带 `?attest=true` 或 `?attest=bundle` 时改为提供它的[已签名证明](#已签名的-sbom-与-vex-证明) |
| `DELETE …/sbom/{id}` | 删除 |

| `format` | 文档 | `spec_version` |
|---|---|---|
| `cyclonedx` | CycloneDX JSON(`application/json`) | `1.4`、`1.5`(默认)、`1.6` |
| `spdx-json` | SPDX JSON(`application/spdx+json`) | `2.3` |
| `spdx3-json` | SPDX 3.0 JSON-LD(`application/ld+json`) | `3.0.1` |
| `spdx` | SPDX tag-value(`text/spdx`) | `2.3` |

文档存放在 blob 存储里。

### SPDX 3.0

`spdx3-json` 生成一份 SPDX 3.0.1 JSON-LD 文档:一个带 `software_Sbom` 根的 `SpdxDocument`,被描述的软件包是 `software_Package`(purl、sha256 哈希、主要用途),它的依赖是通过 `dependsOn` 关系关联的软件包,许可证是 `simplelicensing_LicenseExpression`(非 SPDX 名称时是 `expandedlicensing_CustomLicense`),由 `hasConcludedLicense` / `hasDeclaredLicense` 关联,最近一次扫描的漏洞是 `security_Vulnerability`,每个发现项带一条 VEX 评估关系,它携带推导出或记录的状态。只支持 3.0.1。

输出会对照官方的 [spdx3-validate](https://github.com/spdx/spdx3-validate) 做校验(它会从 spdx.org 取 SPDX 3.0.1 模式和 SHACL 模型):

```sh
pip install spdx3-validate
oa sbom generate REPO --artifact-id my-lib@1.2.3 --format spdx3-json
oa sbom download REPO <ID> sbom.spdx3.json
spdx3-validate --json sbom.spdx3.json -s 3.0.1
```

### 文档包含的内容

- **主体**:由 `artifact_id` 指定的软件包(在最后一个 `@` 处拆成名称和版本),按仓库格式定型,带一个 [purl](https://github.com/package-url/purl-spec)(`pkg:npm/%40babel/core@7.0.0`、`pkg:maven/group/artifact@1.0` 等)。deb 或 rpm 会像它的依赖那样携带命名空间(`pkg:deb/debian/openssl@3.0.11-1~deb12u2`、`pkg:rpm/redhat/openssl@3.0.7-24.el9`):软件包文件告诉的那个(deb 的维护者,rpm 的厂商或发行版标签),以及文件未被读取时版本告诉的那个(Ubuntu 后缀、`.el9`、`.fc39`)。版本没有发行版标签、又读不到厂商的 rpm 得不到命名空间。purl 会编码字母、数字和 `.-_~` 之外的每个字符,所以 epoch 写作 `1%3A1.2.11`。工具(`OpenArtifact`,带服务端版本)记录在元数据里。
- **哈希**:当软件包列表为名称和版本恰好找到唯一匹配时,软件包文件的 `sha256`。匹配有歧义时宁可不写也不猜。
- **组件**:已存储软件包文件声明的依赖(见下表),与制品的 `dependencies` 属性条目合并,后者是一个 JSON 数组,例如 `[{"name":"left-pad","version":"1.3.0","license":"MIT"}]`(一条依赖还可以带 `purl`、`sha256`、`license` 和 `licenses`)。属性列出的条目保留其属性数据;文件补上其余部分,按 purl 去重。文档包含依赖图(CycloneDX 里的 `dependencies`,SPDX 里的 `DEPENDS_ON` 关系):每个组件都直接挂在被打包的制品上,不重建传递边。
- **许可证**:来自最近一次许可证扫描和 `license` / `licenses` 属性。取值是 SPDX 标识符或表达式(`MIT OR Apache-2.0`、`GPL-2.0-or-later WITH Classpath-exception-2.0`)时,会按 SPDX 许可证列表 3.29.0 规范化,并作为 `license.id` / `expression` 输出。其他任何名称在 CycloneDX 里保留为 `license.name`,在 SPDX 里保留为带其原文的 `LicenseRef-*`,放在 `hasExtractedLicensingInfos` 中。`NOASSERTION` 只在什么都没有时出现。
- **漏洞**(CycloneDX):最近一次已完成或部分完成的漏洞扫描的发现项,带 `id`、`source`(`NVD`、`GITHUB`、`OSV`)、`ratings`(严重程度,以及扫描器提供时的 CVSS 评分)、`cwes`、`advisories` 链接、`affects` 和一个 `analysis` 块(见下文)。SPDX 文档把公告作为 `SECURITY` 外部引用携带。
- 请求里的 `metadata` 会被拒绝:组件来自已存储的属性,不来自调用者。

### 从软件包文件读取的组件

`artifact_id` 是 `name@version`,或软件包列表中某一行的 id(`GET …/packages`);第二种形式还会把软件包的真实名称、版本和哈希给到文档。软件包文件通过列表找到(对 Maven,优先用 `.pom` 而不是它旁边的 jar;jar 回退到它内嵌的 `pom.xml`)。它从 blob 存储读取,用的是 AI 分析和许可证扫描所用的同一个有界读取器。

| 格式 | 读取位置 | 说明 |
|---|---|---|
| cargo | `Cargo.toml` 的 `[dependencies]`、`[build-dependencies]` 和 `[target.*.dependencies]`;crate 附带时读 `Cargo.lock` | lockfile 钉住版本并加入锁定的软件包;`Cargo.toml` 里只有 `=x.y.z` 钉住版本 |
| conan | `conanfile.py` 的 `requires` 中带引号的 `name/version` 引用 | 跳过 `tool_requires` 和 `test_requires`;配方从不执行 |
| conda | `info/index.json` 的 `depends` | 只有 `==x.y.z` 钉住版本 |
| deb | 控制文件的 `Pre-Depends` 和 `Depends` | 取一组备选中的第一个;版本或维护者表明时 purl 用命名空间 `ubuntu`,否则用 `debian` |
| docker | 不从 manifest 读取 | 组件来自 `dependencies` 属性;构建随镜像推送的 SBOM 改为[被接收](#容器镜像-sbom) |
| raw、terraform | 不读取 | 组件只来自 `dependencies` 属性 |
| go | `go.mod` 的 `require`(`.mod` 文件或模块 zip 里的那个) | 精确版本 |
| helm | `Chart.yaml` 和 `requirements.yaml` 的依赖,存在时读 `Chart.lock` | lockfile 钉住版本 |
| ivy | `ivy.xml` 的依赖 | |
| maven、sbt | pom 的 `<dependencies>`(`compile` 和 `runtime` 作用域) | `${property}` 引用和 `dependencyManagement` 版本会解析;解析不了的省略版本 |
| npm | `package.json`(`dependencies`、`optionalDependencies`),tarball 附带时读 `npm-shrinkwrap.json` / `package-lock.json` | lockfile 钉住精确版本,并加入已安装的传递软件包(仅开发用的条目被略去)及其许可证 |
| nuget | `.nuspec` 的依赖组 | 只有 `[x.y.z]` 钉住版本 |
| pypi | `METADATA` / `PKG-INFO` 的 `Requires-Dist` | 以 `extra` 为条件的依赖会跳过;只有 `==` 钉住版本 |
| rpm | 头部的 `Requires` | 跳过 rpmlib 特性、文件路径以及共享库或布尔能力;purl 命名空间由 `Vendor` 或发行版标签推导 |
| rubygems | gemspec 的运行时依赖 | 只有 `= x.y.z` 钉住版本 |

依赖清单只给出范围而没有版本的依赖没有 `version`,它的 purl 也不带版本;范围保存在 CycloneDX 组件的属性 `openartifact:version_range` 里。lockfile 为同一个软件包钉住多个版本时,每个版本各列出一次,不带范围。读不了的文件(损坏、不是文件名所说的那种归档)只留下属性这一处来源,并记录日志。**无法安全**读取的文件(清单或 lockfile 超过 8 MiB、解压流超过上限,或归档里同一个清单有两个候选)会让请求以 `422 unsafe_artifact` 失败。每个制品最多列出 10 000 条依赖。见[属性](../repositories/properties.md)。

## 容器镜像 SBOM

容器构建通常在镜像旁边发布一个 SBOM。它被推送到托管 docker 仓库时,OpenArtifact 会读取它,把它存为该镜像的一份 SBOM 报告,并用它的软件包做[漏洞扫描](scanning.md#容器镜像)和许可证评估。镜像由它的 manifest 摘要(`sha256:<hex>`)标识,它就是该报告和这些扫描的 `artifact_id`。

SBOM 有三种可识别的形式:

| 推送形式 | 如何找到 |
|---|---|
| cosign 的 SBOM 标签,`sha256-<hex>.sbom`(`cosign attach sbom`) | 带标签 manifest 的各层持有原始的 SPDX 或 CycloneDX 文档 |
| cosign 证明标签,`sha256-<hex>.att`(`cosign attest`) | 每一层是一个 DSSE 信封;in-toto 声明的谓词类型必须是 `https://spdx.dev/Document` 或 `https://cyclonedx.org/bom`,可带或不带版本后缀(`/v1.5`) |
| OCI referrer(设置了 `subject`) | `artifactType` 是 `application/spdx+json`、`text/spdx+json`、`application/vnd.cyclonedx+json` 或 `text/spdx`,或者是一个 Sigstore 捆绑包,其 `dev.sigstore.bundle.predicateType` 注解是上面某个谓词 |

一层可以是裸的 SPDX 2.x JSON、SPDX 3 JSON、SPDX tag-value 或 CycloneDX JSON,也可以是它们任意一种装在 Sigstore 捆绑包、DSSE 信封或 in-toto 声明里(包括 cosign 的 SPDX 谓词包装,`{"Data": ...}`)。谓词类型是别的(来源证明、漏洞扫描)的声明会被忽略。解析是有界的:文档或信封超过 32 MiB,或命名的组件超过 100 000 个时,整个被拒绝而不是部分读取,并且一个 manifest 最多读 16 层。读不了的文档绝不会让推送失败;它会记录日志。

每个被接收的文档都按写入的样子保留(不带它的信封)。一个镜像每种 SBOM 格式和规范版本各保留一份报告,所以一份 SPDX 2.3 和一份 CycloneDX 1.5 文档并排存在,而同一格式同一版本的新文档会替换旧的;扫描或门禁读取时,所有报告的软件包会被合并,不留重复。OpenArtifact 自己索引的签名和证明不会被当作 SBOM 读取。

扫描用的就是组件的 Package URL 和许可证:见[生态系统表](scanning.md#容器镜像)。没有 Package URL 的组件,以及 [Alpine 发行版未知](scanning.md#alpine-软件包)的 `apk` 软件包,会列在 SBOM 里但不被扫描。

在镜像版本的页面上,**SBOM** 和 **安全** 标签页会在该版本文件的报告和扫描旁边,列出该版本清单摘要(manifest digest)的报告和扫描,版本的安全计数也包含它们。对于多平台镜像,这是标签所指向的镜像索引(image index)的摘要;每个平台清单的报告和扫描仍留在该清单自己的摘要之下。

## VEX

VEX 文档说明制品中发现的漏洞是否真的影响它。OpenArtifact 按需从最近一次扫描和记录的决策构建它。

```sh
curl -sS -H 'Authorization: Bearer <TOKEN>' 'HOST/api/v1/repositories/REPO/vex?artifact_id=my-lib@1.2.3' -o vex.openvex.json
curl -sS -H 'Authorization: Bearer <TOKEN>' 'HOST/api/v1/repositories/REPO/vex?format=cyclonedx&spec_version=1.6' -o vex.cdx.json
oa vex get REPO --artifact-id my-lib@1.2.3 --output vex.openvex.json
```

| 端点 | |
|---|---|
| `GET …/vex` | `format` 为 `openvex`(默认,0.2.0)或 `cyclonedx`,后者可带 `spec_version` `1.4`/`1.5`/`1.6`;`artifact_id` 把它限定到一个制品,否则包含仓库里每个已扫描的制品 |
| `GET …/vex/statements` | 已记录的决策(可选 `artifact_id`) |
| `PUT …/vex/statements` | 为一个 `artifact_id` + `vuln_id` 记录或替换决策 |
| `DELETE …/vex/statements/{id}` | 删除一条决策;该漏洞回退到它推导出的状态 |

### 在 Web UI 中

打开**安全**(`/security?type=vuln`),按仓库筛选并打开一个发现项(或扫描详情),或者打开制品页面的**安全**标签页:每个发现项都有一个 **VEX 决策** 按钮(状态、`not_affected` 的理由、影响说明和处置说明),并显示它记录的状态。扫描下面的 **VEX 决策** 区块列出该仓库的声明,带一个删除操作,并可下载该仓库的 OpenVEX 或 CycloneDX VEX 文档(或从某个制品的发现项抽屉里下载该制品的那份)。

### 漏洞的状态

按顺序:

1. **已记录的决策**优先;
2. 漏洞扫描被**隔离**时是 `affected`(声明里会带一条说明这一点的处置说明);
3. 扫描的 `fixed_in` 小于或等于制品版本时是 `fixed`(见下文);
4. 否则是 `under_investigation`。

如果扫描器列出多个修复版本(`5.3.18, 5.2.20`),只有制品自己发布线上的那个才算数:`5.3.10` 并没有被 `5.2.20` 修复。

RPM 按完整的 `[epoch:]version-release` 比较。当 `name@version` 匹配多个 release 或一个都不知道时,位于同一版本某个 release 中的修复不算数。不带 release 的 pacman 版本同样如此。

`not_affected` 从不被推断。它只作为显式决策存在,并且必须带一个理由:

```sh
oa vex set REPO --artifact-id my-lib@1.2.3 --vuln CVE-2024-1234 --status not_affected \
  --justification vulnerable_code_not_in_execute_path --impact "the parser is never reached"
```

| 字段 | 取值 |
|---|---|
| `status` | `affected`、`not_affected`、`fixed`、`under_investigation` |
| `justification` | `component_not_present`、`vulnerable_code_not_present`、`vulnerable_code_not_in_execute_path`、`vulnerable_code_cannot_be_controlled_by_adversary`、`inline_mitigations_already_exist`;`not_affected` 必填,其他状态会被拒绝 |
| `impact_statement`、`action_statement` | 自由文本 |

决策按仓库存储,是[备份](../operations/backup.md)的一部分,并随仓库一起删除。同样的决策喂给 CycloneDX SBOM 的 `analysis` 块,所以 SBOM 和 VEX 从不互相矛盾。在 CycloneDX 里,理由会映射到 CycloneDX 的词汇(`code_not_present`、`code_not_reachable`、`requires_environment`、`protected_by_mitigating_control` 等)。

### 决策的来源

已记录的决策有来源。你记录的决策是 `local`。从厂商 CSAF 订阅源导入的声明是 `csaf`(见[厂商 VEX 数据源](vex-feeds.md))。从联邦对等节点接管的决策是 `peer`(见[共享 VEX 决策](../operations/federation.md#共享-vex-决策))。

| 字段 | `local` | `csaf` | `peer` |
|---|---|---|---|
| `source_kind` | `local` | `csaf` | `peer` |
| `source_name` | 空 | 订阅源名称 | 对等节点名称 |
| `source_ref` | 空 | CSAF 文档 URL | 对等节点的基址 |

`GET …/vex/statements`、**VEX 决策** 列表和发现项抽屉都会显示来源。在生成的 VEX 文档里,一条声明的状态注记会指出它来自哪个订阅源或对等节点。用 `PUT …/vex/statements` 记录决策会让它成为 `local`,并替换任何其他来源的声明。

## 已签名的 SBOM 与 VEX 证明

**设置 > 安全 > 证明**(仅管理员)显示签名密钥:它的 id、算法、是来自密钥文件还是生成的、可复制或下载的公钥及提供它的 URL,以及一条用来验证捆绑包的 `cosign` 命令。它还逐仓库开关注明:是否为每个托管 docker 仓库的镜像附加已签名的证明。证明未启用,或服务端没有 `OPENARTIFACT_SECRET_KEY` 来保护生成的密钥时,页面会说明这一点。

在 SBOM 下载或 VEX 请求上加上 `?attest=true` 或 `?attest=bundle`,就能拿到包在 [in-toto 声明](https://github.com/in-toto/attestation)(Statement v1)里、以 [DSSE](https://github.com/secure-systems-lab/dsse) 信封签名的文档。文档本身就是谓词:

| 文档 | `predicateType` | `cosign --type` |
|---|---|---|
| CycloneDX SBOM 或 VEX | `https://cyclonedx.org/bom` | `cyclonedx` |
| SPDX 2.3 JSON | `https://spdx.dev/Document` | `spdxjson` |
| SPDX 3.0 JSON-LD | `https://spdx.dev/Document/v3.0` | `https://spdx.dev/Document/v3.0` |
| OpenVEX | `https://openvex.dev/ns` | `openvex` |

SPDX tag-value 不能做证明(它不是 JSON):请求会回答 `400`。`?attest=` 取其他任何值回答 `400`;没有配置服务时回答 `501`。

| `attest` | 响应 | 内容类型 | 文件 |
|---|---|---|---|
| `true` | DSSE 信封(`payloadType` 为 `application/vnd.in-toto+json`) | `application/vnd.dsse.envelope.v1+json` | `sbom.cdx.json.intoto.json` |
| `bundle` | 一个 Sigstore 捆绑包(v0.3),装该信封和公钥提示 | `application/vnd.dev.sigstore.bundle.v0.3+json` | `sbom.cdx.json.sigstore.json` |

声明的**主体**是被描述的软件包(以它的 purl 命名,软件包列表恰好找到唯一匹配时带软件包文件的 `sha256`),对已存储的 SBOM 则还包括 SBOM 文件本身。所以证明能对照你已下载的软件包来验证,VEX 证明则对照 VEX 所谈的那些软件包。不知道软件包哈希时,一份 VEX 证明针对的是已签名文档的摘要。

### 签名密钥

- **未设置(默认):** OpenArtifact 首次使用时生成一把 P-256 密钥,并加密存入数据库。这需要 `OPENARTIFACT_SECRET_KEY`([配置](../getting-started/configuration.md))。没有它,证明端点返回 `409`,代码为 `secret_key_required`。
- **`attestation.keyPath` / `ATTESTATION_KEY_PATH`:** 改用你自己的密钥文件。它必须是不加密的 PKCS#8 或 SEC1 PEM 私钥,ECDSA(P-256、P-384 或 P-521)或 Ed25519。
- 多个副本会收敛到同一把密钥,恢复数据库也会恢复该密钥。

**公钥**在 `HOST/.well-known/openartifact/attestation-key.pem` 上无需认证即可获取。管理员还可以从 `GET /api/v1/admin/attestation` 得到它的 id 和算法。

要轮换密钥,设置新的 `keyPath`,或删除 `attestation.private_key` 系统设置以生成新的。更早的证明只能用签署它们的密钥验证,所以要保留旧的公钥。

### 用 cosign 验证 SBOM

[cosign](https://github.com/sigstore/cosign) v2.5 或更高版本能离线地用公钥验证捆绑包。OpenArtifact 不使用 Sigstore 的透明日志,所以要告诉 cosign 跳过它。

```sh
curl -sS HOST/.well-known/openartifact/attestation-key.pem -o attestation-key.pem
curl -sS -H 'Authorization: Bearer <TOKEN>' -o sbom.cdx.json.sigstore.json \
  'HOST/api/v1/repositories/REPO/sbom/<ID>/download?attest=bundle'
cosign verify-blob-attestation --bundle sbom.cdx.json.sigstore.json --key attestation-key.pem \
  --type cyclonedx --insecure-ignore-tlog my-lib-1.2.3.tgz
```

- 对 `spdx-json` SBOM 用 `--type spdxjson`。对 SPDX 3,用谓词 URI 作为类型。
- 不知道软件包哈希时,主体是已存储的 SBOM 文件。用 `curl ... -o sbom.cdx.json '.../sbom/<ID>/download'` 下载普通 SBOM,并把 `sbom.cdx.json` 而不是软件包传进去。
- `cosign` 打印 `Verified OK` 并退出 0。被改动的软件包会以 `provided artifact digests do not match digests in statement` 失败,另一把密钥则通不过签名检查。

### 用 cosign 验证 VEX

```sh
curl -sS -H 'Authorization: Bearer <TOKEN>' -o vex.openvex.json.sigstore.json \
  'HOST/api/v1/repositories/REPO/vex?artifact_id=my-lib@1.2.3&attest=bundle'
cosign verify-blob-attestation --bundle vex.openvex.json.sigstore.json --key attestation-key.pem \
  --type openvex --insecure-ignore-tlog my-lib-1.2.3.tgz
```

#### 主体未知的 VEX 捆绑包

VEX 覆盖的软件包里没有一个的哈希为 OpenArtifact 所知时,它的主体就是 VEX 文档本身的摘要。每次请求都会生成新文档,所以要用你下载的捆绑包里的谓词来验证它:

```sh
python3 - <<'EOF'
import base64, json
payload = base64.b64decode(json.load(open("vex.openvex.json.sigstore.json"))["dsseEnvelope"]["payload"])
open("vex.predicate.json", "wb").write(payload[payload.index(b'"predicate":') + len(b'"predicate":'):-1])
EOF
cosign verify-blob-attestation --bundle vex.openvex.json.sigstore.json --key attestation-key.pem \
  --type openvex --insecure-ignore-tlog vex.predicate.json
```

### 不用 cosign 验证 DSSE 信封

`?attest=true` 返回普通的 DSSE 信封,in-toto 工具和 DSSE 库都能读。载荷就是声明:

```sh
jq -r .payload sbom.cdx.json.intoto.json | base64 -d | jq '{_type, predicateType, subject}'
```

信封的 `keyid` 为空,所以要把公钥显式交给验证方。

### 附加到镜像(托管 docker 仓库)

OpenArtifact 可以为一个镜像的 SBOM 或 VEX 签名,并把它作为 OCI referrer 附加到该镜像。`cosign tree`、`cosign verify-attestation` 和 `oras discover` 会在镜像旁边找到它。

附加是幂等的:一个镜像每种谓词类型最多各有一个 SBOM 和一个 VEX referrer。再附加同样的文档不改变任何东西(`created` 为 `false`)。重新生成的文档会替换先前的 referrer,仓库 GC 会回收旧的 blob。

附加一份已存储的 SBOM(`cyclonedx`、`spdx-json` 或 `spdx3-json`),或某个镜像的 VEX。你需要管理员令牌和[签名密钥](#签名密钥)。

```sh
curl -X POST -H "Authorization: Bearer $TOKEN" HOST/api/v1/repositories/REPO/sbom/<report-id>/attach
curl -X POST -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"artifact_id":"REPO/IMAGE@TAG"}' HOST/api/v1/repositories/REPO/vex/attach
```

VEX 默认是 OpenVEX;CycloneDX 请发送 `"format": "cyclonedx"`。应答里有 `subject`、`referrer_digest`、`created` 和 `replaced`。

要自动附加,按仓库打开它(默认关闭):

```sh
curl -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"enabled":true}' HOST/api/v1/repositories/REPO/attestation-attach
```

打开之后,为镜像生成 SBOM 时会顺便附加它。一次完成漏洞扫描会附加一份 CycloneDX SBOM 和 OpenVEX 文档。失败只记录日志,绝不会让扫描或生成失败。

然后发现并验证:

```sh
oras discover HOST/REPO/IMAGE@sha256:<digest>
cosign tree HOST/REPO/IMAGE@sha256:<digest>
curl -O HOST/.well-known/openartifact/attestation-key.pem
cosign verify-attestation --key attestation-key.pem --type cyclonedx \
  --insecure-ignore-tlog HOST/REPO/IMAGE@sha256:<digest>
```

细节:

- 证明的主体是镜像 manifest 摘要。
- referrer 是一个 OCI 1.1 镜像 manifest,`artifactType` 为 `application/vnd.dev.sigstore.bundle.v0.3+json`,带一层装 Sigstore 捆绑包。
- 它计入仓库的[存储配额](../repositories/cleanup-and-quotas.md),并出现在 referrers API 里,带注解 `dev.sigstore.bundle.predicateType` 和 `dev.openartifact.attestation.kind`(`sbom` 或 `vex`)。
- 它随镜像在[仓库 GC](../formats/docker.md) 下同生共死:删除标签并回收后它就被移除。

其他格式没有 referrer。用 `?attest=bundle`,并像上面那样用 `cosign verify-blob-attestation` 验证软件包文件。

### 格式细节

- 签名针对的是 `PAE(payloadType, payload)`,即 `DSSEv1 <len(type)> <type> <len(payload)> <payload>`。
- ECDSA 对与曲线匹配的 SHA-2 哈希签名(P-256、P-384、P-521 分别用 SHA-256、SHA-384 或 SHA-512),这是 Sigstore 的要求。Ed25519 直接对编码后的字节签名。

## 使用这些文档

### Dependency-Track

OpenArtifact 可以在上传时和每次扫描后推送 BOM,并在 Dependency-Track 分析后推送 VEX 决策,全部自行完成:见 [Dependency-Track](dependency-track.md)。手动做法是:

上传 CycloneDX SBOM;依赖会以带 purl 和许可证的组件出现(已对照 Dependency-Track 4.14 验证):

```sh
oa sbom generate REPO --artifact-id my-lib@1.2.3
oa sbom download REPO <ID> bom.json
curl -sS -X POST https://dtrack/api/v1/bom -H "X-Api-Key: $DT_KEY" \
  -F projectName=my-lib -F projectVersion=1.2.3 -F autoCreate=true -F bom=@bom.json
```

Dependency-Track 不导入上传 BOM 的 `vulnerabilities` 区块,而且它只对自身分析器(内部、OSV、GitHub 公告等)已经在该项目上找到的漏洞应用 VEX(`curl -X POST .../api/v1/vex -F project=<uuid> -F vex=@vex.cdx.json`);一个都没找到时会记录 `does not have any vulnerabilities; Skipping VEX import`。在 Dependency-Track 里启用一个分析器,它的发现项才能对照 OpenArtifact 的 VEX 决策做匹配。被打包的制品本身是 BOM 的主体(`metadata.component`),而不是 `components` 的一个条目。

### Trivy 和 Grype

用 OpenVEX 文档抑制 `not_affected` 或 `fixed` 的发现项:

```sh
oa vex get REPO --artifact-id my-lib@1.2.3 --output vex.openvex.json
trivy image --vex vex.openvex.json my-image
grype my-image --vex vex.openvex.json
```

## 限制

- SBOM 按制品生成;一份 VEX 文档可以覆盖整个仓库。
- 没有声明任何许可证的 Maven pom 会取同一个仓库里存储的、或它所属组合仓库里的父 pom 的许可证(见 [Maven 父 pom](licenses.md#maven-父-pom));该 pom 的许可证扫描结果存在后(上传会记录它),SBOM 就会显示它。依赖的许可证来自 lockfile 或制品的属性。
- 组件是清单和 lockfile 声明的内容,不是解析后的安装结果:没有 lockfile 的软件包只列出直接依赖,图是平的。依赖的哈希和许可证来自 lockfile 或属性。
- SBOM 里的漏洞来自最近一次已完成或部分完成的扫描;从未被扫描的仓库只为它已有的发现项产出 `under_investigation`,没有发现项时什么也不产出。
- OpenVEX 文档和声明 id 按请求生成;时间戳是生成那一刻的时间。
- SPDX 按 2.3(JSON 和 tag-value)和 3.0.1(JSON-LD)生成;其他 SPDX 版本会被拒绝。
- 证明用一把实例级密钥签名,不会记入透明日志(`--insecure-ignore-tlog`)。
