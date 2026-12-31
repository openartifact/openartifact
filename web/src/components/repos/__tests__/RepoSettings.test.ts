// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import RepoSettings from '../RepoSettings.vue'
import { getRepository, type Repository } from '../../../api/repositories'
import { useSessionStore, type User } from '../../../stores/session'
import { useToastStore } from '../../../stores/toast'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const USAGE = { package_count: 1, version_count: 1, size_bytes: 1, quota: { used_bytes: 1 } }

interface Call {
  method: string
  path: string
  query: URLSearchParams
  body: Record<string, unknown> | null
}

type Handler = (call: Call) => Response | undefined

/** Stubs fetch; `handler` answers the calls a test cares about, everything else is an empty 200. */
function serve(handler: Handler = () => undefined): Call[] {
  const calls: Call[] = []
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    const raw = init?.body
    const call: Call = {
      method: init?.method ?? 'GET',
      path: url.pathname,
      query: url.searchParams,
      body: typeof raw === 'string' ? (JSON.parse(raw) as Record<string, unknown>) : null,
    }
    calls.push(call)
    if (call.path.endsWith('/usage')) return handler(call) ?? json(USAGE)
    return handler(call) ?? json({})
  }) as typeof fetch)
  return calls
}

const writes = (calls: Call[]) => calls.filter((c) => c.method !== 'GET')

const repo = (over: Partial<Repository> = {}): Repository =>
  ({ id: 'r1', name: 'libs', format: 'npm', repo_type: 'hosted', project: 'system', ...over }) as Repository

let router: Router

async function mountSettings(r: Repository, opts: { admin?: boolean } = {}): Promise<VueWrapper> {
  const pinia = createPinia()
  setActivePinia(pinia)
  useSessionStore().user = { id: 'u', username: 'ada', is_admin: opts.admin ?? false } as User
  router = createRouter({ history: createMemoryHistory(), routes: [{ path: '/:rest(.*)*', component: { render: () => null } }] })
  await router.push('/repos/' + r.name)
  const wrapper = mount(RepoSettings, {
    props: { repo: r },
    global: {
      plugins: [pinia, router],
      // These tabs have their own tests; here only their presence matters.
      stubs: { RepoCleanupTab: true, RepoQuotaTab: true, RepoFederationTab: true },
    },
  })
  await flushPromises()
  return wrapper
}

const saveButton = (w: VueWrapper) => w.find('form button[type="submit"]')
const saveDisabled = (w: VueWrapper) => (saveButton(w).element as HTMLButtonElement).disabled
const row = (w: VueWrapper, id: string) => w.find(`[data-row="${id}"]`)

async function save(w: VueWrapper): Promise<void> {
  await w.find('form').trigger('submit')
  await flushPromises()
}

