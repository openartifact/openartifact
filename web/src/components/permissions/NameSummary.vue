<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- The first few names of a list as chips and "+N" for the rest; the title carries the whole list. `undefined` is a list still loading, `null` one that could not be read. -->
<template>
  <span v-if="names === undefined" class="text-muted" aria-busy="true">…</span>
  <span v-else-if="names === null" class="text-xs italic text-muted" data-testid="name-summary-unavailable">{{ t('adm.permissions.unavailable') }}</span>
  <span v-else-if="names.length === 0" class="text-muted">—</span>
  <span v-else class="inline-flex max-w-full flex-wrap items-center gap-1 align-middle" :title="names.join(', ')">
    <span v-for="name in names.slice(0, max)" :key="name" class="max-w-32 truncate rounded bg-surface-hover px-2 py-0.5 font-mono text-xs text-foreground/80">{{ name }}</span>
    <span v-if="names.length > max" class="text-xs text-muted" data-testid="name-summary-more">+{{ names.length - max }}</span>
  </span>
</template>

<script setup lang="ts">
import { t } from '../../i18n'

withDefaults(defineProps<{ names: string[] | null | undefined; max?: number }>(), { max: 2 })
</script>
