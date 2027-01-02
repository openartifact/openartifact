<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- What is in an image: the vulnerabilities its scans found and the packages its SBOM lists, filtered by layer. -->
<template>
  <section :aria-label="t('artifact.layers.contents')">
    <SegmentedControl v-model="view" class="mb-4" :options="views" :label="t('artifact.layers.contents')" />
    <FilterBar v-model:search="search" :search-label="searchLabel" :placeholder="searchLabel" :active="filtered" @clear="clear">
      <label v-if="view === 'vulnerabilities'" class="inline-flex min-h-9 items-center gap-2 text-sm text-foreground max-md:min-h-11">
        <input v-model="fixable" type="checkbox" class="h-4 w-4 rounded border-border-strong" data-testid="layers-fixable" />
        {{ t('artifact.layers.fixable') }}
      </label>
      <span v-if="layer" class="rounded-full border border-info/30 bg-info-soft px-2 py-0.5 text-xs text-info" data-testid="layers-filter">{{ tp('artifact.layers.layer', { number: numbers.get(layer) ?? '–' }) }}</span>
    </FilterBar>

    <template v-if="view === 'vulnerabilities'">
      <p v-for="note in notes" :key="note" role="status" class="mb-3 text-sm text-warning">{{ note }}</p>
      <ListTable
        :columns="FINDING_COLUMNS"
        :rows="pageOf(shownFindings)"
        row-key="key"
        :caption="t('artifact.layers.vulnerabilities')"
        :loading="loading"
        :error="error"
        :total="shownFindings.length"
        :page="page"
        :limit="LIMIT"
        :filtered="filtered && findings.length > 0"
        :empty-title="scanned ? t('artifact.layers.noVulnerabilities') : t('artifact.layers.notScanned')"
        :empty-hint="scanned || !pushable ? undefined : t(sbom ? 'artifact.layers.notScannedHint' : 'artifact.layers.noSbomHint')"
        @update:page="page = $event"
        @clear="clear"
        @retry="emit('retry')"
      >
        <template #cell-id="{ row }"><span class="font-mono text-xs" :title="row.summary">{{ row.id }}</span></template>
        <template #cell-severity="{ row }">
          <span class="inline-flex items-center gap-2"><SeverityBadge :severity="severityOf(row.severity)" /><span v-if="row.cvss > 0" class="font-mono text-xs text-muted">{{ formatNumber(row.cvss) }}</span></span>
        </template>
        <template #cell-package="{ row }"><span class="block truncate font-mono text-xs" :title="row.package">{{ row.package || '–' }}</span></template>
        <template #cell-fixed_in="{ row }"><span class="break-all font-mono text-xs">{{ row.fixed_in || '–' }}</span></template>
        <template #cell-layer="{ row }"><span class="font-mono text-xs tabular-nums">{{ numbers.get(row.layer) ?? '–' }}</span></template>
      </ListTable>
    </template>

    <ListTable
      v-else
      :columns="PACKAGE_COLUMNS"
      :rows="pageOf(shownPackages)"
      :row-key="packageKey"
      :caption="t('artifact.layers.packages')"
      :loading="loading"
      :error="error"
      :total="shownPackages.length"
      :page="page"
      :limit="LIMIT"
      :filtered="filtered && packages.length > 0"
      :empty-title="t(sbom ? 'artifact.layers.noPackages' : 'artifact.layers.noSbom')"
      :empty-hint="sbom || !pushable ? undefined : t('artifact.layers.noSbomHint')"
      @update:page="page = $event"
      @clear="clear"
      @retry="emit('retry')"
    >
      <template #cell-name="{ row }"><span class="block truncate font-mono text-xs" :title="row.purl || row.name">{{ row.name }}</span></template>
      <template #cell-version="{ row }"><span class="break-all font-mono text-xs">{{ row.version || '–' }}</span></template>
      <template #cell-licenses="{ row }"><span class="line-clamp-2 text-xs" :title="row.licenses.join(', ')">{{ row.licenses.join(', ') || '–' }}</span></template>
      <template #cell-layer="{ row }"><span class="font-mono text-xs tabular-nums">{{ numbers.get(row.layer) ?? '–' }}</span></template>
    </ListTable>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import FilterBar from '../ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../ui/ListTable.vue'
