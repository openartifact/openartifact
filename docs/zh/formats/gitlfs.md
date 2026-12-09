<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: ac98f72828defcd1dfdb7c29bc8dbfef10694fe6926fed242c02cd0c857b634b -->

# Git LFS

> 简体中文 · [English](../../formats/gitlfs.md)

用托管的 Git LFS 仓库当作 Git 仓库的大文件存储。`git lfs` 把大文件发往 OpenArtifact;提交留在你的 Git 服务器上,大文件的位置是小指针文件。Git LFS 仓库仅为托管:没有代理,也没有组合。

| 项 | 值 |
|---|---|
| 仓库 URL | `HOST/repos/gitlfs/REPO`(这就是 `lfs.url`) |
| 格式 id | `gitlfs` |
| 仓库类型 | 仅托管;见[托管、代理、组合](../repositories/hosted-proxy-group.md) |
| 协议 | Git LFS 批量 API,`basic` 传输适配器 |

## 配置客户端

Web UI 的连接面板会用你自己的 URL 显示同样的命令。

```sh
git config --global credential.helper store
git credential approve <<EOF
url=HOST/repos/gitlfs/REPO
username=<USERNAME>
password=<TOKEN>

EOF

git lfs install
git config lfs.url HOST/repos/gitlfs/REPO
git lfs track "*.bin"
git add .gitattributes big.bin && git commit -m "add big.bin" && git push origin main
```

令牌放在密码里。用户名可以任意。没有凭据的客户端会收到 `401` 和一个 `LFS-Authenticate: Basic` 响应头,然后询问它的凭据助手,所以交互式的 `git push` 只会提示一次。见[认证](../security/authentication.md)。

要让每个克隆该仓库的人都用同一个服务器,请提交该 URL,而不是每次克隆时单独设置:

```sh
git config -f .lfsconfig lfs.url HOST/repos/gitlfs/REPO
git add .lfsconfig
```

`lfs.url` 不带 `.git` 后缀,也不带 `/info/lfs`:客户端会往它后面加 `/objects/batch`。

## 发布

`git push` 上传服务器还没有的对象,然后推送提交。客户端询问 `POST /objects/batch` 哪些对象缺失,并用 `PUT` 按应答给出的地址逐个上传。已经存储的对象不会再发一次,来自另一个克隆的也不会。

- 需要写令牌。只读令牌可以下载,但上传批量请求和 `PUT` 会返回 `403`。
- 服务端在接收请求体时计算它的哈希。若请求体哈希不等于对象 id,或它的长度不等于声明的尺寸,返回 `422` 且不存储任何内容。
- 每个对象的上限是 5 GiB;更大的请求体返回 `413`。
- [存储配额](../repositories/cleanup-and-quotas.md#计入配额的内容)会被强制执行;超出配额返回 `507`。
- 上传一个已存在的对象会成功,且不改变任何东西。

## 安装与使用

`git clone`、`git checkout` 和 `git lfs pull` 会下载你检出的那些文件的对象。读取私有仓库需要读令牌。

```sh
git clone GIT_URL project
cd project
git lfs pull
```

克隆一个不带 `.lfsconfig` 的仓库,需要先 `git config lfs.url HOST/repos/gitlfs/REPO`。

路径相对于 `HOST/repos/gitlfs/REPO`。`OID` 是文件的小写十六进制 SHA-256。

| 方法与路径 | 结果 |
|---|---|
| `POST /objects/batch` | Git LFS 批量 API:`download` 和 `upload` 操作 |
| `PUT /objects/OID` | 上传一个对象,`200` |
| `GET /objects/OID` | 该对象,带 `Content-Length`、`ETag`、`Last-Modified` 和 `X-Checksum-Sha256`;`Range` 和条件请求会被支持 |
| `HEAD /objects/OID` | 只返回同样的响应头 |
| `POST /verify` | 客户端在上传后运行的检查:对象按该尺寸存储时返回 `200` |

批量 API 遵循 [Git LFS 规范](https://github.com/git-lfs/git-lfs/blob/main/docs/api/batch.md):只支持 `basic` 传输适配器和 `sha256`。它发放的 `download` 和 `upload` 动作是不含令牌的纯 URL;Git LFS 客户端会把凭据发给它们,`curl -u` 也会。

对象在 Web UI 和 REST API 中列为一个以它的对象 id 命名的软件包。删除它会把对象移入[回收站](../operations/trash.md)(种类 `gitlfs_object`),之后 `GET` 返回 `404`。清理策略把每个对象看成一个条目,所以 `keep_last_n` 保留仓库最新的 N 个对象,时长上限会移除旧的对象。

## 限制与行为

- **对象大小。** 每次上传 5 GiB;见[发布](#发布)。批量请求最大 1 MiB。
- **配额。** 超出配额返回 `507`。删除对象会释放它。
- **隔离。** 被[隔离](../security/scanning.md#上传后隔离)的对象在下载时被拒绝,在批量应答中也是如此(该对象返回 `403`),`GET` 也一样。
- **预签名下载。** `GET` 像其他格式一样遵循仓库的[预签名下载](../operations/storage.md#预签名-url)设置。
- **不支持文件锁定。** 锁定端点(`/locks`、`/locks/verify`、`/locks/ID/unlock`)返回 `501`。客户端把它当作"这个服务器没有锁定":`git push` 仍然可用,客户端会自行记录该服务器的 `lfs.URL.locksverify=false`。`git lfs lock` 会失败。
- **仅 HTTP。** 不提供 SSH 传输(`git-lfs-authenticate`)。
- **不托管 Git。** OpenArtifact 只存储 LFS 对象;你的提交留在你的 Git 服务器上。

## 排错

| 现象 | 原因与修复 |
|---|---|
| `could not read Username` 或 `Git credentials ... not found` | 客户端没有凭据且无法提示,CI 中就是如此。用 `git credential approve` 添加令牌,见[配置客户端](#配置客户端)。 |
| `git push` 报 `Authorization error` | 令牌是只读的,或属于另一个项目。改用对该仓库有写权限的令牌。 |
| `git lfs pull` 返回 `404` | 该对象从未推送到这个仓库,或它在[回收站](../operations/trash.md)里。用 `git lfs push --all origin` 再推一次。 |
| 下载时某个对象返回 `403` | 该对象被[隔离](../security/scanning.md#上传后隔离)。 |
| 上传返回 `422` | 请求体不是该对象,或它的长度与声明的尺寸不符。运行 `git lfs fsck`。 |
| 上传返回 `507` | 仓库超出配额。释放空间或提高配额。 |
| `git lfs lock` 返回 `501` | 服务器没有文件锁定。 |
| 创建代理或组合仓库返回 `400` | Git LFS 只作为托管仓库存在。 |
