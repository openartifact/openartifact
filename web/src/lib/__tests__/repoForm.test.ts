// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { buildCreateBody, buildUpdateBody, emptyRepoForm, formValid, nameError, repoFormFrom, upstreamSummary } from '../repoForm'
import type { Repository } from '../../api/repositories'

describe('repo form', () => {
  it('summarises an empty upstream as required only when the format has no default', () => {
    const form = emptyRepoForm({})
    expect(upstreamSummary(form, true)).toBe('Required, set it to continue')
    expect(upstreamSummary(form, false)).toBe('Format default')
    expect(upstreamSummary({ ...form, upstreamUrl: ' https://r.example/ ' }, true)).toBe('https://r.example/')
  })

  it('validates the name and the project prefix', () => {
    expect(nameError('', '')).toBe('')
    expect(nameError('bad name', '')).not.toBe('')
    expect(nameError('lib', 'acme-')).toContain('acme-')
    expect(nameError('acme-lib', 'acme-')).toBe('')
  })

  it('accepts a dotted name but not a leading dot', () => {
    expect(nameError('ghcr.io', '')).toBe('')
    expect(nameError('registry.cn-hangzhou.aliyuncs.com', '')).toBe('')
    expect(nameError('.hidden', '')).not.toBe('')
    expect(nameError('..', '')).not.toBe('')
  })

  it('requires an upstream for proxies of formats that have no default', () => {
    const f = emptyRepoForm({ name: 'p', type: 'proxy', format: 'maven' })
    expect(formValid(f, '', true)).toBe(false)
    expect(formValid({ ...f, upstreamUrl: 'https://u.example' }, '', true)).toBe(true)
    expect(formValid(f, '', false)).toBe(true)
  })

  it('sends only what the type and role allow on create', () => {
    const body = buildCreateBody(emptyRepoForm({ name: ' g ', type: 'group', format: 'npm', members: ['a', 'b'], project: 'acme', mergeProxyVersions: true }), { isAdmin: false })
    expect(body.name).toBe('g')
    expect(body.member_repos).toEqual(['a', 'b'])
    expect(body.project).toBeUndefined()
    expect(body.merge_proxy_versions).toBeUndefined()
    expect(buildCreateBody(emptyRepoForm({ name: 'g', type: 'group', project: 'acme' }), { isAdmin: true }).project).toBe('acme')
  })

  it('sends login_challenge for groups, from administrators and delegated maintainers alike', () => {
    const group = emptyRepoForm({ name: 'g', type: 'group', format: 'npm', loginChallenge: true })
    expect(buildCreateBody(group, { isAdmin: false }).login_challenge).toBe(true)
    const update = (stored: boolean, chosen: boolean) =>
      buildUpdateBody({ ...group, loginChallenge: chosen }, { name: 'g', format: 'npm', repo_type: 'group', login_challenge: stored } as never, { isAdmin: false })
    expect(update(false, true).login_challenge).toBe(true)
    expect(update(true, false).login_challenge).toBe(false)
    // Unchanged: a save must not revert what another session set meanwhile.
    expect(update(false, false)).not.toHaveProperty('login_challenge')
    expect(buildCreateBody(emptyRepoForm({ name: 'h', loginChallenge: true }), { isAdmin: true }).login_challenge).toBeUndefined()
  })

  it('sends the upstream forward proxy on create for a global administrator only', () => {
    const custom = emptyRepoForm({ name: 'p', type: 'proxy', format: 'npm', proxyMode: 'custom', proxyUrl: ' http://px:3128 ', proxyUsername: 'u', proxyPassword: 's' })
    expect(buildCreateBody(custom, { isAdmin: true })).toMatchObject({ upstream_proxy_mode: 'custom', upstream_proxy_url: 'http://px:3128', upstream_proxy_username: 'u', upstream_proxy_password: 's' })
    const direct = buildCreateBody({ ...custom, proxyMode: 'direct' }, { isAdmin: true })
    expect(direct.upstream_proxy_mode).toBe('direct')
    expect(direct.upstream_proxy_url).toBeUndefined()
    expect(buildCreateBody(emptyRepoForm({ name: 'p', type: 'proxy', format: 'npm' }), { isAdmin: true }).upstream_proxy_mode).toBeUndefined()
    expect(buildCreateBody(custom, { isAdmin: false }).upstream_proxy_mode).toBeUndefined()
    expect(formValid({ ...custom, proxyUrl: '' }, '', false)).toBe(false)
  })

  it('sends the deploy target of a group of a supporting format only', () => {
    const group = (format: string, over = {}) => emptyRepoForm({ name: 'g', type: 'group', format: format as 'npm', members: ['a'], deployTarget: 'a', ...over })
    expect(buildCreateBody(group('npm'), { isAdmin: false }).deploy_target).toBe('a')
    expect(buildCreateBody(group('npm', { deployTarget: '' }), { isAdmin: false }).deploy_target).toBeUndefined()
    expect(buildCreateBody(group('deb'), { isAdmin: false }).deploy_target).toBeUndefined()

    const repo = { name: 'g', format: 'npm', repo_type: 'group', deploy_target: 'a', member_repos: ['a'] } as Parameters<typeof repoFormFrom>[0]
    expect(repoFormFrom(repo).deployTarget).toBe('a')
    expect(buildUpdateBody(repoFormFrom(repo), repo, { isAdmin: false }).deploy_target).toBe('a')
    // '' clears it
    expect(buildUpdateBody({ ...repoFormFrom(repo), deployTarget: '' }, repo, { isAdmin: false }).deploy_target).toBe('')
    expect('deploy_target' in buildUpdateBody(repoFormFrom({ ...repo, format: 'deb' }), { ...repo, format: 'deb' }, { isAdmin: false })).toBe(false)
  })

  it('never sends upstream fields on update: ProxySettingsForm owns them', () => {
    const repo = { name: 'p', format: 'npm', repo_type: 'proxy', upstream_url: 'https://u' } as Repository
    const body = buildUpdateBody({ ...repoFormFrom(repo), upstreamUrl: 'https://other', upstreamPassword: 'x' }, repo, { isAdmin: true })
    expect(Object.keys(body).filter((k) => k.startsWith('upstream'))).toEqual([])
  })

  it('resets trash retention with an explicit null and moves project only for admins', () => {
    const repo = { name: 'r', format: 'npm', project: 'system' } as Repository
    const form = { ...repoFormFrom(repo), project: 'acme' }
    expect(buildUpdateBody(form, repo, { isAdmin: true }).trash_retention_days).toBeNull()
    expect(buildUpdateBody(form, repo, { isAdmin: true }).project).toBe('acme')
    expect(buildUpdateBody(form, repo, { isAdmin: false }).project).toBeUndefined()
  })
})

