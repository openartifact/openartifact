// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn, type Mock } from 'bun:test'
import { mount, flushPromises, type VueWrapper } from '@vue/test-utils'
import { createPinia, setActivePinia } from 'pinia'
import { createMemoryHistory, createRouter } from 'vue-router'
import ProjectHomePage from '../ProjectHomePage.vue'
import { useSessionStore, type User } from '../../stores/session'

const json = (body: unknown, status = 200): Response =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

const REPOS = {
  repositories: [
    { id: 'r1', name: 'web-deb', format: 'deb', repo_type: 'hosted', public: false, created_at: '2026-01-02T00:00:00Z' },
    { id: 'r2', name: 'web-npm', format: 'npm', repo_type: 'proxy', public: true, created_at: '2026-01-01T00:00:00Z' },
  ],
  total: 2,
  page: 1,
  limit: 20,
}
const MEMBERS = {
  members: [
    { id: 'm1', user_id: 'u1', username: 'ann', role: 'owner', created_at: '2026-01-01T00:00:00Z' },
    { id: 'm2', user_id: 'u2', username: 'bob', role: 'developer', created_at: '2026-01-01T00:00:00Z' },
  ],
}
const GROUPS = { groups: [{ group_id: 'g1', group_name: 'devs', role: 'developer', created_at: '2026-01-01T00:00:00Z' }] }

const ACTIVITY = {
  data: [
    { id: 'e1', timestamp: '2026-01-02T03:04:05Z', action: 'project.member_added', actor: 'ann', message: 'added bob to alpha' },
  ],
  per_page: 25,
  has_more: false,
}

function project(my_role: string, extra: Record<string, unknown> = {}) {
  return {
    id: 'p1',
    name: 'alpha',
    display_name: 'Alpha Team',
    description: 'The alpha project',
    owner_id: 'u1',
    my_role,
    repository_count: 2,
    ...extra,
  }
}

let fetchSpy: Mock<typeof fetch>

/** Answers the project endpoints; `status` makes the project fetch itself fail. */
async function mountPage(opts: { role?: string; status?: number; accessFails?: () => boolean; query?: string; user?: Partial<User>; reposReply?: (url: URL) => Response | Promise<Response> } = {}) {
  setActivePinia(createPinia())
  useSessionStore().user = (opts.user ?? { id: 'u', username: 'ann' }) as User
  fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = new URL(String(input), 'http://localhost')
    const path = url.pathname
    if (path === '/api/v1/projects/alpha') {
      return opts.status ? json({ error: 'nope' }, opts.status) : json(project(opts.role ?? 'viewer'))
    }
    if (path.endsWith('/repositories')) return opts.reposReply?.(url) ?? json(REPOS)
    if (path.endsWith('/members')) return opts.accessFails?.() ? json({ error: 'boom' }, 500) : json(MEMBERS)
    if (path.endsWith('/groups')) return json(GROUPS)
    if (path.endsWith('/activity')) return json(ACTIVITY)
    return json({}, 404)
  })
  const router = createRouter({
    history: createMemoryHistory(),
    routes: [
      { path: '/projects', component: { template: '<div />' } },
      { path: '/projects/:project', component: ProjectHomePage },
      { path: '/repos/:name', component: { template: '<div />' } },
      { path: '/settings/tokens', component: { template: '<div />' } },
    ],
  })
  await router.push(`/projects/alpha${opts.query ?? ''}`)
  await router.isReady()
  const wrapper = mount(ProjectHomePage, { global: { plugins: [router] } })
  await flushPromises()
  return { wrapper, router }
}

const tabLabels = (w: VueWrapper) =>
  w.findAll('[role="tab"]').map((a) => a.text().replace(/\s*\d+$/, ''))

