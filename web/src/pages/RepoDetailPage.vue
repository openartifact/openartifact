<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div>
    <PageHeader :title="repoName" :description="repo?.description || undefined">
      <template v-if="repo" #meta>
        <RepoMeta :repo="repo" />
      </template>
      <template v-if="repo && canUpload" #actions>
        <AppButton variant="secondary" :aria-expanded="showUpload" @click="showUpload = !showUpload">
          <ArrowUpTrayIcon class="h-4 w-4 text-muted" aria-hidden="true" />
          {{ t('repoDetail.upload') }}
        </AppButton>
      </template>
    </PageHeader>

    <div v-if="loading" role="status" class="space-y-3" data-testid="repo-loading">
      <span class="sr-only">{{ t('common.loading') }}</span>
      <div class="h-24 animate-pulse rounded-lg bg-surface-hover" aria-hidden="true" />
      <div class="h-48 animate-pulse rounded-lg bg-surface-hover" aria-hidden="true" />
    </div>

    <div v-else-if="loadError" class="rounded-lg border border-border bg-surface">
      <StateBlock variant="error" :title="notFound ? t('rl.detail.notFound') : undefined" :hint="loadError">
        <template #action>
          <AppButton v-if="!notFound" variant="secondary" @click="load()">{{ t('ui.state.retry') }}</AppButton>
          <AppButton variant="secondary" to="/repos">{{ t('rl.detail.backToList') }}</AppButton>
        </template>
      </StateBlock>
    </div>

    <template v-else-if="repo">
      <div class="mb-6 space-y-4">
        <ConnectClientPanel :format="repo.format" :repo="repo.name" :repo-type="repo.repo_type" :read-only="repo.repo_type === 'proxy' || repo.repo_type === 'group'" />
        <PackageUploadZone v-if="canUpload && showUpload" id="repo-upload" :repo="repo.name" :format="repo.format" @uploaded="onUploaded" />
        <ProxySettingsCard v-if="repo.repo_type === 'proxy'" :repo="repo" @saved="adopt" />
      </div>

      <AppTabs :key="repoName" :tabs="tabs" :label="t('repoDetail.tabs')">
        <template #panel-members><RepoMembersTab :repo="repo.name" /></template>
        <template #panel-images><RepoProxyImagesTab :repo="repo" /></template>
        <template #panel-packages><RepoPackagesTab :key="uploads" :repo="repo" :can-upload="canUpload" @upload="openUpload" /></template>
        <template #panel-activity><RepoActivityTab :repo="repo.name" :admin="repoAdmin" /></template>
        <template #panel-security><RepoSecurityTab :repo="repo.name" /></template>
        <template #panel-ai><RepoAIAnalysisTab :repo="repo.name" /></template>
        <template #panel-trash><TrashList :repo="repo.name" :permissions="repo.permissions" /></template>
        <template #panel-settings><RepoSettings :repo="repo" @saved="adopt" /></template>
      </AppTabs>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, nextTick, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { ArrowUpTrayIcon } from '@heroicons/vue/24/outline'
import AppButton from '../components/AppButton.vue'
import ConnectClientPanel from '../components/ConnectClientPanel.vue'
import { canUpload as canUploadFormat } from '../lib/uploadPlans'
import PageHeader from '../components/PageHeader.vue'
import RepoMeta from '../components/RepoMeta.vue'
import RepoPackagesTab from '../components/repos/RepoPackagesTab.vue'
import AppTabs from '../components/ui/AppTabs.vue'
import StateBlock from '../components/ui/StateBlock.vue'
import { ApiError } from '../api/client'
import { getRepository, type Repository } from '../api/repositories'
import type { TabDef } from '../composables/useUrlTab'
import { asyncTab } from '../lib/asyncTab'
import { useSessionStore } from '../stores/session'
import { t } from '../i18n'

const route = useRoute()
const session = useSessionStore()

