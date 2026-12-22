<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Single sign-on (OIDC, SAML and GitHub OAuth)

Sign in through an external identity provider; provisioned users get a normal session, and IdP groups can be mapped to local groups and permission targets.

Providers are database rows managed through the admin API (admin only), not config-file entries. Sessions, CSRF and tokens behave as for local login: see [authentication.md](authentication.md).

Contents: [Prerequisites](#prerequisites) · [Provider API](#provider-api) · [`oidc_config`](#oidc_config) · [`saml_config`](#saml_config) · [Logout](#logout) · [Admin UI: presets, icons and the callback URL](#admin-ui-presets-icons-and-the-callback-url) · [Map groups in the UI](#map-groups-in-the-ui) · [Vendor compatibility](#vendor-compatibility) · [Vendor setup](#vendor-setup) · [Dex](#dex) · [Provisioning rules](#provisioning-rules) · [Groups and permissions](#groups-and-permissions)

## Prerequisites

| Setting | Why |
|---|---|
| `BASE_URL` | builds the callback/ACS URLs. Defaults to `http://localhost:8080` with a stderr warning; SSO does not work behind a proxy until it is set to the public URL |
| `OPENARTIFACT_SECRET_KEY` | encrypts the stored `client_secret` and the generated SAML SP private key. Unset: they are stored **unencrypted** in the database (startup warning) |
| `AUTH_HMAC_KEY` (`auth.hmacKey`) | signs SAML RelayState, the request-ID cookie and OIDC login state. Optional: when unset a random key is generated **once** and persisted in `system_settings`, so it survives restarts and is shared by all replicas. Set it to manage the key yourself (it then wins over the stored one) |
| `OPENARTIFACT_SAML_SP_CERT`, `OPENARTIFACT_SAML_SP_KEY` | PEM service-provider certificate and key (RSA, PKCS1 or PKCS8). Optional: when unset a self-signed SP keypair is generated **once** and persisted encrypted in `system_settings`, shared by all replicas. Regenerating it (for example after wiping the database) means re-registering the SP certificate at the IdP |

No manual step is needed for multi-replica deployments.

## Provider API

| Endpoint | Purpose |
|---|---|
| `POST/GET /api/v1/admin/sso-providers` | create / list |
| `GET/PATCH/DELETE /api/v1/admin/sso-providers/{slug}` | read / update / delete |
| `POST /api/v1/admin/sso-providers/{slug}/test` | OIDC discovery / SAML IdP metadata check; returns `{ok,kind}` or `{ok:false,error,…}` |
| `GET /api/v1/auth/sso/providers` | public: `slug`, `kind`, `display_name` and `icon` of enabled providers (for the login page) |

Create body:

| Field | Notes |
|---|---|
| `slug` | `^[a-z0-9_-]{1,64}$`, used in URLs |
| `kind` | `oidc` or `saml` (GitHub and generic OAuth2 use `kind: oidc` with `oidc_config.type`) |
| `display_name` | shown on the login page |
| `icon` | optional icon key for the login button; empty (the default) picks one automatically, see [Admin UI](#admin-ui-presets-icons-and-the-callback-url) |
| `enabled` | optional, default `true`; `false` creates the provider disabled, so the login page does not list it |
| `oidc_config` / `saml_config` | see below; the one matching `kind` |
| `group_mapping` | IdP group → local group name |
| `permission_mapping` | local group name → permission target name |
| `auto_provision_users` | create unknown users on first login |
| `link_by_email` | link to an existing local user with the same IdP-verified email. Local users cannot change their own email (only an admin can), so a user cannot pre-claim another person's address to be linked to their SSO identity |

`PATCH` changes only the fields it names, for example `enabled` or `icon` (an empty `icon` returns to automatic). Admin responses also carry `resolved_icon` (the icon the login page shows) and `callback_url` (the redirect URI for OIDC, the ACS URL for SAML, built from `BASE_URL`). Mappings accept at most 256 entries, keys and values up to 512 characters. A `claim_mapping` field is stored and returned but not used by login.

### `oidc_config`

| Field | Default / meaning |
|---|---|
| `type` | `""` (standard OIDC with discovery), `github` or `oauth2` (see [GitHub](#github-oauth2-githubcom-and-enterprise-server)) |
| `issuer` (must be `https://`; `http://` only for a loopback host; validated against SSRF rules) | required for standard OIDC. The ID token `iss` must match it exactly (a trailing slash matters) |
| `client_id` | required |
| `client_auth` | how the client proves itself at the token endpoint: `client_secret` (default, also for providers created before this field existed), `private_key_jwt` or `federated`. See [Client authentication](#client-authentication). Not available for `github`. Changing it drops the credentials of the old method |
| `client_secret` | required for `client_secret`, rejected for the other methods. Never returned (`has_secret` is); an empty value in a `PATCH` keeps the stored one |
| `client_key` | `private_key_jwt` only, optional: an RSA private key in PEM format (PKCS#1 or PKCS#8), optionally followed by its certificate. Empty uses the key OpenArtifact generated for the instance. Encrypted at rest, never returned (`has_client_key` is); an empty value in a `PATCH` keeps the stored one |
| `federated_source` | `federated` only: `file` or `aws_sts`. Changing it drops the setting of the old source |
| `federated_token_file` | `federated_source: file`: absolute path of the token file |
| `federated_audience` | `federated_source: aws_sts`: audience of the token AWS issues, as the identity provider expects it |
| `scopes` | `openid email profile` (`openid` is always added). `groups` or any IdP-specific scope is **opt-in**: add it explicitly. For `github` the default is `read:user user:email read:org`; with `dex_connector_id` it is `openid email profile groups federated:id` |
| `username_claim` / `email_claim` / `name_claim` / `groups_claim` | `preferred_username` / `email` / `name` / `groups` |
| `allowed_tenants` | Entra multi-tenant only: list of tenant IDs (GUIDs) allowed to sign in. **Required** when the issuer is `https://login.microsoftonline.com/{common\|organizations\|consumers}/v2.0`. The `tid` claim must be in the list and `iss` must equal `https://login.microsoftonline.com/<tid>/v2.0`. For these providers the external ID becomes `<tid>:<sub>`; single-tenant issuers are unchanged |
| `dex_connector_id` | Dex only (`type` empty): the Dex connector this provider signs in through. See [Dex](#dex). Explicit `scopes` must then include `federated:id` |
| `hosted_domain` | Google Workspace domain (`hd`): sent as an authorization hint **and** enforced against the `hd` claim of the ID token |
| `require_email_verified` | reject logins whose `email_verified` is not `true`. Google always enforces it |
| `graph_groups`, `graph_endpoint` | Entra groups overage: when the token carries `_claim_names`/`_claim_sources` instead of `groups`, fetch the groups from Microsoft Graph with the access token. Needs a Graph scope in `scopes` (for example `GroupMember.Read.All` or `User.Read`, see Entra section) and admin consent. On failure the groups count as **absent** (memberships kept) |
| `authorization_url`, `token_url`, `userinfo_url` | `github`/`oauth2` endpoints (defaults for github.com; required for generic `oauth2`) |
| `auth_base_url`, `api_base_url` | GitHub Enterprise Server web and API base URLs |
| `allowed_orgs` | **Required** for `github`: the user must belong to at least one listed organization |

Register the redirect URI `BASE_URL/api/v1/auth/sso/oidc/{slug}/callback` with the IdP. The flow uses the authorization code with PKCE (S256), state and nonce cookies (`oa_oidc_*`), and accepts only same-site relative `redirect` targets.

| Route | |
|---|---|
| `GET /api/v1/auth/sso/oidc/{slug}/login?redirect=/path` | start login; the sign-in page passes the page the user was heading to (`?next=`) as `redirect`, so a deep link survives the round trip |
| `GET /api/v1/auth/sso/oidc/{slug}/callback` | IdP return |
| `POST /api/v1/auth/sso/oidc/{slug}/logout` | same-origin only; see [Logout](#logout) |

### Client authentication

By default OpenArtifact proves who it is at the token endpoint with the client secret. If your identity provider policy forbids long-lived secrets, set `client_auth` to one of the secretless methods. Both send a signed `client_assertion` (RFC 7523) with `client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer` and never a `client_secret`. The authorization code flow, PKCE included, is unchanged. They work for standard OIDC providers and for `oauth2` providers whose token endpoint supports client assertions; GitHub does not.

| `client_auth` | The assertion is | You register at the identity provider |
|---|---|---|
| `client_secret` | none: the client secret is sent | the client secret, in `client_secret` |
| `private_key_jwt` | signed by OpenArtifact for every token request: `iss` and `sub` are the `client_id`, `aud` is the token endpoint, with a unique `jti` and an expiry five minutes ahead, signed RS256 | the public certificate |
| `federated` | a token issued to the workload OpenArtifact runs as, read or requested for every token request | a federated credential that trusts that issuer and subject |

**`private_key_jwt`.** OpenArtifact creates a key pair once, the first time a provider needs it, and keeps it encrypted in the database (`OPENARTIFACT_SECRET_KEY`), so every replica uses the same one. Without `OPENARTIFACT_SECRET_KEY` the server refuses `private_key_jwt`, because it never stores the key unencrypted. All `private_key_jwt` providers share it; give a provider its own with `client_key`. The key is never returned. Its public half is: the admin response of the provider (and the provider form, after you save it) carries `client_certificate` (PEM), `client_key_id`, `client_cert_sha1_thumbprint`, `client_cert_sha256_thumbprint` and `client_jwks` (a JWKS with `x5c`, `x5t` and `x5t#S256`). Every assertion has the header `kid` (the SHA-256 thumbprint of the certificate), `x5t` and `x5t#S256`. Entra needs the thumbprint headers; Keycloak and Okta match on `kid`. When you supply a `client_key` without a certificate, OpenArtifact adds a self-signed one when it stores the key, so the thumbprint stays the same.

```sh
curl -H "Authorization: Bearer $OA_TOKEN" https://oa.example.com/api/v1/admin/sso-providers/entra \
  | jq -r .oidc_config.client_certificate > openartifact-client.pem
```

To rotate without failed logins, create the key and its certificate yourself, so you can register the certificate first:

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 730 -subj /CN=openartifact \
  -keyout client.key -out client.crt
```

1. Register `client.crt` at the identity provider, next to the old certificate.
2. Set `client_key` to the content of both files (`cat client.key client.crt`).
3. Sign in once, then remove the old certificate at the identity provider. A login that started before step 2 still uses the old key and can fail once; that user signs in again.

If you set `client_key` to a private key alone, OpenArtifact creates its certificate when you save, so logins fail until you register the `client_certificate` of the response. Sending the same private key again keeps that certificate.

**`federated`.** `federated_source` says where the assertion comes from:

- `file`: the token in `federated_token_file`, read again for every token request, so a rotated token is used right away. Use it for a Kubernetes projected service account token or the file named by `AZURE_FEDERATED_TOKEN_FILE`. The path must be absolute and the file must hold a token in the form of a signed JWT; anything else, also a JWT with `alg: none`, is refused and never sent. OpenArtifact checks the form only: the identity provider verifies the signature.
- `aws_sts`: a token from AWS IAM outbound identity federation (`sts:GetWebIdentityToken`) for `federated_audience`, signed RS256 and requested with the AWS credentials of the server process (instance role, IRSA, environment). Enable outbound identity federation for the AWS account, allow the role to call `sts:GetWebIdentityToken` and set the AWS region for the process (`AWS_REGION`).

Only administrators can set these fields. They decide which identity provider receives the token, so an administrator can send any JWT the server process can read to an endpoint of their choice. Mount only tokens made for this purpose, and turn off the default Kubernetes service account token (`automountServiceAccountToken: false`) when OpenArtifact does not need it. A token that cannot be read or issued makes the login fail.

### `saml_config`

| Field | Default / meaning |
|---|---|
| `idp_metadata_url` or `idp_metadata_xml` (one required; URL must be `https://` (`http://` only for a loopback host), is SSRF-checked, capped at 1 MiB, and on a private or loopback network needs `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true`; XML is validated) | |
| `idp_metadata_refresh_seconds` | `3600`, allowed `60`..`86400`. The metadata `cacheDuration`/`validUntil` is honoured too. If the URL is down a stale copy is served for up to 24 h. Static `idp_metadata_xml` **never refreshes** |
| `username_attribute` | `uid` |
| `email_attribute` | `mail` |
| `name_attribute` | `displayName` |
| `groups_attribute` | none: no groups are read unless set |
| `allow_idp_initiated` | `false`. See [IdP-initiated login](#idp-initiated-saml-login) |

SP entity ID / metadata: `BASE_URL/api/v1/auth/sso/saml/{slug}/metadata`; ACS URL (HTTP-POST binding): `BASE_URL/api/v1/auth/sso/saml/{slug}/acs`.

| Route | |
|---|---|
| `GET /api/v1/auth/sso/saml/{slug}/login` | start login (SP-initiated) |
| `POST /api/v1/auth/sso/saml/{slug}/acs` | assertion consumer (CSRF-exempt) |
| `GET /api/v1/auth/sso/saml/{slug}/metadata` | SP metadata XML |

Failure codes: `saml_signature_invalid`, `saml_audience_mismatch`, `saml_assertion_expired`, `saml_invalid` (generic). They reach the user as described in [Sign-in failures](#sign-in-failures).

**Certificate rollover.** Every signing certificate listed in the IdP metadata is accepted. With `idp_metadata_url` the new certificate is picked up at the next refresh; with static `idp_metadata_xml` include **both** the old and the new signing certificate in the XML before the IdP switches (or prefer the URL).

#### IdP-initiated SAML login

Off by default; set `allow_idp_initiated: true` to accept unsolicited assertions (no `InResponseTo`). Assertion IDs are kept in a replay cache, and `RelayState` is honoured only as a same-origin relative path, otherwise it is ignored and the user lands on `/`. Caveat: IdP-initiated SSO has no request binding, so it cannot protect against login CSRF (an attacker can make a victim's browser post an assertion issued for the attacker, signing the victim into the attacker's account). Enable it only when users must start from the IdP portal.

SAML is implemented with [crewjam/saml](https://github.com/crewjam/saml) through the fork [openartifact/saml](https://github.com/openartifact/saml) (a `replace` in `go.mod`). The fork adds one fix on top of upstream: with goxmldsig 1.6, signed responses or assertions with more than 1000 XML elements (for example a large groups attribute) were rejected. Prefer OIDC when the IdP supports both.

### Logout

`POST /api/v1/auth/logout` and `POST /api/v1/auth/sso/oidc/{slug}/logout` require a same-origin request. For an OIDC SSO session whose IdP advertises `end_session_endpoint` the response is `200 {"end_session_url": "..."}` and the web UI navigates there. The URL carries `id_token_hint` (the token stored for that session), `client_id` and `post_logout_redirect_uri` = `BASE_URL/login`, which **must be registered** at the IdP as a post-logout redirect URI. Otherwise the response is `204` and only the local session ends. A hint or redirect supplied in the request body is ignored. Google and Dex (v2.46.1) have no `end_session_endpoint`; SAML sign-out is local only (no SLO).

Sessions are rotated on every SSO login: the pre-login session is revoked and a new session and CSRF token are issued.

## Admin UI: presets, icons and the callback URL

The provider form (Settings, SSO) starts from a vendor preset. A preset fills in the type and scopes, shows only the settings that vendor needs, and writes the issuer format as a placeholder with a hint. It never saves a placeholder: the issuer and the client credentials stay empty until you type them. Presets are a convenience of the form; the stored provider is the plain [provider body](#provider-api), and editing an existing provider opens it as generic OIDC (or GitHub, OAuth2 or Dex when it has those settings).

| Preset | Fills in | Issuer shown as |
|---|---|---|
| Google | standard scopes; `hosted_domain` field | `https://accounts.google.com` (fixed, prefilled) |
| Microsoft Entra | `allowed_tenants` and group-overage fields | `https://login.microsoftonline.com/<tenant-id>/v2.0` |
| Okta | `groups` scope | `https://<org>.okta.com` |
| Keycloak | standard scopes | `https://<host>/realms/<realm>` |
| Auth0 | standard scopes | `https://<tenant>.auth0.com/` |
| Authentik | `groups` scope | `https://<host>/application/o/<slug>/` |
| GitHub | `type: github`, organisations, Enterprise Server URLs | not used |
| Generic OIDC / generic OAuth2 | the plain fields | your issuer / the three endpoint URLs |
| Dex | connector id, `federated:id` scope | your Dex issuer |

For Dex, pick the connector type (LDAP, GitHub, GitLab, Google, Microsoft, OpenID Connect, password database or other). The form proposes the connector type as the connector id and the matching icon, and shows a Dex configuration snippet (see [Dex](#dex)).

### Icons

The login page shows an icon on each provider's button. Leave `icon` empty and OpenArtifact picks one, in this order:

1. The GitHub type shows the GitHub icon.
2. A Dex connector id containing `github`, `gitlab`, `google`, `ldap`, `bitbucket`, `gitea`, `openshift`, `keystone` (OpenStack), `atlassian` or `crowd` (Atlassian) shows that vendor.
3. The issuer, or for SAML the metadata URL: `accounts.google.com` (Google), `okta.com` and `oktapreview.com` hosts (Okta), `auth0.com` hosts (Auth0), `gitlab.com`, `github.com`, a path containing `/realms/` (Keycloak) or `/application/o/` (authentik).
4. Otherwise the OpenID icon for OIDC and the SAML icon for SAML.

Set `icon` to override that. The keys are `google`, `github`, `gitlab`, `okta`, `auth0`, `keycloak`, `authentik`, `gitea`, `bitbucket`, `atlassian`, `openshift`, `openstack`, `openid`, `ldap`, `saml` and `key`; any other value is rejected with `validation_failed`.

The icons come from the open-source Simple Icons set, which has no glyph for Microsoft Entra ID, Ping, OneLogin, JumpCloud, Duo or Dex. Those providers show the generic OpenID or SAML icon, or the `key` icon if you pick it. OpenArtifact does not ship its own versions of vendor logos. The same applies to a self-hosted GitLab, Gitea or Keycloak behind a custom domain: the icon is guessed from the host, so set `icon` explicitly when it is not recognised.

### Callback URL

Every provider needs one URL registered at the identity provider: the redirect URI for OIDC, the ACS URL for SAML. The edit form and the provider card show it with a copy button; the API returns it as `callback_url`. It is built from `BASE_URL`, so it is only right once `BASE_URL` is set to the public address (see [Prerequisites](#prerequisites)). Before the first save the form shows the address you are browsing from, which may differ.

### Map groups in the UI

A new provider maps nothing, so signing in gives no groups and no permissions. People without an account can sign in only if **Auto-provision users** is on. Give access under **Groups and permissions** in the provider form:

1. Under **Group mapping**, enter a group of the identity provider and the local group its members join. Entra needs the object ID (GUID) of the group, GitHub `org` or `org/team-slug`. For SAML, also set the **Groups attribute**; without it no groups are read.
2. Under **Permission mapping**, choose the permission target the local group gets.
3. Save, then sign in again: mappings apply at sign-in.

The provider card lists each mapping as IdP group → local group → permission target, and warns when users are created without any group mapping. The **SSO source** column on the Groups page shows which provider and IdP group feed a local group.

**When a user gets no groups,** open the user (Settings, Users, Edit). **Last SSO sign-in** lists the groups the identity provider sent and what each was mapped to. A group marked **Not mapped** has no entry in the group mapping, often because the provider sends another format, such as `CORP\devs` instead of the object ID. The API returns the same list at `GET /api/v1/users/{id}/sso-login` (admin only, at most 256 groups, mapped ones first).

## Vendor compatibility

Status from vendor documentation; "unverified" means not confirmed in vendor docs or by a live test.

| Vendor | Login | Groups | Logout (RP-initiated) | Cert rollover | IdP-initiated |
|---|---|---|---|---|---|
| Entra ID OIDC | yes | GUIDs; overage via `graph_groups` | yes (`end_session_endpoint`) | JWKS (automatic) | n/a (OIDC) |
| Entra ID SAML | yes | GUIDs; overage (150) not resolvable, groups treated as absent | local only | metadata URL | opt-in |
| Okta OIDC / SAML | yes | needs groups claim / attribute statement | yes (OIDC) | JWKS / metadata URL | SAML opt-in |
| Google Workspace OIDC | yes (`hosted_domain`) | none | no (`end_session_endpoint` absent) | JWKS | n/a |
| Keycloak OIDC / SAML | yes | Group Membership mapper | yes (OIDC) | JWKS / metadata URL | SAML opt-in |
| Auth0 OIDC | yes | namespaced custom claim | yes (if `end_session_endpoint` advertised; unverified) | JWKS | n/a |
| Ping (PingOne / PingFederate) | yes | claim / attribute contract (unverified details) | PingOne yes | JWKS / metadata URL | SAML opt-in |
| AD FS OIDC / SAML | yes | claim rules | unverified | JWKS / metadata URL | SAML opt-in |
| JumpCloud OIDC / SAML | yes | group attribute | unverified | unverified | SAML opt-in (portal launch) |
| OneLogin OIDC / SAML | yes | unverified | unverified | unverified | SAML opt-in |
| Authentik OIDC / SAML | yes | `groups` claim (needs `groups` scope) | yes | JWKS / metadata URL | SAML opt-in |
| Zitadel OIDC | yes | roles claim is an object, not a list: needs an Action (unverified) | yes | JWKS | n/a |
| Dex OIDC (LDAP connector) | yes (live test) | `groups` claim (needs `groups` scope) | local only (no `end_session_endpoint`, live test) | JWKS | n/a |
| GitHub (OAuth2) | yes (`allowed_orgs`) | orgs and teams | local only | n/a | n/a |

## Vendor setup

Every OIDC provider uses redirect URI `BASE_URL/api/v1/auth/sso/oidc/{slug}/callback`; every SAML provider uses ACS `BASE_URL/api/v1/auth/sso/saml/{slug}/acs` and entity ID `BASE_URL/api/v1/auth/sso/saml/{slug}/metadata`. Also register `BASE_URL/login` as post-logout redirect where the IdP supports it. Configs below are the `POST /api/v1/admin/sso-providers` body (secrets and group names are placeholders).

### Microsoft Entra ID

Sources: [OIDC protocol](https://learn.microsoft.com/en-us/entra/identity-platform/v2-protocols-oidc), [ID token claims, groups overage](https://learn.microsoft.com/en-us/entra/identity-platform/id-token-claims-reference). Verified from these pages: the `common`/`organizations`/`consumers` authorities, the 150 (SAML) / 200 (JWT) overage limits, the `tid` claim, `hasgroups`/`_claim_names` behaviour.

Single-tenant OIDC:

```json
{ "slug": "entra", "kind": "oidc", "display_name": "Microsoft",
  "oidc_config": { "issuer": "https://login.microsoftonline.com/<tenant-id>/v2.0",
    "client_id": "<app-id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] },
  "auto_provision_users": true }
```

- App registration, Web platform, redirect URI as above. The issuer is the v2.0 endpoint of **your** tenant GUID.
- `email` is not always present for work accounts (it depends on the mailbox); `preferred_username` is the UPN. Consider `"email_claim": "email"` plus the optional claim `email`. Entra does not emit `email_verified`; email linking therefore does not apply unless your tenant is trusted and `require_email_verified` is left off (then `link_by_email` does not link, see [Provisioning rules](#provisioning-rules)).
- Groups: Token configuration, Add groups claim (Security groups or Groups assigned to the application). The claim holds group **object IDs (GUIDs)**, not names, so `group_mapping` keys must be GUIDs. Cloud-only group names need "Cloud-only group display names" under the application-assigned option.
- Overage: above 200 groups (JWT) the token has `_claim_names`/`_claim_sources` instead of `groups`. Set `"graph_groups": true`, add a Graph scope (for example `https://graph.microsoft.com/User.Read` plus a group-read permission) to `scopes` and grant admin consent; the default `graph_endpoint` is Microsoft Graph. Without it (or if the call fails) groups are absent and memberships are kept. Simplest fix: assign groups to the application and emit only assigned groups.
- Logout: `end_session_endpoint` is advertised; register `BASE_URL/login` as a front-channel/post-logout URL.

Without a client secret (a tenant policy can forbid secrets on app registrations). Leave `client_secret` out and use one of the two credentials below; sources: [certificate credentials](https://learn.microsoft.com/en-us/entra/identity-platform/certificate-credentials) and [workload identity federation](https://learn.microsoft.com/en-us/entra/workload-id/workload-identity-federation) (unverified).

- Certificate: set `"client_auth": "private_key_jwt"`, save the provider and download `client_certificate` (see [Client authentication](#client-authentication)). In the app registration open Certificates & secrets, Certificates, Upload certificate, and upload the PEM. Entra shows the thumbprint, which equals `client_cert_sha1_thumbprint`.
- Federated credential: in the app registration open Certificates & secrets, Federated credentials, Add credential. For a Kubernetes pod pick the scenario "Kubernetes accessing Azure resources" (cluster issuer URL, namespace, service account name) and mount a projected service account token with audience `api://AzureADTokenExchange` (or let the Azure workload identity webhook do it). Then set `"client_auth": "federated", "federated_source": "file", "federated_token_file": "/var/run/secrets/azure/tokens/azure-identity-token"` (the value of `AZURE_FEDERATED_TOKEN_FILE`). For a workload on AWS pick "Other issuer", enter the issuer URL and subject of your AWS account's outbound identity federation, and set `"federated_source": "aws_sts", "federated_audience": "api://AzureADTokenExchange"`.

```json
{ "slug": "entra", "kind": "oidc", "display_name": "Microsoft",
  "oidc_config": { "issuer": "https://login.microsoftonline.com/<tenant-id>/v2.0",
    "client_id": "<app-id>", "client_auth": "federated",
    "federated_source": "file", "federated_token_file": "/var/run/secrets/azure/tokens/azure-identity-token" } }
```

Multi-tenant OIDC (issuer `common`, `organizations` or `consumers`):

```json
{ "slug": "entra-mt", "kind": "oidc", "display_name": "Microsoft",
  "oidc_config": { "issuer": "https://login.microsoftonline.com/organizations/v2.0",
    "client_id": "<app-id>", "client_secret": "<secret>",
    "allowed_tenants": ["<tenant-guid-1>", "<tenant-guid-2>"] } }
```

`allowed_tenants` is mandatory; without it the provider is rejected. The app registration must be "Accounts in any organizational directory" (the `common` authority adds personal accounts). The external ID is `<tid>:<sub>` because `sub` is only unique per application and not across tenants. Changing a provider from single- to multi-tenant therefore creates new identities.

SAML:

```json
{ "slug": "entra-saml", "kind": "saml", "display_name": "Microsoft",
  "saml_config": { "idp_metadata_url": "https://login.microsoftonline.com/<tenant-id>/federationmetadata/2007-06/federationmetadata.xml?appid=<app-id>",
    "username_attribute": "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/name",
    "email_attribute": "http://schemas.xmlsoap.org/ws/2005/05/identity/claims/emailaddress",
    "name_attribute": "http://schemas.microsoft.com/identity/claims/displayname",
    "groups_attribute": "http://schemas.microsoft.com/ws/2008/06/identity/claims/groups" } }
```

- Enterprise application, SAML SSO: Identifier (Entity ID) and Reply URL as above. Attribute claim URIs are Entra's defaults (the metadata URL pattern and URIs are from memory of the portal defaults; check them in your tenant: unverified).
- SAML groups also hold GUIDs and overage starts at 150 groups; there is no Graph fallback for SAML, so an overage assertion has no groups attribute and memberships are kept. Assign groups to the application to stay below the limit.
- Entra does not send `email_verified`. Leave it that way unless you need `link_by_email`.
- **Warning:** a constant claim `email_verified` = `true` makes every email count as verified. With `link_by_email` on, anyone who can set the mail attribute of an Entra account to another person's address then signs in as that person's local account.
- Add the constant claim only when users cannot edit their own mail attribute, and the tenant is single-tenant and trusted. Otherwise keep `link_by_email` off.
- Signing certificate rollover: use the metadata URL (an app-specific `?appid=` URL).

### Okta

Sources (not fetched in this session, from product knowledge: unverified): Okta Developer docs "Create an OIDC web app", "Customize tokens returned from Okta with a Groups claim".

OIDC:

```json
{ "slug": "okta", "kind": "oidc", "display_name": "Okta",
  "oidc_config": { "issuer": "https://<org>.okta.com/oauth2/default",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile", "groups"] },
  "group_mapping": { "Engineering": "developers" } }
```

- Issuer: the **authorization server** URL (`https://<org>.okta.com` for the org server, `.../oauth2/default` for the custom `default` server); it must equal the `iss` in tokens. The org server does not allow custom claims; use a custom server for groups.
- Groups: on the authorization server add a `groups` scope and a claim "groups" in ID token, "Matches regex" filter (for example `.*`), so the claim is present. Without that claim OpenArtifact sees no groups (memberships kept).
- Sign-in redirect URI as above; sign-out redirect URI `BASE_URL/login`. `end_session_endpoint` is advertised.
- Without a client secret: in the app's General settings set Client authentication to "Public key / Private key", add a key and paste the JWKS of the provider (`client_jwks`, or the single key in it), and use `"client_auth": "private_key_jwt"`. Okta finds the key by `kid`. Okta has no federated credentials for this: use `private_key_jwt`.

SAML: create a SAML 2.0 app with Single sign-on URL = ACS, Audience URI = entity ID, Name ID format `EmailAddress`; attribute statements `uid`/`mail`/`displayName` (the defaults) and a group attribute statement (name `groups`, filter e.g. `Matches regex .*`) with `"groups_attribute": "groups"`. Use the "Identity Provider metadata" URL. Add an attribute `email_verified` = `"true"` for `link_by_email`. IdP-initiated works from the Okta dashboard with `allow_idp_initiated: true`.

### Google Workspace

Source: [Google OpenID Connect](https://developers.google.com/identity/openid-connect/openid-connect) (verified: discovery document, `hd` parameter).

```json
{ "slug": "google", "kind": "oidc", "display_name": "Google",
  "oidc_config": { "issuer": "https://accounts.google.com",
    "client_id": "<id>.apps.googleusercontent.com", "client_secret": "<secret>",
    "hosted_domain": "example.com" },
  "auto_provision_users": true }
```

- Google Cloud console: OAuth client of type Web application, redirect URI as above. Set the consent screen to **Internal** to restrict to your Workspace.
- `hosted_domain` is sent as the `hd` hint and **checked in the ID token**, because the parameter alone is only a UI hint. `email_verified` is always enforced.
- Google has **no groups claim**: `group_mapping` has no effect, memberships stay as set manually (claim absent, kept). Use Dex or Cloud Identity groups through another IdP if groups are required.
- No `end_session_endpoint`: logout is local only.

### Keycloak

Sources: Keycloak Server Administration Guide (unverified).

OIDC (`issuer` is the realm URL: `https://kc.example.com/realms/<realm>`; older Quarkus-less distributions use `/auth/realms/<realm>`):

```json
{ "slug": "keycloak", "kind": "oidc", "display_name": "Keycloak",
  "oidc_config": { "issuer": "https://kc.example.com/realms/<realm>",
    "client_id": "openartifact", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] },
  "group_mapping": { "developers": "developers" } }
```

- Client: Client authentication on, Standard flow, valid redirect URI as above, valid post-logout redirect URI `BASE_URL/login`.
- Groups: add a **Group Membership** mapper to the client's dedicated scope (token claim name `groups`, add to ID token) and turn **Full group path off**; with it on, values look like `/parent/child` and `group_mapping` keys must match those.
- Keycloak sends `email_verified` per user; mark emails verified for `link_by_email`.
- Without a client secret: in the client's Credentials tab set Client Authenticator to "Signed Jwt", then in the Keys tab import the certificate of the provider (`client_certificate`) or use the JWKS (`client_jwks`), and use `"client_auth": "private_key_jwt"`. Keycloak accepts the token endpoint as audience and matches the key by `kid`. Newer Keycloak versions can also trust a federated identity provider as client authenticator (a preview feature in some releases: check yours); with it, `"client_auth": "federated"` sends the workload token.
- SAML: client of type SAML, Client ID = entity ID, valid redirect URIs / ACS as above, "Sign assertions" on, Name ID format `email` or `username`; add mappers "User Property" (`email`, `username`) and "Group list" (attribute `groups`, Full group path off) and set `groups_attribute: "groups"`. Metadata: `https://kc.example.com/realms/<realm>/protocol/saml/descriptor`. IdP-initiated: set "IDP-Initiated SSO URL name" in the client and `allow_idp_initiated: true`.

### Auth0

Sources: Auth0 docs (unverified).

```json
{ "slug": "auth0", "kind": "oidc", "display_name": "Auth0",
  "oidc_config": { "issuer": "https://<tenant>.<region>.auth0.com/",
    "client_id": "<id>", "client_secret": "<secret>",
    "groups_claim": "https://example.com/groups" },
  "group_mapping": { "admin": "admins" } }
```

- The issuer **must include the trailing slash**: Auth0's tokens carry `iss` = `https://<tenant>.auth0.com/` and the match is exact.
- Application type Regular Web Application; Allowed Callback URLs as above, Allowed Logout URLs `BASE_URL/login`.
- Groups: Auth0 has no built-in groups claim. Add a Post-Login **Action** that sets `api.idToken.setCustomClaim("https://example.com/groups", event.authorization.roles)`; custom claims must be namespaced with a URL and set `groups_claim` to it.
- Auth0 supports RP-initiated logout (`/oidc/logout`); whether it is advertised in discovery for your tenant is unverified, otherwise logout is local.

### Ping Identity (PingOne, PingFederate)

Sources: [PingOne discovery](https://developer.pingidentity.com/pingone-api/auth/openid-connect-oauth-2/authorization/discovery-openid-configuration.html) (verified: issuer `https://auth.pingone.com/<environment-id>/as`, `end_session_endpoint` `.../as/signoff`), [PingOne SAML attribute mapping example](https://workos.com/docs/integrations/pingone-saml) (third party; verified `email`, `firstName`, `lastName`, `id` mapping example). PingOne group claims/attributes: see [Including external groups](https://docs.pingidentity.com/pingone/applications/p1_include_external_groups_in_applications.html) (not fetched: unverified).

```json
{ "slug": "ping", "kind": "oidc", "display_name": "PingOne",
  "oidc_config": { "issuer": "https://auth.pingone.com/<environment-id>/as",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] } }
```

- OIDC web app, redirect URI as above, sign-off URL `BASE_URL/login`. Regions use other domains (`auth.pingone.eu`, `.asia`, `.ca`; unverified); copy the issuer from the app's discovery document.
- Groups: add the group membership attribute to the application's attribute mapping and the `groups` scope (names vs ids: unverified). PingFederate: issuer is `https://<host>:9031` by default (unverified) and claims come from the OIDC policy contract.
- SAML: PingOne SAML app with ACS and entity ID as above; map `email`, `username`/`uid`, and a group attribute, then set the attribute names in `saml_config`. Use the IdP metadata URL from the application.

### AD FS

Sources: Microsoft AD FS docs (unverified).

```json
{ "slug": "adfs", "kind": "oidc", "display_name": "Corporate",
  "oidc_config": { "issuer": "https://adfs.example.com/adfs",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"],
    "username_claim": "upn", "email_claim": "email", "groups_claim": "group" } }
```

- Application Group, "Server application" (confidential client); redirect URI as above. Discovery: `https://adfs.example.com/adfs/.well-known/openid-configuration`.
- Add the claims through the application's transform rules: "Send LDAP Attributes as Claims" (E-Mail-Addresses → `email`, User-Principal-Name → `upn`) and "Send Group Membership as a Claim" (group claim `group`). Default AD FS group claims contain sAMAccountName or the group SID depending on the rule. AD FS does not emit `email_verified` unless a rule adds it.
- SAML: Relying Party Trust from `BASE_URL/api/v1/auth/sso/saml/{slug}/metadata`; claim rules "Send LDAP Attributes as Claims" and "Transform an Incoming Claim" for Name ID (E-Mail → Name ID, format email). Metadata URL: `https://adfs.example.com/FederationMetadata/2007-06/FederationMetadata.xml`. Claim URIs are the long `http://schemas.xmlsoap.org/ws/2005/05/identity/claims/...` URIs unless the rule sets another name. IdP-initiated: `https://adfs.example.com/adfs/ls/idpinitiatedsignon` (unverified).

### JumpCloud

Sources: [JumpCloud OIDC SSO](https://jumpcloud.com/support/sso-with-oidc), [SAML SSO overview](https://jumpcloud.com/support/get-started-applications-saml-sso) (verified: issuer endpoints, redirect URI field, "include group attribute", IdP-initiated from the user portal, metadata export/URL).

```json
{ "slug": "jumpcloud", "kind": "oidc", "display_name": "JumpCloud",
  "oidc_config": { "issuer": "https://oauth.id.jumpcloud.com/",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"],
    "groups_claim": "groups" } }
```

- Issuer: US `https://oauth.id.jumpcloud.com/`, EU `https://oauth.id.eu.jumpcloud.com/`, IN `https://oauth.id.in.jumpcloud.com/` (note the trailing slash as published).
- SSO application, Custom OIDC App, Authorization Code grant, redirect URI as above, client authentication type Client Secret POST or Basic. Under attribute mapping select the Email and Profile scopes and tick **include group attribute** with the claim name (use `groups` or set `groups_claim`). Only groups bound to the application are sent.
- SAML: Custom SAML App; IdP URL / SP entity ID and ACS as above; export metadata or copy the metadata URL; map `email`, `username`, and group attributes (JumpCloud requires adding "include group attribute" with a name). Attribute details beyond that are unverified.
- Logout and certificate rollover: unverified.

### OneLogin

Sources: [OneLogin OIDC authorization code flow](https://developers.onelogin.com/openid-connect/api/authorization-code) (verified: `https://<subdomain>.onelogin.com/oidc/2/auth`). Everything else unverified.

```json
{ "slug": "onelogin", "kind": "oidc", "display_name": "OneLogin",
  "oidc_config": { "issuer": "https://<subdomain>.onelogin.com/oidc/2",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile"] } }
```

- OpenId Connect (OIDC) app connector, redirect URI as above, token endpoint authentication method "POST" or "Basic" matching the app. Groups: the `groups` scope returns group names (unverified; check the app's Parameters tab).
- SAML: "SAML Custom Connector (Advanced)" with Audience (EntityID) and ACS as above, SAML nameID format email, parameters `email`, `name`, and `groups` (value "User Roles"/"MemberOf", unverified).

### Authentik

Sources: [authentik OAuth2/OIDC provider](https://goauthentik.io/docs/providers/oauth2/) (verified: per-application issuer and endpoint paths `/application/o/<slug>/`, `end-session`, `read:org` GitHub mention, `email_verified` change in 2025.10).

```json
{ "slug": "authentik", "kind": "oidc", "display_name": "authentik",
  "oidc_config": { "issuer": "https://auth.example.com/application/o/<app-slug>/",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile", "groups"] } }
```

- The issuer depends on the provider's "Issuer mode" (per-provider URL by default; trailing slash included). Copy it from the discovery document `.../application/o/<app-slug>/.well-known/openid-configuration`.
- Redirect URI as above (strict). Authentik has a `groups` scope mapping; confirm it is attached to the provider.
- Before authentik 2025.10 the `email` scope always returned `email_verified: true`; later it reflects the user.
- SAML: SAML provider with ACS URL and Audience = entity ID, Issuer, Service Provider Binding Post, signing certificate set, NameID property mapping Email. Metadata is downloadable from the provider (unverified path). Group attribute: add a property mapping (unverified).

### Zitadel

Source: [Zitadel claims](https://zitadel.com/docs/apis/openidoauth/claims) (verified: `urn:zitadel:iam:org:project:roles` is an **object** keyed by role name, `{"role": {"orgId": "domain"}}`).

```json
{ "slug": "zitadel", "kind": "oidc", "display_name": "Zitadel",
  "oidc_config": { "issuer": "https://<instance>.zitadel.cloud",
    "client_id": "<id>", "client_secret": "<secret>",
    "scopes": ["openid", "email", "profile", "urn:zitadel:iam:org:project:roles"],
    "groups_claim": "urn:zitadel:iam:org:project:roles" } }
```

- Application type Web, Code flow with PKCE-capable client (Basic or Post auth), redirect URI as above, post-logout URI `BASE_URL/login`. Issuer is the instance domain (no path).
- **Caveat:** the roles claim is a JSON object (role name as key), not an array of strings. Whether OpenArtifact flattens an object-valued groups claim is not part of the documented contract: unverified. If it does not, add a Zitadel Action that emits a plain `groups` string array.
- Zitadel emits `email_verified`.

### GitHub (OAuth2, github.com and Enterprise Server)

Source: [GitHub OAuth scopes](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/scopes-for-oauth-apps) (verified: `read:org`).

```json
{ "slug": "github", "kind": "oidc", "display_name": "GitHub",
  "oidc_config": { "type": "github", "client_id": "<id>", "client_secret": "<secret>",
    "allowed_orgs": ["my-org"] },
  "group_mapping": { "my-org/platform": "platform", "my-org": "developers" },
  "auto_provision_users": true }
```

- GitHub is not OIDC. Register an OAuth App (callback URL as above). Default scopes `read:user user:email read:org`. The user must belong to one of `allowed_orgs` (required). Groups become `org` and `org/team-slug`. Only the **primary and verified** email is used. The external ID is the numeric GitHub user id. Organizations with OAuth app access restrictions must approve the app, or the membership is not visible.
- GitHub Enterprise Server: set `auth_base_url` (for example `https://ghe.example.com`) and `api_base_url` (`https://ghe.example.com/api/v3`).
- Generic OAuth2 (`type: "oauth2"`): set `authorization_url`, `token_url`, `userinfo_url`; the subject is `sub` from the userinfo response, else `id`. No ID token, so no RP-initiated logout.
- Logout: local only.

## Dex

[Dex](https://dexidp.io) is an OpenID Connect server that signs users in through other systems (connectors) and issues them one ID token. Add it to OpenArtifact as an OIDC provider, and set `dex_connector_id` to tie the provider to one connector.

### When to use Dex

- **Use Dex** when the users live in LDAP or Active Directory (OpenArtifact has no built-in LDAP), or when one OIDC front end should cover several sources.
- **Use the native provider** when the source already speaks OIDC or SAML: see [Vendor setup](#vendor-setup). It is one component fewer to run, and it gets logout and group handling from the vendor's own endpoints.
- **Do not use Dex's SAML connector.** Dex documents it as [unmaintained and likely vulnerable to authentication bypass](https://dexidp.io/docs/connectors/saml/). Add the SAML IdP to OpenArtifact directly.

### One client, one provider per connector

Register one Dex client for OpenArtifact. Create one OpenArtifact provider per connector, each with its own slug, and give each the `dex_connector_id` of its connector (the `id` in Dex's config):

```json
{
  "slug": "dex-ldap",
  "kind": "oidc",
  "display_name": "Corporate directory",
  "oidc_config": {
    "issuer": "https://dex.example.com",
    "client_id": "openartifact",
    "client_secret": "<same as OPENARTIFACT_DEX_CLIENT_SECRET>",
    "dex_connector_id": "ldap"
  },
  "group_mapping": { "artifact-admins": "admins", "developers": "developers" },
  "auto_provision_users": true
}
```

List every provider's callback in the Dex client, one `redirectURIs` entry per slug (`BASE_URL/api/v1/auth/sso/oidc/dex-ldap/callback`, and so on).

With `dex_connector_id` set:

- **No chooser.** OpenArtifact sends `connector_id` on the authorization request, so Dex goes straight to that connector's sign-in. Without it, Dex shows its own list of connectors and one provider serves all of them.
- **Scopes.** If `scopes` is empty, they default to `openid email profile groups federated:id`. Explicit `scopes` must include `federated:id`, or the server refuses the provider.
- **The connector is checked.** The ID token's `federated_claims.connector_id` (released by the `federated:id` scope) must equal `dex_connector_id`. Otherwise the login fails with `sso_login_denied`.
- **Why the check.** `connector_id` is only a hint in the browser's address bar. A user can remove it and sign in through another connector of the same Dex. Without the check, that login would land on this provider and its `group_mapping`.
- **Scope of the field.** It is only valid for standard OIDC providers (`type` empty), and the id is 1 to 64 letters, digits, `_` or `-`.

Per-connector providers also let you set `group_mapping`, `auto_provision_users` and `link_by_email` per source.

The Dex provider form generates the Dex side for you: a `staticClients` entry (the client id, the name, this provider's callback URL as `redirectURIs`, and `secretEnv` naming an environment variable, never the secret itself) and a skeleton of the chosen connector with `$ENV_VAR` placeholders. Copy it into Dex's config and fill in the placeholders. The skeletons follow the [Dex connector documentation](https://dexidp.io/docs/connectors/); check them against the Dex version you run.

### What Dex sends

Seen in a live test against Dex v2.46.1 with these three connectors:

| Claim | `ldap` | `local` (password database) | `oidc` to a second Dex |
|---|---|---|---|
| `sub` | opaque, from `idAttr` and the connector `id` | opaque, from the user ID and `local` | opaque, from the upstream `sub` and the connector `id` |
| `preferred_username` | `preferredUsernameAttr` | absent | absent |
| `email` | `emailAttr` | the static user's email | the upstream email |
| `email_verified` | `true` | `true` | `true` (the upstream said so) |
| `name` | `nameAttr` | the username | the upstream name |
| `groups` | group search, with the `groups` scope | none | none |
| `federated_claims.connector_id` | `ldap` | `local` | `upstream` |

- **Username.** Without `preferred_username`, OpenArtifact uses the local part of the email.
- **Stable identity.** OpenArtifact binds the account to `sub`. Never rename a connector `id`, and pick an `idAttr` that never changes: either one gives every user a new `sub`, so they sign in as new accounts.
- **Groups.** Dex sends `groups` only when the scope is requested. The default scopes of an unpinned provider do not include it, so no group sync happens and existing memberships stay.
- **Wrong password.** Dex shows its form again. OpenArtifact is never called back, so no user or session is created.

### Email verification and linking

`link_by_email` binds a first-time login to a local account that has the same email, but only when the ID token says `email_verified` is `true` (see [Provisioning rules](#provisioning-rules)). Check what each connector asserts first:

- **`ldap`, `local` and an `oidc` connector (live test).** Dex sets `true` for every user. For LDAP it does not check the address: the directory's `mail` attribute decides which local account a user takes over. Turn `link_by_email` on only when users cannot edit their own `mail`.
- **Other connectors (not exercised by the test).** Read the connector's page in the Dex documentation before enabling `link_by_email`. The `authproxy` connector trusts a header, so anyone who can reach Dex without the proxy can claim any address.
- **Off (default).** A login whose email already belongs to a local account is refused with `sso_login_denied` and no second account is created.

### Connector examples

The Dex excerpts below are the connector part of Dex's config. Only `ldap`, the password database and `oidc` are exercised by the integration test; the others follow the Dex documentation linked on each line. Each connector `id` becomes the `dex_connector_id` of its OpenArtifact provider.

**LDAP and Active Directory** ([Dex LDAP connector](https://dexidp.io/docs/connectors/ldap/), exercised):

```yaml
connectors:
  - type: ldap
    id: ldap
    name: Corporate directory
    config:
      host: ldap.example.com:636
      bindDN: cn=dex,ou=services,dc=example,dc=com
      bindPW: $LDAP_BIND_PASSWORD
      userSearch:
        baseDN: ou=people,dc=example,dc=com
        filter: "(objectClass=person)"
        username: uid            # sAMAccountName for Active Directory
        idAttr: uid
        emailAttr: mail
        nameAttr: cn
        preferredUsernameAttr: uid
      groupSearch:
        baseDN: ou=groups,dc=example,dc=com
        filter: "(objectClass=groupOfNames)"
        userMatchers:
          - userAttr: DN
            groupAttr: member
        nameAttr: cn
```

**Generic upstream OIDC** ([Dex OIDC connector](https://dexidp.io/docs/connectors/oidc/), exercised against a second Dex). Set `insecureEnableGroups: true` to pass the upstream's groups on:

```yaml
  - type: oidc
    id: upstream
    name: Upstream IdP
    config:
      issuer: https://idp.example.com
      clientID: dex
      clientSecret: $UPSTREAM_CLIENT_SECRET
      redirectURI: https://dex.example.com/callback
```

**Password database** ([Dex static passwords](https://dexidp.io/docs/connectors/local/), exercised): set `enablePasswordDB: true` and list `staticPasswords`. The connector `id` is `local`, users sign in with their email, and Dex sends no groups.

**GitHub** ([Dex GitHub connector](https://dexidp.io/docs/connectors/github/), not exercised): `type: github` with `clientID`, `clientSecret`, `redirectURI` and `orgs`. Dex puts the user's organizations and teams in `groups`. OpenArtifact also has a native [GitHub provider](#github-oauth2-githubcom-and-enterprise-server).

**GitLab** ([Dex GitLab connector](https://dexidp.io/docs/connectors/gitlab/), not exercised): `type: gitlab` with `baseURL`, `clientID`, `clientSecret`, `redirectURI` and optionally `groups` to restrict who may sign in. Dex sends the user's GitLab groups in `groups`.

**Google** ([Dex Google connector](https://dexidp.io/docs/connectors/google/), not exercised): `type: google` with `clientID`, `clientSecret`, `redirectURI` and `hostedDomains`. Groups need a Google Workspace service account with domain-wide delegation (`serviceAccountFilePath` and `adminEmail`). Without them there are no groups. The native [Google provider](#google-workspace) enforces `hosted_domain` itself.

**Microsoft** ([Dex Microsoft connector](https://dexidp.io/docs/connectors/microsoft/), not exercised): `type: microsoft` with `clientID`, `clientSecret`, `redirectURI` and `tenant`. Group handling (`groups`, `groupNameFormat`) is described on that page. The native [Entra ID provider](#microsoft-entra-id) also resolves the groups overage.

**Auth proxy** ([Dex authproxy connector](https://dexidp.io/docs/connectors/authproxy/), not exercised): `type: authproxy` takes the email from the `X-Remote-User` header and the groups from `X-Remote-Group`, both set by a reverse proxy that authenticates users. Dex documents the connector as experimental. Dex must be reachable only through that proxy.

### Logout

Dex v2.46.1 does not advertise an `end_session_endpoint`, so `POST /api/v1/auth/sso/oidc/{slug}/logout` answers `204` and ends only the OpenArtifact session; the live test checks that the session is gone. See [Logout](#logout).

### Try it locally

The `dex` profile of `docker/docker-compose.yml` starts Dex with two connectors: an OpenLDAP with two demo users (`ldap`) and Dex's password database with one (`local`). It does not change a plain `docker compose up`.

```sh
docker compose -f docker/docker-compose.yml --env-file docker/.env --profile dex up -d dex openldap
curl -s http://127.0.0.1:5556/dex/.well-known/openid-configuration
```

Dex listens on `127.0.0.1:5556` with issuer `http://127.0.0.1:5556/dex`. The client secret is `dex-dev-secret`, or the value of `OPENARTIFACT_DEX_CLIENT_SECRET` in `docker/.env`. The Dex client accepts the callbacks of the slugs `dex-ldap` and `dex-local` on an OpenArtifact at port 8080, on `127.0.0.1` or `localhost`. Create the two providers:

```json
{
  "slug": "dex-ldap",
  "kind": "oidc",
  "display_name": "Dex (demo LDAP)",
  "oidc_config": {
    "issuer": "http://127.0.0.1:5556/dex",
    "client_id": "openartifact",
    "client_secret": "dex-dev-secret",
    "dex_connector_id": "ldap"
  },
  "group_mapping": { "artifact-admins": "admins", "developers": "developers" },
  "auto_provision_users": true
}
```

Repeat it with slug `dex-local`, `"dex_connector_id": "local"` and no `group_mapping`.

| Connector | Sign in as | Password | Groups |
|---|---|---|---|
| `ldap` | `alice` | `alice-pass` | `artifact-admins`, `developers` |
| `ldap` | `bob` | `bob-pass` | `developers` |
| `local` | `carol@example.org` | `carol-pass` | none |

Run the server on the same host (`make build`), with `BASE_URL=http://127.0.0.1:8080` and `OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS=true` (the issuer is a loopback address, which the SSRF check refuses by default). The `openartifact` compose service cannot use this Dex: inside its container `127.0.0.1` is the container itself, and OpenArtifact accepts plain `http` only for a loopback issuer.

The credentials are for a demo only, and the config lives in `docker/dex/`. Stop and remove the two containers with `docker compose -f docker/docker-compose.yml --env-file docker/.env --profile dex rm -sfv dex openldap`.

## Provisioning rules

1. The user is looked up by (external ID, provider slug).
2. Unknown user and `link_by_email` on and the email is IdP-verified: an existing unlinked local user with that email is linked.
3. Conflicts end in the generic `sso_login_denied` failure ("SSO sign-in could not be completed; contact your administrator"): the email is already used by another account (unverified email, or `link_by_email` off), the matching account is already bound to another identity, or the email matches more than one account. The reason is only in the server log.
4. Unknown user and `auto_provision_users` off: `user_not_provisioned`. Disabled account: `account_disabled`.
5. Otherwise a user is created (username from the username claim, else the email local part, else the subject; reduced to `[a-zA-Z0-9_-]`, 3 to 64 characters, so it cannot contain `/` or control characters; a hash of the subject is used when nothing usable remains. An email without `@`, with whitespace or over 254 characters is ignored) with no password and SSO-managed groups.

Email verification decides whether an email can link or overwrite an account:

- **OIDC:** `email_verified` must be `true`. A custom `email_claim` counts as never verified.
- **SAML:** the email counts as verified only when the assertion carries an `email_verified` attribute equal to `true`. Without it, the email is never used to link or overwrite an account.
- For a SAML provider that should use `link_by_email`, configure the IdP to release `email_verified=true`, and only when the IdP controls the mail attribute.

### Sign-in failures

The browser reaches `/login`, `/callback` and `/acs` by navigation, so a failure is a `303` to `/login?sso_error=<code>`, not a JSON body. The sign-in page shows the message of the code in the user's language and removes the parameter from the address. The codes are a closed set: `sso_login_denied`, `user_not_provisioned`, `account_disabled`, `provider_not_found`, `oidc_discovery_failed`, `idp_metadata_unavailable`, `id_token_missing`, `id_token_expired`, `exchange_failed`, `missing_session_cookies`, `state_mismatch`, `nonce_mismatch`, `saml_signature_invalid`, `saml_audience_mismatch`, `saml_assertion_expired`, `saml_invalid`, `missing_subject`, `invalid_relay_state`, `access_denied`, `oidc_error` and `internal_error`. An unknown value shows a generic message.

When the IdP itself answers the authorization request with an error (`?error=` on the callback), only `access_denied` is passed on; any other value (RFC 6749 section 4.1.2.1 defines several, and the parameter is attacker-controllable) becomes `oidc_error` and the original is only in the server log. The SAML metadata endpoint and the OIDC logout endpoint are not navigations and still answer JSON errors.

### Groups and permissions

- `group_mapping` creates missing local groups and **replaces** the user's SSO-managed memberships on login, but **only when the IdP actually sent a groups claim/attribute**. An absent claim (or an unresolved Entra overage) keeps the existing memberships and logs a warning. A claim that lists groups, none of them mapped, is logged too, with the number of groups but not their names. A present but empty claim clears them. For SAML this applies only when `groups_attribute` is configured and present in the assertion. Memberships added manually are always kept.
- `permission_mapping` assigns the named permission target to the local group. It is **add-only**: removing a mapping never removes an assignment. Unknown target names are logged and skipped.
- Sync failures do not block the login.

How targets are evaluated: [rbac.md](rbac.md).
