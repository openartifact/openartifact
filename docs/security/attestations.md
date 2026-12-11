<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Image attestations

OpenArtifact indexes the signatures, SLSA provenance and SBOMs that cosign and Tekton Chains push next to an image in a hosted [docker repository](../formats/docker.md), and verifies them against a trust configuration you set per repository. Use it to see who built an image, and to refuse to promote an image that has no verified provenance.

Pushes are never blocked: the signature and the attestation arrive after the image, so verification only labels what is stored and gates promotion.

## Trust the signer of your builds

A repository verifies nothing until you tell it which keys or identities to trust. Send the configuration with `PUT /api/v1/repositories/{name}/attestation-trust` (repository admin or global manage). The repository settings page in the web UI edits the same document.

Trust a static key (a cosign or Chains key pair, ECDSA, RSA or Ed25519):

```bash
curl -X PUT "$OA_URL/api/v1/repositories/konflux/attestation-trust" \
  -H "Authorization: Bearer $OA_TOKEN" -H 'Content-Type: application/json' \
  -d "$(jq -n --rawfile key cosign.pub '{keys: [$key], require_verified_provenance: false}')"
```

Trust a keyless identity (a Fulcio certificate): give the Fulcio root and the identities allowed to sign.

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

Add `tlog` and `rekor_keys` to [check the transparency log](#check-the-transparency-log-offline).

The fields:

| Field | Meaning |
|---|---|
| `keys` | PEM public keys (`PUBLIC KEY` blocks). At most 16. |
| `fulcio.roots` | PEM certificates of the Fulcio roots. At most 16. Needs `identities`. |
| `fulcio.identities` | Signers a certificate may name. At most 32. Each has an `issuer` and exactly one of `subject` or `subject_regexp`. |
| `tlog` | `off` (default), `warn` or `require`: what to do with the Rekor entry of a signature. See [below](#check-the-transparency-log-offline). |
| `rekor_keys` | PEM public keys of the Rekor logs to believe. At most 16. Needed by `warn` and `require`. |
| `require_verified_provenance` | Refuse to promote a docker image that has no verified SLSA provenance. |

A `subject_regexp` must match the whole subject, not a part of it. An identity matches the certificate's e-mail or URI subject alternative name and the OIDC issuer recorded in its extension.

## See what an image carries

List the attachments of an image digest. The read permission on the repository is enough:

```bash
curl -H "Authorization: Bearer $OA_TOKEN" \
  "$OA_URL/api/v1/repositories/konflux/attestations?subject=sha256:<DIGEST>"
```

Each entry has `kind` (`signature`, `attestation` or `sbom`), `predicate_type`, `signer_identity`, `issuer`, `verified`, `verify_error`, `created_at` and `tlog_status`. A signature whose log entry was checked also has `tlog_log_index` and, when the entry carries a signed timestamp, `tlog_integrated_at`. Fetch the decoded in-toto statement of one with `GET .../attestations/{digest}`. The `oa attestations` command prints the same list.

In the web UI the image detail page shows the attachments with a verified badge, a log badge when the transparency log was checked, the signer and the predicate.

## Check the transparency log offline

A Sigstore bundle, and a cosign `.sig` layer signed with `--tlog-upload`, carries the Rekor entry that recorded the signature. OpenArtifact checks that entry itself, from the bytes in the bundle, and never calls Rekor, so downloads and indexing keep working when the log is unreachable. Set the policy and the Rekor public keys in the trust configuration:

```json
{
  "keys": [],
  "fulcio": {"roots": ["..."], "identities": [{"issuer": "https://token.actions.githubusercontent.com", "subject_regexp": "https://github.com/acme/.*"}]},
  "tlog": "require",
  "rekor_keys": ["-----BEGIN PUBLIC KEY-----\n...\n-----END PUBLIC KEY-----\n"]
}
```

The public Sigstore log publishes its key at `https://rekor.sigstore.dev/api/v1/log/publicKey`. A private Rekor has its own key. Entries signed by any other log are not believed.

| `tlog` | Effect |
|---|---|
| `off` | The default. Log entries are ignored. Keyless signatures are judged when first seen. |
| `warn` | The entry is checked. A signature without a valid entry still verifies, and `verify_error` says what is wrong with the entry. |
| `require` | A signature, keyed or keyless, verifies only when its entry has an inclusion proof that checks out. |

`warn` and `require` need at least one key in `rekor_keys`.

A log entry counts when:

- The log is one of `rekor_keys`.
- The signed entry timestamp, or the inclusion proof with its checkpoint, verifies under that key. The proof is checked as a Merkle audit path (RFC 9162) to the root the log signed in the checkpoint.
- The entry records this signature: a `hashedrekord` for a blob signature, a `dsse` or `intoto` entry for an attestation, with the digest and signature of the attached envelope. An entry for another signature does not count.
- The log's time is not in the future.

`tlog_status` tells which of these happened:

| Status | Meaning |
|---|---|
| `verified` | The inclusion proof and checkpoint verified. |
| `signed_timestamp` | Only the signed entry timestamp verified, as with the cosign bundle annotation of a `.sig` layer. Accepted by `warn`, refused by `require`. |
| `missing` | The signature carries no log entry. |
| `invalid` | The entries do not verify or do not record this signature. |
| empty | The policy was `off` when the attachment was verified. |

When the signed entry timestamp verifies, its integrated time replaces the time of first sight as the moment a Fulcio certificate is judged at. A keyless signature made while its ten minute certificate was valid verifies at any later time, however late it was indexed or verified again, and one logged after the certificate expired does not. An inclusion proof alone does not carry a signed time, so it leaves the first-seen rule in place.

With `tlog` set to `require` on the source repository, `require_verified_provenance` also needs the provenance to have `tlog_status` `verified`, so provenance indexed before the policy was set does not pass until it is verified again.

Changing `tlog` or `rekor_keys` does not touch what is indexed: [verify again](#verify-again-after-you-change-the-trust).

## Verify again after you change the trust

Changing the trust configuration does not touch what is indexed. Verify again, for one image or for the whole repository:

```bash
curl -X POST -H "Authorization: Bearer $OA_TOKEN" \
  "$OA_URL/api/v1/repositories/konflux/attestations/reverify?subject=sha256:<DIGEST>"
curl -X POST -H "Authorization: Bearer $OA_TOKEN" \
  "$OA_URL/api/v1/repositories/konflux/attestations/reverify"
```

Both answer `{"reverified": n}`, the number of attachment manifests read again. Without `subject` only images that already have an indexed attachment are visited. To index an image whose rows are gone, for example after a restore, or one that arrived by promotion, pass `subject` and `image`.

## Require verified provenance on promotion

With `require_verified_provenance` set on the source or the target repository, promoting a [release bundle](../repositories/release-bundles.md#promoting-a-bundle) that holds a docker image without verified SLSA provenance answers `422` with the code `PROVENANCE_REQUIRED`. Provenance counts when its predicate is `https://slsa.dev/provenance/v0.2` or `https://slsa.dev/provenance/v1` and it verified against the **source** repository's trust configuration. Configure the trust where the images are built, and set the flag on the repository that must stay clean.

## What is detected and verified

| Pushed as | Kind | Verified against |
|---|---|---|
| Tag `sha256-<DIGEST>.att` (cosign, Chains) | `attestation` | The DSSE signature of each envelope layer |
| Tag `sha256-<DIGEST>.sig` | `signature` | The signature in the layer annotation, over the layer's simple signing payload |
| Tag `sha256-<DIGEST>.sbom` | `sbom` | Never: these SBOMs are unsigned. They are indexed as unverified |
| Referrer with a Sigstore bundle (v0.3) or a DSSE envelope as artifact type | `attestation` | The envelope inside, with the certificate the bundle carries |

An attachment verifies when the signature checks against a trusted key, or against the leaf certificate of a trusted Fulcio identity whose chain ends in a configured root. The statement must also name the image digest in its `subject`, or the signed payload must name it, so a valid attestation about another image cannot be filed under this one. An envelope larger than 4 MiB is indexed as unverified.

## Limitations

- **The log is checked from the bundle only.** OpenArtifact never asks Rekor for an entry, so a signature without a log entry in its bundle cannot be proven to be logged, and nothing watches the log for entries of your identities (monitoring), or checks that the log is consistent from one checkpoint to the next. Only `hashedrekord`, `dsse` and `intoto` entries are matched to a signature; an entry of another type is reported as `invalid`.
- **Keyless signatures are judged when first seen, unless the log gives a time.** Fulcio certificates live about ten minutes. With `tlog` `off`, or when the entry has no signed timestamp, OpenArtifact checks the certificate at the moment it first indexed the envelope, and keeps that time on every verification. A keyless signature imported long after it was made, or indexed after its certificate expired, shows as not verified unless `tlog` is `warn` or `require` and the log's signed time falls inside the certificate's validity.
- **Promotion does not index in the target.** A promoted image brings its signature and attestation tags, but the target repository's index holds nothing for it until you run `reverify` with `subject` and `image`. Provenance is judged in the source repository.
- **Message-signature bundles are not verified.** A Sigstore bundle that signs a blob rather than an attestation is listed as a signature with the reason in `verify_error`.

## Tekton Chains and Konflux

Konflux writes the `.sig` and `.att` tags next to every image by default, so no Chains change is needed. Settings to check:

- Konflux runs Chains with `transparency.enabled: "false"`, so its signatures carry no log entry and `tlog` stays `off`. Signatures that carry an entry, such as Sigstore bundle referrers, can use `tlog` `warn` or `require`.
- For keyless signatures, trust the identity Konflux publishes as `tektonChainsIdentity` and the issuer it publishes as `defaultOIDCIssuer`, both in the `konflux-info` `cluster-config` ConfigMap. Put them in `fulcio.identities`. Add the Fulcio root of the cluster to `fulcio.roots`.
- For key-based signing, put the public key of the Chains signing secret in `keys`.
- Chains stores its attestations as `in-toto` statements with SLSA provenance predicate v0.2, or v1 with the `slsa/v1` format. Both count for `require_verified_provenance`.

Check the result from the Konflux side with the same identity:

```bash
cosign verify-attestation --type slsaprovenance \
  --certificate-identity "$TEKTON_CHAINS_IDENTITY" \
  --certificate-oidc-issuer "$DEFAULT_OIDC_ISSUER" \
  --insecure-ignore-tlog <OA-HOST>/konflux/<NAMESPACE>/<COMPONENT>@sha256:<DIGEST>
```

## Troubleshooting

| Symptom | Cause |
|---|---|
| `verify_error` says the repository trusts no key and no Fulcio identity | No trust configuration is set. Set it and run `reverify`. |
| `the certificate identity is not trusted` | The certificate's subject or issuer matches none of `fulcio.identities`. The row's `signer_identity` and `issuer` show what the certificate claims. |
| `does not chain to a trusted Fulcio root` | The root is not in `fulcio.roots`, or the certificate was not valid when the envelope was first seen, or at the time the log signed when `tlog` is `warn` or `require`. |
| `transparency log: the signature carries no transparency log entry` | The signature was made without uploading to Rekor, or the bundle was stripped of its entry. Under `require` the attachment is not verified. |
| `transparency log: ... does not trust` | The entry was signed by a log that is not in `rekor_keys`. |
| `transparency log: ... no inclusion proof` | Only a signed entry timestamp was found, which `require` does not accept. Sign with a cosign that writes a Sigstore bundle with an inclusion proof. |
| `does not cover the image digest` | The statement is about another image than the tag it was pushed under. |
| Nothing is listed for an image | The attachment manifest was not a cosign tag or a referrer of that digest, or it was pushed to another image name. |
