<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <section class="bg-surface rounded-xl border border-border p-5 space-y-4" :aria-label="t('adm.dt.repos')">
    <div>
      <h3 class="text-sm font-semibold text-foreground">{{ t('adm.dt.repos') }}</h3>
      <p class="text-caption text-muted mt-0.5">{{ t('adm.dt.reposHint') }}</p>
    </div>

    <div class="max-w-sm">
      <label for="dt-repo" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.repository') }}</label>
      <select id="dt-repo" v-model="repo" :class="MONO_INPUT_CLASS" @change="onRepoChange">
        <option value="">{{ t('adm.dt.selectRepo') }}</option>
        <option v-for="r in repos" :key="r.name" :value="r.name">{{ r.name }}</option>
      </select>
    </div>

    <div v-if="repoError" class="text-danger text-sm" role="alert">{{ repoError }}</div>
    <div v-else-if="repoLoading" class="text-muted text-sm" role="status">{{ t('common.loading') }}</div>

    <template v-else-if="repo && effective">
      <!-- Effective configuration -->
      <DependencyTrackEffective :effective="effective" />

      <!-- Override form -->
      <form class="rounded-lg border border-border p-4 space-y-4" @submit.prevent="saveOverride()">
        <div>
          <h4 class="text-xs font-semibold text-foreground">{{ t('adm.dt.override') }}</h4>
          <p class="text-caption text-muted mt-0.5">{{ t('adm.dt.overrideHint') }}</p>
        </div>

        <div class="flex items-center gap-3">
          <AppToggle v-model="form.enabled" labelledby="dt-ovr-enable" />
          <span id="dt-ovr-enable" class="text-sm text-foreground">{{ t('adm.dt.overrideEnabled') }}</span>
        </div>

        <div class="grid grid-cols-2 gap-x-4 gap-y-4">
          <DependencyTrackFields v-model:form="form" v-model:api-key="apiKey" :api-key-set="apiKeySet" :saving="saving" @remove-key="saveOverride('')" />
          <div class="col-span-2 sm:col-span-1">
            <label for="dt-ovr-auto" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.autoPush') }}</label>
            <select id="dt-ovr-auto" v-model="form.auto_push" :class="MONO_INPUT_CLASS">
              <option v-for="o in triOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
            </select>
          </div>
          <div class="col-span-2 sm:col-span-1">
            <label for="dt-ovr-releases" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.releasesOnly') }}</label>
            <select id="dt-ovr-releases" v-model="form.releases_only" :class="MONO_INPUT_CLASS">
              <option v-for="o in triOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
            </select>
          </div>
          <div class="col-span-2 sm:col-span-1">
            <label for="dt-ovr-vex" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.pushVex') }}</label>
            <select id="dt-ovr-vex" v-model="form.push_vex" :class="MONO_INPUT_CLASS">
              <option v-for="o in triOptions" :key="o.value" :value="o.value">{{ o.label }}</option>
            </select>
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-2">
          <AppButton type="submit" size="sm" :loading="saving">{{ t('adm.dt.saveOverride') }}</AppButton>
          <AppButton v-if="hasOverride" variant="danger-outline" size="sm" :disabled="saving" @click="removeOverride">
            {{ t('adm.dt.removeOverride') }}
          </AppButton>
          <AppButton variant="secondary" size="sm" :loading="testing" @click="runTest">{{ t('adm.dt.test') }}</AppButton>
        </div>
      </form>

      <DependencyTrackTestResult :result="testResult" :error="testError" />

      <!-- Manual push -->
      <form class="rounded-lg border border-border p-4 space-y-3" @submit.prevent="push">
        <div>
          <h4 class="text-xs font-semibold text-foreground">{{ t('adm.dt.push') }}</h4>
          <p class="text-caption text-muted mt-0.5">{{ t('adm.dt.pushHint') }}</p>
        </div>
        <div class="flex items-end gap-2">
          <div class="flex-1 max-w-md">
            <label for="dt-artifact-id" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.artifactId') }}</label>
            <input id="dt-artifact-id" v-model="artifactId" type="text" :placeholder="t('adm.dt.artifactIdPlaceholder')" :class="MONO_INPUT_CLASS" />
          </div>
          <AppButton type="submit" size="sm" :loading="pushing" :disabled="artifactId.trim() === ''">{{ t('adm.dt.pushButton') }}</AppButton>
        </div>
      </form>

      <!-- Pushes -->
      <div class="space-y-2">
        <h4 class="text-xs font-semibold text-foreground">{{ t('adm.dt.pushes') }}</h4>
        <p v-if="pushes.length === 0" class="text-sm text-muted">{{ t('adm.dt.noPushes') }}</p>
        <DependencyTrackPushesTable v-else :pushes="pushes" />
      </div>
    </template>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, reactive, ref } from 'vue'
