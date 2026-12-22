// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, it, expect } from 'bun:test'
import { groupSources, mappedGroups, mappingFrom, provisionsWithoutGroups, unreachableGroups } from '../ssoMappings'

describe('mappingFrom', () => {
  it('trims both sides and drops blank rows', () => {
    expect(mappingFrom([{ from: ' guid ', to: 'devs ' }, { from: '', to: ' ' }])).toEqual({ map: { guid: 'devs' } })
  })

  it('refuses a half-filled row and a key mapped twice', () => {
    expect(mappingFrom([{ from: 'guid', to: '' }])).toEqual({ error: 'mappingIncomplete' })
    expect(mappingFrom([{ from: '', to: 'devs' }])).toEqual({ error: 'mappingIncomplete' })
    expect(mappingFrom([{ from: 'a', to: 'x' }, { from: 'a ', to: 'y' }])).toEqual({ error: 'mappingDuplicate' })
  })

  it('keeps stored text exactly as sign-in matches it', () => {
    expect(mappingFrom([{ from: ' team ', to: 'devs' }, { from: ' new ', to: 'ops' }], { ' team ': 'devs' })).toEqual({ map: { ' team ': 'devs', new: 'ops' } })
  })

  it('keeps a group named like an object property', () => {
    const built = mappingFrom([{ from: '__proto__', to: 'devs' }])
    expect('map' in built && Object.entries(built.map)).toEqual([['__proto__', 'devs']])
  })
})

describe('mapping views', () => {
  const corp = { display_name: 'Corp', group_mapping: { g1: 'devs', g2: 'ops', g3: 'devs' }, permission_mapping: { devs: 'publish' } }

  it('joins IdP group, local group and permission target', () => {
    expect(mappedGroups(corp)).toEqual([
      { idpGroup: 'g1', localGroup: 'devs', target: 'publish' },
      { idpGroup: 'g2', localGroup: 'ops', target: undefined },
      { idpGroup: 'g3', localGroup: 'devs', target: 'publish' },
    ])
  })

  it('does not take an object property for a target', () => {
    expect(mappedGroups({ group_mapping: { g: 'constructor' }, permission_mapping: { devs: 'x' } })[0]?.target).toBeUndefined()
  })

  it('lists every provider and IdP group that feeds a local group', () => {
    const github = { display_name: 'GitHub', group_mapping: { 'acme/dev': 'devs' } }
    expect(groupSources([corp, github, { display_name: 'Empty' }], 'devs')).toEqual(['Corp: g1', 'Corp: g3', 'GitHub: acme/dev'])
    expect(groupSources([corp], 'admins')).toEqual([])
  })

  it('finds permission rows no IdP group leads to', () => {
    expect(unreachableGroups([{ from: 'g1', to: 'devs' }], [{ from: 'devs', to: 'a' }, { from: 'ops', to: 'b' }, { from: '', to: '' }])).toEqual(['ops'])
  })

  it('warns only when users are created without a group mapping', () => {
    expect(provisionsWithoutGroups({ auto_provision_users: true })).toBe(true)
    expect(provisionsWithoutGroups({ auto_provision_users: false })).toBe(false)
    expect(provisionsWithoutGroups({ auto_provision_users: true, group_mapping: { a: 'b' } })).toBe(false)
  })
})
