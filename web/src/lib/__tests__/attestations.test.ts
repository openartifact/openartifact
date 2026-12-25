// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from 'bun:test'
import { formToTrust, imageDigests, imageInRepo, predicateLabel, subjectDigest, trustToForm } from '../attestations'

const HEX = 'a'.repeat(64)

describe('predicateLabel', () => {
  it('maps the known predicate types', () => {
    expect(predicateLabel('https://slsa.dev/provenance/v0.2')).toBe('provenance')
    expect(predicateLabel('https://slsa.dev/provenance/v1')).toBe('provenance')
    expect(predicateLabel('https://sigstore.dev/cosign/sign/v1')).toBe('signature')
    expect(predicateLabel('https://spdx.dev/Document')).toBe('sbom')
    expect(predicateLabel('https://cyclonedx.org/bom')).toBe('sbom')
  })
  it('leaves anything else raw', () => {
    expect(predicateLabel('https://example.com/custom/v1')).toBe('other')
    expect(predicateLabel(undefined)).toBe('other')
  })
})

describe('imageInRepo', () => {
  it('takes the repository off the front, once', () => {
    expect(imageInRepo('docker-demo', 'docker-demo/app')).toBe('app')
    expect(imageInRepo('docker-demo', 'docker-demo/team/app')).toBe('team/app')
    expect(imageInRepo('app', 'app/app/app')).toBe('app/app')
  })
  it('is empty for the default image', () => {
    expect(imageInRepo('docker-demo', 'docker-demo')).toBe('')
  })
  it('leaves a name without the repository as it is', () => {
    expect(imageInRepo('docker', 'docker-demo/app')).toBe('docker-demo/app')
  })
})

describe('subjectDigest', () => {
  it('accepts sha256 digests with or without the prefix', () => {
    expect(subjectDigest(HEX)).toBe(`sha256:${HEX}`)
    expect(subjectDigest(`sha256:${HEX}`)).toBe(`sha256:${HEX}`)
  })
  it('rejects anything else', () => {
    expect(subjectDigest('abc')).toBeNull()
    expect(subjectDigest(undefined)).toBeNull()
  })
})

describe('trust form', () => {
  it('round-trips a full configuration', () => {
    const cfg = {
      keys: ['KEY'],
      fulcio: { roots: ['ROOT'], identities: [{ issuer: 'https://i', subject: 'me@x' }, { issuer: 'https://j', subject_regexp: '^a.*$' }] },
      require_verified_provenance: true,
    }
    expect(formToTrust(trustToForm(cfg))).toEqual(cfg)
  })
  it('omits fulcio when unset and drops blank entries', () => {
    const form = trustToForm({ keys: [], require_verified_provenance: false })
    form.keys = ['  K  ', ' ']
    form.roots = ['']
    form.identities = [{ issuer: '', match: 'subject', value: '' }]
    expect(formToTrust(form)).toEqual({ keys: ['K'], require_verified_provenance: false })
  })
  it('keeps half a fulcio block so the server can say what is missing', () => {
    const form = trustToForm({ keys: [], require_verified_provenance: false })
    form.roots = ['ROOT']
    expect(formToTrust(form).fulcio).toEqual({ roots: ['ROOT'], identities: [] })
  })
})

describe('imageDigests', () => {
  it('gives the manifest digests of a docker version, once each', () => {
    const files = [{ sha256: HEX }, { sha256: `sha256:${HEX}` }, { sha256: 'b'.repeat(64) }, { sha256: 'not-a-digest' }]
    expect(imageDigests('docker', files)).toEqual([`sha256:${HEX}`, `sha256:${'b'.repeat(64)}`])
  })

  it('takes the digest from the filename, also when the manifest blob hash is empty', () => {
    expect(imageDigests('docker', [{ filename: `sha256:${HEX}`, sha256: '' }])).toEqual([`sha256:${HEX}`])
    expect(imageDigests('docker', [{ filename: `sha256:${HEX}`, sha256: 'b'.repeat(64) }])).toEqual([`sha256:${HEX}`])
  })

  it('falls back to the hash when the filename is not a digest', () => {
    expect(imageDigests('docker', [{ filename: 'library/alpine/manifests/3', sha256: HEX }])).toEqual([`sha256:${HEX}`])
  })

  it('gives nothing for other formats', () => {
    expect(imageDigests('deb', [{ sha256: HEX }])).toEqual([])
  })
})
