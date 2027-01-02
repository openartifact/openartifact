// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

const VENDORS: Record<string, string> = { alpine: 'Alpine', amzn: 'Amazon Linux', debian: 'Debian', fedora: 'Fedora', rhel: 'RHEL', ubuntu: 'Ubuntu' }

/** The name of a distribution release as the API writes it: "debian-12" is "Debian 12". */
export function distroLabel(distro: string): string {
  const [vendor = '', ...release] = distro.split('-')
  const name = VENDORS[vendor]
  return name ? `${name} ${release.join('-')}`.trim() : distro
}
