<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Everything a repository's maintainers configure, in one place: the same fields as the create drawer,
  the storage quota, package curation (proxies), cleanup policies, federation and deletion.
-->
<template>
  <div class="space-y-6">
    <form class="space-y-4 rounded-lg border border-border bg-surface p-5" novalidate :aria-label="t('rl.settings.general')" @submit.prevent="save">
      <h2 class="text-sm font-semibold text-foreground">{{ t('rl.settings.general') }}</h2>
      <FormField :label="t('repos.settings.description')" id="rl-description">
        <textarea id="rl-description" v-model="form.description" rows="2" :class="INPUT_CLASS" />
      </FormField>
      <RepoDefaultsRows v-model="form" mode="edit" :is-admin="session.isAdmin" :policy="null" :candidates="candidates" :hosted="hostedNames" :members-state="membersState" :catalog-ready="catalogReady" :catalog-error="catalogError" @retry-members="loadMembers" @retry-catalog="reloadCatalog" />
      <p v-if="saveError" role="alert" class="text-sm text-danger">{{ saveError }}</p>
      <div class="flex justify-end">
        <AppButton type="submit" :disabled="!dirty || !valid" :loading="saving">{{ saving ? t('common.saving') : t('common.save') }}</AppButton>
      </div>
    </form>

    <section class="space-y-4 rounded-lg border border-border bg-surface p-5" :aria-label="t('repos.settings.quota')">
      <h2 class="text-sm font-semibold text-foreground">{{ t('repos.settings.quota') }}</h2>
      <p v-if="usage" class="text-sm text-muted" data-testid="usage-line">
        {{ tp('rl.settings.usage', { packages: usage.package_count, versions: usage.version_count, size: formatBytes(usage.size_bytes) }) }}
      </p>
      <QuotaBar v-if="usage" :used="usage.quota.used_bytes" :limit="usage.quota.limit_bytes" />
      <p v-else-if="usageFailed" class="text-xs text-muted">{{ t('rl.settings.usageUnavailable') }}</p>
      <AppButton variant="secondary" size="sm" :aria-expanded="quotaOpen" aria-controls="rl-quota-editor" data-testid="quota-toggle" @click="quotaOpen = !quotaOpen">
        {{ quotaOpen ? t('rl.settings.hideQuota') : t('rl.settings.editQuota') }}
      </AppButton>
      <div v-if="quotaOpen" id="rl-quota-editor"><RepoQuotaTab :repo-name="repo.name" @changed="loadUsage" /></div>
    </section>

    <ApkKeyPanel v-if="repo.format === 'apk' && repo.repo_type !== 'proxy'" :repo="repo.name" />
    <NixKeyPanel v-if="repo.format === 'nix' && repo.repo_type !== 'proxy'" :repo="repo.name" />

    <RepoAttestationTrust v-if="trusts" :repo="repo.name" />

    <RepoCurationSection v-if="curates" :repo="repo" @saved="(r) => emit('saved', r)" />

    <section class="space-y-4 rounded-lg border border-border bg-surface p-5" :aria-label="t('repoDetail.tab.cleanup')">
      <h2 class="text-sm font-semibold text-foreground">{{ t('repoDetail.tab.cleanup') }}</h2>
      <RepoCleanupTab :repo-name="repo.name" :format="repo.format" />
    </section>

    <RepoDockerGcSection v-if="collects" :repo-name="repo.name" />

    <section v-if="session.isAdmin && showsFederation(repo)" class="space-y-4 rounded-lg border border-border bg-surface p-5" :aria-label="t('federation.tab')">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0">
          <h2 class="text-sm font-semibold text-foreground">{{ t('federation.tab') }}</h2>
          <p v-if="!federationShown" class="mt-1 max-w-xl text-sm text-muted" data-testid="federation-off">{{ t('rl.federation.off') }}</p>
        </div>
        <AppButton v-if="!federationShown" variant="secondary" size="sm" data-testid="federation-setup" @click="federationOpen = true">{{ t('rl.federation.setup') }}</AppButton>
      </div>
      <RepoFederationTab v-if="federationShown" :repo="repo" @toggled="onFederationToggled" />
    </section>

    <section class="space-y-3 rounded-lg border border-danger/40 bg-surface p-5" :aria-label="t('rl.settings.danger')">
      <h2 class="text-sm font-semibold text-danger">{{ t('rl.settings.danger') }}</h2>
      <p class="max-w-xl text-sm text-muted">{{ repoDeleteHint(effectiveRetention(repo)) }}</p>
      <AppButton variant="danger-outline" data-testid="delete-repo" @click="deleteOpen = true">{{ t('rl.settings.delete') }}</AppButton>
    </section>

    <RepoDeleteDialog :open="deleteOpen" :name="repo.name" :retention-days="effectiveRetention(repo)" :busy="deleting" @close="deleteOpen = false" @confirm="remove" />
  </div>
