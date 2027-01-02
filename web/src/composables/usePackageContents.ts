// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { computed, ref, shallowRef, watch } from 'vue'
import { getPackageContents, type PackageContents } from '../api/contents'
import { getVulnScan, listVulnScans, type VulnScan } from '../api/security'
import { packageFindings } from '../lib/packageContents'

interface Source {
  repo: () => string
  /** Id of the stored file shown; empty while unknown. */
  fileId: () => string
  /** Scan results are served to admins only. */
  admin: () => boolean
}

const message = (err: unknown): string => (err instanceof Error ? err.message : String(err))

/** The files inside one package file, and the vulnerabilities its scans found. */
export function usePackageContents(source: Source) {
  const contents = shallowRef<PackageContents | null>(null)
  const loading = ref(false)
  const error = ref('')
  const scans = shallowRef<VulnScan[]>([])
  const scansLoading = ref(false)
  const scansError = ref('')
  const findings = computed(() => packageFindings(scans.value, contents.value?.files ?? []))

  let generation = 0

  async function loadFiles(mine: number): Promise<void> {
    loading.value = true
    try {
      const got = await getPackageContents(source.repo(), source.fileId())
      if (mine === generation) contents.value = got
    } catch (err) {
      if (mine === generation) error.value = message(err)
    } finally {
      if (mine === generation) loading.value = false
    }
  }

  async function loadScans(mine: number): Promise<void> {
    scansLoading.value = true
    try {
      const found = await listVulnScans(source.repo(), [source.fileId()])
      const full = await Promise.all(found.map((s) => getVulnScan(source.repo(), s.id)))
      if (mine === generation) scans.value = full
    } catch (err) {
      if (mine === generation) scansError.value = message(err)
    } finally {
      if (mine === generation) scansLoading.value = false
    }
  }

  async function load(): Promise<void> {
    const mine = ++generation
    contents.value = null
    scans.value = []
    error.value = ''
    scansError.value = ''
    loading.value = false
    scansLoading.value = false
    if (!source.fileId()) return
    await Promise.all([loadFiles(mine), source.admin() ? loadScans(mine) : undefined])
  }

  watch(() => [source.repo(), source.fileId(), source.admin()], load, { immediate: true })

  return { contents, loading, error, scans, scansLoading, scansError, findings, load }
}
