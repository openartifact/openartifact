<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Layers tab of a docker image: its build steps, and what each layer brought in (administrators only). -->
<template>
  <MovedTagState v-if="ctx.movedFrom.value" tab="layers" />
  <p v-else-if="loading || (!image && !error)" role="status" class="text-sm text-muted">{{ loading ? t('common.loading') : t('artifact.layers.unknown') }}</p>
  <div v-else class="space-y-6">
    <dl v-if="image || platforms.length > 1" class="flex flex-wrap items-start gap-x-8 gap-y-3 text-sm">
      <div>
        <dt class="text-xs text-muted"><label v-if="platforms.length > 1" for="image-platform">{{ t('artifact.layers.platform') }}</label><template v-else>{{ t('artifact.layers.platform') }}</template></dt>
        <dd class="mt-0.5">
          <select
            v-if="platforms.length > 1"
            id="image-platform"
            :value="platform"
            class="h-9 rounded-lg border border-border-strong bg-surface px-2 font-mono text-sm text-foreground focus:ring-2 focus:ring-primary max-md:h-11"
            @change="selectPlatform(($event.target as HTMLSelectElement).value)"
          >
            <option v-for="p in platforms" :key="p.digest" :value="p.digest">{{ p.platform }}</option>
          </select>
          <span v-else class="font-mono">{{ image?.platform || '–' }}</span>
        </dd>
      </div>
      <template v-if="image">
        <div>
          <dt class="text-xs text-muted">{{ t('artifact.layers.created') }}</dt>
          <dd class="mt-0.5"><RelativeTime :value="image.created_at" fallback="–" /></dd>
        </div>
        <div>
          <dt class="text-xs text-muted">{{ t('artifact.layers.size') }}</dt>
          <dd class="mt-0.5 tabular-nums">{{ formatBytes(image.size) }}</dd>
        </div>
        <div class="min-w-0">
          <dt class="text-xs text-muted">{{ t('artifact.layers.digest') }}</dt>
          <dd class="-mt-1.5 flex items-center gap-1"><span class="truncate font-mono text-xs" :title="image.digest">{{ image.digest.slice(0, 'sha256:'.length + 12) }}</span><CopyButton :text="image.digest" /></dd>
        </div>
      </template>
    </dl>

    <StateBlock v-if="error" variant="error" :title="t('artifact.layers.loadFailed')" :hint="error">
      <template #action><AppButton variant="secondary" data-testid="layers-retry" @click="retry">{{ t('ui.state.retry') }}</AppButton></template>
    </StateBlock>
    <div v-else-if="image" class="grid grid-cols-1 gap-8 min-[1800px]:grid-cols-2">
      <ImageLayerList class="min-w-0" :image="image" :counts="counts" :selected="layer" :selectable="admin && packages?.sbom === true" @select="layer = $event" />
      <ImageContents
        v-if="admin"
        class="min-w-0"
        :findings="findings"
        :packages="packages?.packages ?? []"
        :scans="scans"
        :sbom="packages?.sbom === true"
        :pushable="ctx.repository.value?.repo_type !== 'proxy'"
        :numbers="numbers"
        :layer="layer"
        :loading="contentsLoading"
        :error="contentsError"
        @clear-layer="layer = ''"
        @retry="retry"
      />
      <p v-else class="text-sm text-muted" data-testid="layers-restricted">{{ t('artifact.layers.restricted') }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import AppButton from '../AppButton.vue'
import CopyButton from '../ui/CopyButton.vue'
import RelativeTime from '../ui/RelativeTime.vue'
import StateBlock from '../ui/StateBlock.vue'
import ImageContents from './ImageContents.vue'
import ImageLayerList from './ImageLayerList.vue'
import MovedTagState from './MovedTagState.vue'
import { useArtifactContext } from '../../composables/useArtifact'
import { useImageLayers } from '../../composables/useImageLayers'
import { formatBytes } from '../../lib/quota'
import { t } from '../../i18n'

const ctx = useArtifactContext()
const admin = computed(() => ctx.caps.value.admin)

const { image, platforms, platform, loading, error, packages, scans, findings, counts, numbers, contentsLoading, contentsError, reload, selectPlatform } = useImageLayers({
  repo: () => ctx.repoName.value,
  // The image a moved tag points to now is not the one the page was opened for: nothing of it is loaded.
  digest: () => (ctx.movedFrom.value ? null : (ctx.imageDigests.value[0] ?? null)),
  contents: () => admin.value,
})

// A platform that failed is asked for again, not the first one; without platforms the image itself failed.
const retry = (): Promise<void> => (platforms.value.length > 0 ? selectPlatform(platform.value) : reload())

const layer = ref('')
watch(image, () => {
  layer.value = ''
})
</script>
