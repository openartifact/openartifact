// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { request, ApiError, JSON_HEADERS } from './client'

// SSO config. OIDC/SAML settings sit at the top level of the body
// (`oidc_config` / `saml_config`), matching models.SSOProvider.
/** `''` is a standards-compliant OIDC provider (issuer discovery). */
export type OIDCType = '' | 'github' | 'oauth2'

/** How the client authenticates at the token endpoint. */
export type OIDCClientAuth = 'client_secret' | 'private_key_jwt' | 'federated'
/** Where a `federated` client assertion comes from. */
export type OIDCFederatedSource = '' | 'file' | 'aws_sts'

/** Mirrors models.OIDCConfig; `client_secret` and `client_key` are write-only (omit them to keep the stored ones). */
export interface OIDCConfigInput {
  type?: OIDCType
  issuer?: string
  client_id?: string
  client_secret?: string
  client_auth?: OIDCClientAuth
  /** PEM private key for `private_key_jwt`; empty uses the instance key. */
  client_key?: string
  federated_source?: OIDCFederatedSource
  federated_token_file?: string
  federated_audience?: string
  scopes?: string[]
  /** ID token (or userinfo) claim that carries the groups; empty means `groups`. */
  groups_claim?: string
  allowed_tenants?: string[]
  hosted_domain?: string
  require_email_verified?: boolean
  graph_groups?: boolean
  graph_endpoint?: string
  authorization_url?: string
  token_url?: string
  userinfo_url?: string
  auth_base_url?: string
  api_base_url?: string
  allowed_orgs?: string[]
  /** Dex connector `id` (plain OIDC only): sign in through that one connector. */
  dex_connector_id?: string
}

/** The public half of the `private_key_jwt` signing key, to register at the identity provider (read-only). */
export interface OIDCClientKeyInfo {
  client_certificate?: string
  client_key_id?: string
  client_cert_sha1_thumbprint?: string
  client_cert_sha256_thumbprint?: string
  client_jwks?: { keys: unknown[] }
}

export interface SAMLConfigInput {
  idp_metadata_url?: string
  idp_metadata_xml?: string
  /** Assertion attribute that carries the groups; without it no groups are read. */
  groups_attribute?: string
}

export interface SSOConfigInput {
  slug: string
  kind: 'oidc' | 'saml'
  display_name: string
  /** Icon key (see `SSO_ICON_KEYS`); `""` is automatic. Always sent, so a PATCH can go back to automatic. */
  icon?: string
  oidc_config?: OIDCConfigInput
  saml_config?: SAMLConfigInput
  auto_provision_users?: boolean
  link_by_email?: boolean
  /** IdP group -> local group. A PATCH replaces the whole map. */
  group_mapping?: Record<string, string>
  /** Local group -> permission target name. A PATCH replaces the whole map. */
  permission_mapping?: Record<string, string>
}

/** Response shape of the admin SSO API: the client secret is never returned, so `oidc_config.client_secret` is always absent. */
export interface SSOProvider {
  id: string
  slug: string
  kind: 'oidc' | 'saml'
  display_name: string
  enabled: boolean
  /** Stored icon key; `""` is automatic. */
  icon: string
  /** The icon the login page shows (the stored one, else derived from the settings); never empty. */
  resolved_icon: string
  /** Redirect URI (OIDC) or ACS URL (SAML) to register with the identity provider, built from BASE_URL. */
  callback_url: string
  oidc_config?: OIDCConfigInput & OIDCClientKeyInfo & { has_secret?: boolean; has_client_key?: boolean }
  saml_config?: SAMLConfigInput
  auto_provision_users: boolean
  link_by_email: boolean
  /** Absent when empty. */
  group_mapping?: Record<string, string>
  permission_mapping?: Record<string, string>
  created_at: string
  updated_at: string
}

/** Partial update sent by {@link updateSSOProvider}; the server merges it into the stored provider. */
export type SSOProviderPatch = Partial<Omit<SSOConfigInput, 'slug' | 'kind'>> & { enabled?: boolean }

interface SSOTestResult {
  ok: boolean
  message?: string
  error?: string
}

const BASE = '/api/v1/admin/sso-providers'
const enc = encodeURIComponent

export async function listAdminSSOProviders(): Promise<SSOProvider[]> {
  const res = await request<{ providers?: SSOProvider[] }>(BASE)
  return res?.providers ?? []
}

export async function saveSSOProvider(body: SSOConfigInput): Promise<void> {
  return request<void>(BASE, {
    method: 'POST',
    headers: JSON_HEADERS,
    body: JSON.stringify(body),
  })
}

export function updateSSOProvider(slug: string, body: SSOProviderPatch): Promise<SSOProvider> {
  return request<SSOProvider>(`${BASE}/${enc(slug)}`, {
    method: 'PATCH',
    headers: JSON_HEADERS,
    body: JSON.stringify(body),
  })
}

export function deleteSSOProvider(slug: string): Promise<void> {
  return request<void>(`${BASE}/${enc(slug)}`, { method: 'DELETE' })
}

/** Resolves with `ok: false` both for transport errors and for 200 responses that report failure. */
export async function testSSOProvider(slug: string): Promise<SSOTestResult> {
  try {
    const res = await request<SSOTestResult>(`${BASE}/${enc(slug)}/test`, { method: 'POST' })
    return { ...res, ok: res?.ok === true }
  } catch (err) {
    if (err instanceof ApiError) return { ok: false, message: err.message }
    throw err
  }
}
