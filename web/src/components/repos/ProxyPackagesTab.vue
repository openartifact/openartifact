<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Packages in the cache of a proxy repository, one row per version, architecture and distribution, with their size and scan state. -->
<template>
  <div>
    <FilterBar
      :search="list.text.q"
      :search-label="t('repoDetail.proxyPackages.search')"
      :placeholder="t('repoDetail.proxyPackages.search')"
      :active="list.filtered.value"
      @update:search="(v) => list.setFilter('q', v)"
      @clear="list.clear"
    >
      <select
        v-for="c in choices"
        :key="c.key"
        :value="list.filters.value[c.key]"
        :aria-label="c.label"
        class="h-9 rounded-lg border border-border-strong bg-surface px-2 text-sm text-foreground focus:ring-2 focus:ring-primary max-md:h-11"
        @change="list.setFilter(c.key, ($event.target as HTMLSelectElement).value)"
      >
        <option value="">{{ c.all }}</option>
        <option v-for="v in c.values" :key="v" :value="v">{{ c.key === 'distro' ? distroLabel(v) : v }}</option>
      </select>
      <label class="inline-flex min-h-9 items-center gap-2 text-sm text-foreground max-md:min-h-11">
        <input type="checkbox" :checked="list.filters.value.flagged" class="h-4 w-4 rounded border-border-strong" @change="list.setFilter('flagged', ($event.target as HTMLInputElement).checked)" />
        {{ t('rl.filter.flagged') }}
      </label>
    </FilterBar>

    <p v-if="list.rows.value.length > 0" class="mb-3 text-xs text-muted">{{ t('repoDetail.proxyPackages.hint') }}</p>
    <p v-if="info.truncated" role="status" class="mb-3 text-sm text-warning">{{ t('repoDetail.proxyPackages.truncated') }}</p>

    <ListTable
      :columns="columns"
      :caption="t('repoDetail.proxyPackages.caption')"
      :query="list"
      :row-key="(r) => `${r.name} ${r.version} ${r.arch} ${r.distro}`"
      :empty-title="t(info.supported ? 'repoDetail.proxyPackages.empty' : 'repoDetail.proxyPackages.unsupported')"
      :empty-hint="t(info.supported ? 'repoDetail.proxyPackages.emptyHint' : 'repoDetail.proxyPackages.unsupportedHint')"
    >
      <template #cell-name="{ row }">
        <router-link :to="artifactPath(repo.name, row.path)" class="block truncate font-mono text-sm font-semibold text-foreground hover:text-primary" :title="row.path">{{ row.name }}</router-link>
      </template>
      <template #cell-version="{ row }"><span class="break-all font-mono text-xs">{{ row.version }}</span></template>
      <template #cell-arch="{ row }"><span class="font-mono text-xs text-muted">{{ row.arch || '—' }}</span></template>
      <template #cell-distro="{ row }"><span class="text-xs">{{ row.distro ? distroLabel(row.distro) : '—' }}</span></template>
      <template #cell-size="{ row }"><span class="whitespace-nowrap tabular-nums">{{ formatBytesOrDash(row.size_bytes) }}</span></template>
      <template #cell-security="{ row }"><PackageSecurityCell :security="row.security" :scanned-at="row.scanned_at" :secrets="row.secrets" :quarantined="row.quarantined" /></template>
      <template #cell-cached="{ row }"><RelativeTime :value="row.cached_at" class="text-xs text-muted" /></template>
      <template #cell-downloaded="{ row }"><RelativeTime :value="row.last_downloaded_at" fallback="—" class="text-xs text-muted" /></template>
    </ListTable>
  </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import FilterBar from '../ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../ui/ListTable.vue'
import RelativeTime from '../ui/RelativeTime.vue'
import PackageSecurityCell from './PackageSecurityCell.vue'
import { listProxyPackages } from '../../api/proxyCache'
import type { Repository } from '../../api/repositories'
import { useListQuery } from '../../composables/useListQuery'
import { boolParam, strParam } from '../../composables/useUrlState'
import { artifactPath } from '../../lib/artifactPath'
import { distroLabel } from '../../lib/distro'
import { formatBytesOrDash } from '../../lib/quota'
import { t } from '../../i18n'

const props = defineProps<{ repo: Repository }>()

/** What the server says of the whole cache, whatever the filters. */
const info = ref({ supported: true, truncated: false, archs: [] as string[], distros: [] as string[] })

const list = useListQuery({
  filters: { q: strParam(), arch: strParam(), distro: strParam(), flagged: boolParam() },
  debounce: ['q'],
  limit: 20,
  async fetch(req) {
    const res = await listProxyPackages(props.repo.name, { page: req.page, limit: req.limit, ...req.filters })
    info.value = { supported: res.supported, truncated: res.truncated, archs: res.archs, distros: res.distros }
    return { rows: res.packages, total: res.total }
  },
})

const choices = computed(() =>
  [
    { key: 'arch' as const, label: t('repoDetail.proxyPackages.arch'), all: t('repoDetail.proxyPackages.allArchs'), values: info.value.archs },
    { key: 'distro' as const, label: t('repoDetail.proxyPackages.distro'), all: t('repoDetail.proxyPackages.allDistros'), values: info.value.distros },
  ].filter((c) => c.values.length > 0),
)

// Formats without architectures or distributions (npm, Maven) have no such columns.
const columns = computed<ListColumn[]>(() => [
  { key: 'name', label: t('packages.column.name'), grow: true },
  { key: 'version', label: t('artifact.version') },
  ...choices.value.map((c) => ({ key: c.key, label: c.label })),
  { key: 'size', label: t('packages.column.size'), align: 'end' as const, dropOrder: 2 },
  { key: 'security', label: t('rl.column.security') },
  { key: 'cached', label: t('repoDetail.proxyPackages.cached'), dropOrder: 3 },
  { key: 'downloaded', label: t('artifact.aside.lastDownloaded'), dropOrder: 1 },
])
</script>
