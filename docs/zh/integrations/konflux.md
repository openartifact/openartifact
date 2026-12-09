<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: cb05d55df067dd54756985646c772583044058474102578d669b508e38116614 -->

# Konflux

> 简体中文 · [English](../../integrations/konflux.md)

[Konflux](https://konflux-ci.dev) 用 Tekton 构建、测试和发布容器镜像。OpenArtifact 可以充当 Konflux 推送的目标仓库、为封闭构建服务的软件包仓库代理,以及镜像被捆绑和晋级的地方。本页除了一个包含 [Tekton 目录](tekton.md)的发行版之外,不需要任何 OpenArtifact 代码;一切都靠配置。

## 1. 构建用的仓库

创建两个托管 docker 仓库、为每个租户命名空间创建一个用户,并为该用户创建一个部署令牌。

```sh
oa repo create konflux --format docker
oa repo create konflux-ta --format docker
```

为该租户的用户创建一个 **部署** [令牌](../security/authentication.md#api-令牌)和一个[权限目标](../security/rbac.md),把该用户限制在租户自己的镜像上:`repository_filter: ^konflux$`、`path_pattern: team-a/.*`、`actions: [read, write]`。

Konflux UI 通过 image-controller 创建仓库,而 image-controller 只会和 Quay 通信。要保留这条 UI 流程,请使用 [Konflux image controller](konflux-image-controller.md) 里描述的 Quay 兼容 API。仓库路径是 `HOST/konflux/team-a/<component>`:第一段是仓库,其余的是镜像([docker 格式](../formats/docker.md))。

在租户命名空间中创建推送密钥,并把它关联到构建用的服务账号:

```sh
kubectl create secret docker-registry oa-push -n team-a \
  --docker-server=oa.example.com --docker-username=oa --docker-password="$TOKEN"
kubectl patch serviceaccount build-pipeline-<COMPONENT> -n team-a \
  -p '{"secrets":[{"name":"oa-push"}]}'
```

把 Component 的 `spec.containerImage` 设为 `oa.example.com/konflux/team-a/<COMPONENT>`。

Trusted Artifacts 体积大、存活时间短。把 `ociStorage` 参数指向 `oa.example.com/konflux-ta/team-a`,并给 `konflux-ta` 一条带 `keep_since_days: 1` 的[清理策略](../repositories/cleanup-and-quotas.md)。

### 信任 OpenArtifact 证书

把为 OpenArtifact 证书签名的 CA 放进 `trusted-ca` ConfigMap(键 `ca-bundle.crt`)。Chains 和 `buildah-oci-ta` 会读它。在 OpenShift 上,由集群 `service-ca` 签发的证书已被预取任务信任。

[目录](tekton.md)里的 Tekton 任务接受一个 `CA_FILE`,并把它导出为 `SSL_CERT_FILE`。如果 OpenArtifact 自己必须访问私有地址上的颁发者或 Webhook 接收方,请在服务端设置 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。

### 不存储密钥的令牌

目录里的任务通过 [OIDC 令牌交换](ci.md#kubernetes-与-tekton-服务账号)用 Pod 投影的服务账号令牌认证,所以不需要密钥。Konflux 自带的构建任务读的是静态 docker 配置;请使用一个带有效期的部署令牌,并在它过期前滚动更新 Secret。

## 2. 封闭构建

Konflux 可以让 Hermeto 的依赖下载走软件包仓库代理。OpenArtifact 代理仓库对构建拉取的每个东西施加隔离、策展、最小发布时长和许可证策略。在 `konflux-info/cluster-config` ConfigMap(`KonfluxInfo` 自定义资源)里设置这些代理键:

```yaml
allow-package-registry-proxy: "true"
package-registry-proxy-npm-url: https://oa.example.com/repos/npm-proxy/
package-registry-proxy-yarn-url: https://oa.example.com/repos/npm-proxy/
package-registry-proxy-pnpm-url: https://oa.example.com/repos/npm-proxy/
package-registry-proxy-pip-url: https://oa.example.com/repos/pypi-proxy/simple/
package-registry-proxy-cargo-url: sparse+https://oa.example.com/repos/cargo-proxy/index/
package-registry-proxy-gomod-url: https://oa.example.com/repos/go-proxy
package-registry-proxy-bundler-url: https://oa.example.com/repos/gems-proxy/
```

这些 URL 不能包含凭据,因为每个已认证用户都能读该 ConfigMap。让代理仓库公开可读,并且只能从集群内部访问(用一个 Service 和一个 NetworkPolicy)。这些格式在 [npm](../formats/npm.md)、[PyPI](../formats/pypi.md)、[Cargo](../formats/cargo.md)、[Go](../formats/go.md) 和 [RubyGems](../formats/rubygems.md) 中有说明。

说明:

- Go 模块:校验和数据库不被代理,所以预取步骤需要能访问 `sum.golang.org`。
- Bundler:Hermeto 会向代理请求 `/downloads/<gem>`;OpenArtifact 把它作为 `/gems/<gem>` 的别名提供。
- Maven、RPM 和通用文件没有代理键。请配合 OpenArtifact 仓库 URL 使用 `artifacts.lock.yaml` 或 `rpms.lock.yaml`。

## 3. Conforma

[Conforma](https://conforma.dev) 校验构建。把 OpenArtifact 加进它的规则数据,让通过代理获取的依赖能通过 `maven_repos`、`rpm_repos` 和 `base_image_registries` 检查。要离线工作,请通过一个 docker 代理仓库拉取策略和可接受捆绑包数据,并使用 `oci::oa.example.com/<proxy-repo>/...` 来源。

用一条 `trusted_task_rules` 允许规则信任目录里的任务,把它钉在目录捆绑包的签名身份上(见 [Tekton 目录](tekton.md#在-conforma-中信任该目录))。

要用 Conforma 给晋级设门禁,请把该检查列进阶段的 `required_checks`,并用 `oa-report-check` 任务上报它。没有成功检查的晋级返回 422 `CHECKS_REQUIRED`,并指名缺失的检查。见[发布捆绑包](../repositories/release-bundles.md)。

## 4. 有变更时重新构建

OpenArtifact 的 [Webhook](../operations/webhooks.md) 调用一个 Tekton Triggers EventListener,由它给 Konflux Component 加注解以启动构建。

1. 创建一个 cloudevents 格式、带密钥的 Webhook。它的 URL 是 EventListener Service。目标是私有地址,所以设置 `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`。
2. 用 `github` 拦截器和共享密钥校验 `X-Hub-Signature-256`。
3. 用 CEL 过滤。每次 manifest 推送都会触发事件,包括 cosign 的 `.sig`、`.att` 和 `.sbom` 标签,所以要排除它们:

```yaml
- ref: {name: cel}
  params:
    - name: filter
      value: >-
        body.type == 'io.openartifact.artifact.uploaded' &&
        !body.data.version.matches('^sha256-[0-9a-f]{64}(\\.(sig|att|sbom|src))?$')
```

4. TriggerTemplate 用一个被允许 patch Component 的服务账号运行 `kubectl annotate components/<COMPONENT> build.appstudio.openshift.io/request=trigger-pac-build --overwrite`。投递是至少一次:用 `X-OA-Delivery` 作为触发器幂等键。

`scan.completed`、`vulnerability.found` 和 `quarantine.changed` 这类事件也可用,格式相同。

当目录捆绑包按摘要引用时,MintMaker 会让它们的摘要保持最新。

## 5. 发布

`integrations/tekton/pipelines/` 里的 `push-to-openartifact` 托管流水线具有发布服务目录中 `push-to-external-registry` 的契约。它运行 Conforma,把 Snapshot 复制进一个 OpenArtifact docker 仓库,封存一个捆绑包,把 Conforma 结果作为捆绑包检查上报,然后晋级。用 `git` resolver 从 ReleasePlanAdmission 的 `spec.pipeline.pipelineRef` 引用它,并提供额外参数 `server`、`registryHost`、`repository`、`stage`。

想要更小的流程,可以在集成测试场景里或手动运行 `oa-release`。

## 6. 为集成测试设门禁

把 `oa-gate` 用作集成测试场景。它汇总 Snapshot 中每个镜像的漏洞门禁、许可证策略、隔离状态和是否存在证明,并返回标准的 `TEST_OUTPUT`:

```yaml
taskRef:
  resolver: bundles
  params:
    - {name: bundle, value: "ghcr.io/openartifact/tekton-catalog/task-oa-gate@sha256:<DIGEST>"}
    - {name: name, value: oa-gate}
    - {name: kind, value: task}
params:
  - {name: SERVER, value: https://oa.example.com}
  - {name: REPOSITORY, value: konflux}
  - {name: SNAPSHOT, value: $(params.SNAPSHOT)}
```

在 shell 里做同样的检查:`oa gate konflux --digest sha256:<DIGEST>` 在门禁失败时退出码为 1。

## 相关

- [Tekton 目录](tekton.md)
- [CI 集成](ci.md)
- [Docker 格式](../formats/docker.md)
- [Konflux image controller](konflux-image-controller.md)
- [证明](../security/attestations.md)
