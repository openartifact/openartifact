<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Registry garbage collection of a hosted docker repository (global administrators): preview, then run
  after a confirmation, both with the configured grace period.
-->
<template>
  <section class="space-y-4 rounded-lg border border-border bg-surface p-5" :aria-label="t('dockerGc.title')">
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0">
        <h2 class="text-sm font-semibold text-foreground">{{ t('dockerGc.title') }}</h2>
        <p class="mt-1 max-w-2xl text-sm text-muted">{{ t('dockerGc.hint') }}</p>
      </div>
      <div class="flex flex-wrap gap-2">
        <AppButton variant="secondary" size="sm" data-testid="gc-preview" :loading="busy === 'preview'" :disabled="busy !== null" @click="start(true)">
          {{ t('dockerGc.preview') }}
        </AppButton>
        <AppButton v-if="canRun || busy === 'run'" variant="danger" size="sm" data-testid="gc-run" :loading="busy === 'run'" :disabled="busy !== null" @click="confirming = true">
          {{ t('dockerGc.run') }}
        </AppButton>
      </div>
    </div>

    <p v-if="busy" role="status" class="text-sm text-muted" data-testid="gc-progress">
      {{ busy === 'run' ? t('dockerGc.running') : t('dockerGc.previewing') }}
    </p>
    <p v-if="error" role="alert" class="text-sm text-danger" data-testid="gc-error">{{ error }}</p>

    <div v-if="report" class="space-y-3 border-t border-border pt-4 text-sm" data-testid="gc-report">
      <h3 class="font-semibold text-foreground">{{ report.dry_run ? t('dockerGc.previewTitle') : t('dockerGc.resultTitle') }}</h3>
      <StateBlock v-if="nothing && report.dry_run" :title="t('dockerGc.nothing')" :level="3" />
      <dl v-else class="grid grid-cols-2 gap-x-4 gap-y-2 md:grid-cols-4">
        <div v-for="row in totals" :key="row.label">
          <dt class="text-caption text-muted">{{ row.label }}</dt>
          <dd class="font-semibold tabular-nums text-foreground">{{ row.value }}</dd>
        </div>
      </dl>
      <p class="text-muted">{{ tp('dockerGc.gracePeriod', { duration: formatExactDuration(report.grace_period_seconds ?? 0) }) }}</p>
      <p v-if="report.failures" class="text-danger">{{ t('dockerGc.failuresHint') }}</p>
      <p v-if="report.manifests_missing_body" class="text-danger">{{ t('dockerGc.missingBodyHint') }}</p>
      <p v-if="report.manifests_skipped" class="text-warning" data-testid="gc-skipped">{{ t('dockerGc.skippedHint') }}</p>
      <p v-if="!report.dry_run" class="text-muted" data-testid="gc-sweeper">{{ t('dockerGc.sweeper') }}</p>
      <p v-if="report.truncated" class="text-warning" data-testid="gc-truncated">{{ t('dockerGc.truncated') }}</p>

      <div v-for="list in lists" :key="list.title">
        <h4 class="mb-1 font-medium text-foreground">{{ list.title }}</h4>
        <ul class="max-h-64 divide-y divide-border overflow-y-auto rounded-md border border-border">
          <li v-for="entry in list.entries" :key="entry.name" class="flex justify-between gap-3 px-3 py-1.5">
            <span class="min-w-0 truncate font-mono text-xs text-foreground" :title="entry.name">{{ entry.name }}</span>
            <span class="shrink-0 tabular-nums text-muted">{{ formatBytes(entry.size) }}</span>
          </li>
        </ul>
      </div>
    </div>

    <ConfirmDialog
      :open="confirming"
      :title="t('dockerGc.confirmTitle')"
      :description="tp('dockerGc.confirmText', { name: repoName })"
      :confirm-label="t('dockerGc.run')"
      @confirm="start(false)"
      @close="confirming = false"
    />
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import AppButton from '../AppButton.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import StateBlock from '../ui/StateBlock.vue'
import { ApiError } from '../../api/client'
import { runDockerGc, type DockerGcReport } from '../../api/dockerGc'
import { formatExactDuration } from '../../lib/duration'
import { formatNumber } from '../../lib/intl'
import { formatBytes } from '../../lib/quota'
import { t, tp } from '../../i18n'

const props = defineProps<{ repoName: string }>()

/** Answers of a proxy that gave up waiting; a request that got no answer at all is no ApiError. */
const TIMEOUT_STATUSES = new Set([408, 504, 524])

const busy = ref<'preview' | 'run' | null>(null)
const confirming = ref(false)
const report = ref<DockerGcReport | null>(null)
const error = ref('')

const nothing = computed(() => !report.value?.manifests_deleted && !report.value?.blob_refs_deleted)
const canRun = computed(() => report.value?.dry_run === true && !nothing.value)

const totals = computed(() => {
  const r = report.value
  if (!r) return []
  const rows = [
    { label: t('dockerGc.manifests'), value: formatNumber(r.manifests_deleted ?? 0) },
    // Images past quay.expires-after, which can be tagged: only repositories that honour it have any.
    ...(r.manifests_expired ? [{ label: t('dockerGc.expired'), value: formatNumber(r.manifests_expired) }] : []),
    { label: t('dockerGc.blobs'), value: formatNumber(r.blob_refs_deleted ?? 0) },
    { label: r.dry_run ? t('dockerGc.wouldFree') : t('dockerGc.freed'), value: formatBytes(r.bytes_freed ?? 0) },
  ]
  if (!r.dry_run) {
    rows.push(
      { label: t('dockerGc.failures'), value: formatNumber(r.failures ?? 0) },
      { label: t('dockerGc.missingBody'), value: formatNumber(r.manifests_missing_body ?? 0) },
      ...(r.manifests_skipped ? [{ label: t('dockerGc.skipped'), value: formatNumber(r.manifests_skipped) }] : []),
    )
  }
  return rows
})

const lists = computed(() =>
  [
    {
      title: t('dockerGc.manifests'),
      // The default image has no name of its own: it is pulled by the repository name.
      entries: (report.value?.manifests ?? []).map((m) => ({ name: `${m.image || props.repoName}@${m.digest}`, size: m.size })),
    },
    { title: t('dockerGc.blobs'), entries: (report.value?.blobs ?? []).map((b) => ({ name: b.digest, size: b.size })) },
  ].filter((l) => l.entries.length > 0),
)

function failureText(err: unknown, dryRun: boolean): string {
  if (!(err instanceof ApiError) || TIMEOUT_STATUSES.has(err.status)) return dryRun ? t('dockerGc.noAnswerPreview') : t('dockerGc.noAnswerRun')
  if (err.status === 409) return t('dockerGc.busy')
  return err.message
}

async function start(dryRun: boolean): Promise<void> {
  confirming.value = false
  busy.value = dryRun ? 'preview' : 'run'
  error.value = ''
  // A preview is used up by the run it was made for, and replaced by the next one.
  report.value = null
  try {
    report.value = await runDockerGc(props.repoName, dryRun)
  } catch (err) {
    error.value = failureText(err, dryRun)
  } finally {
    busy.value = null
  }
}
</script>
