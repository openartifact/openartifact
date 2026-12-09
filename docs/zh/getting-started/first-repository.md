<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 5498230a9e41a2c9555cc76e97df88ec244cd3875b0c5865d564de31282367af -->

# 你的第一个仓库

> 简体中文 · [English](../../getting-started/first-repository.md)

创建一个仓库,做一个访问令牌,然后发布并安装一个软件包。这一页用 npm;其他任何格式的做法都一样,命令见各自的[格式页面](../formats/README.md)。

你需要一个运行中的服务端([安装](installation.md))、`admin` 的密码([首次登录](installation.md#首次登录))和 `npm`。示例用 `http://localhost:8080`,请替换成你的服务端 URL。

## 1. 创建托管仓库

1. 在 <http://localhost:8080> 以 `admin` 登录。如果 UI 要你修改生成的密码,先改掉。
2. 打开 **仓库**,选择 **新建仓库**。
3. 选择格式 **npm**,类型保持 **托管**,命名为 `npm-hosted`。
4. 创建它。

格式和类型之后都不能更改。托管仓库保存你发布的软件包。[代理仓库和组合仓库](../repositories/hosted-proxy-group.md)镜像一个上游仓库,或者把多个仓库合并在一起。

## 2. 创建访问令牌

包客户端用令牌登录,而不是用你的密码。

1. 打开 **设置 > 访问令牌**,选择 **创建令牌**。
2. 类型保持 **个人**,令牌命名为 `first-token`,种类选 **部署:仅限制品**。
3. 创建它并复制密钥。它只显示一次。

部署令牌可以发布和下载软件包,但不能调用管理 API,所以它是客户端和 CI 的安全选择。只有管理 OpenArtifact 自身的脚本才用 **访问:与你本人同权**。关于令牌的更多内容:[认证](../security/authentication.md#api-令牌)。

## 3. 让 npm 指向这个仓库

在一个空的项目目录里运行下面的命令,这样设置只留在本地。令牌就是你复制的那个:

```sh
npm config set registry http://localhost:8080/repos/npm-hosted/ --location=project
npm config set //localhost:8080/repos/npm-hosted/:_authToken <TOKEN> --location=project
```

不要提交生成的 `.npmrc` 文件:它里面有令牌。[客户端配置](../formats/client-setup.md)页面给出了其他所有客户端的命令。

## 4. 发布软件包

```sh
cat > package.json <<'EOF'
{ "name": "hello-oa", "version": "1.0.0", "description": "My first package" }
EOF
echo "module.exports = 'hello'" > index.js
npm publish
```

npm 会打印 `+ hello-oa@1.0.0`。打开 **仓库 > npm-hosted** 就能看到这个软件包。再次发布同一个版本会失败并返回 `409`,因为版本不可变。

## 5. 安装它

在另一个目录里用同样两条 `npm config set` 命令,然后:

```sh
npm init -y
npm install hello-oa
```

npm 会把 `hello-oa` 从你的仓库下载到 `node_modules`。

## 改用终端完成

第 1 步和第 2 步也可以通过 API 完成。创建令牌需要一个登录会话,而不是另一个令牌:

```sh
HOST=http://localhost:8080
curl -sS -c jar -X POST $HOST/api/v1/auth/login -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"<PASSWORD>"}' -o /dev/null
CSRF=$(awk '$6=="oa_csrf"{print $7}' jar)

curl -sS -b jar -X POST $HOST/api/v1/repositories -H "X-CSRF-Token: $CSRF" \
  -H 'Content-Type: application/json' \
  -d '{"name":"npm-hosted","format":"npm","repo_type":"hosted"}'

curl -sS -b jar -X POST $HOST/api/v1/auth/tokens -H "X-CSRF-Token: $CSRF" \
  -H 'Content-Type: application/json' -d '{"name":"first-token","kind":"deploy"}'
```

最后一个响应在 `token` 字段里包含令牌,只此一次。[`oa` CLI](../integrations/cli.md)用 `oa auth login` 和 `oa repo create` 做同样的事。

## 下一步

- [客户端配置](../formats/client-setup.md):每个包客户端的命令。
- [托管、代理和组合仓库](../repositories/hosted-proxy-group.md):镜像一个上游并合并仓库。
- [RBAC](../security/rbac.md)和[项目](../security/projects.md):谁能读写什么。
- [CI 集成](../integrations/ci.md):给流水线用的最小权限令牌。
- [Web UI 导览](web-ui.md)。