describe('RepoSettings: which fields each repository type offers', () => {
  it('a hosted repository has no upstream or members rows and its type is locked', async () => {
    const w = await mountSettings(repo())
    expect(row(w, 'upstream').exists()).toBe(false)
    expect(row(w, 'members').exists()).toBe(false)
    expect(row(w, 'type').find('[role="radiogroup"]').exists()).toBe(false)
    expect(w.find('#rl-upstream-url').exists()).toBe(false)
  })

  it('a proxy has no upstream fields here: they are edited on the proxy settings card', async () => {
    const w = await mountSettings(
      repo({ repo_type: 'proxy', format: 'maven', upstream_url: 'https://repo.example.org/maven2', upstream_username: 'svc' }),
    )
    expect(row(w, 'upstream').exists()).toBe(false)
    expect(w.find('#rl-upstream-url').exists()).toBe(false)
    expect(w.find('#rl-upstream-pass').exists()).toBe(false)
  })

  it('a group lists as candidates only same-format non-group repositories other than itself', async () => {
    serve((c) =>
      c.path === '/api/v1/repositories'
        ? json({
            repositories: [
              repo({ id: 'a', name: 'npm-a' }),
              repo({ id: 'b', name: 'npm-b' }),
              repo({ id: 'c', name: 'npm-group2', repo_type: 'group' }),
              repo({ id: 'd', name: 'pypi-a', format: 'pypi' }),
              repo({ id: 'e', name: 'all-npm', repo_type: 'group' }),
            ],
            total: 5,
          })
        : undefined,
    )
    const w = await mountSettings(repo({ name: 'all-npm', repo_type: 'group', member_repos: ['npm-a'] }))
    const available = w.findAll('[data-testid="members-available"] li').map((l) => l.text())
    expect(available).toEqual(['npm-b'])
    expect(w.findAll('[data-testid="members-selected"] li').map((l) => l.text())).toEqual([expect.stringContaining('npm-a')])
  })

  it('shows the merge-proxy-versions policy on groups only, and locked for non-admins', async () => {
    serve()
    const hosted = await mountSettings(repo())
    expect(hosted.text()).not.toContain('Merge')
    const asMember = await mountSettings(repo({ repo_type: 'group' }))
    const box = asMember.findAll('input[type="checkbox"]').filter((c) => (c.element as HTMLInputElement).disabled)
    expect(box).toHaveLength(1)
    const asAdmin = await mountSettings(repo({ repo_type: 'group' }), { admin: true })
    expect(asAdmin.findAll('input[type="checkbox"]').some((c) => (c.element as HTMLInputElement).disabled)).toBe(false)
  })

  it('offers package signing only for hosted rpm repositories', async () => {
    serve()
    const labels = async (r: Repository) => (await mountSettings(r)).findAll('[data-row="policies"] input[type="checkbox"]').length
    expect(await labels(repo({ format: 'rpm' }))).toBe(2)
    expect(await labels(repo({ format: 'deb' }))).toBe(1)
    expect(await labels(repo({ format: 'rpm', repo_type: 'proxy', upstream_url: 'https://x.example' }))).toBe(1)
  })

  it('shows the federation section to admins for capable formats only', async () => {
    serve()
    expect((await mountSettings(repo(), { admin: true })).find('[data-testid="federation-off"]').exists()).toBe(true)
    expect((await mountSettings(repo(), { admin: false })).find('[data-testid="federation-off"]').exists()).toBe(false)
    expect((await mountSettings(repo({ format: 'rpm' }), { admin: true })).find('[data-testid="federation-off"]').exists()).toBe(false)
    const enabled = await mountSettings(repo({ format: 'rpm', federated: true }), { admin: true })
    expect(enabled.find('[data-testid="federation-off"]').exists()).toBe(false)
  })
})

describe('RepoSettings: curation', () => {
  const shown = (w: VueWrapper) => w.find('[data-testid="curation-section"]').exists()
  const proxy = (over: Partial<Repository> = {}) => repo({ repo_type: 'proxy', upstream_url: 'https://registry.example.org', ...over })

  it('is offered to a global admin on a proxy repository only', async () => {
    serve()
    expect(shown(await mountSettings(proxy(), { admin: true }))).toBe(true)
    expect(shown(await mountSettings(repo(), { admin: true }))).toBe(false)
    expect(shown(await mountSettings(repo({ repo_type: 'group' }), { admin: true }))).toBe(false)
    // Curation does not cover the requests of these clients.
    expect(shown(await mountSettings(proxy({ format: 'terraform' }), { admin: true }))).toBe(false)
  })

  it('is offered to the maintainers of the repository and hidden from everyone else', async () => {
    serve()
    expect(shown(await mountSettings(proxy({ permissions: { admin: true } as Repository['permissions'] })))).toBe(true)
    expect(shown(await mountSettings(proxy({ permissions: { admin: false } as Repository['permissions'] })))).toBe(false)
    expect(shown(await mountSettings(proxy()))).toBe(false)
  })
})

