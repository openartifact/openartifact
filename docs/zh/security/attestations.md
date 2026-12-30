<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 21f83ec5ebaef8a3c77672cd8e9b3bce07e069cb4972d2927a0503fe25ec47f3 -->

# 镜像证明

> 简体中文 · [English](../../security/attestations.md)

cosign 和 Tekton Chains 会把签名、SLSA 来源证明和 SBOM 推送到托管 [docker 仓库](../formats/docker.md)中镜像的旁边,OpenArtifact 索引它们,并按你为每个仓库设置的信任配置校验。用它查看镜像由谁构建,并拒绝晋级没有验证过来源证明的镜像。

推送永不被拦截:签名和证明在镜像之后到达,所以校验只给已存储的内容打标签,并对晋级设门禁。

## 信任构建的签名者

在你告诉仓库该信任哪些密钥或身份之前,它什么都不校验。用 `PUT /api/v1/repositories/{name}/attestation-trust` 发送配置(仓库管理员或全局 manage)。Web UI 里的仓库设置页编辑的是同一份文档。

信任一个静态密钥(一对 cosign 或 Chains 密钥,ECDSA、RSA 或 Ed25519):

```bash
curl -X PUT "$OA_URL/api/v1/repositories/konflux/attestation-trust" \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d "$(jq -n --rawfile key cosign.pub '{keys: [$key], require_verified_provenance: false}')"
```

信任一个无密钥身份(一份 Fulcio 证书):给出 Fulcio 根和允许签名的身份。

```json
{
  "keys": [],
  "fulcio": {
    "roots": ["-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----\n"],
    "identities": [
      {
        "issuer": "https://kubernetes.default.svc",
        "subject": "https://kubernetes.io/namespaces/tekton-chains/serviceaccounts/tekton-chains-controller"
      }
    ]
  },
  "require_verified_provenance": true
}
```

字段:

| 字段 | 含义 |
|---|---|
| `keys` | PEM 公钥(`PUBLIC KEY` 块)。最多 16 个。 |
| `fulcio.roots` | Fulcio 根的 PEM 证书。最多 16 个。需要 `identities`。 |
| `fulcio.identities` | 证书可以指名的签名者。最多 32 个。每个有一个 `issuer`,以及 `subject` 或 `subject_regexp` 中恰好一个。 |
| `require_verified_provenance` | 拒绝晋级没有验证过 SLSA 来源证明的 docker 镜像。 |

`subject_regexp` 必须匹配整个 subject,而不是它的一部分。一个身份匹配证书的电子邮件或 URI subject alternative name,以及记录在其扩展里的 OIDC 颁发者。

## 查看镜像携带的内容

列出某个镜像摘要的附件。仓库上的读权限就够:

```bash
curl -H "Authorization: Bearer $OA_TOKEN" \
  "$OA_URL/api/v1/repositories/konflux/attestations?subject=sha256:<DIGEST>"
```

每条记录包含 `kind`(`signature`、`attestation` 或 `sbom`)、`predicate_type`、`signer_identity`、`issuer`、`verified`、`verify_error` 和 `created_at`。用 `GET .../attestations/{digest}` 获取其中一条解码后的 in-toto 声明。`oa attestations` 命令打印同样的列表。

一个仓库中的两个镜像可以有相同的摘要,例如同一次构建推送的 `konflux:1.0` 和 `konflux/app:1.0`。用 `image` 选择其中一个:

| 查询 | 返回哪些镜像的附件 |
|---|---|
| 不带 `image` | 具有该摘要的所有镜像 |
| `image=app` | 镜像 `app` |
| `image=` | 默认镜像,即推送时不带镜像名的镜像(`konflux:1.0`) |

`reverify` 和声明请求以同样方式读取 `image`。声明请求还接受 `subject`,用于属于多个摘要的附件。

在 Web UI 中,镜像详情页显示这些附件,带一个已验证徽标、签名者和谓词。

## 修改信任后重新校验

修改信任配置不会动已索引的内容。为一个镜像或整个仓库重新校验:

```bash
curl -X POST -H "Authorization: Bearer $OA_TOKEN" \
  "$OA_URL/api/v1/repositories/konflux/attestations/reverify?subject=sha256:<DIGEST>"
curl -X POST -H "Authorization: Bearer $OA_TOKEN" \
  "$OA_URL/api/v1/repositories/konflux/attestations/reverify"
```

两者都回答 `{"reverified": n}`,即被重新读取的附件 manifest 数量。不带 `subject` 时,只访问已经有已索引附件的镜像。要索引一个行已消失的镜像(例如恢复之后),或一个由晋级到来的镜像,请传入 `subject` 和 `image`。

## 晋级时要求验证过的来源证明

