// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import type { OIDCClientAuth, OIDCConfigInput, OIDCFederatedSource, OIDCType } from '../api/sso'
import { guessDexConnectorType, inferPreset, type DexConnectorType, type SSOPresetId } from './ssoPresets'

// List-valued settings are edited as one comma/space-separated text field.
export type OIDCTextKey =
  | 'scopes' | 'groups_claim' | 'allowed_tenants' | 'allowed_orgs' | 'hosted_domain' | 'graph_endpoint'
  | 'authorization_url' | 'token_url' | 'userinfo_url' | 'auth_base_url' | 'api_base_url'
  | 'dex_connector_id'

interface OIDCForm extends Record<OIDCTextKey, string> {
  type: OIDCType
  issuer: string
  client_id: string
  client_secret: string
  client_auth: OIDCClientAuth
  /** Write-only PEM for `private_key_jwt`; blank keeps the stored key (or the instance key). */
  client_key: string
  federated_source: OIDCFederatedSource
  federated_token_file: string
  federated_audience: string
  require_email_verified: boolean
  graph_groups: boolean
  /** UI only, never stored: the vendor preset that decides which settings are shown. `dex` is a plain OIDC provider signing in through one Dex connector. */
  preset: SSOPresetId
  /** UI only, never stored: the Dex connector type behind the `dex` preset. */
  dex_connector_type: DexConnectorType
}

const DEX_CONNECTOR_RE = /^[A-Za-z0-9_-]{1,64}$/

export function emptyOIDCForm(): OIDCForm {
  return {
    type: '', issuer: '', client_id: '', client_secret: '',
    client_auth: 'client_secret', client_key: '', federated_source: 'file', federated_token_file: '', federated_audience: '',
    scopes: '', groups_claim: '', allowed_tenants: '', allowed_orgs: '', hosted_domain: '', graph_endpoint: '',
    authorization_url: '', token_url: '', userinfo_url: '', auth_base_url: '', api_base_url: '',
    dex_connector_id: '',
    require_email_verified: false, graph_groups: false, preset: 'oidc', dex_connector_type: 'other',
  }
}

function splitList(value: string): string[] {
  return value.split(/[\s,]+/).filter(Boolean)
}

/**
 * The oidc_config body for the form. Every setting is sent, those that do not
 * apply to the selected type as empty, so switching type clears the previous
 * type's fields on the server.
 */
export function buildOIDCPayload(f: OIDCForm, includeSecret: boolean): OIDCConfigInput {
  const oidc = f.type === ''
  // GitHub only does client secrets; the other methods send their own settings and clear the rest.
  const auth: OIDCClientAuth = f.type === 'github' ? 'client_secret' : f.client_auth
  const federated = auth === 'federated'
  const payload: OIDCConfigInput = {
    type: f.type,
    client_auth: auth,
    federated_source: federated ? f.federated_source : '',
    federated_token_file: federated && f.federated_source === 'file' ? f.federated_token_file.trim() : '',
    federated_audience: federated && f.federated_source === 'aws_sts' ? f.federated_audience.trim() : '',
    issuer: oidc ? f.issuer : '',
    client_id: f.client_id,
    require_email_verified: f.require_email_verified,
    graph_groups: oidc && f.graph_groups,
    hosted_domain: oidc ? f.hosted_domain : '',
    graph_endpoint: oidc ? f.graph_endpoint : '',
    allowed_tenants: oidc ? splitList(f.allowed_tenants) : [],
    allowed_orgs: f.type === 'github' ? splitList(f.allowed_orgs) : [],
    auth_base_url: f.type === 'github' ? f.auth_base_url : '',
    api_base_url: f.type === 'github' ? f.api_base_url : '',
    authorization_url: f.type === 'oauth2' ? f.authorization_url : '',
    token_url: f.type === 'oauth2' ? f.token_url : '',
    userinfo_url: f.type === 'oauth2' ? f.userinfo_url : '',
    scopes: splitList(f.scopes),
    // GitHub groups are the organizations and teams, not a claim.
    groups_claim: f.type === 'github' ? '' : f.groups_claim.trim(),
    dex_connector_id: oidc && f.preset === 'dex' ? f.dex_connector_id.trim() : '',
  }
  if (includeSecret && auth === 'client_secret') payload.client_secret = f.client_secret
  if (auth === 'private_key_jwt' && f.client_key.trim()) payload.client_key = f.client_key.trim()
  return payload
}

/** Fills the form from a stored (secret-less) provider config. */
export function oidcFormFrom(cfg: OIDCConfigInput | undefined): OIDCForm {
  const form = emptyOIDCForm()
  if (!cfg) return form
  form.type = cfg.type ?? ''
  form.issuer = cfg.issuer ?? ''
  form.client_id = cfg.client_id ?? ''
  form.client_auth = cfg.client_auth ?? 'client_secret'
  form.federated_source = cfg.federated_source || 'file'
  form.federated_token_file = cfg.federated_token_file ?? ''
  form.federated_audience = cfg.federated_audience ?? ''
  form.require_email_verified = cfg.require_email_verified ?? false
  form.graph_groups = cfg.graph_groups ?? false
  form.hosted_domain = cfg.hosted_domain ?? ''
  form.graph_endpoint = cfg.graph_endpoint ?? ''
  form.authorization_url = cfg.authorization_url ?? ''
  form.token_url = cfg.token_url ?? ''
  form.userinfo_url = cfg.userinfo_url ?? ''
  form.auth_base_url = cfg.auth_base_url ?? ''
  form.api_base_url = cfg.api_base_url ?? ''
  form.dex_connector_id = cfg.dex_connector_id ?? ''
  form.preset = inferPreset(cfg)
  form.dex_connector_type = guessDexConnectorType(form.dex_connector_id)
  form.groups_claim = cfg.groups_claim ?? ''
  form.scopes = (cfg.scopes ?? []).join(' ')
  form.allowed_tenants = (cfg.allowed_tenants ?? []).join(', ')
  form.allowed_orgs = (cfg.allowed_orgs ?? []).join(', ')
  return form
}

export type OIDCFormError = 'dexConnectorInvalid' | 'dexScopesFederated'

/** Mirrors the server's Dex checks; returns the error to show, or null when the form is valid. */
export function validateOIDCForm(f: OIDCForm): OIDCFormError | null {
  if (f.type !== '' || f.preset !== 'dex') return null
  if (!DEX_CONNECTOR_RE.test(f.dex_connector_id.trim())) return 'dexConnectorInvalid'
  const scopes = splitList(f.scopes)
  if (scopes.length > 0 && !scopes.includes('federated:id')) return 'dexScopesFederated'
  return null
}
