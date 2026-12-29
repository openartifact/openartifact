<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div>
    <PageHeader :title="t('security.page.title')" :description="t('security.page.description')">
      <template #actions>
        <ScanExportButtons
          v-if="!forbidden"
          :formats="FINDINGS_EXPORT_FORMATS"
          :url="(format) => findingsExportUrl(toFindingFilters(filters), format as FindingsExportFormat)"
          :disabled="list.loading.value"
          size="md"
        />
        <AppButton v-if="isAdmin && !forbidden" variant="primary" data-testid="run-scan" @click="scanOpen = true">
          <ShieldCheckIcon class="h-4 w-4" aria-hidden="true" />
          {{ t('security.scan.run') }}
        </AppButton>
      </template>
    </PageHeader>

    <StateBlock v-if="forbidden" variant="forbidden" :title="t('security.forbidden.title')" :hint="t('security.forbidden.hint')" data-testid="security-forbidden">
      <template #action>
        <AppButton to="/packages" variant="primary" data-testid="forbidden-packages">{{ t('security.forbidden.action') }}</AppButton>
      </template>
    </StateBlock>

    <template v-else>
      <p v-if="!isAdmin" class="mb-4 rounded-lg border border-border bg-surface-hover px-4 py-2.5 text-sm text-muted" data-testid="scope-note">
        {{ t('security.scope.note') }}
      </p>

      <SecurityHealthNotice v-if="health" :health="health" class="mb-4" />

      <OsvMirrorCard v-if="isAdmin" class="mb-4" />

      <SecuritySummaryStrip class="mb-2" :summary="summary" :filters="filters" :error="summaryError" @select="applyStrip" />

      <p v-if="hiddenUntagged > 0" class="mb-2 text-sm text-muted" data-testid="untagged-hidden">
        {{ tpn('security.untagged.hidden', hiddenUntagged) }}
        <button type="button" class="text-primary hover:underline max-md:min-h-11" data-testid="untagged-show" @click="list.setFilter('tags', 'all')">{{ t('security.untagged.show') }}</button>
      </p>

      <ExploitFeedStatus class="mb-4" />

      <div class="mb-3 flex flex-wrap items-center justify-between gap-2">
        <SecurityTypeSwitch :model-value="filters.type" :summary="summary" @update:model-value="(ty) => list.setFilter('type', ty)" />
      </div>

      <FilterBar
        :search="list.text.q ?? filters.q"
        :search-label="t('security.filter.search')"
        :placeholder="t('security.filter.searchPlaceholder')"
        :active="filtersActive"
        @update:search="(v) => list.setFilter('q', v)"
        @clear="clearAll"
      >
        <select
          :value="filters.severity"
          :aria-label="t('security.filter.severity')"
          :class="SELECT"
          data-testid="filter-severity"
          @change="list.setFilter('severity', ($event.target as HTMLSelectElement).value as InboxFilters['severity'])"
        >
          <option value="">{{ t('security.filter.allSeverities') }}</option>
          <option v-for="s in SEVERITY_FILTERS" :key="s" :value="s">{{ t(`ui.severity.${s}`) }}</option>
        </select>
        <select
          :value="filters.status"
          :aria-label="t('security.filter.status')"
          :class="SELECT"
          data-testid="filter-status"
          @change="list.setFilter('status', ($event.target as HTMLSelectElement).value as InboxFilters['status'])"
        >
          <option value="">{{ t('security.filter.allStatuses') }}</option>
          <option v-for="s in STATUS_FILTERS" :key="s" :value="s">{{ tDynamic(`security.status.${s}`) }}</option>
        </select>
        <select
          :value="filters.repo"
          :aria-label="t('security.filter.repo')"
          :class="SELECT"
          data-testid="filter-repo"
          @change="list.setFilter('repo', ($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ t('security.filter.allRepos') }}</option>
          <option v-if="filters.repo && !repoOptions.includes(filters.repo)" :value="filters.repo">{{ filters.repo }}</option>
          <option v-for="name in repoOptions" :key="name" :value="name">{{ name }}</option>
        </select>
        <select
          :value="filters.priority"
          :aria-label="t('security.filter.priority')"
          :class="SELECT"
          data-testid="filter-priority"
          @change="list.setFilter('priority', ($event.target as HTMLSelectElement).value as InboxFilters['priority'])"
        >
          <option value="">{{ t('security.filter.allPriorities') }}</option>
          <option v-for="p in PRIORITY_FILTERS" :key="p" :value="p">{{ priorityLabel(p) }}</option>
        </select>
        <select
          :value="filters.epss_min"
          :aria-label="t('security.filter.epss')"
          :class="SELECT"
          data-testid="filter-epss"
          @change="list.setFilter('epss_min', ($event.target as HTMLSelectElement).value as InboxFilters['epss_min'])"
        >
          <option value="">{{ t('security.filter.anyEpss') }}</option>
          <option v-for="v in EPSS_MIN_OPTIONS" :key="v" :value="v">{{ tp('security.filter.epssAtLeast', { value: formatEpssThreshold(v) }) }}</option>
        </select>
        <select
          :value="filters.cache"
          :aria-label="t('security.filter.cache')"
          :class="SELECT"
          data-testid="filter-cache"
          @change="list.setFilter('cache', ($event.target as HTMLSelectElement).value as InboxFilters['cache'])"
        >
          <option value="">{{ t('security.filter.cacheAny') }}</option>
          <option value="only">{{ t('security.filter.cacheOnly') }}</option>
          <option value="hide">{{ t('security.filter.cacheHide') }}</option>
        </select>
        <select
          :value="filters.tags"
          :aria-label="t('security.filter.tags')"
          :class="SELECT"
          data-testid="filter-tags"
          @change="list.setFilter('tags', ($event.target as HTMLSelectElement).value as InboxFilters['tags'])"
        >
          <option value="tagged">{{ t('security.filter.tagsTagged') }}</option>
          <option value="all">{{ t('security.filter.tagsAll') }}</option>
          <option value="untagged">{{ t('security.filter.tagsUntagged') }}</option>
        </select>
        <select
          :value="filters.pulled"
          :aria-label="t('security.filter.pulled')"
          :class="SELECT"
          data-testid="filter-pulled"
          @change="list.setFilter('pulled', ($event.target as HTMLSelectElement).value as InboxFilters['pulled'])"
        >
          <option value="">{{ t('security.filter.pulledAny') }}</option>
          <option value="yes">{{ t('security.filter.pulledOnly') }}</option>
          <option value="no">{{ t('security.filter.pulledHide') }}</option>
        </select>
        <input
          type="text"
          :value="list.text.by ?? filters.by"
          :aria-label="t('security.filter.pulledBy')"
          :placeholder="t('security.filter.pulledBy')"
          maxlength="255"
          :class="SELECT"
          data-testid="filter-pulled-by"
          @input="list.setFilter('by', ($event.target as HTMLInputElement).value)"
        />
        <label class="inline-flex h-9 items-center gap-2 rounded-lg border border-border-strong bg-surface px-3 text-sm text-foreground max-md:h-11">
          <input
            type="checkbox"
            :checked="filters.kev"
            data-testid="filter-kev"
            @change="list.setFilter('kev', ($event.target as HTMLInputElement).checked)"
          />
          {{ t('security.filter.kev') }}
        </label>
        <template #after>
          <span class="text-sm text-muted" aria-hidden="true">{{ t('security.sort.label') }}</span>
          <SegmentedControl
            :model-value="filters.sort"
            :options="sortOptions"
            :label="t('security.sort.label')"
            data-testid="sort-by"
            @update:model-value="(v) => list.setFilter('sort', v as InboxFilters['sort'])"
          />
        </template>
      </FilterBar>
      <p v-if="list.meta.value?.pulledInTruncated" class="mb-2 text-xs text-warning" role="status" data-testid="pulled-in-truncated">
        {{ t('security.filter.pulledByTruncated') }}
      </p>

      <!-- Distinct non-list states: nothing scanned yet, all clear, AI off. -->
      <div v-if="blockState" class="rounded-lg border border-border bg-surface" data-testid="security-state">
        <StateBlock v-if="blockState === 'never'" variant="empty" :title="t('security.never.title')" :hint="t('security.never.hint')" :command="t('security.never.command')">
          <template v-if="isAdmin" #action>
            <AppButton variant="primary" @click="scanOpen = true">{{ t('security.scan.run') }}</AppButton>
          </template>
        </StateBlock>
        <StateBlock
          v-else-if="blockState === 'ai-off'"
          variant="off"
          :title="t('security.ai.offTitle')"
          :hint="aiAvailable ? t('security.ai.offHint') : t('security.ai.unavailable')"
          data-testid="ai-off"
        >
          <template v-if="aiAvailable" #action>
            <AppButton to="/settings/ai" variant="primary">{{ t('security.ai.offAction') }}</AppButton>
          </template>
        </StateBlock>
        <StateBlock v-else variant="empty" :title="t('security.clear.title')" :hint="t('security.clear.hint')" data-testid="all-clear" />
      </div>

      <ListTable
        v-else
        :columns="columns"
        :caption="t('security.table.caption')"
        :rows="list.rows.value"
        row-key="id"
        :loading="list.loading.value"
        :error="list.error.value"
        paging="cursor"
        :has-more="list.hasMore.value"
        :filtered="filtersActive"
        :empty-title="t('security.empty.title')"
        :empty-hint="t('security.empty.hint')"
        @load-more="list.loadMore()"
        @retry="list.reload()"
        @clear="clearAll"
      >
        <template #cell-severity="{ row }">
          <SeverityBadge :severity="(row as FindingRow).severity" />
        </template>
        <template #cell-title="{ row }">
          <div class="min-w-0">
            <button
              type="button"
              class="max-w-full text-left font-medium text-foreground hover:text-primary hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary max-md:min-h-11"
              :data-testid="`finding-${(row as FindingRow).id}`"
              @click="selected = (row as FindingRow).source"
            >
              <span class="line-clamp-2 break-words">{{ (row as FindingRow).title || t('security.table.untitled') }}</span>
            </button>
            <div class="mt-0.5 flex flex-wrap items-center gap-1.5 text-caption text-muted">
              <span class="rounded border border-border px-1.5 py-px">{{ tDynamic(`security.type.${(row as FindingRow).type}`) }}</span>
              <span v-if="(row as FindingRow).vexStatus">
                <VexStatusBadge :status="(row as FindingRow).vexStatus!" />
              </span>
              <MetadataOnlyBadge v-if="(row as FindingRow).metadataOnly" />
              <UntaggedBadge v-if="(row as FindingRow).untagged" />
            </div>
          </div>
        </template>
        <template #cell-artifact="{ row }">
          <div class="min-w-0">
            <router-link :to="linkOf(row as FindingRow)" :title="(row as FindingRow).source.package_version || undefined" class="break-words font-medium text-primary hover:underline">{{ (row as FindingRow).artifact || t('security.table.removedPackage') }}</router-link>
            <div class="mt-0.5 flex items-center gap-1.5 text-caption text-muted">
              <FormatBadge v-if="(row as FindingRow).format" :format="(row as FindingRow).format" size="sm" />
              {{ (row as FindingRow).repository }}
            </div>
            <div v-if="(row as FindingRow).pulledInBy" class="mt-0.5 break-all text-caption text-muted" data-testid="pulled-in-by">
              {{ tp('security.table.pulledInBy', { package: (row as FindingRow).pulledInBy }) }}
            </div>
          </div>
        </template>
        <template #cell-exploit="{ row }">
          <div v-if="(row as FindingRow).kevCount > 0 || (row as FindingRow).maxEpss !== null" class="flex flex-wrap items-center gap-1">
            <KevBadge v-if="(row as FindingRow).kevCount > 0" :count="(row as FindingRow).kevCount" />
            <EpssBadge v-if="(row as FindingRow).maxEpss !== null" :score="(row as FindingRow).maxEpss!" :elevated="(row as FindingRow).priority === 'epss'" />
          </div>
          <span v-else class="text-sm text-muted">—</span>
        </template>
        <template #cell-scanner="{ row }">
          <span class="text-sm text-muted">{{ (row as FindingRow).scanners.join(', ') || '—' }}</span>
        </template>
        <template #cell-counts="{ row }">
          <div class="flex flex-wrap gap-x-1 text-xs tabular-nums text-muted">
            <span v-for="count in countsOf(row as FindingRow)" :key="count" class="whitespace-nowrap">{{ count }}</span>
          </div>
        </template>
        <template #cell-status="{ row }">
          <StatusBadge :label="tDynamic(`security.status.${(row as FindingRow).status}`)" :variant="statusVariant((row as FindingRow).status)" />
        </template>
        <template #cell-scannedAt="{ row }">
          <time class="whitespace-nowrap text-xs text-muted" :datetime="(row as FindingRow).scannedAt" :title="formatDateTime((row as FindingRow).scannedAt)">
            {{ timeAgo((row as FindingRow).scannedAt) }}
          </time>
        </template>
      </ListTable>

      <VexStatementsPanel
        v-if="isAdmin && filters.repo && (filters.type === 'all' || filters.type === 'vuln')"
        :key="vexKey"
        class="mt-6"
        :repo="filters.repo"
        :artifact-labels="vexLabels"
        @changed="vexKey++"
      />
      <VexSuggestionsPanel
        v-if="isAdmin && filters.repo && (filters.type === 'all' || filters.type === 'vuln')"
        class="mt-6"
        :repo="filters.repo"
        :artifact-labels="vexLabels"
        @accepted="vexKey++"
      />
    </template>

    <SecurityFindingDrawer :finding="selected" :can-act="isAdmin" @close="selected = null" @changed="onChanged" />
    <SecurityScanDrawer
      v-if="isAdmin"
      :open="scanOpen"
      :repo="filters.repo"
      :initial-kind="filters.type === 'all' ? 'vuln' : filters.type"
      :ai-enabled="health?.ai.enabled"
      @close="scanOpen = false"
      @started="onChanged"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { ShieldCheckIcon } from '@heroicons/vue/24/outline'