// Loaded when the tab is first shown.
// Only the Packages tab is open on arrival: the other tabs, the upload zone and the proxy card load when shown.
const RepoProxyImagesTab = asyncTab(() => import('../components/repos/RepoProxyImagesTab.vue'))
const RepoActivityTab = asyncTab(() => import('../components/repos/RepoActivityTab.vue'))
const RepoMembersTab = asyncTab(() => import('../components/repos/RepoMembersTab.vue'))
const RepoSecurityTab = asyncTab(() => import('../components/repos/RepoSecurityTab.vue'))
const RepoAIAnalysisTab = asyncTab(() => import('../components/repos/RepoAIAnalysisTab.vue'))
const TrashList = asyncTab(() => import('../components/trash/TrashList.vue'))
const RepoSettings = asyncTab(() => import('../components/repos/RepoSettings.vue'))
const PackageUploadZone = defineAsyncComponent(() => import('../components/PackageUploadZone.vue'))
const ProxySettingsCard = defineAsyncComponent(() => import('../components/repos/ProxySettingsCard.vue'))

const repoName = computed(() => route.params.repo as string)
const repo = ref<Repository | null>(null)
const loading = ref(true)
const loadError = ref('')
const notFound = ref(false)
const showUpload = ref(false)
// Bumped after an upload so the package list refetches.
const uploads = ref(0)

// Global admins and maintainers/owners of the repository's project (repo.permissions.admin).
const repoAdmin = computed(() => session.isAdmin || repo.value?.permissions?.admin === true)
// The browser uploads the formats that have a plan in lib/uploadPlans.ts (nix shows its `nix copy` instructions); the others
// are published with their native client tooling. Proxy and group repositories are read-only.
const canUpload = computed(
  () =>
    (session.isAdmin || repo.value?.permissions?.write === true) &&
    (repo.value?.repo_type ?? 'hosted') === 'hosted' &&
    canUploadFormat(repo.value?.format),
)

const tabs = computed<TabDef[]>(() => {
  const type = repo.value?.repo_type ?? 'hosted'
  return [
    { id: 'members', label: t('repoDetail.tab.members'), hidden: type !== 'group' || !repoAdmin.value },
    { id: 'images', label: t('repoDetail.tab.images'), hidden: type !== 'proxy' || repo.value?.format !== 'docker' },
    { id: 'packages', label: type === 'proxy' ? t('repoDetail.tab.cached') : t('repoDetail.tab.packages'), hidden: type === 'group' },
    { id: 'activity', label: t('rl.tab.activity') },
    { id: 'security', label: t('rl.tab.security') },
    // The AI analysis endpoints need the global manage permission.
    { id: 'ai', label: t('rl.tab.ai'), hidden: !session.isAdmin },
    // Repo-scoped permissions come from the server, so principals with a delete grant also see the trash.
    { id: 'trash', label: t('trash.title'), hidden: !(session.isAdmin || repo.value?.permissions?.delete === true) },
    { id: 'settings', label: t('rl.tab.settings'), hidden: !repoAdmin.value },
  ]
})

// The empty package list offers the same upload as the header button: open the zone and bring it into view.
function openUpload(): void {
  showUpload.value = true
  void nextTick(() => document.getElementById('repo-upload')?.scrollIntoView?.({ block: 'center' }))
}

function onUploaded(): void {
  uploads.value++
}

// A write answer without member_repos does not know the members (they are left out for callers who may not
// see them and when the lookup failed): keep the list already loaded rather than reading it as empty.
function adopt(next: Repository): void {
  const known = repo.value?.name === next.name ? repo.value.member_repos : undefined
  repo.value = next.member_repos === undefined && known !== undefined ? { ...next, member_repos: known } : next
}

let generation = 0

async function load(): Promise<void> {
  const mine = ++generation
  loading.value = true
  loadError.value = ''
  notFound.value = false
  try {
    const res = await getRepository(repoName.value)
    if (mine === generation) repo.value = res
  } catch (err) {
    if (mine !== generation) return
    repo.value = null
    notFound.value = err instanceof ApiError && err.status === 404
    loadError.value = err instanceof Error ? err.message : t('repoDetail.loadFailed')
  } finally {
    if (mine === generation) loading.value = false
  }
}

// The router reuses this component between /repos/a and /repos/b.
watch(
  repoName,
  () => {
    showUpload.value = false
    void load()
  },
  { immediate: true },
)
</script>