describe('ProjectHomePage', () => {
  it('shows the overview: facts, counts and recent repositories', async () => {
    const { wrapper } = await mountPage({ role: 'viewer' })
    expect(wrapper.find('h1').text()).toBe('Alpha Team')
    const facts = wrapper.find('[data-testid="project-facts"]')
    expect(facts.text()).toContain('alpha')
    expect(facts.find('[data-testid="fact-repositories"]').text()).toBe('2')
    expect(facts.find('[data-testid="fact-members"]').text()).toBe('2')
    expect(wrapper.text()).toContain('web-deb')
    expect(wrapper.text()).toContain('web-npm')
  })

  it('does not present a failed access load as an empty project, and retries it', async () => {
    let failing = true
    const { wrapper, router } = await mountPage({ accessFails: () => failing })
    expect(wrapper.find('[data-testid="fact-members"]').text()).toBe('—')
    failing = false
    await router.push('/projects/alpha?tab=members')
    await flushPromises()
    await wrapper.find('[data-testid="access-retry"]').trigger('click')
    await flushPromises()
    await router.push('/projects/alpha')
    await flushPromises()
    expect(wrapper.find('[data-testid="fact-members"]').text()).toBe('2')
  })

  it('lists every section for a viewer and has no tokens tab', async () => {
    const { wrapper } = await mountPage({ role: 'viewer' })
    expect(tabLabels(wrapper)).toEqual(['Overview', 'Repositories', 'Members & groups', 'Activity', 'Usage & quota', 'Settings'])
  })

  it('shows the activity tab for a viewer, newest first', async () => {
    const { wrapper } = await mountPage({ role: 'viewer', query: '?tab=activity' })
    const rows = wrapper.findAll('[data-testid="activity-row"]')
    expect(rows).toHaveLength(1)
    expect(rows[0]!.text()).toContain('project.member_added')
    expect(rows[0]!.text()).toContain('added bob to alpha')
    expect(fetchSpy.mock.calls.map((c) => String(c[0]))).toContain('/api/v1/projects/alpha/activity?per_page=25')
  })

  it('shows the repositories tab as a paginated table linking to /repos/:name', async () => {
    const { wrapper } = await mountPage({ role: 'viewer', query: '?tab=repositories' })
    const rows = wrapper.findAll('#' + wrapper.get('[role="tabpanel"]:not([style*="none"])').attributes('id') + ' tbody tr')
    expect(rows).toHaveLength(2)
    expect(rows[0]!.find('a').attributes('href')).toBe('/repos/web-deb')
    expect(rows[0]!.text()).toContain('Deb')
    expect(rows[1]!.text()).toContain('Public')
    expect(wrapper.text()).toContain('2 of 2')
    expect(fetchSpy.mock.calls.map((c) => String(c[0]))).toContain('/api/v1/projects/alpha/repositories?page=1&limit=20')
  })

  for (const failSecondPage of [false, true]) {
    it(`keeps recent repositories independent of page two (failure: ${failSecondPage})`, async () => {
      const repos = Array.from({ length: 25 }, (_, i) => ({ ...REPOS.repositories[0], id: `r${i}`, name: `repo-${i}` }))
      const { wrapper, router } = await mountPage({ reposReply: (url) => {
        const page = Number(url.searchParams.get('page') ?? 1)
        const limit = Number(url.searchParams.get('limit') ?? 20)
        if (page === 2 && failSecondPage) return json({ error: 'boom' }, 500)
        return json({ repositories: repos.slice((page - 1) * limit, page * limit), total: repos.length, page, limit })
      } })
      const recent = () => wrapper.findAll('section[aria-label="Recent repositories"] li a').map((a) => a.text())
      expect(recent()).toEqual(repos.slice(0, 5).map((r) => r.name))
      await router.push('/projects/alpha?tab=repositories')
      await flushPromises()
      await wrapper.findAll('button').find((b) => b.text() === 'Next')!.trigger('click')
      await flushPromises()
      if (failSecondPage) expect(wrapper.text()).toContain('Failed to load repositories')
      else expect(wrapper.text()).toContain('repo-20')
      await router.push('/projects/alpha')
      await flushPromises()
      expect(recent()).toEqual(repos.slice(0, 5).map((r) => r.name))
      expect(wrapper.get('section[aria-label="Recent repositories"]').text()).not.toContain('Failed to load repositories')
      wrapper.unmount()
    })
  }

  it('retries a failed recent-repositories request independently of the table', async () => {
    let failRecent = true
    const { wrapper, router } = await mountPage({ reposReply: (url) =>
      url.searchParams.get('limit') === '5' && failRecent ? json({ error: 'boom' }, 500) : json(REPOS) })
    const section = () => wrapper.get('section[aria-label="Recent repositories"]')
    expect(section().get('[role="alert"]').text()).toBe('Failed to load repositories')
    await router.push('/projects/alpha?tab=repositories')
    await flushPromises()
    expect(wrapper.text()).toContain('web-deb')
    await router.push('/projects/alpha')
    await flushPromises()
    failRecent = false
    await section().get('button').trigger('click')
    await flushPromises()
    expect(section().text()).toContain('web-deb')
    expect(section().find('[role="alert"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('falls back to the overview for an unknown ?tab=', async () => {
    const { wrapper } = await mountPage({ role: 'viewer', query: '?tab=bogus' })
    expect(wrapper.find('[data-testid="project-facts"]').exists()).toBe(true)
  })

  describe('members tab by role', () => {
    it('is read-only for a viewer', async () => {
      const { wrapper } = await mountPage({ role: 'viewer', query: '?tab=members' })
      expect(wrapper.findAll('[data-testid="member-row"]')).toHaveLength(2)
      expect(wrapper.find('[data-testid="member-row"]').text()).toContain('ann')
      expect(wrapper.find('[data-testid="member-add"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="group-attach"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="members-readonly"]').exists()).toBe(true)
      expect(wrapper.find('table select').exists()).toBe(false)
    })

    it('is read-only for a developer', async () => {
      const { wrapper } = await mountPage({ role: 'developer', query: '?tab=members' })
      expect(wrapper.find('[data-testid="member-add"]').exists()).toBe(false)
    })

    it('offers add, attach and role changes to a maintainer', async () => {
      const { wrapper } = await mountPage({ role: 'maintainer', query: '?tab=members' })
      expect(wrapper.find('[data-testid="member-add"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="group-attach"]').exists()).toBe(true)
      expect(wrapper.findAll('table')[0]!.findAll('select')).toHaveLength(2)
    })
  })

  describe('settings tab by role', () => {
    it('is read-only for a maintainer and shows the policy as managed by a global admin', async () => {
      const { wrapper } = await mountPage({ role: 'maintainer', query: '?tab=settings' })
      expect(wrapper.find('[data-testid="project-edit"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="project-readonly"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="project-danger"]').exists()).toBe(false)
      expect(wrapper.find('[data-testid="project-policy"]').text()).toContain('managed by a global admin')
      expect(wrapper.find('[data-testid="project-policy"] a').exists()).toBe(false)
    })

    it('lets an owner edit the details with PATCH and delete the project', async () => {
      const { wrapper } = await mountPage({ role: 'owner', query: '?tab=settings' })
      expect(wrapper.find('[data-testid="project-edit"]').exists()).toBe(true)
      expect(wrapper.find('[data-testid="project-danger"]').exists()).toBe(true)

      const input = wrapper.find('#project-display-name')
      await input.setValue('Alpha Renamed')
      await wrapper.find('[data-testid="project-edit"]').trigger('submit')
      await flushPromises()
      const patch = fetchSpy.mock.calls.find((c) => (c[1] as RequestInit | undefined)?.method === 'PATCH')!
      expect(String(patch[0])).toBe('/api/v1/projects/alpha')
      expect(JSON.parse((patch[1] as RequestInit).body as string)).toEqual({
        display_name: 'Alpha Renamed',
        description: 'The alpha project',
      })
    })

    it('lets admins edit the policy in a drawer', async () => {
      const { wrapper } = await mountPage({
        role: 'owner',
        query: '?tab=settings',
        user: { id: 'a', username: 'root', is_admin: true },
      })
      expect(wrapper.find('[data-testid="edit-policy"]').exists()).toBe(true)
    })

    it('does not offer the policy editor to project owners who are not admins', async () => {
      const { wrapper } = await mountPage({ role: 'owner', query: '?tab=settings' })
      expect(wrapper.find('[data-testid="edit-policy"]').exists()).toBe(false)
    })

    it('links project tokens to the token settings instead of a tab', async () => {
      const { wrapper } = await mountPage({ role: 'owner', query: '?tab=settings' })
      expect(wrapper.get('[data-testid="project-tokens-link"] a').attributes('href')).toBe('/settings/tokens?type=project&project=alpha')
    })
  })

  it('shows the not-found state for 404', async () => {
    const { wrapper } = await mountPage({ status: 404 })
    expect(wrapper.text()).toContain('Project not found')
    expect(wrapper.find('[role="tablist"]').exists()).toBe(false)
  })

  it('shows the forbidden state for 403', async () => {
    const { wrapper } = await mountPage({ status: 403 })
    expect(wrapper.text()).toContain('Access denied')
  })

  it('offers a retry for other failures', async () => {
    const { wrapper } = await mountPage({ status: 500 })
    expect(wrapper.text()).toContain('Failed to load the project')
    expect(wrapper.text()).toContain('Retry')
  })
})
