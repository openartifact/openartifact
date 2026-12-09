<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- English source sha256: 0d5841afa3882b3a3b75468d25314a39e662cfd07ed408faa9d9948abdf9f94f -->

# 白标品牌定制

> 简体中文 · [English](../../operations/branding.md)

实例可以改用你自己的产品名、徽标、网站图标、主色、登录消息和支持链接,而不是 OpenArtifact 的那一套。每个值都是可选的:什么都不设置时,UI 显示内置的 OpenArtifact 品牌。

品牌定制改变的是人们**看到**的东西。它不改变协议标识:`openartifact` Webhook 载荷格式、sbt realm、`X-OA-*` 请求头、`oa` 命令行客户端和已发布的文档都保持原样,因此改名后客户端和集成仍能正常工作。

## 你可以设置什么

| 设置 | 含义 | 规则 |
|---|---|---|
| `productName` | 替换页面标题、侧边栏、登录页面、已安装应用(PWA)名称和离线页面中的 “OpenArtifact” | 1 到 64 个字符,不能含控制字符或双向覆盖字符 |
| `logoLight` | 浅色背景上显示的徽标 | PNG 或 SVG,最大 512 KiB |
| `logoDark` | 深色背景上显示的徽标 | PNG 或 SVG,最大 512 KiB。只设置一个徽标时,两种主题都用它 |
| `favicon` | 浏览器标签页图标,以及已安装应用的图标 | PNG 或 SVG,最大 512 KiB |
| `primaryColor` | 主色(按钮、链接、焦点环、活动导航) | `#rrggbb` |
| `loginMessage` | 登录表单下方的文字 | 最多 2000 字节;纯文本,支持 `**粗体**`、`*斜体*`、`` `code` `` 和 `[文字](https://…)` 链接。不支持 HTML |
| `supportUrl` | 关于对话框中的 “Get help” 链接 | `http(s)://…` 或 `mailto:…`;留空则隐藏 |
| `sourceUrl` | “Source code” 链接指向的位置(见 [署名](#署名agpl-13)) | `http(s)://…`;默认 `https://github.com/openartifact/openartifact`;不能为空 |

图片:

- PNG 文件在上传时重新编码(元数据被丢弃),单边最大 2048 像素。类型必须与字节一致:改名为 `.png` 的文件会被拒绝。
- SVG 文件在上传时净化。脚本、事件处理器、`foreignObject`、内嵌或外部图片、外部引用、`@import`、DOCTYPE/实体声明和动画元素会被移除,否则整个文件被拒绝。保留下来的就是纯矢量图。提供的是净化后的文件,带 `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'` 和 `X-Content-Type-Options: nosniff`。
- 没有自定义徽标但有自定义名称时,UI 会在你的名称旁边显示内置的 OpenArtifact 标记作为文字,绝不会把 OpenArtifact 文字标识当作你自己的。
- 如果人们会把 UI 安装为应用,请选至少 192x192 像素的网站图标(建议 512x512):它是生成的 Web 清单中唯一的图标,浏览器对更小的图标会拒绝提供安装。SVG 网站图标也可以。使用 SVG 网站图标时,iOS 主屏图标会被丢弃,而不是回退到 OpenArtifact 的那个。

### 浅色和深色主题中的主色

你选的颜色只是起点。服务端为每种主题派生一个变体,使文字在页面背景、卡片以及徽章所用的浅色填充上保持可读(WCAG AA,4.5:1):浅色在浅色主题中被加深,深色在深色主题中被提亮。主色之上的文字颜色(白色或近黑色)也按同样方式选择。本身已足够清晰的颜色保持不变。

## 在哪里配置

三层,优先级从高到低:

1. **运行时,在管理 UI 中**(**设置 > 品牌定制**,`/settings/branding`)或通过 API。存储在数据库中,几秒内对每个副本生效,无需重启。每个字段都会显示它是否被覆盖,并可以重置为配置的默认值。
2. **配置**:YAML 文件中的 `branding.*` 或 `OPENARTIFACT_BRANDING_*` 环境变量,启动时读取。徽标和网站图标的值是**文件路径**。无效的值(颜色格式错误、图片无法读取或不安全)会在启动时中止服务端,并给出指明该键的消息。
3. **内置默认值**。

```yaml
branding:
  productName: Acme Artifacts
  logoLight: /etc/openartifact/brand/logo-light.svg
  logoDark: /etc/openartifact/brand/logo-dark.svg
  favicon: /etc/openartifact/brand/favicon.png
  primaryColor: "#0f766e"
  loginMessage: "Internal use only. Contact **IT** for access."
  supportUrl: https://support.example.com
  sourceUrl: https://git.example.com/acme/openartifact
```

等价的变量:`OPENARTIFACT_BRANDING_PRODUCT_NAME`、`_LOGO_LIGHT`、`_LOGO_DARK`、`_FAVICON`、`_PRIMARY_COLOR`、`_LOGIN_MESSAGE`、`_SUPPORT_URL`、`_SOURCE_URL`。所有键都列在[配置参考](../../reference/config.md#branding)中。

在 UI 中重置某个覆盖项会回退到配置的值,而不是 OpenArtifact 的。“全部重置”会移除所有运行时覆盖项。

## API

| 方法与路径 | 认证 | 用途 |
|---|---|---|
| `GET /api/v1/branding` | 无 | 生效的品牌定制:`product_name`、`primary_color` 和按主题给出的 `theme` 调色板、图片 URL、`login_message`、`support_url`、`source_url` 以及一个 `revision`。带 `ETag` 发送(应答 `304`);仅当请求不含 `Authorization` 请求头且不含 cookie 时才带 `Cache-Control: public` |
| `GET /api/v1/branding/{logo-light,logo-dark,favicon}` | 无 | 图片,未设置时返回 `404`。对外公布的 URL 中的 `v=<revision>` 让改动的图片绕过缓存 |
| `GET /api/v1/admin/branding` | 管理员 | `effective`、`defaults`(重置时回退到什么)和 `overrides`(哪些字段被覆盖) |
| `PUT /api/v1/admin/branding` | 管理员 | 部分更新文本字段:字符串设置覆盖项,`null` 移除它,缺省的字段保持不变。校验错误返回 `400 validation_failed` |
| `DELETE /api/v1/admin/branding` | 管理员 | 移除所有覆盖项,包括图片 |
| `PUT /api/v1/admin/branding/{logo-light,logo-dark,favicon}` | 管理员 | 以原始请求体上传图片,`Content-Type: image/png` 或 `image/svg+xml`。超过 512 KiB 返回 `413` |
| `DELETE /api/v1/admin/branding/{asset}` | 管理员 | 移除一个图片覆盖项 |

```bash
curl -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"product_name":"Acme Artifacts","primary_color":"#0f766e"}' \
  https://artifacts.example.com/api/v1/admin/branding

curl -X PUT -H "Authorization: Bearer $TOKEN" -H 'Content-Type: image/svg+xml' \
  --data-binary @logo.svg https://artifacts.example.com/api/v1/admin/branding/logo-light
```

公开端点在登录之前就能访问,因为登录页面需要它们。`/api/v1/admin/branding` 下的一切都需要全局管理员。

## 如何无闪烁地到达浏览器

服务端在 `index.html` 发送之前重写它:`<title>`、网站图标链接、iOS 主屏标题、主色变量,以及一小段带品牌定制的 JSON。因此页面绝不会先显示 OpenArtifact 的名称或颜色。`/manifest.webmanifest` 也按请求从同一批设置生成;它的 `short_name`(已安装应用图标下方的标签)在产品名不超过 12 个字符时就是产品名,否则是能放下的前几个完整单词,所以 “Zextras Artifact Hub” 显示为 “Zextras”。Service worker 从不缓存这两者以及任何 `/api` 响应,所以改动在下次加载页面时就能看到。离线页面在浏览器的本地存储中保留一份名称和颜色的副本,因为离线时它无法询问服务端。

## 署名(AGPL §13)

OpenArtifact 依据 GNU Affero 通用公共许可证 v3.0 授权。第 13 条规定:如果你修改本程序并让用户通过网络远程与之交互,你必须向这些用户提供他们所使用版本的**对应源代码**。更改品牌定制本身并不会免除这项义务,并且必须让实例的任何用户都能轻松看到他们用的是哪个程序、其源代码在哪里。本页不构成法律意见。

因此 UI 始终显示以下内容,品牌定制无法移除或隐藏:

- **Powered by OpenArtifact vX.Y.Z**,在关于对话框(用户菜单)和登录页面页脚中。
- 一个指向 `sourceUrl` 的 **Source code** 链接。

如果你运行的是修改过的构建,把 `sourceUrl` 指向你发布该构建确切源代码的位置(一个 fork、一个发布 tarball)。如果你运行的是未修改的发布,默认值就是正确的。`sourceUrl` 不能为空。

## 商标

品牌定制功能的存在,是为了你不必为自己的产品使用 OpenArtifact 的名称或徽标。名称和徽标何时可以使用见 [TRADEMARKS.md](../../../TRADEMARKS.md)。UI 随附的品牌资产以 CC-BY-SA-4.0 授权,它只授予版权许可,不授予任何商标权。
