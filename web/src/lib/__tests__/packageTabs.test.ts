// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { resolveTab } from '../../composables/useUrlTab'
import { PACKAGE_TABS, packageTabDefs } from '../packageTabs'

describe('packageTabDefs', () => {
  const tabs = packageTabDefs({ canSeeActivity: true, canSeeSbom: true, versionCount: 12, fileCount: 3, securityFlag: '2 critical' })

  it('lists every tab and opens the overview, for an image its layers', () => {
    expect(tabs.map((tab) => tab.id)).toEqual([...PACKAGE_TABS])
    expect(resolveTab(tabs, undefined)).toBe('overview')
    expect(resolveTab(packageTabDefs({ canSeeActivity: true, canSeeSbom: true, canSeeLayers: true }), undefined)).toBe('layers')
  })

  it('carries the counts and the security flag on their tabs only', () => {
    expect(tabs.find((tab) => tab.id === 'versions')!.count).toBe(12)
    expect(tabs.find((tab) => tab.id === 'files')!.count).toBe(3)
    expect(tabs.find((tab) => tab.id === 'security')!.flag).toBe('2 critical')
    expect(tabs.find((tab) => tab.id === 'sbom')!.count).toBeUndefined()
  })

  it('hides activity from people who cannot read it', () => {
    expect(packageTabDefs({ canSeeActivity: false, canSeeSbom: true }).find((tab) => tab.id === 'activity')!.hidden).toBe(true)
    expect(tabs.find((tab) => tab.id === 'activity')!.hidden).toBe(false)
  })

  it('hides the SBOM tab from everyone but admins, whom the server serves it to', () => {
    expect(packageTabDefs({ canSeeActivity: true, canSeeSbom: false }).find((tab) => tab.id === 'sbom')!.hidden).toBe(true)
    expect(tabs.find((tab) => tab.id === 'sbom')!.hidden).toBe(false)
  })
})

it('shows the attestations tab for docker images only', () => {
  const find = (docker?: boolean) => packageTabDefs({ canSeeActivity: true, canSeeSbom: true, canSeeAttestations: docker }).find((tab) => tab.id === 'attestations')!
  expect(find(true).hidden).toBe(false)
  expect(find(false).hidden).toBe(true)
  expect(find().hidden).toBe(true)
})

it('shows the dependents tab for maven repositories only', () => {
  const find = (maven?: boolean) => packageTabDefs({ canSeeActivity: true, canSeeSbom: true, canSeeDependents: maven }).find((tab) => tab.id === 'dependents')!
  expect(find(true).hidden).toBe(false)
  expect(find(false).hidden).toBe(true)
  expect(find().hidden).toBe(true)
})

describe('tab resolution', () => {
  const tabs = packageTabDefs({ canSeeActivity: false, canSeeSbom: true })

  it('opens the tab the URL names', () => {
    expect(resolveTab(tabs, 'files')).toBe('files')
    expect(resolveTab(tabs, 'sbom')).toBe('sbom')
  })

  it('resolves unknown, legacy and hidden tabs to overview', () => {
    expect(resolveTab(tabs, undefined)).toBe('overview')
    expect(resolveTab(tabs, 'properties')).toBe('overview')
    expect(resolveTab(tabs, 'activity')).toBe('overview')
    expect(resolveTab(tabs, ['nope', 'files'])).toBe('overview')
  })
})