import SegmentedControl from '../ui/SegmentedControl.vue'
import SeverityBadge, { type Severity } from '../ui/SeverityBadge.vue'
import type { ImagePackage } from '../../api/images'
import type { VulnScan } from '../../api/security'
import { severityPriority } from '../../lib/exploitPriority'
import type { ImageFinding } from '../../lib/imageLayers'
import { formatNumber } from '../../lib/intl'
import { t, tp } from '../../i18n'

const LIMIT = 10

const props = defineProps<{
  findings: ImageFinding[]
  packages: ImagePackage[]
  scans: VulnScan[]
  /** The image has a stored SBOM: without one its packages are unknown. */
  sbom: boolean
  /** Images are pushed here, so an SBOM can come with them; a proxy only caches images. */
  pushable: boolean
  /** Step number of each layer digest. */
  numbers: Map<string, number>
  /** Only what this layer brought in; empty for the whole image. */
  layer: string
  loading: boolean
  error: string
}>()

const emit = defineEmits<{ 'clear-layer': []; retry: [] }>()

const layerColumn: ListColumn = { key: 'layer', label: t('artifact.layers.column.layer'), align: 'end' }
const FINDING_COLUMNS: ListColumn[] = [
  { key: 'id', label: t('security.vuln.finding.id') },
  { key: 'severity', label: t('security.vuln.finding.severity') },
  { key: 'package', label: t('artifact.layers.column.package'), grow: true },
  { key: 'fixed_in', label: t('security.vuln.finding.fixedIn'), dropOrder: 1 },
  layerColumn,
]
const PACKAGE_COLUMNS: ListColumn[] = [
  { key: 'name', label: t('artifact.layers.column.package'), grow: true },
  { key: 'version', label: t('artifact.version') },
  { key: 'licenses', label: t('artifact.layers.column.license'), dropOrder: 1 },
  layerColumn,
]

const view = ref('vulnerabilities')
const search = ref('')
const fixable = ref(false)
const page = ref(1)

const inLayer = (row: { layer: string }): boolean => !props.layer || row.layer === props.layer
const has = (...texts: string[]): boolean => texts.some((text) => text.toLowerCase().includes(search.value.trim().toLowerCase()))

const shownFindings = computed(() => props.findings.filter((f) => inLayer(f) && (!fixable.value || f.fixed_in !== '') && has(f.id, f.cve, f.package)))
const shownPackages = computed(() => props.packages.filter((p) => inLayer(p) && has(p.name, p.purl)))
const filtered = computed(() => search.value.trim() !== '' || props.layer !== '' || (view.value === 'vulnerabilities' && fixable.value))
const scanned = computed(() => props.scans.some((s) => s.scan_status === 'completed' || s.scan_status === 'partial'))

const views = computed(() => [
  { value: 'vulnerabilities', label: t('artifact.layers.vulnerabilities'), count: props.findings.length },
  { value: 'packages', label: t('artifact.layers.packages'), count: props.packages.length },
])
const searchLabel = computed(() => t(view.value === 'packages' ? 'artifact.layers.searchPackages' : 'artifact.layers.searchVulnerabilities'))
const notes = computed(() =>
  props.scans.flatMap((s) => {
    if (s.scan_status === 'failed' || s.scan_status === 'partial') return [s.scan_error || t('artifact.security.scanFailed')]
    return s.scan_status === 'completed' ? [] : [t('artifact.layers.scanning')]
  }),
)

function pageOf<T>(rows: T[]): T[] {
  return rows.slice((page.value - 1) * LIMIT, page.value * LIMIT)
}
const packageKey = (p: ImagePackage): string => `${p.purl} ${p.name}@${p.version}`

function severityOf(raw: string): Severity {
  const s = severityPriority(raw)
  return s === 'kev' || s === 'epss' ? 'none' : s
}

function clear(): void {
  search.value = ''
  fixable.value = false
  emit('clear-layer')
}

watch([view, search, fixable, () => props.layer, () => props.findings, () => props.packages], () => {
  page.value = 1
})
</script>