describe('RepoSettings: saving', () => {
  it('keeps save disabled until something changes, and sends only hosted-allowed fields', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo({ description: 'new' })) : undefined))
    const w = await mountSettings(repo({ description: 'old' }))
    expect(saveDisabled(w)).toBe(true)
    await w.find('#rl-description').setValue('new')
    expect(saveDisabled(w)).toBe(false)
    await save(w)
    const [patch, ...rest] = writes(calls)
    expect(rest).toEqual([])
    expect(patch.method).toBe('PATCH')
    expect(patch.path).toBe('/api/v1/repository/libs')
    expect(patch.body).toEqual({
      description: 'new',
      public: false,
      presign_downloads: null,
      trash_retention_days: null,
      immutable_releases: false,
    })
    expect(w.emitted('saved')![0][0]).toMatchObject({ description: 'new' })
    expect(useToastStore().queue.map((t) => t.level)).toEqual(['success'])
  })

  it('sends sign_packages only for a hosted rpm repository', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const w = await mountSettings(repo({ format: 'rpm' }))
    await w.find('[data-row="policies"] input[type="checkbox"]').setValue(true)
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ sign_packages: true })
  })

  it('sends honour_quay_expiry only for a hosted docker repository', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const w = await mountSettings(repo({ format: 'docker' }))
    await w.find('[data-row="policies"] input[type="checkbox"]').setValue(true)
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ honour_quay_expiry: true })
  })

  it('shows and sends allow_full_unpublish only for a hosted npm repository', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const w = await mountSettings(repo({ format: 'npm', allow_full_unpublish: false }))
    await w.find('[data-row="policies"] input[type="checkbox"]').setValue(true)
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ allow_full_unpublish: true })

    const on = await mountSettings(repo({ format: 'npm', allow_full_unpublish: true }))
    await on.find('#rl-description').setValue('new')
    await save(on)
    expect(writes(calls)[1].body).not.toHaveProperty('allow_full_unpublish')

    for (const other of [repo({ format: 'raw' }), repo({ format: 'npm', repo_type: 'proxy', upstream_url: 'https://registry.example.org' })]) {
      const wo = await mountSettings(other)
      expect(wo.text()).not.toContain('Allow unpublishing at any age')
    }
  })

  it('sends retain_cached_files only for a raw proxy repository', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const rawProxy = repo({ format: 'raw', repo_type: 'proxy', upstream_url: 'https://dl.example.org', retain_cached_files: false })
    const w = await mountSettings(rawProxy)
    await w.find('[data-row="policies"] input[type="checkbox"]').setValue(true)
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ retain_cached_files: true })

    for (const other of [repo({ format: 'raw' }), repo({ format: 'npm', repo_type: 'proxy', upstream_url: 'https://registry.example.org' })]) {
      const wo = await mountSettings(other)
      expect(wo.text()).not.toContain('Keep cached files permanently')
    }
  })

  it('sends skip_metadata_only_findings only for a Maven proxy repository', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const mavenProxy = repo({ format: 'maven', repo_type: 'proxy', upstream_url: 'https://repo.example.org/maven2', skip_metadata_only_findings: false })
    const w = await mountSettings(mavenProxy)
    await w.find('[data-row="policies"] input[type="checkbox"]').setValue(true)
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ skip_metadata_only_findings: true })

    for (const other of [repo({ format: 'maven' }), repo({ format: 'npm', repo_type: 'proxy', upstream_url: 'https://registry.example.org' })]) {
      const wo = await mountSettings(other)
      expect(wo.text()).not.toContain('Skip metadata-only findings')
    }
  })

  it('sends npm_audit_upstream only for an npm proxy repository', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const npmProxy = repo({ format: 'npm', repo_type: 'proxy', upstream_url: 'https://registry.example.org', npm_audit_upstream: false })
    const w = await mountSettings(npmProxy)
    const label = w.findAll('[data-row="policies"] label').find((l) => l.text().includes('npm audit'))!
    await label.find('input[type="checkbox"]').setValue(true)
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ npm_audit_upstream: true })

    for (const other of [repo({ format: 'npm' }), repo({ format: 'maven', repo_type: 'proxy', upstream_url: 'https://repo.example.org/maven2' })]) {
      const wo = await mountSettings(other)
      expect(wo.text()).not.toContain('npm audit')
    }
  })

  it('maps the trash retention input: empty resets to the default (null), 0 and N are sent, text is refused', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const w = await mountSettings(repo({ trash_retention_days: 7 }))
    expect((w.find('#rl-retention').element as HTMLInputElement).value).toBe('7')

    await w.find('#rl-retention').setValue('0')
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ trash_retention_days: 0 })

    await w.find('#rl-retention').setValue('12')
    await save(w)
    expect(writes(calls)[1].body).toMatchObject({ trash_retention_days: 12 })

    await w.find('#rl-retention').setValue('')
    await save(w)
    expect(writes(calls)[2].body).toMatchObject({ trash_retention_days: null })

    await w.find('#rl-retention').setValue('1.5')
    expect(saveDisabled(w)).toBe(true)
    await save(w)
    expect(writes(calls)).toHaveLength(3)
    await w.find('#rl-retention').setValue('-3')
    expect(saveDisabled(w)).toBe(true)
  })

  it('maps the presign choice to true, false or null', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const edit = async (stored: boolean | null, choice: string): Promise<void> => {
      const w = await mountSettings(repo({ presign_downloads: stored }))
      await w.find('#rl-presign').setValue(choice)
      await save(w)
    }
    await edit(null, 'always')
    await edit(null, 'never')
    await edit(true, 'inherit')
    expect(writes(calls).map((c) => c.body!.presign_downloads)).toEqual([true, false, null])
  })

  it('surfaces a failed save and keeps the edit', async () => {
    serve((c) => (c.method === 'PATCH' ? json({ error: 'description too long', code: 'validation_failed' }, 400) : undefined))
    const w = await mountSettings(repo())
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect(w.find('[role="alert"]').text()).toBe('description too long')
    expect(w.emitted('saved')).toBeUndefined()
    expect(saveDisabled(w)).toBe(false)
    expect((w.find('#rl-description').element as HTMLTextAreaElement).value).toBe('x')
  })

  it('shows a saved-error again after a retry succeeds: the alert is cleared', async () => {
    let fail = true
    serve((c) => (c.method === 'PATCH' ? (fail ? json({ error: 'boom' }, 500) : json(repo())) : undefined))
    const w = await mountSettings(repo())
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect(w.find('[role="alert"]').exists()).toBe(true)
    fail = false
    await save(w)
    expect(w.find('[role="alert"]').exists()).toBe(false)
    expect(w.emitted('saved')).toHaveLength(1)
  })

  const description = (w: VueWrapper) => (w.find('#rl-description').element as HTMLTextAreaElement).value

  it('takes the new values of a repository the user has not edited', async () => {
    serve()
    const w = await mountSettings(repo({ description: 'old' }))
    await w.setProps({ repo: repo({ description: 'from server' }) })
    expect(description(w)).toBe('from server')
    expect(saveDisabled(w)).toBe(true)
  })

  it('keeps an edit when another section saved the same repository', async () => {
    serve()
    const w = await mountSettings(repo({ description: 'old' }))
    await w.find('#rl-description').setValue('typed')
    await w.setProps({ repo: repo({ description: 'old', federated: true }) })
    expect(description(w)).toBe('typed')
    expect(saveDisabled(w)).toBe(false)
  })

  it('starts over for another repository', async () => {
    serve()
    const w = await mountSettings(repo({ description: 'old' }))
    await w.find('#rl-description').setValue('typed')
    await w.setProps({ repo: repo({ id: 'r2', name: 'other', description: 'theirs' }) })
    expect(description(w)).toBe('theirs')
    expect(saveDisabled(w)).toBe(true)
  })

  it('shows the stored value after its own save', async () => {
    serve((c) => (c.method === 'PATCH' ? json(repo({ description: 'typed' })) : undefined))
    const w = await mountSettings(repo({ description: 'old' }))
    await w.find('#rl-description').setValue(' typed ')
    await save(w)
    await w.setProps({ repo: w.emitted('saved')![0]![0] as Repository })
    expect(description(w)).toBe('typed')
    expect(saveDisabled(w)).toBe(true)
  })
})

