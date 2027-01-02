<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- The build steps of an image, oldest first. A step that wrote a layer is a toggle that filters the contents by it. -->
<template>
  <section aria-labelledby="image-layers">
    <h2 id="image-layers" class="mb-2 text-base font-semibold text-foreground">{{ tp('artifact.layers.title', { count: layerCount }) }}</h2>
    <p v-if="!image.history" class="mb-3 max-w-2xl text-sm text-muted" data-testid="layers-no-history">{{ t('artifact.layers.noHistory') }}</p>
    <ol class="divide-y divide-border overflow-hidden rounded-lg border border-border bg-surface">
      <li v-for="(step, i) in image.steps" :key="i">
        <component
          :is="step.digest && selectable ? 'button' : 'div'"
          :type="step.digest && selectable ? 'button' : undefined"
          :aria-pressed="step.digest && selectable ? step.digest === selected : undefined"
          class="flex min-h-11 w-full items-center gap-3 px-4 py-2 text-left text-sm"
          :class="[
            step.digest && selectable ? 'hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary' : '',
            step.digest && step.digest === selected ? 'bg-primary-soft' : '',
          ]"
          data-testid="layer-step"
          @click="step.digest && selectable && emit('select', step.digest === selected ? '' : step.digest)"
        >
          <span class="w-6 shrink-0 text-right font-mono text-xs tabular-nums text-muted">{{ i }}</span>
          <span class="min-w-0 flex-1">
            <span class="block truncate font-mono text-xs" :class="step.digest ? 'text-foreground' : 'text-muted'" :title="step.created_by || step.digest">{{ stepCommand(step.created_by) || step.digest }}</span>
            <span v-if="counts.get(step.digest)" class="mt-1 flex flex-wrap items-center gap-x-3" data-testid="layer-findings">
              <template v-for="s in SEVERITIES" :key="s"><SeverityBadge v-if="counts.get(step.digest)![s] > 0" :severity="s" :count="counts.get(step.digest)![s]" /></template>
            </span>
          </span>
          <span class="w-20 shrink-0 text-right font-mono text-xs tabular-nums text-muted">{{ formatBytes(step.size) }}</span>
        </component>
      </li>
    </ol>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import SeverityBadge from '../ui/SeverityBadge.vue'
import type { ImageDetail } from '../../api/images'
import { stepCommand, type SeverityCounts } from '../../lib/imageLayers'
import { formatBytes } from '../../lib/quota'
import { t, tp } from '../../i18n'

const SEVERITIES = ['critical', 'high', 'medium', 'low'] as const

const props = defineProps<{
  image: ImageDetail
  /** Findings by layer digest. */
  counts: Map<string, SeverityCounts>
  /** Digest of the layer the contents are filtered by; empty for none. */
  selected: string
  /** False when there are no contents to filter. */
  selectable: boolean
}>()

const emit = defineEmits<{ select: [digest: string] }>()

const layerCount = computed(() => props.image.steps.filter((s) => s.digest !== '').length)
</script>
