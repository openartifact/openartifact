<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- The rows of one mapping: a free-text key, a value from the default slot, and a remove button. -->
<template>
  <fieldset class="space-y-2">
    <legend class="mb-1 block text-sm font-medium text-foreground">{{ legend }}</legend>
    <p class="text-xs text-muted">{{ hint }}</p>
    <div v-for="(row, i) in rows" :key="i" class="flex items-center gap-2" :data-testid="`${name}-row`">
      <input
        v-model="row.from"
        type="text"
        :aria-label="`${fromLabel} ${i + 1}`"
        :placeholder="fromLabel"
        :list="fromList"
        :class="MAPPING_INPUT"
      />
      <span class="shrink-0 text-muted" aria-hidden="true">→</span>
      <slot :row="row" :label="`${toLabel} ${i + 1}`" />
      <button
        type="button"
        class="shrink-0 rounded p-1.5 text-muted hover:bg-danger/10 hover:text-danger"
        :aria-label="`${t('adm.sso.mapping.remove')}: ${row.from || i + 1}`"
        @click="rows.splice(i, 1)"
      >
        <XMarkIcon class="h-4 w-4" aria-hidden="true" />
      </button>
    </div>
    <AppButton variant="secondary" size="xs" @click="rows.push({ from: '', to: '' })">
      <PlusIcon class="h-3.5 w-3.5" aria-hidden="true" />
      {{ addLabel }}
    </AppButton>
  </fieldset>
</template>

<script setup lang="ts">
import { PlusIcon, XMarkIcon } from '@heroicons/vue/24/outline'
import AppButton from '../../../components/AppButton.vue'
import { t } from '../../../i18n'
import type { MappingRow } from '../../../lib/ssoMappings'
import { MAPPING_INPUT } from './ssoMappingStyles'

defineProps<{ name: string; legend: string; hint: string; fromLabel: string; toLabel: string; addLabel: string; fromList?: string }>()
defineSlots<{ default(props: { row: MappingRow; label: string }): unknown }>()
const rows = defineModel<MappingRow[]>({ required: true })
</script>
