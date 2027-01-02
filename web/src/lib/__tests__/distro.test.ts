// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { expect, it } from 'bun:test'
import { distroLabel } from '../distro'

it.each([
  ['debian-12', 'Debian 12'],
  ['ubuntu-24.04', 'Ubuntu 24.04'],
  ['alpine-edge', 'Alpine edge'],
  ['amzn-2023', 'Amazon Linux 2023'],
  ['other-1', 'other-1'],
])('%s is %s', (distro, want) => {
  expect(distroLabel(distro)).toBe(want)
})