import AppButton from '../../components/AppButton.vue'
import FormatBadge from '../../components/FormatBadge.vue'
import PageHeader from '../../components/PageHeader.vue'
import ScanExportButtons from '../../components/ScanExportButtons.vue'
import StatusBadge from '../../components/StatusBadge.vue'
import VexStatementsPanel from '../../components/VexStatementsPanel.vue'
import VexStatusBadge from '../../components/VexStatusBadge.vue'
import VexSuggestionsPanel from '../../components/VexSuggestionsPanel.vue'
import OsvMirrorCard from '../../components/security/OsvMirrorCard.vue'
import SecurityFindingDrawer from '../../components/security/SecurityFindingDrawer.vue'
import SecurityHealthNotice from '../../components/security/SecurityHealthNotice.vue'
import SecurityScanDrawer from '../../components/security/SecurityScanDrawer.vue'
import SecuritySummaryStrip from '../../components/security/SecuritySummaryStrip.vue'
import SecurityTypeSwitch from '../../components/security/SecurityTypeSwitch.vue'
import EpssBadge from '../../components/security/EpssBadge.vue'
import ExploitFeedStatus from '../../components/security/ExploitFeedStatus.vue'
import KevBadge from '../../components/security/KevBadge.vue'
import MetadataOnlyBadge from '../../components/security/MetadataOnlyBadge.vue'
import UntaggedBadge from '../../components/security/UntaggedBadge.vue'
import FilterBar from '../../components/ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../../components/ui/ListTable.vue'
import SegmentedControl from '../../components/ui/SegmentedControl.vue'
import SeverityBadge from '../../components/ui/SeverityBadge.vue'
import StateBlock from '../../components/ui/StateBlock.vue'
import { listAllRepositories } from '../../api/repositories'
import { FINDINGS_EXPORT_FORMATS, findingsExportUrl, type FindingsExportFormat, type SecurityFinding } from '../../api/security'
import { useAiAvailable } from '../../composables/useAppVersion'
import { useSecurityInbox } from '../../composables/useSecurityInbox'
import { formatDateTime, timeAgo } from '../../lib/datetime'
import { EPSS_MIN_OPTIONS, PRIORITY_FILTERS, formatEpssThreshold, type PriorityFilter } from '../../lib/exploitPriority'
import {
  SEVERITY_FILTERS,
  SORTS,
  STATUS_FILTERS,
  countLabels,
  findingLink,
  hasNarrowingFilters,
  statusVariant,
  toFindingFilters,
  type FindingRow,
  type InboxFilters,
} from '../../lib/securityFindings'
import { useSessionStore } from '../../stores/session'
import { t, tDynamic, tp, tpn } from '../../i18n'

