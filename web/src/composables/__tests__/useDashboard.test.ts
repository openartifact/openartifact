// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { mount, flushPromises } from '@vue/test-utils'
import { defineComponent, h } from 'vue'
import { createPinia, setActivePinia } from 'pinia'
import { useSessionStore, type User } from '../../stores/session'
import { useDashboard } from '../useDashboard'

describe('useDashboard project total', () => {
  for (const admin of [false, true]) {
    it(`counts the caller's visible projects (administrator: ${admin})`, async () => {
      setActivePinia(createPinia())
      useSessionStore().user = { id: 'actor', username: 'viewer', is_admin: admin } as User
      const fetchSpy = spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
        const path = String(input)
        if (path === '/api/v1/projects?all=true' || path === '/api/v1/projects') {
          const projects = path.endsWith('?all=true') ? [{ name: 'mine' }, { name: 'other-team' }] : [{ name: 'mine' }]
          return new Response(JSON.stringify({ projects, can_create: admin }), { headers: { 'Content-Type': 'application/json' } })
        }
        return new Response(JSON.stringify({ error: 'fixture only' }), { status: 403, headers: { 'Content-Type': 'application/json' } })
      })
      const w = mount(defineComponent({ setup() {
        const dashboard = useDashboard()
        return () => h('div', String(dashboard.totals.value.projects ?? ''))
      } }))
      try {
        await flushPromises()
        expect(w.text()).toBe(admin ? '2' : '1')
        const requests = fetchSpy.mock.calls.map((c) => String(c[0])).filter((path) => path === '/api/v1/projects' || path.startsWith('/api/v1/projects?'))
        expect(requests).toEqual([admin ? '/api/v1/projects?all=true' : '/api/v1/projects'])
      } finally {
        w.unmount()
        fetchSpy.mockRestore()
      }
    })
  }
})