</template>

<script setup lang="ts">
import { useLoadable } from '../../composables/useLoadable'
import { computed, onMounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import AppButton from '../AppButton.vue'
import FormField from '../FormField.vue'
import RepoDeleteDialog from '../RepoDeleteDialog.vue'
import { effectiveRetention, repoDeleteHint } from '../../lib/trash'
import ApkKeyPanel from './ApkKeyPanel.vue'
import NixKeyPanel from './NixKeyPanel.vue'
import RepoAttestationTrust from './RepoAttestationTrust.vue'
import QuotaBar from './QuotaBar.vue'
import RepoCleanupTab from './RepoCleanupTab.vue'
import RepoCurationSection from './RepoCurationSection.vue'
import RepoDockerGcSection from './RepoDockerGcSection.vue'
import RepoDefaultsRows from './RepoDefaultsRows.vue'
import RepoFederationTab from './RepoFederationTab.vue'
import RepoQuotaTab from './RepoQuotaTab.vue'
import {
  deleteRepository,
  getRepositoryUsage,
  listAllRepositories,
  listRepoMembers,
  updateRepoMembers,
  updateRepository,
  type Repository,
  type RepositoryUsage,
} from '../../api/repositories'
import { showsFederation } from '../../lib/federation'
import { INPUT_CLASS } from '../../lib/formClasses'
import { NO_CURATION_FORMATS } from '../../lib/formats.generated'
import { keepEdits } from '../../lib/formMerge'
import { formatBytes } from '../../lib/quota'
import { buildUpdateBody, formValid, repoFormFrom, type RepoForm } from '../../lib/repoForm'
import { useSessionStore } from '../../stores/session'
import { useToastStore } from '../../stores/toast'
import { t, tp } from '../../i18n'

const props = defineProps<{ repo: Repository }>()
const emit = defineEmits<{ saved: [repo: Repository] }>()

const session = useSessionStore()
const toasts = useToastStore()
const router = useRouter()

// Curation rules decide what a proxy may serve: only the repository's maintainers and global admins manage them.
const curates = computed(() => props.repo.repo_type === 'proxy' && !NO_CURATION_FORMATS.some((f) => f === props.repo.format) && (session.isAdmin || props.repo.permissions?.admin === true))

// The attestation trust is read and written by the repository's admins (and global admins), docker repositories only.
const trusts = computed(() => props.repo.format === 'docker' && (session.isAdmin || props.repo.permissions?.admin === true))

// Registry garbage collection is a global administrator's action on a hosted docker repository.
const collects = computed(() => session.isAdmin && props.repo.format === 'docker' && (props.repo.repo_type ?? 'hosted') === 'hosted')

// The complete member list of a group, null while unknown. The server leaves member_repos out of a response
// when the caller may not see it or the lookup failed: absent is not empty, and saving a list built on an
// empty guess would drop the existing members.
const knownMembers = ref<string[] | null>(props.repo.repo_type === 'group' ? (props.repo.member_repos ?? null) : [])
const membersState = ref<'ready' | 'loading' | 'failed'>(knownMembers.value === null ? 'loading' : 'ready')

const form = ref(repoFormFrom(props.repo))
const initial = ref(JSON.stringify(form.value))
const dirty = computed(() => JSON.stringify(form.value) !== initial.value)
// The name is fixed after creation, so the create-time name rules do not apply: an empty prefix and the stored name always pass.
const valid = computed(() => formValid(form.value, '', false))
const saving = ref(false)
const saveError = ref('')

// Bumped by every commit of a member list, so a members GET that finishes after a newer list is known
// is dropped instead of overwriting it.
let membersGeneration = 0

// The same repository comes in again when another section of the page saved it (cleanup, quota, federation):
// what the user is typing here stays.
function reset(repo: Repository, previous: Repository): void {
  // A response without member_repos keeps the list already known.
  if (repo.repo_type === 'group' && repo.member_repos) {
    membersGeneration++
    knownMembers.value = [...repo.member_repos]
    membersState.value = 'ready'
  }
  const next = repoFormFrom({ ...repo, member_repos: knownMembers.value ?? undefined })
  form.value = repo.id === previous.id ? keepEdits(form.value, JSON.parse(initial.value) as RepoForm, next) : next
  initial.value = JSON.stringify(next)
}
watch(() => props.repo, reset)

// Reads the complete list from the members route; the form's members are not touched by the user until then.
async function loadMembers(): Promise<void> {
  const generation = ++membersGeneration
  membersState.value = 'loading'
  try {
    const names = (await listRepoMembers(props.repo.name)).map((m) => m.name)
    if (generation !== membersGeneration) return
    knownMembers.value = names
    form.value = { ...form.value, members: [...names] }
    initial.value = JSON.stringify({ ...JSON.parse(initial.value), members: names })
    membersState.value = 'ready'
  } catch {
    if (generation === membersGeneration) membersState.value = 'failed'
  }
}

// Only a group picks members from the other repositories. A failed catalog stays not ready: an empty list
// from a failure must not clear the deploy target.
const {
  data: others,
  loading: catalogLoading,
  error: catalogError,
  reload: reloadCatalog,
} = useLoadable<Repository[]>(async () => (props.repo.repo_type === 'group' ? listAllRepositories() : []), [])
const catalogReady = computed(() => props.repo.repo_type !== 'group' || (!catalogLoading.value && !catalogError.value))
const candidates = computed(() =>
  others.value.filter((r) => r.format === props.repo.format && r.repo_type !== 'group' && r.name !== props.repo.name).map((r) => r.name),
)

const hostedNames = computed(() =>
  others.value.filter((r) => r.format === props.repo.format && r.repo_type === 'hosted' && r.name !== props.repo.name).map((r) => r.name),
)

const usage = ref<RepositoryUsage | null>(null)
const usageFailed = ref(false)
const quotaOpen = ref(false)

async function loadUsage(): Promise<void> {
  try {
    usage.value = await getRepositoryUsage(props.repo.name)
    usageFailed.value = false
  } catch {
    usage.value = null
    usageFailed.value = true
  }
}

onMounted(() => {
  void loadUsage()
  if (props.repo.repo_type === 'group' && knownMembers.value === null) void loadMembers()
})

async function save(): Promise<void> {
  if (saving.value || !dirty.value || !valid.value) return
  saving.value = true
  saveError.value = ''
  const sent = JSON.stringify(form.value)
  try {
    // The members go first: the deploy target sent with the settings must be one of them.
    const before = knownMembers.value
    // Members are only written once the complete list is known (the editor is locked until then).
    const membersChanged = props.repo.repo_type === 'group' && before !== null && form.value.members.join('\n') !== before.join('\n')
    if (membersChanged) await updateRepoMembers(props.repo.name, form.value.members)
    let updated = await updateRepository(props.repo.name, buildUpdateBody(form.value, props.repo, { isAdmin: session.isAdmin }))
    // The PATCH answer is the current list when it has one (even []); only when it omits the members,
    // report the list this save stored or already knew.
    if (props.repo.repo_type === 'group') {
      const stored = updated.member_repos ?? (membersChanged ? [...form.value.members] : (before ?? undefined))
      if (stored) {
        membersGeneration++
        knownMembers.value = [...stored]
        membersState.value = 'ready'
        updated = { ...updated, member_repos: [...stored] }
      }
    }
    toasts.success(t('rl.settings.saved'))
    // Only what was typed while the request ran is still an edit.
    initial.value = sent
    emit('saved', updated)
  } catch (err) {
    saveError.value = err instanceof Error ? err.message : t('repos.settings.saveFailed')
  } finally {
    saving.value = false
  }
}

// Federation: a repository without it shows one row that says so and offers the set-up.
const federationOpen = ref(false)
const federationShown = computed(() => federationOpen.value || props.repo.federated === true)

function onFederationToggled(enabled: boolean): void {
  emit('saved', { ...props.repo, federated: enabled })
}

const deleteOpen = ref(false)
const deleting = ref(false)

async function remove(): Promise<void> {
  deleting.value = true
  try {
    await deleteRepository(props.repo.name)
    deleteOpen.value = false
    await router.push('/repos')
  } catch (err) {
    toasts.error(t('repoDetail.deleteRepoFailed'), err instanceof Error ? err.message : undefined)
  } finally {
    deleting.value = false
  }
}
</script>