import AppButton from '../../../components/AppButton.vue'
import AppToggle from '../../../components/AppToggle.vue'
import DependencyTrackEffective from './DependencyTrackEffective.vue'
import DependencyTrackFields from './DependencyTrackFields.vue'
import DependencyTrackPushesTable from './DependencyTrackPushesTable.vue'
import DependencyTrackTestResult from './DependencyTrackTestResult.vue'
import { useToastStore } from '../../../stores/toast'
import { listAllRepositories } from '../../../api/repositories'
import type { Repository } from '../../../api/repositories'
import {
  getRepoDependencyTrack,
  saveRepoDependencyTrack,
  deleteRepoDependencyTrack,
  testRepoDependencyTrack,
  pushRepoDependencyTrack,
  listRepoDependencyTrackPushes,
} from '../../../api/dependencyTrack'
import type {
  DependencyTrackRepository,
  DependencyTrackPush,
  DependencyTrackTest,
} from '../../../api/dependencyTrack'
import { MONO_INPUT_CLASS } from '../../../lib/formClasses'
import { skipWhileHidden } from '../../../lib/visibility'
import { t } from '../../../i18n'

// Pushes are polled while one is queued/running, at most MAX_POLLS times.
const POLL_MS = 3000
const MAX_POLLS = 100

type Tri = 'inherit' | 'on' | 'off'

const toasts = useToastStore()

const repos = ref<Repository[]>([])
const repo = ref('')
const repoLoading = ref(false)
const repoError = ref('')
const effective = ref<DependencyTrackRepository['effective'] | null>(null)
const hasOverride = ref(false)
const saving = ref(false)
const testing = ref(false)
const pushing = ref(false)
const testResult = ref<DependencyTrackTest | null>(null)
const testError = ref('')
const artifactId = ref('')
const pushes = ref<DependencyTrackPush[]>([])

const apiKey = ref('')
const apiKeySet = ref(false)
const form = reactive({
  enabled: false,
  base_url: '',
  project_name: '',
  project_version: '',
  auto_push: 'inherit' as Tri,
  push_vex: 'inherit' as Tri,
  releases_only: 'inherit' as Tri,
  name_pattern: '',
  version_pattern: '',
})

const triOptions = computed<Array<{ value: Tri; label: string }>>(() => [
  { value: 'inherit', label: t('adm.dt.inherit') },
  { value: 'on', label: t('adm.dt.on') },
  { value: 'off', label: t('adm.dt.off') },
])

function toTri(v: boolean | null | undefined): Tri {
  return v == null ? 'inherit' : v ? 'on' : 'off'
}
function fromTri(v: Tri): boolean | null {
  return v === 'inherit' ? null : v === 'on'
}

function applyRepo(res: DependencyTrackRepository): void {
  effective.value = res.effective ?? null
  const o = res.override
  hasOverride.value = !!o
  form.enabled = o?.enabled ?? false
  form.base_url = o?.base_url ?? ''
  form.project_name = o?.project_name ?? ''
  form.project_version = o?.project_version ?? ''
  form.auto_push = toTri(o?.auto_push)
  form.push_vex = toTri(o?.push_vex)
  form.releases_only = toTri(o?.releases_only)
  form.name_pattern = o?.name_pattern ?? ''
  form.version_pattern = o?.version_pattern ?? ''
  apiKeySet.value = o?.api_key_set ?? false
  apiKey.value = ''
}

// --- polling -----------------------------------------------------------------

let timer: ReturnType<typeof setInterval> | null = null
let polls = 0
let unmounted = false
// Guards against a slow response for a previously selected repository.
let loadSeq = 0

