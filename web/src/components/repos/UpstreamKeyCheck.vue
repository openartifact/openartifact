<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Whether the signing key of a Debian proxy's upstream is good: a warning (an error for a revoked key) says what
  clients will run into, and the
  fingerprint is there to compare with the vendor's, which no check can do.
-->
<template>
  <div class="space-y-1 font-sans" data-testid="upstream-key-check">
    <p v-if="state === 'loading'" role="status" class="text-muted">{{ t('repoDetail.proxy.key.checking') }}</p>
    <p v-else-if="state === 'failed' || !check" role="status" class="text-muted">{{ t('repoDetail.proxy.key.failed') }}</p>
    <template v-else>
      <p :role="severity === 'ok' ? 'status' : 'alert'" :class="TONE[severity]" :data-severity="severity">
        {{ t(`repoDetail.proxy.key.status.${check.status}` as 'repoDetail.proxy.key.status.valid') }}
      </p>
      <p v-if="badSuites" :class="TONE[severity]">{{ tp('repoDetail.proxy.key.suites', { suites: badSuites }) }}</p>
      <p v-for="key in check.keys" :key="key.fingerprint" class="break-all text-muted">
        <span class="font-mono text-foreground">{{ key.fingerprint }}</span>
        <template v-if="key.user_id"> · {{ key.user_id }}</template>
        <span v-if="key.status === 'revoked'" class="font-medium text-danger"> · {{ t('repoDetail.proxy.key.revoked') }}</span>
        <template v-if="key.expires_at"> · {{ tp('repoDetail.proxy.key.expires', { date: formatDate(key.expires_at) }) }}</template>
      </p>
      <p v-if="check.keys.length > 0" class="text-muted">{{ t('repoDetail.proxy.key.compare') }}</p>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { checkUpstreamKey, type UpstreamKeyResponse } from '../../api/repositories'
import { formatDate } from '../../lib/datetime'
import { t, tp } from '../../i18n'

const props = defineProps<{ repo: string; url: string }>()

const check = ref<UpstreamKeyResponse | null>(null)
const state = ref<'loading' | 'ready' | 'failed'>('loading')

const TONE = { ok: 'text-muted', warning: 'font-medium text-warning', error: 'font-medium text-danger' } as const

// A revoked key may be in someone else's hands: an error, where the rest only keeps apt from working.
const severity = computed<keyof typeof TONE>(() => {
  const status = check.value?.status ?? 'unset'
  if (status === 'revoked') return 'error'
  return ['valid', 'unchecked', 'unset'].includes(status) ? 'ok' : 'warning'
})
const badSuites = computed(() => (check.value?.suites ?? []).filter((s) => s.status !== 'valid').map((s) => s.suite).join(', '))

watch(
  () => [props.repo, props.url],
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