describe('RepoSettings: proxy payload', () => {
  it('saves a proxy without touching its upstream or cache settings', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const w = await mountSettings(
      repo({ repo_type: 'proxy', format: 'maven', upstream_url: 'https://repo.example.org', upstream_username: 'svc', cache_ttl_seconds: 60 }),
    )
    await w.find('textarea').setValue('mirror')
    await save(w)
    const body = writes(calls)[0].body!
    expect(body).toMatchObject({ description: 'mirror' })
    for (const key of ['upstream_url', 'upstream_username', 'upstream_password', 'cache_ttl_seconds', 'sign_packages', 'merge_proxy_versions']) {
      expect(key in body).toBe(false)
    }
  })
})

describe('RepoSettings: group payload', () => {
  const group = (over: Partial<Repository> = {}) => repo({ name: 'all', repo_type: 'group', member_repos: ['a', 'b'], ...over })
  const candidates = () => (c: Call) =>
    c.path === '/api/v1/repositories'
      ? json({ repositories: [repo({ name: 'a' }), repo({ name: 'b' }), repo({ name: 'c' })], total: 3 })
      : c.method === 'PATCH'
        ? // An answer without the members: the editor reports the list it stored.
          json(group({ member_repos: undefined }))
        : c.method === 'PUT'
          ? json({ members: [] })
          : undefined

  it('does not touch the members endpoint when only the description changed', async () => {
    const calls = serve(candidates())
    const w = await mountSettings(group())
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect(writes(calls).map((c) => c.method)).toEqual(['PATCH'])
    expect('member_repos' in writes(calls)[0].body!).toBe(false)
    expect('upstream_url' in writes(calls)[0].body!).toBe(false)
  })

  it('saves reordered/added members through the members endpoint before the settings, and reports them', async () => {
    const calls = serve(candidates())
    const w = await mountSettings(group())
    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    await w.findAll('[data-testid="members-selected"] li')[1].findAll('button')[0].trigger('click')
    await save(w)
    expect(writes(calls).map((c) => `${c.method} ${c.path}`)).toEqual(['PUT /api/v1/repositories/all/members', 'PATCH /api/v1/repository/all'])
    expect(writes(calls)[0].body).toEqual({ member_repos: ['b', 'a', 'c'] })
    expect((w.emitted('saved')![0][0] as Repository).member_repos).toEqual(['b', 'a', 'c'])
  })

  it('a group loaded from GET /repository/{name} lists its members, and adding one keeps them in the PUT', async () => {
    // The shape the server answers for a group: the members arrive as member_repos (#609).
    const served = {
      id: 'g1',
      name: 'all',
      format: 'npm',
      repo_type: 'group',
      description: '',
      public: false,
      project: 'system',
      member_repos: ['b', 'a'],
      created_at: '2026-01-01T00:00:00Z',
      updated_at: '2026-01-01T00:00:00Z',
    }
    const calls = serve((c) => (c.path === '/api/v1/repository/all' && c.method === 'GET' ? json(served) : candidates()(c)))
    const w = await mountSettings(await getRepository('all'))
    const listed = () => w.findAll('[data-testid="members-selected"] li').map((li) => li.text())
    expect(listed()).toHaveLength(2)
    expect(listed()[0]).toContain('b')
    expect(listed()[1]).toContain('a')

    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    await save(w)
    expect(writes(calls)[0].body).toEqual({ member_repos: ['b', 'a', 'c'] })
  })

  it('removing every member is saved as an empty list', async () => {
    const calls = serve(candidates())
    const w = await mountSettings(group())
    for (let i = 0; i < 2; i++) await w.find('[data-testid="members-selected"] li').findAll('button')[2].trigger('click')
    await save(w)
    expect(writes(calls)[0].body).toEqual({ member_repos: [] })
  })

  it('picks the deploy target among the hosted members, and clears it when its member leaves', async () => {
    const calls = serve(candidates())
    const w = await mountSettings(group())
    const select = w.find('#rl-deploy-target')
    expect(select.findAll('option').map((o) => o.text())).toEqual([expect.stringContaining('read-only'), 'a', 'b'])
    await select.setValue('a')
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ deploy_target: 'a' })

    await w.findAll('[data-testid="members-selected"] li')[0].findAll('button')[2].trigger('click')
    expect((w.find('#rl-deploy-target').element as HTMLSelectElement).value).toBe('')
  })

  it('has no deploy target for a format that cannot publish through a group', async () => {
    const w = await mountSettings(group({ format: 'deb' }))
    expect(w.find('#rl-deploy-target').exists()).toBe(false)
  })

  it('reports a failed member update and does not announce a save', async () => {
    const calls = serve((c) => (c.method === 'PUT' ? json({ error: 'member c is a group' }, 400) : candidates()(c)))
    const w = await mountSettings(group())
    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    await save(w)
    expect(writes(calls)).toHaveLength(1)
    expect(w.find('[role="alert"]').text()).toBe('member c is a group')
    expect(w.emitted('saved')).toBeUndefined()
  })

  it('sends merge_proxy_versions only for admins', async () => {
    const asAdmin = serve(candidates())
    const a = await mountSettings(group(), { admin: true })
    await a.findAll('[data-row="policies"] input[type="checkbox"]')[1].setValue(true)
    await save(a)
    expect(writes(asAdmin)[0].body).toMatchObject({ merge_proxy_versions: true })

    const asMember = serve(candidates())
    const m = await mountSettings(group())
    await m.find('#rl-description').setValue('x')
    await save(m)
    expect('merge_proxy_versions' in writes(asMember)[0].body!).toBe(false)
  })
})