const SELECT =
  'h-9 rounded-lg border border-border-strong bg-surface px-3 text-sm text-foreground focus:outline-none focus:ring-2 focus:ring-primary max-md:h-11'

const session = useSessionStore()
const isAdmin = computed(() => session.isAdmin)
const aiAvailable = useAiAvailable()
const { list, filters, forbidden, summary, summaryError, hiddenUntagged, health, vexLabels, allClear, neverScanned, applyStrip, refresh } =
  useSecurityInbox()

const selected = ref<SecurityFinding | null>(null)
const scanOpen = ref(false)
const vexKey = ref(0)
const repoNames = ref<string[]>([])

onMounted(async () => {
  try {
    repoNames.value = (await listAllRepositories()).map((r) => r.name)
  } catch {
    // The select keeps the repository from the URL; the list itself reports its own errors.
  }
})

// A security_read holder without read access gets no repository from the repository list, so the
// repositories of the loaded findings are offered too, and stay offered once one is selected.
const foundRepos = ref<string[]>([])
watch(
  () => list.rows.value,
  (rows) => {
    foundRepos.value = [...new Set([...foundRepos.value, ...rows.map((r) => (r as FindingRow).repository)])]
  },
  { immediate: true },
)
const repoOptions = computed(() => [...new Set([...repoNames.value, ...foundRepos.value])])

