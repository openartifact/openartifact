<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  The packages of this repository whose poms declare a direct dependency on the
  open package (Maven). What a pom declares, not a resolved graph: a version range
  or a version managed by a parent or BOM is shown as it is written, or as
  "managed elsewhere".
-->
<template>
  <section aria-labelledby="artifact-dependents">
    <h2 id="artifact-dependents" class="sr-only">{{ t('artifact.tab.dependents') }}</h2>
    <FilterBar :active="list.filtered.value" @clear="list.clear()">
      <select
        :value="list.filters.value.declared"
        :aria-label="t('artifact.dependents.declared')"
        class="h-9 rounded-lg border border-border-strong bg-surface px-2 text-sm text-foreground focus:ring-2 focus:ring-primary max-md:h-11"
        data-testid="dependents-declared"
        @change="list.setFilter('declared', ($event.target as HTMLSelectElement).value)"
      >
        <option value="">{{ t('artifact.dependents.allVersions') }}</option>
        <option value="this">{{ tp('artifact.dependents.thisVersion', { version }) }}</option>
      </select>
    </FilterBar>
    <ListTable
      :columns="columns"
      :query="list"
      row-key="key"
      :caption="tp('artifact.dependents.caption', { name: ctx.pkgName.value })"
      :empty-title="t('artifact.dependents.empty')"
      :empty-hint="t('artifact.dependents.emptyHint')"
    >
      <template #cell-name="{ row }">
        <RouterLink :to="artifactPath(ctx.repoName.value, row.name, row.version)" class="block truncate font-mono text-xs text-primary hover:underline" :title="row.name">{{ row.name }}</RouterLink>
      </template>
      <template #cell-version="{ row }"><span class="break-all font-mono text-xs">{{ row.version }}</span></template>
      <template #cell-declared="{ row }">
        <span v-if="row.declared_version" class="break-all font-mono text-xs">{{ row.declared_version }}</span>
        <span v-else class="text-xs text-muted">{{ t('artifact.dependents.unspecified') }}</span>
      </template>
      <template #cell-scope="{ row }"><span class="text-xs text-muted">{{ row.scope }}</span></template>
    </ListTable>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import FilterBar from '../ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../ui/ListTable.vue'
import { listPackageDependents } from '../../api/artifact'
import { useArtifactContext } from '../../composables/useArtifact'
import { useListQuery } from '../../composables/useListQuery'
import { strParam } from '../../composables/useUrlState'
import { artifactPath } from '../../lib/artifactPath'
import { primaryFile } from '../../lib/artifactVersions'
import { t, tp } from '../../i18n'

const ctx = useArtifactContext()

const PAGE_SIZE = 50

const columns: ListColumn[] = [
  { key: 'name', label: t('artifact.dependents.column.name'), grow: true },
  { key: 'version', label: t('artifact.dependents.column.version') },
  { key: 'declared', label: t('artifact.dependents.column.declared') },
  { key: 'scope', label: t('artifact.dependents.column.scope'), dropOrder: 1 },
]

const version = computed(() => ctx.entry.value?.version ?? '')

// The endpoint pages by number and says whether another page follows; the table
// pages by cursor, so the next page number is the cursor.
const list = useListQuery({
  filters: { declared: strParam() },
  paging: 'cursor',
  limit: PAGE_SIZE,
  fetch: async ({ filters, cursor }) => {
    const entry = ctx.entry.value
    const file = entry ? primaryFile(entry) : undefined
    if (!file) return { rows: [], hasMore: false }
    const page = cursor ? Number(cursor) : 1
    const res = await listPackageDependents(ctx.repoName.value, file.id, {
      version: filters.declared === 'this' ? entry?.version : undefined,
      page,
      limit: PAGE_SIZE,
    })
    const rows = res.dependents.map((d) => ({ ...d, key: `${d.name}\u0000${d.version}\u0000${d.declared_version}\u0000${d.scope}` }))
    return { rows, hasMore: res.has_more, nextCursor: res.has_more ? String(page + 1) : undefined }
  },
})
</script>
