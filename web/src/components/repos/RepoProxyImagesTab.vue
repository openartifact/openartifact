<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Images a docker proxy has cached, one row per image, like the package list of a
  hosted repository. The cached files themselves, layers included, are the next tab.
-->
<template>
  <div>
    <FilterBar
      :search="list.text.q"
      :search-label="t('repoDetail.images.search')"
      :placeholder="t('repoDetail.images.search')"
      :active="list.filtered.value"
      @update:search="(v) => list.setFilter('q', v)"
      @clear="list.clear"
    />

    <p v-if="list.rows.value.length > 0" class="mb-3 text-xs text-muted">{{ t('repoDetail.images.hint') }}</p>

    <ListTable
      :columns="columns"
      :caption="t('repoDetail.images.caption')"
      :query="list"
      :row-key="(r) => r.name"
      :empty-title="t('repoDetail.proxy.emptyTitle')"
      :empty-hint="tp('repoDetail.proxy.emptyFetch', { upstream: proxyUpstreamLabel(repo) })"
      :empty-command="proxyEmptyCommand(repo)"
    >
      <template #cell-name="{ row }">
        <router-link
          :to="manifestPath(row, row.tags[0]?.name ?? row.digest)"
          class="block truncate font-mono text-sm font-semibold text-foreground hover:text-primary"
          :title="`${repo.name}/${row.name}`"
        >{{ repo.name }}/{{ row.name }}</router-link>
      </template>
      <template #cell-tags="{ row }">
        <span class="flex flex-wrap items-center gap-1.5">
          <router-link
            v-for="tag in row.tags.slice(0, SHOWN_TAGS)"
            :key="tag.name"
            :to="manifestPath(row, tag.name)"
            class="max-w-48 truncate rounded-full border border-border px-2 py-0.5 font-mono text-xs text-foreground hover:border-primary hover:text-primary"
            :title="tag.name"
            data-testid="image-tag"
          >{{ tag.name }}</router-link>
          <router-link
            v-if="row.tag_count > SHOWN_TAGS"
            :to="{ query: { tab: 'packages', q: `${row.name}/manifests/` } }"
            class="text-xs text-muted hover:text-primary"
            data-testid="image-more-tags"
          >{{ tp('repoDetail.images.moreTags', { n: row.tag_count - SHOWN_TAGS }) }}</router-link>
          <span v-if="row.tag_count === 0" class="font-mono text-xs text-muted" :title="row.digest">{{ row.digest.slice(0, 19) }}…</span>
        </span>
      </template>
      <template #cell-size="{ row }"><span class="tabular-nums">{{ formatBytesOrDash(row.size_bytes) }}</span></template>
      <template #cell-last_pulled="{ row }"><RelativeTime :value="row.last_pulled_at" class="text-xs text-muted" /></template>
      <template #cell-security="{ row }"><PackageSecurityCell :row="row" /></template>
      <template #cell-scanned="{ row }">
        <RelativeTime :value="row.scanned_at" :fallback="t('rl.packages.neverScanned')" class="text-xs text-muted" />
      </template>
    </ListTable>
  </div>
</template>

<script setup lang="ts">
import FilterBar from '../ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../ui/ListTable.vue'
import RelativeTime from '../ui/RelativeTime.vue'
import PackageSecurityCell from './PackageSecurityCell.vue'
import { listProxyImages, type ProxyImage } from '../../api/proxyCache'
import type { Repository } from '../../api/repositories'
import { useListQuery } from '../../composables/useListQuery'
import { strParam } from '../../composables/useUrlState'
import { artifactPath } from '../../lib/artifactPath'
import { proxyEmptyCommand, proxyUpstreamLabel } from '../../lib/proxyEmptyCommand'
import { formatBytesOrDash } from '../../lib/quota'
import { t, tp } from '../../i18n'

const props = defineProps<{ repo: Repository }>()

const SHOWN_TAGS = 5

/** The page of a cached manifest: the proxy lists it under its upstream path. */
const manifestPath = (image: ProxyImage, ref: string) => artifactPath(props.repo.name, `${image.name}/manifests/${ref}`)

const list = useListQuery({
  filters: { q: strParam() },
  debounce: ['q'],
  sorts: ['name', 'last_pulled'],
  limit: 20,
  async fetch(req) {
    const res = await listProxyImages(props.repo.name, {
      q: req.filters.q,
      sort: req.sort === 'last_pulled' ? 'last_pulled' : 'name',
      order: req.dir,
      page: req.page,
      limit: req.limit,
    })
    return { rows: res.images, total: res.total }
  },
})

const columns: ListColumn[] = [
  { key: 'name', label: t('repoDetail.images.column.image'), sortable: true, grow: true },
  { key: 'tags', label: t('repoDetail.images.column.tags') },
  { key: 'size', label: t('repoDetail.images.column.size'), align: 'end', dropOrder: 2 },
  { key: 'last_pulled', label: t('repoDetail.images.column.lastPulled'), sortable: true },
  { key: 'security', label: t('rl.column.security') },
  { key: 'scanned', label: t('rl.packages.lastScanned'), dropOrder: 1 },
]
</script>
