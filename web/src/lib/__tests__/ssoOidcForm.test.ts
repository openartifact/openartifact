// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { buildOIDCPayload, emptyOIDCForm, oidcFormFrom, validateOIDCForm } from '../ssoOidcForm'

describe('buildOIDCPayload', () => {
  it('sends only the OIDC settings for a standard provider and clears the others', () => {
    const form = {
      ...emptyOIDCForm(),
      issuer: 'https://login.microsoftonline.com/organizations/v2.0',
      client_id: 'cid',
      client_secret: 's3cret',
      allowed_tenants: 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa, bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb',
      scopes: 'openid  email groups',
      graph_groups: true,
      allowed_orgs: 'ignored',
      token_url: 'https://ignored.example/token',
    }
    expect(buildOIDCPayload(form, true)).toMatchObject({
      type: '',
      issuer: 'https://login.microsoftonline.com/organizations/v2.0',
      client_secret: 's3cret',
      allowed_tenants: ['aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa', 'bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb'],
      scopes: ['openid', 'email', 'groups'],
      graph_groups: true,
      allowed_orgs: [],
      token_url: '',
    })
  })

  it('omits the secret when it is not being changed', () => {
    const payload = buildOIDCPayload({ ...emptyOIDCForm(), issuer: 'https://idp.example', client_id: 'c' }, false)
    expect('client_secret' in payload).toBe(false)
  })

  it('private_key_jwt sends no secret, clears the federated settings and sends a supplied key', () => {
    const form = {
      ...emptyOIDCForm(), issuer: 'https://idp.example', client_id: 'c', client_secret: 'stale',
      client_auth: 'private_key_jwt' as const, client_key: ' PEM \n', federated_token_file: '/ignored',
    }
    const payload = buildOIDCPayload(form, true)
    expect(payload).toMatchObject({ client_auth: 'private_key_jwt', client_key: 'PEM', federated_source: '', federated_token_file: '' })
    expect('client_secret' in payload).toBe(false)
    expect('client_key' in buildOIDCPayload({ ...form, client_key: '' }, true)).toBe(false)
  })

  it('federated sends only the settings of the selected source', () => {
    const base = { ...emptyOIDCForm(), issuer: 'https://idp.example', client_id: 'c', client_auth: 'federated' as const }
    expect(buildOIDCPayload({ ...base, federated_source: 'file', federated_token_file: ' /var/run/t ', federated_audience: 'x' }, true))
      .toMatchObject({ federated_source: 'file', federated_token_file: '/var/run/t', federated_audience: '' })
    expect(buildOIDCPayload({ ...base, federated_source: 'aws_sts', federated_token_file: '/x', federated_audience: 'api://a' }, true))
      .toMatchObject({ federated_source: 'aws_sts', federated_token_file: '', federated_audience: 'api://a' })
  })

  it('github always uses the client secret', () => {
    const form = { ...emptyOIDCForm(), type: 'github' as const, client_id: 'c', client_secret: 's', client_auth: 'federated' as const }
    expect(buildOIDCPayload(form, true)).toMatchObject({ client_auth: 'client_secret', client_secret: 's' })
  })

  it('github keeps its organizations and enterprise URLs, and drops the issuer and Graph settings', () => {
    const form = {
      ...emptyOIDCForm(),
      type: 'github' as const,
      issuer: 'https://stale.example',
      client_id: 'c',
      allowed_orgs: 'Acme,other',
      api_base_url: 'https://ghe.example/api/v3',
      graph_groups: true,
      hosted_domain: 'example.com',
    }
    expect(buildOIDCPayload(form, false)).toMatchObject({
      type: 'github',
      issuer: '',
      allowed_orgs: ['Acme', 'other'],
      api_base_url: 'https://ghe.example/api/v3',
      graph_groups: false,
      hosted_domain: '',
    })
  })

  it('oauth2 sends its three endpoints', () => {
    const form = {
      ...emptyOIDCForm(),
      type: 'oauth2' as const,
      client_id: 'c',
      authorization_url: 'https://idp.example/authorize',
      token_url: 'https://idp.example/token',
      userinfo_url: 'https://idp.example/userinfo',
    }
    expect(buildOIDCPayload(form, true)).toMatchObject({
      type: 'oauth2',
      authorization_url: 'https://idp.example/authorize',
      token_url: 'https://idp.example/token',
      userinfo_url: 'https://idp.example/userinfo',
    })
  })
})

describe('oidcFormFrom', () => {
  it('round-trips a stored config into the editable form', () => {
    const form = oidcFormFrom({
      type: 'github',
      client_id: 'c',
      allowed_orgs: ['acme', 'other'],
      scopes: ['read:user', 'user:email'],
      require_email_verified: true,
    })
    expect(form).toMatchObject({
      type: 'github',
      client_id: 'c',
      allowed_orgs: 'acme, other',
      scopes: 'read:user user:email',
      require_email_verified: true,
      client_secret: '',
    })
  })

  it('an absent config gives the empty form', () => {
    expect(oidcFormFrom(undefined)).toEqual(emptyOIDCForm())
  })
})

describe('Dex connector', () => {
  const dexForm = () => ({ ...emptyOIDCForm(), issuer: 'https://dex.example', client_id: 'c', preset: 'dex' as const, dex_connector_type: 'other' as const, dex_connector_id: 'github-main' })

  it('round-trips dex_connector_id from config to form to payload', () => {
    const form = oidcFormFrom({ type: '', issuer: 'https://dex.example', client_id: 'c', dex_connector_id: 'github-main' })
    expect(form.preset).toBe('dex')
    expect(form.dex_connector_id).toBe('github-main')
    expect(buildOIDCPayload(form, false).dex_connector_id).toBe('github-main')
  })

  it('sends an empty value when empty, when the preset is off, and for other types, so a PATCH clears it', () => {
    expect(buildOIDCPayload({ ...dexForm(), dex_connector_id: '' }, false).dex_connector_id).toBe('')
    expect(buildOIDCPayload({ ...dexForm(), preset: 'oidc' as const }, false).dex_connector_id).toBe('')
    expect(buildOIDCPayload({ ...dexForm(), type: 'github' }, false).dex_connector_id).toBe('')
    expect(oidcFormFrom({ type: '', client_id: 'c' }).preset).toBe('oidc')
  })

  it('validates the connector ID charset and length', () => {
    expect(validateOIDCForm(dexForm())).toBeNull()
    expect(validateOIDCForm({ ...dexForm(), dex_connector_id: '' })).toBe('dexConnectorInvalid')
    expect(validateOIDCForm({ ...dexForm(), dex_connector_id: 'a b' })).toBe('dexConnectorInvalid')
    expect(validateOIDCForm({ ...dexForm(), dex_connector_id: 'a'.repeat(65) })).toBe('dexConnectorInvalid')
    expect(validateOIDCForm({ ...dexForm(), dex_connector_id: 'a'.repeat(64) })).toBeNull()
  })

  it('requires federated:id in explicit scopes only', () => {
    expect(validateOIDCForm({ ...dexForm(), scopes: 'openid email' })).toBe('dexScopesFederated')
    expect(validateOIDCForm({ ...dexForm(), scopes: 'openid federated:id' })).toBeNull()
    expect(validateOIDCForm({ ...dexForm(), scopes: '' })).toBeNull()
    expect(validateOIDCForm({ ...emptyOIDCForm(), scopes: 'openid' })).toBeNull()
  })
})
