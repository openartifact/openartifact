// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { computed, ref, shallowRef, watch } from 'vue'
import { getImage, listImagePackages, type ImageDetail, type ImagePackageList } from '../api/images'
import { getVulnScan, listVulnScans, type VulnScan } from '../api/security'
import { countByLayer, imageFindings, layerNumbers, pickPlatform } from '../lib/imageLayers'

interface Source {
  repo: () => string
  /** `sha256:<hex>` of the manifest or index the tag points at; null when unknown. */
  digest: () => string | null
  /** Packages and scan results are served to admins only. */
  contents: () => boolean
  /** Platform to show first (`os/arch`), if the image has it. */
  platform?: () => unknown
}

const message = (err: unknown): string => (err instanceof Error ? err.message : String(err))

/** The layers of one image, the packages and vulnerabilities in it, and the platform shown of a multi-platform one. */
export function useImageLayers(source: Source) {
  const index = shallowRef<ImageDetail | null>(null)
  const image = shallowRef<ImageDetail | null>(null)
  /** Digest of the platform asked for, also when it could not be loaded (a proxy may have cached only another one). */
  const platform = ref('')
  const loading = ref(false)
  const error = ref('')
  const packages = shallowRef<ImagePackageList | null>(null)
  const scans = shallowRef<VulnScan[]>([])
  const contentsLoading = ref(false)
  const contentsError = ref('')

  const platforms = computed(() => index.value?.platforms ?? [])
  const findings = computed(() => imageFindings(scans.value, packages.value?.packages ?? []))
  const counts = computed(() => countByLayer(findings.value))
  const numbers = computed(() => layerNumbers(image.value?.steps ?? []))

  let generation = 0
  async function loadContents(digest: string, mine: number): Promise<void> {
    if (!source.contents()) return
    contentsLoading.value = true
    try {
      const [listed, found] = await Promise.all([listImagePackages(source.repo(), digest), listVulnScans(source.repo(), [digest])])
      const full = await Promise.all(found.map((s) => getVulnScan(source.repo(), s.id)))
      if (mine !== generation) return
      packages.value = listed
      scans.value = full
    } catch (err) {
      if (mine === generation) contentsError.value = message(err)
    } finally {
      if (mine === generation) contentsLoading.value = false
    }
  }

  async function show(digest: string | null, asIndex: boolean): Promise<void> {
    const mine = ++generation
    if (asIndex) index.value = null
    image.value = null
    platform.value = asIndex ? '' : (digest ?? '')
    packages.value = null
    scans.value = []
    error.value = ''
    contentsError.value = ''
    contentsLoading.value = false
    loading.value = digest !== null
    if (!digest) return
    try {
      let shown = await getImage(source.repo(), digest)
      if (mine !== generation) return
      if (asIndex) index.value = shown
      const first = pickPlatform(shown.platforms, source.platform?.())
      if (asIndex && first) {
        platform.value = first.digest
        shown = await getImage(source.repo(), first.digest)
      }
      if (mine !== generation) return
      image.value = shown
      void loadContents(shown.digest, mine)
    } catch (err) {
      if (mine === generation) error.value = message(err)
    } finally {
      if (mine === generation) loading.value = false
    }
  }

  const reload = (): Promise<void> => show(source.digest(), true)
  /** Shows another platform of the image. */
  const selectPlatform = (digest: string): Promise<void> => show(digest, false)

  watch(() => [source.repo(), source.digest(), source.contents()], reload, { immediate: true })

  return { image, platforms, platform, loading, error, packages, scans, findings, counts, numbers, contentsLoading, contentsError, reload, selectPlatform }
}
