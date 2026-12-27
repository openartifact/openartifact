// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { computed, inject, provide, ref, shallowRef, watch, type ComputedRef, type InjectionKey, type Ref } from 'vue'
import { listProxyVersions, type HeldBackVersion, type ProxyVersion } from '../api/curation'
import { getPackageDetail, getSecuritySummary, type PackageDetail, type SecuritySummary } from '../api/artifact'
import { getRepository, listPackageVersions, type PackageItem, type Repository } from '../api/repositories'
import { artifactCapabilities, type ArtifactCapabilities } from '../lib/artifactSecurity'
import { imageDigests as imageDigestsOf, subjectDigest } from '../lib/attestations'
import { groupVersions, primaryFile, selectVersion, type VersionEntry } from '../lib/artifactVersions'
import { useSessionStore } from '../stores/session'

/** What every part of the artifact page reads; provided by the page, injected by its tabs. */
export interface ArtifactContext {
  repoName: ComputedRef<string>
  pkgName: ComputedRef<string>
  repository: Ref<Repository | null>
  format: ComputedRef<string>
  versions: ComputedRef<VersionEntry[]>
  /** The version the page shows (the requested one, else the latest). */
  entry: ComputedRef<VersionEntry | null>
  detail: Ref<PackageDetail | null>
  /** Why the shown version's detail could not load; empty otherwise. */
  detailError: Ref<string>
  /** Every version of a proxy package its cached upstream metadata names (newest first); empty for anything else or when nothing is cached. */
  proxyVersions: Ref<ProxyVersion[]>
  /** True when the proxy's format tells which of its versions are cached, so `cached` of a proxy version is real. */
  cacheKnown: Ref<boolean>
  /** The versions of a proxy package its gate holds back (minimum age, curation), a view of `proxyVersions`. */
  heldBack: ComputedRef<HeldBackVersion[]>
  /** Counts of the shown version's scans; null while loading, when it failed, for a never-scanned version or while `movedFrom` is set. */
  summary: ComputedRef<SecuritySummary | null>
  /** Manifest digests of the shown docker version (empty for other formats): its image SBOMs and scans are kept under them. */
  imageDigests: ComputedRef<string[]>
  /**
   * The image digest the page was opened for (a security finding's) when the shown tag points to another image by
   * now; null otherwise. The page then shows and changes no scan state of that other image.
   */
  movedFrom: ComputedRef<string | null>
  /** The digest the page was opened for when no listed tag of the image points to it (a link without a version); null otherwise. */
  untaggedDigest: ComputedRef<string | null>
  caps: ComputedRef<ArtifactCapabilities>
  /** Reloads the version list and everything of the shown version. */
  reload: () => Promise<void>
  /** Reloads the shown version's security counts (after a quarantine, VEX decision or scan). */
  reloadSecurity: () => Promise<void>
}

const KEY: InjectionKey<ArtifactContext> = Symbol('artifact')

export function useArtifactContext(): ArtifactContext {
  const ctx = inject(KEY)
  if (!ctx) throw new Error('useArtifactContext outside the artifact page')
  return ctx
}

interface ArtifactSource {
  repo: () => string
  pkg: () => string
  /** The version of the URL; undefined for the package URL (latest). */
  version: () => string | undefined
  /** The image digest the URL asks to review (`?digest=`), if any. */
  digest?: () => unknown
}

/**
 * Loads one package of one repository: the repository (format, permissions), the rows of the
 * package grouped into versions, and, for the shown version, its detail and security counts.
 * A response that arrives after the route moved on is dropped.
 */
