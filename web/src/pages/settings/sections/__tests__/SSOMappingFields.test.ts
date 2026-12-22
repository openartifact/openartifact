// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect, spyOn } from 'bun:test'
import { flushPromises, mount } from '@vue/test-utils'
import { reactive } from 'vue'
import { buildSSOConfig, emptyForm, formFromProvider } from '../../../../lib/ssoProviderForm'
import type { SSOProvider } from '../../../../api/sso'
import SSOMappingFields from '../SSOMappingFields.vue'

async function mountFields(opts: { status?: number; form?: ReturnType<typeof emptyForm> } = {}) {
  spyOn(globalThis, 'fetch').mockImplementation((async (input: RequestInfo | URL) => {
    if (opts.status) return new Response('{"error":"boom"}', { status: opts.status })
    const data = String(input).startsWith('/api/v1/groups') ? [{ id: 'g', name: 'devs' }] : [{ id: 't', name: 'admin-all' }]
    return new Response(JSON.stringify({ data }), { status: 200 })
  }) as never)
  const form = reactive(opts.form ?? emptyForm())
  const wrapper = mount(SSOMappingFields, { props: { modelValue: form } })
  await flushPromises()
  return { form, wrapper }
}

const stored = (over: Partial<SSOProvider>): SSOProvider => ({
  id: '1', slug: 'corp', kind: 'saml', display_name: 'Corp', enabled: true, icon: '', resolved_icon: 'saml', callback_url: '',
  auto_provision_users: true, link_by_email: false, created_at: '', updated_at: '', ...over,
})

describe('SSOMappingFields', () => {
  it('adds a group and a permission mapping that end up in the saved body', async () => {
    const { form, wrapper } = await mountFields()
    const add = wrapper.findAll('button')
    await add[0]!.trigger('click')
    await add[1]!.trigger('click')
    await wrapper.get('[aria-label="IdP group 1"]').setValue('guid-1')
    await wrapper.get('input[aria-label="Local group 1"][maxlength]').setValue('devs')
    await wrapper.get('[data-testid="sso-permission-row"] input').setValue('devs')
    await wrapper.get('select').setValue('admin-all')
    form.oidc_config.client_secret = 's'
    expect(buildSSOConfig(form, null)).toMatchObject({ config: { group_mapping: { 'guid-1': 'devs' }, permission_mapping: { devs: 'admin-all' } } })
  })

  it('removing the last row saves an empty map, so the server clears it', async () => {
    const provider = stored({ group_mapping: { a: 'devs' } })
    const form = formFromProvider(provider)
    expect(buildSSOConfig(form, provider)).not.toHaveProperty('config.group_mapping')
    const { wrapper } = await mountFields({ form })
    await wrapper.get('[aria-label="Remove mapping: a"]').trigger('click')
    expect(buildSSOConfig(form, provider)).toMatchObject({ config: { group_mapping: {} } })
  })

  it('keeps a stored target that no longer exists selected', async () => {
    const { wrapper } = await mountFields({ form: formFromProvider(stored({ group_mapping: { a: 'devs' }, permission_mapping: { devs: 'gone' } })) })
    expect(wrapper.get<HTMLSelectElement>('select').element.value).toBe('gone')
    expect(wrapper.get('select').text()).toContain('gone (not found)')
  })

  it('lets the target be typed when the targets cannot be loaded', async () => {
    const { wrapper } = await mountFields({ status: 500, form: formFromProvider(stored({ permission_mapping: { devs: 'publish' } })) })
    expect(wrapper.find('select').exists()).toBe(false)
    expect(wrapper.get<HTMLInputElement>('[aria-label="Permission target 1"]').element.value).toBe('publish')
    expect(wrapper.get('[data-testid="sso-mapping-unreachable"]').text()).toContain('devs')
  })

  it('warns about auto-provisioning without a mapping and explains the Entra group IDs', async () => {
    const { form, wrapper } = await mountFields()
    expect(wrapper.find('[data-testid="sso-mapping-none"]').exists()).toBe(false)
    form.auto_provision_users = true
    form.oidc_config.issuer = 'https://login.microsoftonline.com/tenant/v2.0'
    await flushPromises()
    expect(wrapper.find('[data-testid="sso-mapping-none"]').exists()).toBe(true)
    expect(wrapper.get('[data-testid="sso-mapping-vendor-hint"]').text()).toContain('GUID')
  })
})