const sortOptions = computed(() => SORTS.map((value) => ({ value, label: t(`security.sort.${value}`) })))

/** `kev` and `epss` have their own labels; the severity priorities read like the severity filter. */
const priorityLabel = (p: PriorityFilter): string => (p === 'kev' || p === 'epss' ? t(`security.exploit.priority.${p}`) : t(`ui.severity.${p}`))

const columns = computed<ListColumn[]>(() => [
  { key: 'severity', label: t('security.col.severity') },
  { key: 'title', label: t('security.col.finding'), hideLabel: true, grow: true },
  { key: 'artifact', label: t('security.col.package'), hideLabel: true },
  ...(filters.value.type === 'all' || filters.value.type === 'vuln' ? [{ key: 'exploit', label: t('security.col.exploit'), dropOrder: 4 }] : []),
  ...(filters.value.type === 'all' || filters.value.type === 'vuln' ? [{ key: 'scanner', label: t('security.col.scanner'), dropOrder: 2 }] : []),
  { key: 'counts', label: t('security.col.counts'), dropOrder: 3 },
  { key: 'status', label: t('security.col.status') },
  { key: 'scannedAt', label: t('security.col.found'), dropOrder: 1 },
])

/** Anything beyond the type and repository narrows the list: an empty result is "no matches", not "all clear". */
const filtersActive = computed(() => hasNarrowingFilters(filters.value) || filters.value.repo !== '')

const blockState = computed<'never' | 'ai-off' | 'clear' | null>(() => {
  if (neverScanned.value) return 'never'
  if (filters.value.type === 'ai' && health.value?.ai.enabled === false && list.rows.value.length === 0 && !list.loading.value && !list.error.value) return 'ai-off'
  return allClear.value ? 'clear' : null
})

function clearAll(): void {
  list.setFilters({ severity: '', status: '', repo: '', q: '', kev: false, epss_min: '', priority: '', cache: '', tags: 'tagged', pulled: '', by: '' })
}

const linkOf = (row: FindingRow): string => findingLink(row.source)

const countsOf = (row: FindingRow): string[] => {
  const labels = countLabels(row.source.counts, (s) => t(`ui.severity.${s}`))
  return labels.length > 0 ? labels : ['—']
}

function onChanged(): void {
  vexKey.value++
  void refresh()
}
</script>