describe('RepoSettings: project move', () => {
  it('admins move a repository by sending the project, a cleared project means the system project', async () => {
    const calls = serve((c) => {
      if (c.path === '/api/v1/projects') return json({ projects: [{ name: 'team-a' }, { name: 'system' }], total: 2 })
      if (c.method === 'PATCH') return json(repo())
      return undefined
    })
    const w = await mountSettings(repo({ project: 'team-a' }), { admin: true })
    await w.find('#rl-project').setValue('')
    expect(saveDisabled(w)).toBe(false)
    // Back to the original project: nothing to move, nothing else changed.
    await w.find('#rl-project').setValue('team-a')
    expect(saveDisabled(w)).toBe(true)

    await w.find('#rl-project').setValue('')
    await save(w)
    expect(writes(calls)[0].body).toMatchObject({ project: 'system' })
    // The repository is in the system project now, so the first one is a move again.
    await w.find('#rl-project').setValue('team-a')
    expect(saveDisabled(w)).toBe(false)
  })

  it('does not send a project for non-admins and does not let them pick one', async () => {
    const calls = serve((c) => (c.method === 'PATCH' ? json(repo()) : undefined))
    const w = await mountSettings(repo({ project: 'team-a' }))
    expect(w.find('#rl-project').exists()).toBe(false)
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect('project' in writes(calls)[0].body!).toBe(false)
  })
})