当来源或目标仓库设置了 `require_verified_provenance` 时,晋级一个含有未验证 SLSA 来源证明的 docker 镜像的 [发布捆绑包](../repositories/release-bundles.md#晋升捆绑包)会返回 `422`,代码为 `PROVENANCE_REQUIRED`。当来源证明的谓词是 `https://slsa.dev/provenance/v0.2` 或 `https://slsa.dev/provenance/v1`,并且它已对**来源**仓库的信任配置校验通过时,它才算数。在镜像被构建的地方配置信任,在必须保持干净的仓库上设置这个标志。

## 检测并校验什么

| 推送形式 | 类型 | 校验依据 |
|---|---|---|
| 标签 `sha256-<DIGEST>.att`(cosign、Chains) | `attestation` | 每个信封层的 DSSE 签名 |
| 标签 `sha256-<DIGEST>.sig` | `signature` | 层注解里的签名,作用于该层的简单签名载荷 |
| 标签 `sha256-<DIGEST>.sbom` | `sbom` | 从不:这些 SBOM 未签名。它们被索引为未验证 |
| 以 Sigstore 捆绑包(v0.3)或 DSSE 信封为制品类型的 referrer | `attestation` | 里面的信封,用捆绑包携带的证书校验 |

当签名能对可信密钥校验通过,或能对某个可信 Fulcio 身份的叶证书校验通过(该证书的链终止于某个已配置的根)时,一个附件即为验证通过。声明还必须在它的 `subject` 中指明镜像摘要,或者被签名的载荷必须指明它,这样一份关于另一个镜像的有效证明就无法被归到这一个镜像下。大于 4 MiB 的信封被索引为未验证。

一个载荷可以带有多个签名,例如 cosign 再次签署某个镜像时。每个签名单独判定,只要其中任何一个来自可信的密钥或身份,附件即为已验证。之后出现的不可信或无效签名不会改变这一点;移除信任则会,在下一次重新校验时生效。

当 `.sig` 或 `.att` 标签已移到更新的清单时,原有签名同样适用:只要仓库仍保存着先前的清单且它不在回收站中,它就继续有效。垃圾回收会删除没有标签的清单,其中的签名也随之删除。

## 限制

- **没有透明日志。** OpenArtifact 不检查 Rekor,所以签名的日志收录情况无法证明。用 `transparency.enabled: "false"` 运行 Tekton Chains,并用 `ec validate image ... --ignore-rekor` 或 `cosign verify-attestation --insecure-ignore-tlog` 校验。
- **无密钥签名在首次见到时判定。** Fulcio 证书大约存活十分钟,而没有日志就没有签名时间。OpenArtifact 在它首次索引该信封的那一刻检查证书,并在每次校验时沿用那个时间。同一载荷的新签名有它自己的时间;例外是:记录早于保存这些时间的功能且其清单暂时无法读取时,不会存储时间,之后的校验按校验时刻判定。一份在生成很久之后才导入,或在证书过期之后才被索引的无密钥签名,显示为未验证。
- **晋级不会在目标仓库中索引。** 一个被晋级的镜像会带上它的签名和证明标签,但在你用带 `subject` 和 `image` 的 `reverify` 之前,目标仓库的索引对它不持有任何东西。来源证明在来源仓库中判定。
- **消息签名捆绑包不被校验。** 一个签名对象是 blob 而不是证明的 Sigstore 捆绑包,被列为签名,原因在 `verify_error` 中。

## Tekton Chains 与 Konflux

Konflux 默认在每个镜像旁边写入 `.sig` 和 `.att` 标签,所以不需要改动 Chains。要检查的设置:

- 像 Konflux 那样,在 Chains 配置里保留 `transparency.enabled: "false"`。校验随后不需要日志。
- 对无密钥签名,信任 Konflux 发布为 `tektonChainsIdentity` 的身份,以及它发布为 `defaultOIDCIssuer` 的颁发者,两者都在 `konflux-info` 的 `cluster-config` ConfigMap 中。把它们放进 `fulcio.identities`。把集群的 Fulcio 根加到 `fulcio.roots`。
- 对基于密钥的签名,把 Chains 签名密钥的公钥放进 `keys`。
- Chains 把它的证明存为带 SLSA 来源证明谓词 v0.2 的 `in-toto` 声明,或用 `slsa/v1` 格式存为 v1。两者都算 `require_verified_provenance`。

用同一个身份从 Konflux 一侧检查结果:

```bash
cosign verify-attestation --type slsaprovenance \
  --certificate-identity "$TEKTON_CHAINS_IDENTITY" \
  --certificate-oidc-issuer "$DEFAULT_OIDC_ISSUER" \
  --insecure-ignore-tlog <OA-HOST>/konflux/<NAMESPACE>/<COMPONENT>@sha256:<DIGEST>
```

## 排错

| 现象 | 原因 |
|---|---|
| `verify_error` 说该仓库不信任任何密钥、也不信任任何 Fulcio 身份 | 没有设置信任配置。设置它并运行 `reverify`。 |
| `the certificate identity is not trusted` | 证书的 subject 或 issuer 与 `fulcio.identities` 中任何一个都不匹配。该行的 `signer_identity` 和 `issuer` 显示证书声称的内容。 |
| `does not chain to a trusted Fulcio root` | 根不在 `fulcio.roots` 中,或者该证书在信封首次被见到时无效。 |
| `does not cover the image digest` | 声明是关于另一个镜像的,而不是它被推送时所属标签指的那个。 |
| 某个镜像没有列出任何东西 | 附件 manifest 不是该摘要的 cosign 标签或 referrer,或者它被推送到了另一个镜像名下。 |
