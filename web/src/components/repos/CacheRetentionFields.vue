<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Retention of a proxy repository's cached files: delete after the fill, delete
  when idle, and, for an existing repository, a count of what would go now.
-->
<template>
  <div class="space-y-3" data-testid="cache-retention">
    <p class="text-xs text-muted">{{ t('repos.settings.cacheRetentionHint') }}</p>
    <div class="grid gap-3 sm:grid-cols-2">
      <FormField :label="t('repos.settings.cacheMaxAge')" id="rl-cache-max-age" :hint="t('repos.settings.cacheMaxAgeHint')" :error="cacheDaysError(form.cacheMaxAgeDays)">
        <input id="rl-cache-max-age" v-model="form.cacheMaxAgeDays" type="number" min="1" step="1" :placeholder="t('repos.settings.cacheOff')" :class="INPUT_CLASS" />
      </FormField>
      <FormField :label="t('repos.settings.cacheMaxIdle')" id="rl-cache-max-idle" :hint="t('repos.settings.cacheMaxIdleHint')" :error="cacheDaysError(form.cacheMaxIdleDays)">
        <input id="rl-cache-max-idle" v-model="form.cacheMaxIdleDays" type="number" min="1" step="1" :placeholder="t('repos.settings.cacheOff')" :class="INPUT_CLASS" />
      </FormField>
    </div>
    <p v-if="retentionConflicts(form)" role="alert" class="text-sm text-danger">{{ t('repos.settings.cacheRetentionConflict') }}</p>
    <div v-if="repo" class="flex flex-wrap items-center gap-3">
      <AppButton variant="secondary" size="sm" data-testid="cache-preview" :disabled="!previewable" @click="preview">
        {{ t('repos.settings.cachePreview') }}
      </AppButton>
      <p v-if="result" class="text-sm text-muted" role="status" data-testid="cache-preview-result">
        {{ tpn('repos.settings.cachePreviewResult', result.files, { size: formatBytes(result.bytes) }) }}
      </p>
      <p v-if="failure" role="alert" class="text-sm text-danger">{{ failure }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import AppButton from '../AppButton.vue'
import FormField from '../FormField.vue'
import { previewRetention, type CacheRemoval } from '../../api/proxyCache'
import { INPUT_CLASS } from '../../lib/formClasses'
import { formatBytes } from '../../lib/quota'
import { cacheDaysError, cacheDaysOf, retentionConflicts, type RepoForm } from '../../lib/repoForm'
import { t, tpn } from '../../i18n'

const props = defineProps<{ /** The existing repository to preview; empty while creating one. */ repo: string }>()
const form = defineModel<RepoForm>({ required: true })

const result = ref<CacheRemoval | null>(null)
const failure = ref('')
const busy = ref(false)

const previewable = computed(() => {
  const { cacheMaxAgeDays: age, cacheMaxIdleDays: idle } = form.value
  if (busy.value || retentionConflicts(form.value) || cacheDaysError(age) || cacheDaysError(idle)) return false
  return cacheDaysOf(age) !== null || cacheDaysOf(idle) !== null
})

// A count belongs to the values it was asked for.
watch(
  () => [props.repo, form.value.cacheMaxAgeDays, form.value.cacheMaxIdleDays],
  () => {
    result.value = null
    failure.value = ''
  },
)

async function preview(): Promise<void> {
  busy.value = true
  failure.value = ''
  try {
    result.value = await previewRetention(props.repo, cacheDaysOf(form.value.cacheMaxAgeDays), cacheDaysOf(form.value.cacheMaxIdleDays))
  } catch (err) {
    failure.value = err instanceof Error ? err.message : t('repos.settings.cachePreviewFailed')
  } finally {
    busy.value = false
  }
}
</script>
