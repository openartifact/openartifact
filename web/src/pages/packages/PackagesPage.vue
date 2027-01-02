<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div>
    <PageHeader :title="t('search.title')" :description="t('search.description')" />

    <SearchControls
      :list="list"
      :mode="mode"
      :auto-checksum="autoChecksum"
      :repos="repoNames"
      :projects="projectOptions"
      @update:mode="setMode"
    />

    <div v-if="plan.kind === 'idle' && loadError" class="rounded-lg border border-border bg-surface" data-testid="search-load-error">
      <StateBlock variant="error" :title="t('search.loadFailed')" :hint="loadError">
        <template #action>
          <AppButton variant="secondary" @click="loadSupport">{{ t('ui.state.retry') }}</AppButton>
        </template>
      </StateBlock>
    </div>
    <div v-else-if="plan.kind === 'idle'" class="rounded-lg border border-border bg-surface" data-testid="search-start">
      <StateBlock variant="empty" :title="t('search.start.title')" :hint="examples.length > 0 ? t('search.start.hintExamples') : t('search.start.hint')">
        <template v-if="examples.length > 0" #action>
          <router-link
            v-for="e in examples"
            :key="e.name"
            :to="{ path: '/packages', query: { q: e.name } }"
            class="max-w-full rounded-md border border-border px-3 py-1.5 text-left hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary max-md:min-h-11"
            data-testid="search-example"
          >
            <code class="block truncate font-mono text-sm text-foreground">{{ e.name }}</code>
            <span class="block truncate text-xs text-muted">{{ e.repository }}</span>
          </router-link>
        </template>
        <template v-else #action>
          <p class="w-full text-sm text-muted">{{ t('search.start.publish') }}</p>
          <div class="flex max-w-full items-start gap-1 rounded-md border border-border bg-surface-hover pl-3 text-left">
            <code class="min-w-0 overflow-x-auto whitespace-pre py-2 font-mono text-xs text-foreground">{{ t('search.start.publishCommand') }}</code>
            <CopyButton :text="t('search.start.publishCommand')" :label="t('ui.state.copyCommand')" />
          </div>
          <AppButton variant="secondary" to="/#connect">{{ t('search.start.connect') }}</AppButton>
        </template>
      </StateBlock>
    </div>
    <section v-if="plan.kind === 'idle' && !loadError && recent.length > 0" class="mt-6" aria-labelledby="pk-recent">
      <h2 id="pk-recent" class="mb-2 text-base font-semibold">{{ t('search.recent.title') }}</h2>
      <RecentPackages :items="recent" />
    </section>

    <div v-else-if="plan.kind === 'invalid-checksum'" class="rounded-lg border border-border bg-surface" data-testid="bad-checksum">
      <StateBlock variant="empty" :title="t('search.badChecksum.title')" :hint="t('search.badChecksum.hint')">
        <template #action>
          <AppButton variant="secondary" @click="setMode('name')">{{ t('search.badChecksum.name') }}</AppButton>
        </template>
      </StateBlock>
    </div>

    <SearchResults v-else-if="plan.kind !== 'idle'" :list="list" :mode="mode" />
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { listRecentPackages, type RecentPackage } from '../../api/dashboard'
import { listAllRepositories } from '../../api/repositories'
import { listProjects } from '../../api/projects'
import AppButton from '../../components/AppButton.vue'
import PageHeader from '../../components/PageHeader.vue'
import RecentPackages from '../../components/packages/RecentPackages.vue'
import SearchControls from '../../components/packages/SearchControls.vue'
import SearchResults from '../../components/packages/SearchResults.vue'
import CopyButton from '../../components/ui/CopyButton.vue'
import StateBlock from '../../components/ui/StateBlock.vue'
import { useSearch } from '../../composables/useSearch'
import { t } from '../../i18n'
import { compareText } from '../../lib/intl'

const { list, plan, mode, autoChecksum, setMode } = useSearch()

// These lists feed the filters and the start screen (examples and recent packages); search itself works without them.
const repoNames = ref<string[]>([])
const projectOptions = ref<{ name: string; label: string }[]>([])
const recent = ref<RecentPackage[]>([])
const loadError = ref('')
// Names to try, taken from what was published last: the search starts from something that exists.
const examples = computed(() => [...new Map(recent.value.map((p) => [p.name, p])).values()].slice(0, 3))

async function loadSupport(): Promise<void> {
  loadError.value = ''
  const [repos, latest, projects] = await Promise.allSettled([
    listAllRepositories({ sort: 'name' }),
    listRecentPackages({ mine: false, limit: 5 }),
    listProjects(),
  ])
  if (repos.status === 'fulfilled') repoNames.value = repos.value.map((r) => r.name)
  if (latest.status === 'fulfilled') recent.value = latest.value
  // The caller's own projects: the project filter only matches projects the caller holds a role in.
  if (projects.status === 'fulfilled') {
    projectOptions.value = projects.value.projects
      .flatMap((p) => (p.name ? [{ name: p.name, label: p.display_name || p.name }] : []))
      .sort((a, b) => compareText(a.label, b.label))
  }
  const failed = [repos, latest, projects].find((r) => r.status === 'rejected')
  if (failed) loadError.value = failed.reason instanceof Error ? failed.reason.message : t('search.loadFailed')
}
onMounted(() => void loadSupport())
</script>
