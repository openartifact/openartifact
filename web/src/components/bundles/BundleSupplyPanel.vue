<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- SBOM tab of a bundle: the attached CycloneDX document and the push of the bundle to Dependency-Track. -->
<template>
  <div class="space-y-5">
    <section class="rounded-lg border border-border bg-surface p-4 sm:p-5 space-y-3" :aria-label="t('bundles.bom.title')" data-testid="bundle-bom">
      <h2 class="text-sm font-semibold text-foreground">{{ t('bundles.bom.title') }}</h2>
      <template v-if="bundle.bom">
        <p class="text-sm text-foreground">{{ tpn('bundles.bom.summary', bundle.bom.components, { spec: bundle.bom.spec_version }) }}</p>
        <p class="flex items-center gap-2 text-xs text-muted">
          <ShortSha :sha="bundle.bom.sha256" />
          <span class="tabular-nums">{{ formatBytes(bundle.bom.size_bytes) }}</span>
          <RelativeTime :value="bundle.bom.uploaded_at" />
        </p>
      </template>
      <p v-else class="text-sm text-muted">{{ t('bundles.bom.none') }}</p>
      <p class="text-xs text-muted">{{ bundle.state === 'draft' ? t('bundles.bom.draftHint') : t('bundles.bom.frozen') }}</p>
      <div class="flex flex-wrap gap-2">
        <AppButton v-if="bundle.bom" variant="secondary" size="sm" class="max-md:h-11" data-testid="bom-download" @click="download">
          <ArrowDownTrayIcon class="h-4 w-4" aria-hidden="true" />
          {{ t('bundles.bom.download') }}
        </AppButton>
        <template v-if="bundle.state === 'draft'">
          <AppButton variant="secondary" size="sm" class="max-md:h-11" data-testid="bom-attach" :loading="uploading" :disabled="removing" @click="input?.click()">
            {{ bundle.bom ? t('bundles.bom.replace') : t('bundles.bom.attach') }}
          </AppButton>
          <input ref="input" type="file" accept=".json,application/json" class="hidden" data-testid="bom-file" @change="attach" />
          <AppButton v-if="bundle.bom" variant="secondary" size="sm" class="max-md:h-11" data-testid="bom-remove" :loading="removing" :disabled="uploading" @click="remove">
            {{ t('bundles.bom.remove') }}
          </AppButton>
        </template>
      </div>
    </section>

    <section class="rounded-lg border border-border bg-surface p-4 sm:p-5 space-y-3" :aria-label="t('bundles.dtrack.title')" data-testid="bundle-dtrack">
      <h2 class="text-sm font-semibold text-foreground">{{ t('bundles.dtrack.title') }}</h2>
      <p v-if="failed" class="text-sm text-danger" role="alert">{{ failed }}</p>
      <template v-else-if="status">
        <dl v-if="status.push" class="grid grid-cols-[max-content_1fr] gap-x-6 gap-y-2 text-sm">
          <dt class="text-muted">{{ t('adm.dt.col.state') }}</dt>
          <dd class="flex items-center gap-2">
            <StatusBadge :label="t(`adm.dt.state.${status.push.state}`)" :variant="STATE_VARIANT[status.push.state]" />
            <StatusBadge v-if="status.push.latest" :label="t('bundles.dtrack.latest')" variant="neutral" />
          </dd>
          <dt class="text-muted">{{ t('adm.dt.col.project') }}</dt>
          <dd class="break-all font-mono text-xs text-foreground">{{ status.push.project_name }} {{ status.push.project_version }}</dd>
          <dt class="text-muted">{{ t('adm.dt.col.components') }}</dt>
          <dd class="text-foreground tabular-nums">{{ status.push.components }}</dd>
          <template v-if="status.push.detail">
            <dt class="text-muted">{{ t('adm.dt.col.detail') }}</dt>
            <dd class="break-words text-foreground">{{ status.push.detail }}</dd>
          </template>
          <dt class="text-muted">{{ t('adm.dt.col.updated') }}</dt>
          <dd class="text-foreground"><RelativeTime :value="status.push.updated_at" /></dd>
        </dl>
        <p v-else class="text-sm text-muted">{{ t('bundles.dtrack.never') }}</p>
        <p v-if="!status.configured" class="text-xs text-muted">{{ t('bundles.dtrack.notConfigured') }}</p>
        <p v-else-if="bundle.state !== 'sealed'" class="text-xs text-muted">{{ t('bundles.dtrack.sealedOnly') }}</p>
      </template>
      <p v-else class="text-sm text-muted" role="status">{{ t('common.loading') }}</p>
      <div v-if="status || failed" class="flex flex-wrap gap-2">
        <AppButton
          v-if="!failed && status?.configured && bundle.state === 'sealed'"
          variant="secondary"
          size="sm"
          class="max-md:h-11"
          data-testid="dtrack-push"
          :loading="pushing"
          @click="push"
        >
          {{ t('bundles.dtrack.push') }}
        </AppButton>
        <AppButton variant="secondary" size="sm" class="max-md:h-11" data-testid="dtrack-refresh" @click="load">
          {{ t('bundles.dtrack.refresh') }}
        </AppButton>
      </div>
    </section>
  </div>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { ArrowDownTrayIcon } from '@heroicons/vue/24/outline'
