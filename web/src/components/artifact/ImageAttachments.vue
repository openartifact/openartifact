<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- The SBOMs, build provenance, VEX and signatures of an image and its platforms. -->
<template>
  <section aria-labelledby="image-attached" data-testid="image-attached">
    <h2 id="image-attached" class="mb-2 text-base font-semibold text-foreground">{{ t('artifact.attached.title') }}</h2>
    <StateBlock v-if="error" variant="error" :title="t('artifact.attached.loadFailed')" :hint="error">
      <template #action><AppButton variant="secondary" @click="load">{{ t('ui.state.retry') }}</AppButton></template>
    </StateBlock>
    <ListTable
      v-else
      :columns="columns"
      :rows="rows"
      row-key="id"
      :loading="loading"
      :limit="Math.max(rows.length, 1)"
      :caption="t('artifact.attached.title')"
      :empty-title="t('artifact.attached.empty')"
      :empty-hint="t('artifact.attached.emptyHint')"
    >
      <template #cell-kind="{ row }">{{ kindLabel(row as AttachedRow) }}</template>
      <template #cell-platform="{ row }">
        <span v-if="(row as AttachedRow).platform" class="font-mono text-xs">{{ (row as AttachedRow).platform }}</span>
        <template v-else>{{ t('artifact.attached.whole') }}</template>
      </template>
      <template #cell-details="{ row }">
        <ul class="text-xs text-muted">
          <li v-for="line in details(row as AttachedRow)" :key="line" class="break-all">{{ line }}</li>
        </ul>
      </template>
      <template #cell-status="{ row }"><StatusBadge :label="statusLabel((row as AttachedRow).status)" :variant="VARIANT[(row as AttachedRow).status]" /></template>
    </ListTable>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import AppButton from '../AppButton.vue'
import StatusBadge from '../StatusBadge.vue'
import ListTable, { type ListColumn } from '../ui/ListTable.vue'
import StateBlock from '../ui/StateBlock.vue'
import { useArtifactContext } from '../../composables/useArtifact'
import { useImageAttachments } from '../../composables/useImageAttachments'
import { formatDateTime } from '../../lib/datetime'
import type { AttachedRow, AttachedStatus } from '../../lib/imageAttachments'
import { formatNumber } from '../../lib/intl'
import { t, tp } from '../../i18n'

const ctx = useArtifactContext()
const { rows, loading, error, load } = useImageAttachments({
  repo: () => ctx.repoName.value,
  digest: () => ctx.imageDigests.value[0] ?? null,
  fileIds: () => ctx.entry.value?.files.map((f) => f.id) ?? [],
  admin: () => ctx.caps.value.admin,
})

const columns = computed<ListColumn[]>(() => [
  { key: 'kind', label: t('artifact.attestations.col.kind') },
  { key: 'platform', label: t('artifact.layers.platform'), dropOrder: 1 },
  { key: 'details', label: t('artifact.attached.details'), grow: true },
  { key: 'status', label: t('artifact.attestations.col.verified') },
])

const VARIANT: Record<AttachedStatus, 'success' | 'warning' | 'neutral'> = { verified: 'success', unverified: 'warning', unsigned: 'neutral', stored: 'neutral' }

function statusLabel(status: AttachedStatus): string {
  switch (status) {
    case 'verified':
      return t('artifact.attestations.verified')
    case 'unverified':
      return t('artifact.attestations.notVerified')
    case 'unsigned':
      return t('artifact.attached.unsigned')
    default:
      return t('artifact.attached.stored')
  }
}

function kindLabel(row: AttachedRow): string {
  switch (row.kind) {
    case 'provenance':
      return t('artifact.attestations.predicate.provenance')
    case 'vex':
      return 'VEX'
    default:
      return t(`artifact.attestations.kind.${row.kind}`)
  }
}

function details(row: AttachedRow): string[] {
  const { report, provenance, decisions } = row
  if (report) {
    const lines = [`${report.format}${report.spec_version ? ` ${report.spec_version}` : ''}`]
    if (report.component_count != null) lines.push(tp('artifact.attached.packages', { count: formatNumber(report.component_count) }))
    return lines
  }
  if (decisions) return [tp('artifact.attached.decisions', { count: formatNumber(decisions) })]
  const lines: string[] = []
  if (provenance?.source) lines.push(tp('artifact.attached.source', { name: provenance.revision ? `${provenance.source}@${provenance.revision}` : provenance.source }))
  if (provenance?.builder) lines.push(tp('artifact.attached.builder', { name: provenance.builder }))
  if (provenance?.finished_at) lines.push(tp('artifact.attached.built', { date: formatDateTime(provenance.finished_at) }))
  return lines.length > 0 ? lines : [row.predicateType]
}
</script>