describe('RepoSettings: usage and deletion', () => {
  it('shows package, version and size totals, and degrades when usage cannot be loaded', async () => {
    serve((c) =>
      c.path.endsWith('/usage')
        ? json({ package_count: 4, version_count: 9, size_bytes: 2048, quota: { used_bytes: 2048, limit_bytes: 4096 } })
        : undefined,
    )
    const ok = await mountSettings(repo())
    expect(ok.find('[data-testid="usage-line"]').text()).toContain('4')
    expect(ok.find('[data-testid="usage-line"]').text()).toContain('9')
    expect(ok.find('[data-testid="usage-line"]').text()).toContain('2.0 KB')

    serve((c) => (c.path.endsWith('/usage') ? json({ error: 'down' }, 500) : undefined))
    const bad = await mountSettings(repo())
    expect(bad.find('[data-testid="usage-line"]').exists()).toBe(false)
  })

  it('deletes only after the repository name is typed, with the name as explicit confirmation, then leaves to the list', async () => {
    const calls = serve((c) => (c.method === 'DELETE' ? new Response(null, { status: 204 }) : undefined))
    const w = await mountSettings(repo({ name: 'libs' }))
    const push = spyOn(router, 'push')
    await w.find('[data-testid="delete-repo"]').trigger('click')
    await flushPromises()
    const input = document.body.querySelector<HTMLInputElement>('#repo-delete-confirm')!
    expect(input).not.toBeNull()
    const confirm = [...document.body.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Delete' && b.closest('[role="dialog"]'))!
    expect(confirm.disabled).toBe(true)
    input.value = 'libs'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    expect(confirm.disabled).toBe(false)
    confirm.click()
    await flushPromises()
    const del = writes(calls)[0]
    expect(del.method).toBe('DELETE')
    expect(del.path).toBe('/api/v1/repository/libs')
    expect(del.query.get('confirm')).toBe('libs')
    expect(push).toHaveBeenCalledWith('/repos')
  })

  it.each([
    [{ trash_retention_days: null, trash_retention_effective_days: 0 }, 'deleted permanently and cannot be restored'],
    [{ trash_retention_days: 0 }, 'deleted permanently and cannot be restored'],
    [{ trash_retention_days: null, trash_retention_effective_days: 7 }, 'restore them for 7 days'],
  ])('says what a delete does under the effective trash retention %o', async (over, text) => {
    serve()
    const w = await mountSettings(repo({ name: 'libs', ...over }))
    expect(w.text()).toContain(text)
    await w.find('[data-testid="delete-repo"]').trigger('click')
    await flushPromises()
    expect(document.body.querySelector('[role="dialog"]')!.textContent).toContain(text)
  })

  it('stays on the page and toasts when the delete fails', async () => {
    serve((c) => (c.method === 'DELETE' ? json({ error: 'repository is locked' }, 409) : undefined))
    const w = await mountSettings(repo({ name: 'libs' }))
    const push = spyOn(router, 'push')
    await w.find('[data-testid="delete-repo"]').trigger('click')
    await flushPromises()
    const input = document.body.querySelector<HTMLInputElement>('#repo-delete-confirm')!
    input.value = 'libs'
    input.dispatchEvent(new Event('input', { bubbles: true }))
    await flushPromises()
    ;[...document.body.querySelectorAll('button')].find((b) => b.textContent?.trim() === 'Delete' && b.closest('[role="dialog"]'))!.click()
    await flushPromises()
    expect(push).not.toHaveBeenCalled()
    expect(useToastStore().queue.map((t) => [t.level, t.description])).toEqual([['error', 'repository is locked']])
  })
})

describe('RepoSettings: a group whose members are not in the response', () => {
  const unknown = (over: Partial<Repository> = {}) => repo({ name: 'all', repo_type: 'group', ...over })
  const members = (...names: string[]) => json({ members: names.map((name) => ({ id: name, name, format: 'npm', repo_type: 'hosted', priority: 0 })) })
  const answer = (membersAnswer: () => Response) => (c: Call) =>
    c.path === '/api/v1/repositories'
      ? json({ repositories: [repo({ name: 'a' }), repo({ name: 'b' }), repo({ name: 'c' })], total: 3 })
      : c.path === '/api/v1/repositories/all/members' && c.method === 'GET'
        ? membersAnswer()
        : c.method === 'PUT'
          ? json({ members: [] })
          : c.method === 'PATCH'
            ? json(unknown())
            : undefined
  const selected = (w: VueWrapper) => w.findAll('[data-testid="members-selected"] li').map((li) => li.text())

  it('loads the list from the members endpoint, so adding one keeps the existing members in the PUT', async () => {
    const calls = serve(answer(() => members('b', 'a')))
    const w = await mountSettings(unknown())
    expect(calls.some((c) => c.method === 'GET' && c.path === '/api/v1/repositories/all/members')).toBe(true)
    expect(selected(w)).toHaveLength(2)

    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    await save(w)
    expect(writes(calls)[0].body).toEqual({ member_repos: ['b', 'a', 'c'] })
  })

  it('says the repository catalog failed to load, and offers the candidates after a retry', async () => {
    let healthy = false
    const ok = answer(() => members('a'))
    serve((c) => (c.path === '/api/v1/repositories' && !healthy ? json({ error: 'boom' }, 500) : ok(c)))
    const w = await mountSettings(unknown())
    expect(w.find('[data-testid="catalog-failed"]').text()).toContain('boom')

    healthy = true
    await w.find('[data-testid="catalog-failed"] button').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="catalog-failed"]').exists()).toBe(false)
    expect(w.findAll('[data-testid="members-available"] li')).toHaveLength(2)
  })

  it('locks member editing with a retry while the list cannot be loaded, and unlocks after a successful retry', async () => {
    let healthy = false
    const calls = serve(answer(() => (healthy ? members('a') : json({ error: 'boom' }, 500))))
    const w = await mountSettings(unknown())
    expect(w.find('[data-testid="members-unknown"]').exists()).toBe(true)
    expect(w.find('[data-testid="members-available"]').exists()).toBe(false)
    expect(w.find('[data-testid="members-selected"]').exists()).toBe(false)

    await w.find('#rl-description').setValue('x')
    await save(w)
    expect(writes(calls).map((c) => c.method)).toEqual(['PATCH'])

    healthy = true
    await w.find('[data-testid="members-retry"]').trigger('click')
    await flushPromises()
    expect(w.find('[data-testid="members-unknown"]').exists()).toBe(false)
    expect(selected(w)).toHaveLength(1)
  })

  it('keeps the known members when the settings answer leaves them out', async () => {
    const calls = serve(answer(() => members('a')))
    const w = await mountSettings(unknown({ member_repos: ['a'] }))
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect((w.emitted('saved')![0][0] as Repository).member_repos).toEqual(['a'])

    // The parent adopts that answer; a later member edit still starts from the stored list.
    await w.setProps({ repo: w.emitted('saved')![0][0] as Repository })
    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    await save(w)
    expect(writes(calls).find((c) => c.method === 'PUT')!.body).toEqual({ member_repos: ['a', 'b'] })
  })

  it('takes the member list of the settings answer over the one it knew', async () => {
    // Another update added b since the editor loaded [a]: the PATCH answer has the current list.
    serve((c) => (c.method === 'PATCH' ? json(unknown({ member_repos: ['a', 'b'] })) : answer(() => members('a'))(c)))
    const w = await mountSettings(unknown({ member_repos: ['a'] }))
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect((w.emitted('saved')![0][0] as Repository).member_repos).toEqual(['a', 'b'])
  })

  it('drops a members GET that finishes after a newer list is known', async () => {
    let finish!: (r: Response) => void
    const late = new Promise<Response>((resolve) => (finish = resolve))
    const calls = serve(answer(() => late as unknown as Response))
    const w = await mountSettings(unknown())
    // A repository answer with the list arrives first, and the user adds b.
    await w.setProps({ repo: unknown({ member_repos: ['a'] }) })
    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    finish(members('a'))
    await flushPromises()
    expect(selected(w)).toHaveLength(2)
    await save(w)
    expect(writes(calls).find((c) => c.method === 'PUT')!.body).toEqual({ member_repos: ['a', 'b'] })
  })

  it('keeps the deploy target when the catalog fails', async () => {
    let finish!: (r: Response) => void
    const late = new Promise<Response>((resolve) => (finish = resolve))
    const calls = serve((c) => (c.path === '/api/v1/repositories' ? json({ error: 'boom' }, 500) : answer(() => late as unknown as Response)(c)))
    const w = await mountSettings(unknown({ deploy_target: 'a' }))
    finish(members('a', 'b'))
    await flushPromises()
    await w.find('#rl-description').setValue('x')
    await save(w)
    expect(writes(calls).find((c) => c.method === 'PATCH')!.body).toMatchObject({ deploy_target: 'a' })
  })

  it('keeps the list it knew when the parent passes a repository without members', async () => {
    const calls = serve(answer(() => members()))
    const w = await mountSettings(unknown({ member_repos: ['a'] }))
    await w.setProps({ repo: unknown({ description: 'fresh' }) })
    expect(selected(w)).toHaveLength(1)
    await w.findAll('[data-testid="members-available"] button')[0].trigger('click')
    await save(w)
    expect(writes(calls).find((c) => c.method === 'PUT')!.body).toEqual({ member_repos: ['a', 'b'] })
  })
})