import AppButton from '../AppButton.vue'
import StatusBadge from '../StatusBadge.vue'
import ShortSha from '../ShortSha.vue'
import RelativeTime from '../ui/RelativeTime.vue'
import {
  attachBundleBom,
  bundleBomUrl,
  getBundleDependencyTrack,
  pushBundleDependencyTrack,
  removeBundleBom,
  type Bundle,
  type BundleDependencyTrack,
  type BundleDependencyTrackPush,
} from '../../api/bundles'
import { downloadAttachment } from '../../api/client'
import { formatBytes } from '../../lib/quota'
import { useToastStore } from '../../stores/toast'
import { t, tpn } from '../../i18n'

const STATE_VARIANT: Record<BundleDependencyTrackPush['state'], 'success' | 'warning' | 'neutral' | 'danger'> = {
  queued: 'warning',
  running: 'warning',
  done: 'success',
  skipped: 'neutral',
  failed: 'danger',
}

const props = defineProps<{ bundle: Bundle; name: string; version: string }>()
const emit = defineEmits<{ changed: [] }>()

const toasts = useToastStore()
const input = ref<HTMLInputElement | null>(null)
const uploading = ref(false)
const removing = ref(false)
const pushing = ref(false)
const status = ref<BundleDependencyTrack | null>(null)
const failed = ref('')

function message(err: unknown, fallback: string): string {
  return err instanceof Error ? err.message : fallback
}

// Only the answer to the newest status request is shown.
let latestLoad = 0

async function load(): Promise<void> {
  const request = ++latestLoad
  try {
    const res = await getBundleDependencyTrack(props.name, props.version)
    if (request !== latestLoad) return
    status.value = res
    failed.value = ''
  } catch (err) {
    if (request !== latestLoad) return
    failed.value = message(err, t('bundles.dtrack.loadFailed'))
  }
}

// Sealing may queue a push, so the status is read again when the state changes.
watch(
  () => [props.name, props.version, props.bundle.state],
  () => {
    status.value = null
    failed.value = ''
    void load()
  },
  { immediate: true },
)

async function push(): Promise<void> {
  pushing.value = true
  try {
    await pushBundleDependencyTrack(props.name, props.version)
    toasts.success(t('bundles.dtrack.queued'))
    await load()
  } catch (err) {
    toasts.error(message(err, t('bundles.dtrack.pushFailed')))
  } finally {
    pushing.value = false
  }
}

async function attach(event: Event): Promise<void> {
  const el = event.target as HTMLInputElement
  const file = el.files?.[0]
  // Picking the same file again must fire another change.
  el.value = ''
  if (!file) return
  uploading.value = true
  try {
    await attachBundleBom(props.name, props.version, file)
    toasts.success(t('bundles.bom.attached'))
    emit('changed')
  } catch (err) {
    toasts.error(message(err, t('bundles.bom.attachFailed')))
  } finally {
    uploading.value = false
  }
}

async function remove(): Promise<void> {
  removing.value = true
  try {
    await removeBundleBom(props.name, props.version)
    toasts.success(t('bundles.bom.removed'))
    emit('changed')
  } catch (err) {
    toasts.error(message(err, t('bundles.action.failed')))
  } finally {
    removing.value = false
  }
}

async function download(): Promise<void> {
  try {
    await downloadAttachment(bundleBomUrl(props.name, props.version), `${props.name}-${props.version}.cdx.json`)
  } catch (err) {
    toasts.error(message(err, t('bundles.action.downloadFailed')))
  }
}
</script>
