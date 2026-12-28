<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Removes a cached file, or every cached file of its package version, from a
  proxy repository; the next request fetches it again. Administrators only.
-->
<template>
  <div class="flex flex-wrap gap-2" data-testid="cache-remove">
    <AppButton variant="secondary" size="sm" data-testid="cache-remove-file" @click="pending = 'file'">
      {{ t('artifact.cacheRemove.file') }}
    </AppButton>
    <AppButton v-if="cacheVersion" variant="secondary" size="sm" data-testid="cache-remove-version" @click="pending = 'version'">
      {{ t('artifact.cacheRemove.version') }}
    </AppButton>
    <ConfirmDialog
      :open="pending !== null"
      :title="pending === 'version' && cacheVersion ? tp('artifact.cacheRemove.versionTitle', { name: cacheVersion.package, version: cacheVersion.version }) : tp('artifact.cacheRemove.fileTitle', { name: fileName })"
      :description="t('artifact.cacheRemove.description')"
      :confirm-label="t('artifact.cacheRemove.confirm')"
      :busy-label="t('artifact.cacheRemove.busy')"
      :busy="busy"
      @confirm="remove"
      @close="pending = null"
    />
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import AppButton from '../AppButton.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import { removeCachedFile, removeCachedVersion } from '../../api/proxyCache'
import type { CacheVersion } from '../../api/generated/types.gen'
import { useToastStore } from '../../stores/toast'
import { t, tp, tpn } from '../../i18n'

const props = defineProps<{ repo: string; id: string; fileName: string; cacheVersion?: CacheVersion }>()

const router = useRouter()
const toasts = useToastStore()
const pending = ref<'file' | 'version' | null>(null)
const busy = ref(false)

async function remove(): Promise<void> {
  const what = pending.value
  if (!what) return
  busy.value = true
  try {
    const v = props.cacheVersion
    const out = what === 'version' && v ? await removeCachedVersion(props.repo, v.package, v.version) : await removeCachedFile(props.repo, props.id)
    pending.value = null
    toasts.success(tpn('artifact.cacheRemove.done', out.files))
    await router.push({ path: `/repos/${encodeURIComponent(props.repo)}`, query: { tab: 'packages' } })
  } catch (err) {
    toasts.error(t('artifact.cacheRemove.failed'), err instanceof Error ? err.message : undefined)
  } finally {
    busy.value = false
  }
}
</script>
