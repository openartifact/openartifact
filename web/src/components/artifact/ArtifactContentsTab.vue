<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Contents tab of a package: the files inside it and the vulnerabilities its scans found (administrators only), linked to the files of the bundled dependency they are in. -->
<template>
  <section :aria-label="t('artifact.tab.contents')">
    <div class="mb-4 flex flex-wrap items-center gap-3">
      <SegmentedControl v-model="view" :options="views" :label="t('artifact.tab.contents')" />
      <select
        v-if="files.length > 1"
        v-model="fileId"
        :aria-label="t('artifact.contents.file')"
        class="h-9 max-w-full rounded-lg border border-border-strong bg-surface px-2 font-mono text-sm text-foreground focus:ring-2 focus:ring-primary max-md:h-11"
      >
        <option v-for="f in files" :key="f.id" :value="f.id">{{ f.filename }}</option>
      </select>
    </div>
    <FilterBar v-model:search="search" :search-label="searchLabel" :placeholder="searchLabel" :active="filtered" @clear="clear">
      <label v-if="view === 'vulnerabilities'" class="inline-flex min-h-9 items-center gap-2 text-sm text-foreground max-md:min-h-11">
        <input v-model="fixable" type="checkbox" class="h-4 w-4 rounded border-border-strong" />
        {{ t('artifact.layers.fixable') }}
      </label>
      <span v-if="view === 'files' && dependency" class="rounded-full border border-info/30 bg-info-soft px-2 py-0.5 text-xs text-info" data-testid="contents-dependency">{{ tp('artifact.contents.filesOf', { name: dependency.package }) }}</span>
    </FilterBar>

    <template v-if="view === 'files'">
      <p v-if="contents?.truncated" role="status" class="mb-3 text-sm text-warning">{{ t('artifact.contents.truncated') }}</p>
      <ListTable
        :columns="FILE_COLUMNS"
        :rows="pageOf(shownFiles)"
        row-key="key"
        :caption="t('artifact.contents.files')"
        :loading="loading"
        :error="error"
        :total="shownFiles.length"
        :page="page"
        :limit="LIMIT"
        :filtered="filtered && (contents?.files.length ?? 0) > 0"
        :empty-title="t(contents?.supported === false ? 'artifact.contents.unsupported' : 'artifact.contents.empty')"
        :empty-hint="contents?.supported === false ? t('artifact.contents.unsupportedHint') : undefined"
        @update:page="page = $event"
        @clear="clear"
        @retry="load"
      >
        <template #cell-path="{ row }"><span class="break-all font-mono text-xs">{{ row.path }}<span v-if="row.link" class="text-muted"> → {{ row.link }}</span></span></template>
        <template #cell-size="{ row }"><span class="font-mono text-xs tabular-nums">{{ row.link ? '–' : formatBytes(row.size) }}</span></template>
      </ListTable>
    </template>

    <template v-else>
      <p class="mb-3 max-w-2xl text-sm text-muted" data-testid="contents-scope">{{ t('artifact.contents.scope') }}</p>
      <p v-for="note in notes" :key="note" role="status" class="mb-3 text-sm text-warning">{{ note }}</p>
      <ListTable
        :columns="FINDING_COLUMNS"
        :rows="pageOf(shownFindings)"
        row-key="key"
        :caption="t('artifact.layers.vulnerabilities')"
        :loading="scansLoading"
        :error="scansError"
        :total="shownFindings.length"
        :page="page"
        :limit="LIMIT"
        :filtered="filtered && findings.length > 0"
        :empty-title="t(finished.length ? 'artifact.layers.noVulnerabilities' : 'artifact.contents.notScanned')"
        @update:page="page = $event"
        @clear="clear"
        @retry="load"
      >
        <template #cell-id="{ row }"><span class="font-mono text-xs" :title="row.summary">{{ row.id }}</span></template>
        <template #cell-severity="{ row }">
          <span class="inline-flex items-center gap-2"><SeverityBadge :severity="severityOf(row.severity)" /><span v-if="row.cvss > 0" class="font-mono text-xs text-muted">{{ row.cvss }}</span></span>
        </template>
        <template #cell-package="{ row }"><span class="block truncate font-mono text-xs" :title="row.package || itself">{{ row.package || itself }}</span></template>
        <template #cell-fixed_in="{ row }"><span class="break-all font-mono text-xs">{{ row.fixed_in || '–' }}</span></template>
        <template #cell-inside="{ row }">
          <button v-if="row.paths.length" type="button" class="text-sm text-primary hover:underline" :aria-label="tp('artifact.contents.filesOf', { name: row.package })" @click="showFiles(row)">{{ t('artifact.contents.showFiles') }}</button>
          <span v-else class="text-muted">–</span>
        </template>
      </ListTable>
    </template>
    <p v-if="!admin" class="mt-4 text-sm text-muted" data-testid="contents-restricted">{{ t('artifact.contents.restricted') }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import FilterBar from '../ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../ui/ListTable.vue'
import SegmentedControl from '../ui/SegmentedControl.vue'
import SeverityBadge, { type Severity } from '../ui/SeverityBadge.vue'
import { useArtifactContext } from '../../composables/useArtifact'
import { usePackageContents } from '../../composables/usePackageContents'
import { severityPriority } from '../../lib/exploitPriority'
import { isInside, type PackageFinding } from '../../lib/packageContents'
import { formatBytes } from '../../lib/quota'
import { t, tp } from '../../i18n'

const LIMIT = 25

const FILE_COLUMNS: ListColumn[] = [
  { key: 'path', label: t('artifact.contents.path'), grow: true },
  { key: 'size', label: t('artifact.files.column.size'), align: 'end' },
]
const FINDING_COLUMNS: ListColumn[] = [
  { key: 'id', label: t('security.vuln.finding.id') },
  { key: 'severity', label: t('security.vuln.finding.severity') },
  { key: 'package', label: t('artifact.layers.column.package'), grow: true },
  { key: 'fixed_in', label: t('security.vuln.finding.fixedIn'), dropOrder: 1 },
  { key: 'inside', label: t('artifact.contents.inside') },
]

const ctx = useArtifactContext()
const admin = computed(() => ctx.caps.value.admin)
const files = computed(() => ctx.entry.value?.files ?? [])
const fileId = ref('')
watch(
  files,
  (now) => {
    if (!now.some((f) => f.id === fileId.value)) fileId.value = ctx.detail.value?.id ?? now[0]?.id ?? ''
    if (!now.some((f) => f.id === fileId.value)) fileId.value = now[0]?.id ?? ''
  },
  { immediate: true },
)

const { contents, loading, error, scans, scansLoading, scansError, findings, load } = usePackageContents({
  repo: () => ctx.repoName.value,
  fileId: () => fileId.value,
  admin: () => admin.value,
})

/** What a finding without a package name is about: the package of the page. */
const itself = computed(() => `${ctx.pkgName.value}@${ctx.entry.value?.version ?? ''}`)

const view = ref('files')
const search = ref('')
const fixable = ref(false)
const dependency = ref<PackageFinding | null>(null)
const page = ref(1)

const has = (...texts: string[]): boolean => texts.some((text) => text.toLowerCase().includes(search.value.trim().toLowerCase()))
const shownFiles = computed(() => {
  const paths = dependency.value?.paths
  // An archive can hold the same path twice.
  return (contents.value?.files ?? []).map((f, key) => ({ ...f, key })).filter((f) => (!paths || isInside(f.path, paths)) && has(f.path))
})
const shownFindings = computed(() => findings.value.filter((f) => (!fixable.value || f.fixed_in !== '') && has(f.id, f.cve, f.package || itself.value)))
const filtered = computed(() => search.value.trim() !== '' || (view.value === 'files' ? dependency.value !== null : fixable.value))
const finished = computed(() => scans.value.filter((s) => s.scan_status === 'completed' || s.scan_status === 'partial'))
/** What the scans say of the dependencies inside the package, when that is not a full answer. */
const bundledNote = computed(() => {
  if (!finished.value.length) return ''
  const bundled = finished.value.flatMap((s) => s.bundled ?? [])
  if (!bundled.length) return t('artifact.contents.bundledUnknown')
  if (bundled.every((b) => b.status === 'unsupported')) return t('artifact.contents.bundledUnsupported')
  return bundled.some((b) => b.status === 'failed' || b.status === 'partial' || b.truncated) ? t('artifact.contents.bundledIncomplete') : ''
})
const notes = computed(() => [
  ...scans.value.filter((s) => s.scan_status === 'failed' || s.scan_status === 'partial').map((s) => s.scan_error || t('artifact.security.scanFailed')),
  ...(bundledNote.value ? [bundledNote.value] : []),
])

const views = computed(() => [
  { value: 'files', label: t('artifact.contents.files'), count: contents.value?.files.length },
  ...(admin.value ? [{ value: 'vulnerabilities', label: t('artifact.layers.vulnerabilities'), count: findings.value.length }] : []),
])
const searchLabel = computed(() => t(view.value === 'files' ? 'artifact.contents.path' : 'artifact.layers.searchVulnerabilities'))

const pageOf = <T,>(rows: T[]): T[] => rows.slice((page.value - 1) * LIMIT, page.value * LIMIT)

function severityOf(raw: string): Severity {
  const s = severityPriority(raw)
  return s === 'kev' || s === 'epss' ? 'none' : s
}

function clear(): void {
  search.value = ''
  fixable.value = false
  dependency.value = null
}

function showFiles(finding: PackageFinding): void {
  clear()
  dependency.value = finding
  view.value = 'files'
}

watch(fileId, clear)
watch([view, search, fixable, dependency, contents, findings], () => {
  page.value = 1
})
</script>