describe('repo form: proxy cache retention', () => {
  const proxy = { id: 'r1', name: 'npm-proxy', format: 'npm', repo_type: 'proxy', upstream_url: 'https://r.example' } as Repository
  const form = (over: Partial<ReturnType<typeof emptyRepoForm>> = {}) => ({ ...repoFormFrom(proxy), ...over })

  it('saves the typed days and switches an emptied setting off with null', () => {
    const stored = repoFormFrom({ ...proxy, cache_max_age_days: 180, cache_max_idle_days: 90 })
    expect(buildUpdateBody({ ...stored, cacheMaxAgeDays: '' }, proxy, { isAdmin: true })).toMatchObject({
      cache_max_age_days: null,
      cache_max_idle_days: 90,
    })
  })

  it('sends nothing for a hosted repository', () => {
    const hosted = { ...proxy, repo_type: 'hosted' } as Repository
    const body = buildUpdateBody({ ...repoFormFrom(hosted), cacheMaxIdleDays: '90' }, hosted, { isAdmin: true })
    expect(body).not.toHaveProperty('cache_max_idle_days')
  })

  it('refuses zero, negatives, fractions and out of range days', () => {
    for (const bad of ['0', '-1', '1.5', '36501']) expect(formValid(form({ cacheMaxIdleDays: bad }), '', false)).toBe(false)
    expect(formValid(form({ cacheMaxIdleDays: '1' }), '', false)).toBe(true)
  })

  it('refuses retention together with keeping cached files', () => {
    const raw = { ...proxy, format: 'raw' } as Repository
    const both = { ...repoFormFrom(raw), retainCachedFiles: true, cacheMaxIdleDays: '90' }
    expect(formValid(both, '', false)).toBe(false)
    expect(formValid({ ...both, cacheMaxIdleDays: '' }, '', false)).toBe(true)
  })
})