describe('RepoSettings: registry garbage collection', () => {
  it.each([
    ['a global admin of a hosted docker repository', { format: 'docker' }, true, true],
    ['a non-admin maintainer', { format: 'docker', permissions: { admin: true } }, false, false],
    ['another format', { format: 'npm' }, true, false],
    ['a proxy', { format: 'docker', repo_type: 'proxy' }, true, false],
    ['a group', { format: 'docker', repo_type: 'group', member_repos: [] }, true, false],
  ] as [string, Partial<Repository>, boolean, boolean][])('%s', async (_name, over, admin, shown) => {
    serve()
    const w = await mountSettings(repo(over), { admin })
    expect(w.find('[data-testid="gc-preview"]').exists()).toBe(shown)
  })
})

describe('RepoSettings: proxy cache retention', () => {
  const proxy = () => repo({ repo_type: 'proxy', upstream_url: 'https://registry.example.org' })

  it('previews the typed values without saving them', async () => {
    const calls = serve((c) => (c.path.endsWith('/proxy-cache/retention/dry-run') ? json({ files: 3, bytes: 2048 }) : undefined))
    const w = await mountSettings(proxy())
    await w.find('[data-row="retention"] button').trigger('click')
    await w.find('#rl-cache-max-idle').setValue('90')
    await w.find('[data-testid="cache-preview"]').trigger('click')
    await flushPromises()
    expect(writes(calls)).toEqual([
      expect.objectContaining({
        method: 'POST',
        path: '/api/v1/repositories/libs/proxy-cache/retention/dry-run',
        body: { cache_max_age_days: null, cache_max_idle_days: 90 },
      }),
    ])
    expect(w.find('[data-testid="cache-preview-result"]').text()).toContain('3 files')
  })

  it('a hosted repository offers no cache retention', async () => {
    const w = await mountSettings(repo())
    await w.find('[data-row="retention"] button').trigger('click')
    expect(w.find('[data-testid="cache-retention"]').exists()).toBe(false)
  })
})