export function useArtifact(source: ArtifactSource) {
  const session = useSessionStore()
  const repository = ref<Repository | null>(null)
  const rows = shallowRef<PackageItem[]>([])
  const loading = ref(true)
  const error = ref('')
  const detail = ref<PackageDetail | null>(null)
  const detailError = ref('')
  // The counts of the version as it is now, whatever the page was opened for.
  const currentSummary = ref<SecuritySummary | null>(null)
  const proxyVersions = ref<ProxyVersion[]>([])
  const cacheKnown = ref(false)
  const heldBack = computed<HeldBackVersion[]>(() =>
    proxyVersions.value.filter((v) => v.status === 'held').map((v) => ({ version: v.version, published_at: v.published_at, reasons: v.reasons })),
  )

  const repoName = computed(source.repo)
  const pkgName = computed(source.pkg)
  const format = computed(() => repository.value?.format ?? rows.value[0]?.format ?? '')
  // A proxy package is also backed by the cached upstream metadata (its row has an empty version): that is not a
  // version a client can install, so the page never shows it as one. Only a proxy whose format lists versions
  // (proxy-versions endpoint `supported`) has such a row; other formats keep versionless rows (raw files).
  const proxyVersionsSupported = ref(false)
  const realRows = computed(() => (proxyVersionsSupported.value ? rows.value.filter((r) => r.version !== '') : rows.value))
  // Some proxies (pypi) list no row for the cached metadata at all: what the gate holds back then proves the package exists.
  const metadataOnly = computed(
    () => realRows.value.length === 0 && (rows.value.length > 0 || (repository.value?.repo_type === 'proxy' && proxyVersions.value.length > 0)),
  )
  const versions = computed(() => groupVersions(realRows.value))
  const wantedDigest = computed(() => {
    const wanted = source.digest?.()
    return format.value === 'docker' && typeof wanted === 'string' ? subjectDigest(wanted) : null
  })
  // Without a version the digest chooses the tag: the image may have been tagged since the link was made.
  const entry = computed(() => {
    const digest = source.version() ? null : wantedDigest.value
    const tagged = digest ? versions.value.find((v) => imageDigestsOf(format.value, v.files).includes(digest)) : undefined
    return tagged ?? selectVersion(versions.value, source.version())
  })
  const imageDigests = computed(() => imageDigestsOf(format.value, entry.value?.files ?? []))
  const movedFrom = computed(() => {
    const digest = wantedDigest.value
    if (!digest || !entry.value) return null
    return imageDigests.value.includes(digest) ? null : digest
  })
  const untaggedDigest = computed(() => (source.version() || (entry.value && !movedFrom.value) ? null : wantedDigest.value))
  const summary = computed(() => (movedFrom.value ? null : currentSummary.value))
  const caps = computed(() => artifactCapabilities({ isAdmin: session.isAdmin, permissions: repository.value?.permissions }))

  let listGeneration = 0
  async function loadList(): Promise<void> {
    const mine = ++listGeneration
    loading.value = true
    error.value = ''
    try {
      const [repo, list] = await Promise.all([getRepository(repoName.value), listPackageVersions(repoName.value, pkgName.value)])
      if (mine !== listGeneration) return
      repository.value = repo
      rows.value = list.filter((p) => p.name === pkgName.value)
      await loadProxyVersions()
    } catch (err) {
      if (mine !== listGeneration) return
      rows.value = []
      proxyVersions.value = []
      error.value = err instanceof Error ? err.message : String(err)
    } finally {
      if (mine === listGeneration) loading.value = false
    }
  }

  // What the proxy's cached metadata knows of the package is not stored as versions, so it is not in the list: ask.
  async function loadProxyVersions(): Promise<void> {
    const mine = listGeneration
    proxyVersions.value = []
    cacheKnown.value = false
    proxyVersionsSupported.value = false
    if (repository.value?.repo_type !== 'proxy') return
    try {
      const res = await listProxyVersions(repoName.value, pkgName.value)
      if (mine !== listGeneration) return
      proxyVersions.value = res.versions
      cacheKnown.value = res.cache_known
      proxyVersionsSupported.value = res.supported
    } catch {
      // An extra: the page shows the versions it has.
    }
  }

  let detailGeneration = 0
  async function loadDetail(): Promise<void> {
    const mine = ++detailGeneration
    const current = entry.value
    const file = current ? primaryFile(current) : undefined
    detail.value = null
    detailError.value = ''
    if (!file) return
    try {
      const res = await getPackageDetail(repoName.value, file.id)
      if (mine === detailGeneration) detail.value = res
    } catch (err) {
      if (mine === detailGeneration) detailError.value = err instanceof Error ? err.message : String(err)
    }
  }

  let summaryGeneration = 0
  async function loadSummary(): Promise<void> {
    const mine = ++summaryGeneration
    const current = entry.value
    if (!current) {
      currentSummary.value = null
      return
    }
    try {
      const res = await getSecuritySummary(repoName.value, pkgName.value, current.version, imageDigests.value)
      if (mine === summaryGeneration) currentSummary.value = res
    } catch {
      // Counts are an extra: without them the page shows "not scanned" instead of failing.
      if (mine === summaryGeneration) currentSummary.value = null
    }
  }

  watch(
    [repoName, pkgName],
    () => {
      // Another package: nothing of the previous one may show while this one loads.
      rows.value = []
      repository.value = null
      void loadList()
    },
    { immediate: true },
  )
  // The shown version changes with the URL and when the list (re)loads.
  watch(
    () => (entry.value ? `${entry.value.version}\u0000${primaryFile(entry.value)?.id ?? ''}` : ''),
    () => {
      currentSummary.value = null
      void loadDetail()
      void loadSummary()
    },
    { immediate: true },
  )

  const context: ArtifactContext = {
    repoName,
    pkgName,
    repository,
    format,
    versions,
    entry,
    detail,
    detailError,
    summary,
    imageDigests,
    movedFrom,
    untaggedDigest,
    proxyVersions,
    cacheKnown,
    heldBack,
    caps,
    reload: async () => {
      await loadList()
      await Promise.all([loadDetail(), loadSummary()])
    },
    reloadSecurity: loadSummary,
  }
  provide(KEY, context)

  return { ...context, currentSummary, loading, error, metadataOnly }
}
