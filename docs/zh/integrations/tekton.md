<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: d5a815b366d9841e9cd0f203ecd06d48bc77a59777e363da4f1b1f02729e0c25 -->

# Tekton 目录

> 简体中文 · [English](../../integrations/tekton.md)

OpenArtifact Tekton 目录为 Tekton 流水线(包括 [Konflux](konflux.md) 的流水线)提供任务:无需存储密钥即可发布到 OpenArtifact、给镜像设门禁并晋级捆绑包。它位于 `integrations/tekton/`,需要 Tekton Pipelines 0.62 或更新版本。

## 从捆绑包使用任务

每个发行版都把每个 StepAction、Task 和 Pipeline 发布为一个已签名的 Tekton 捆绑包,`ghcr.io/openartifact/tekton-catalog/<KIND>-<NAME>:<VERSION>`。按摘要引用它:

```yaml
taskRef:
  resolver: bundles
  params:
    - {name: bundle, value: "ghcr.io/openartifact/tekton-catalog/task-oa-gate@sha256:<DIGEST>"}
    - {name: name, value: oa-gate}
    - {name: kind, value: task}
```

这些任务通过 `ref: {name: ...}` 运行 StepAction,所以把两个 StepAction(`oa-exchange-token`、`oa-upload`)装在同一个命名空间,或用 `kubectl apply -f integrations/tekton/stepactions -f integrations/tekton/tasks -f integrations/tekton/pipelines` 安装整个目录。在 bundles resolver 下,如果服务器使用私有的 CA,Tekton Pod 需要 OpenArtifact 的 CA。

## 里面有什么

| 名称 | 种类 | 做什么 |
|---|---|---|
| `oa-exchange-token` | StepAction | 把投影的服务账号令牌换成短期的 OpenArtifact 令牌,并写入一个 docker `config.json` |
| `oa-upload` | StepAction | 用于 deb、ivy、maven、raw、rpm 和 sbt 仓库的 `oa upload`;上传失败时该步骤失败 |
| `oa-publish` | Task | 上传来自 Trusted Artifact 的文件,或把 Snapshot 镜像复制进一个 docker 仓库;Snapshot 中有组件缺少 `containerImage` 时失败 |
| `oa-bundle-promote` | Task | `oa bundle create`、`add --digest`、`seal` 和 `oa promote --stage`;`MODE` 把封存与晋级分开 |
| `oa-gate` | Task | 针对 Snapshot 或一组摘要的 `oa gate`;发出 `TEST_OUTPUT`、`SCAN_OUTPUT` 和 `GATE_RESULT`,Snapshot 无法读取或有组件缺少摘要时为 `ERROR` |
| `oa-sbom-fetch` | Task | 下载镜像的 SBOM 和证明;镜像无法读取时失败 |
| `oa-report-check` | Task | 用 `oa bundle check report` 在捆绑包上报告 Conforma 或测试结果 |
| `oa-release` | Pipeline | 发布、设门禁、封存、报告门禁、晋级 |
| `push-to-openartifact` | Pipeline | 具有 `push-to-external-registry` 契约的托管发布流水线 |

所有任务都使用镜像 `ghcr.io/openartifact/oa-tekton`,它包含 `oa`、`cosign`、`oras`、`skopeo` 和 `jq`。它从 `docker/Dockerfile.oa-tekton` 构建。

## 认证

每个任务声明一个投影的 `serviceAccountToken` 卷,受众为 `openartifact`,有效期为 600 秒。创建一条 [OIDC 信任策略](ci.md#kubernetes-与-tekton-服务账号),让它的 `sub` 条件匹配流水线服务账号,任务就不需要密钥。可能匹配多条策略时传入 `POLICY`。

## 在流水线中发布和晋级

```yaml
- name: seal
  taskRef: {name: oa-bundle-promote}
  params:
    - {name: SERVER, value: https://oa.example.com}
    - {name: REPOSITORY, value: konflux}
    - {name: BUNDLE_NAME, value: app}
    - {name: BUNDLE_VERSION, value: 1.4.0}
    - {name: DIGESTS, value: ["sha256:<DIGEST>"]}
    - {name: MODE, value: seal}
```

带 `required_checks` 的阶段需要在 `MODE: promote` 之前报告这些检查;顺序见 `oa-release`。

## Pipelines as Code

用 bundles resolver 从 `.tekton` 流水线使用该目录,或按原始 URL 获取一个任务:

```yaml
pipelinesascode.tekton.dev/task: "[https://raw.githubusercontent.com/openartifact/openartifact/<TAG>/integrations/tekton/tasks/oa-gate.yaml]"
```

请钉住一个标签或提交,绝不要用分支。

## 在 Conforma 中信任该目录

Conforma 只在任务位于 `trusted_tasks` 中或匹配一条允许规则时才接受它。为所有目录捆绑包写一条规则,钉在签署它们的身份上:

```yaml
trusted_task_rules:
  allow:
    - name: OpenArtifact catalog
      pattern: "oci://ghcr.io/openartifact/tekton-catalog/*"
      signing_identity:
        issuer: https://token.actions.githubusercontent.com
        subject: https://github.com/openartifact/openartifact/.github/workflows/tekton-catalog.yml@refs/tags/*
```

手工验证一个捆绑包:

```sh
cosign verify \
  --certificate-identity-regexp '^https://github.com/openartifact/openartifact/.github/workflows/tekton-catalog.yml@refs/tags/v' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com \
  ghcr.io/openartifact/tekton-catalog/task-oa-gate@sha256:<DIGEST>
```

## 背后的 `oa` 命令

| 命令 | 用途 |
|---|---|
| `oa oidc exchange` | 令牌交换;`--docker-config DIR` 写入 `config.json` |
| `oa bundle add --digest` | 把镜像清单放进捆绑包 |
| `oa bundle check report` | 在捆绑包上报告一项检查 |
| `oa gate` | 针对一个摘要或一次扫描设门禁;失败时退出码为 1 |
| `oa attestations` | 列出某个主体摘要的证明 |

## 相关

- [Konflux](konflux.md)
- [CI 集成](ci.md)
- [CLI](cli.md)
