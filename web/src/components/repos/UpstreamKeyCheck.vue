<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  The signing key URLs of a Debian proxy's upstream and whether the keys are good: a warning (an error for a revoked
  key) says what clients will run into. Each release has keys of its own, so it names the keys per release, and the
  fingerprints are there to compare with the vendor's, which no check can do.
-->
<template>
  <div class="space-y-2" data-testid="upstream-key-check">
    <div v-for="url in urls" :key="url" data-testid="key-file">
      <p>{{ url }}</p>
      <template v-if="fileOf(url)">
        <p v-if="!['valid', 'expired', 'revoked'].includes(fileOf(url)!.status)" class="font-sans text-warning">{{ statusText(fileOf(url)!.status) }}</p>
        <p v-for="key in fileOf(url)!.keys" :key="key.fingerprint" class="font-sans text-muted">
          <span class="font-mono">{{ key.fingerprint }}</span>
          <template v-if="key.user_id"> · {{ key.user_id }}</template>
          <span v-if="key.status === 'revoked'" class="font-medium text-danger"> · {{ t('repoDetail.proxy.key.revoked') }}</span>
          <template v-if="key.expires_at"> · {{ tp('repoDetail.proxy.key.expires', { date: formatDate(key.expires_at) }) }}</template>
        </p>
      </template>
    </div>
    <div class="space-y-1 font-sans">
      <p v-if="state === 'loading'" role="status" class="text-muted">{{ t('repoDetail.proxy.key.checking') }}</p>
      <p v-else-if="state === 'failed' || !check" role="status" class="text-muted">{{ t('repoDetail.proxy.key.failed') }}</p>
      <template v-else>
        <p :role="severity === 'ok' ? 'status' : 'alert'" :class="TONE[severity]" :data-severity="severity">{{ statusText(check.status) }}</p>
        <ul v-if="check.suites.length > 0" class="space-y-1">
          <li v-for="suite in check.suites" :key="suite.suite" class="text-muted" data-testid="key-suite">
            <span class="font-mono">{{ suite.suite }}</span> ·
            <span :class="TONE[severityOf(suite.status)]" :data-severity="severityOf(suite.status)" data-testid="key-suite-status">{{ suiteStatusText(suite.status) }}</span>
            <template v-if="suite.signed_by?.length"> · {{ tp('repoDetail.proxy.key.signedBy', { keys: suite.signed_by.join(', ') }) }}</template>
            <template v-else-if="suite.missing_keys?.length"> · {{ tp('repoDetail.proxy.key.missing', { keys: suite.missing_keys.join(', ') }) }}</template>
          </li>
        </ul>
        <p v-if="check.incomplete" class="text-muted" data-testid="key-incomplete">{{ t('repoDetail.proxy.key.incomplete') }}</p>
        <p v-if="check.files.some((file) => file.keys.length > 0)" class="text-muted">{{ t('repoDetail.proxy.key.compare') }}</p>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { checkUpstreamKey, type UpstreamKeyResponse } from '../../api/repositories'
import { formatDate } from '../../lib/datetime'
import { t, tp } from '../../i18n'

const props = defineProps<{ repo: string; urls: string[] }>()

const check = ref<UpstreamKeyResponse | null>(null)
const state = ref<'loading' | 'ready' | 'failed'>('loading')

const TONE = { ok: 'text-muted', warning: 'font-medium text-warning', error: 'font-medium text-danger' } as const

// A revoked key may be in someone else's hands: an error, where the rest only keeps apt from working.
function severityOf(status: string): keyof typeof TONE {
  if (status === 'revoked') return 'error'
  return ['valid', 'unchecked', 'incomplete', 'unset'].includes(status) ? 'ok' : 'warning'
}
const severity = computed(() => severityOf(check.value?.status ?? 'unset'))
const fileOf = (url: string) => (state.value === 'ready' ? check.value?.files.find((file) => file.url === url) : undefined)
const statusText = (status: string) => t(`repoDetail.proxy.key.status.${status}` as 'repoDetail.proxy.key.status.valid')
const suiteStatusText = (status: string) => t(`repoDetail.proxy.key.suite.${status}` as 'repoDetail.proxy.key.suite.valid')

watch(
  () => [props.repo, ...props.urls],
  async (_now, _before, onCleanup) => {
    let current = true
    onCleanup(() => (current = false))
    state.value = 'loading'
    try {
      const answer = await checkUpstreamKey(props.repo)
      if (!current) return
      check.value = answer
      state.value = 'ready'
    } catch {
      if (current) state.value = 'failed'
    }
  },
  { immediate: true },
)
</script>