function stopPolling(): void {
  if (timer !== null) {
    clearInterval(timer)
    timer = null
  }
}

const hasActivePush = (): boolean => pushes.value.some((p) => p.state === 'queued' || p.state === 'running')

function syncPolling(): void {
  if (unmounted || !hasActivePush() || polls >= MAX_POLLS) {
    stopPolling()
    return
  }
  if (timer === null) {
    timer = setInterval(skipWhileHidden(() => void refreshPushes()), POLL_MS)
  }
}

async function refreshPushes(): Promise<void> {
  if (!repo.value) return
  const seq = loadSeq
  polls++
  try {
    const list = await listRepoDependencyTrackPushes(repo.value)
    if (seq !== loadSeq || unmounted) return
    pushes.value = list
  } catch {
    // transient: keep the last list, the next tick retries
  }
  syncPolling()
}

// --- actions -----------------------------------------------------------------

async function loadRepo(): Promise<void> {
  stopPolling()
  polls = 0
  const seq = ++loadSeq
  const name = repo.value
  effective.value = null
  pushes.value = []
  testResult.value = null
  testError.value = ''
  repoError.value = ''
  if (!name) return
  repoLoading.value = true
  try {
    const [cfg, list] = await Promise.all([getRepoDependencyTrack(name), listRepoDependencyTrackPushes(name)])
    if (seq !== loadSeq || unmounted) return
    applyRepo(cfg)
    pushes.value = list
    syncPolling()
  } catch (err) {
    if (seq !== loadSeq) return
    repoError.value = err instanceof Error ? err.message : t('adm.dt.repoLoadFailed')
  } finally {
    if (seq === loadSeq) repoLoading.value = false
  }
}

function onRepoChange(): void {
  void loadRepo()
}

/** `key` undefined keeps the stored key, `''` clears it. */
async function saveOverride(key?: string): Promise<void> {
  if (saving.value || !repo.value) return
  saving.value = true
  try {
    const typed = key ?? (apiKey.value !== '' ? apiKey.value : undefined)
    const res = await saveRepoDependencyTrack(repo.value, {
      enabled: form.enabled,
      base_url: form.base_url,
      ...(typed !== undefined ? { api_key: typed } : {}),
      project_name: form.project_name,
      project_version: form.project_version,
      auto_push: fromTri(form.auto_push),
      push_vex: fromTri(form.push_vex),
      releases_only: fromTri(form.releases_only),
      name_pattern: form.name_pattern,
      version_pattern: form.version_pattern,
    })
    applyRepo(res)
    toasts.success(t('adm.dt.overrideSaved'))
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.dt.overrideSaveFailed'))
  } finally {
    saving.value = false
  }
}

async function removeOverride(): Promise<void> {
  if (saving.value || !repo.value) return
  saving.value = true
  try {
    await deleteRepoDependencyTrack(repo.value)
    toasts.success(t('adm.dt.overrideRemoved'))
    saving.value = false
    await loadRepo()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.dt.overrideRemoveFailed'))
  } finally {
    saving.value = false
  }
}

async function runTest(): Promise<void> {
  if (!repo.value) return
  testing.value = true
  testResult.value = null
  testError.value = ''
  try {
    testResult.value = await testRepoDependencyTrack(repo.value)
  } catch (err) {
    testError.value = err instanceof Error ? err.message : t('adm.dt.testFailed')
  } finally {
    testing.value = false
  }
}

async function push(): Promise<void> {
  const id = artifactId.value.trim()
  if (!id || !repo.value || pushing.value) return
  pushing.value = true
  try {
    await pushRepoDependencyTrack(repo.value, id)
    toasts.success(t('adm.dt.pushQueued'))
    artifactId.value = ''
    polls = 0
    await refreshPushes()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.dt.pushFailed'))
  } finally {
    pushing.value = false
  }
}

onMounted(async () => {
  try {
    const all = await listAllRepositories()
    if (!unmounted) repos.value = all
  } catch (err) {
    repoError.value = err instanceof Error ? err.message : t('adm.dt.repoLoadFailed')
  }
})

onUnmounted(() => {
  unmounted = true
  stopPolling()
})
</script>
