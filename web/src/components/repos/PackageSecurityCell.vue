<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Security of one row of a package or image list: its findings by severity, clean, or not scanned. -->
<template>
  <span v-if="found.length > 0" class="flex flex-wrap items-center gap-x-3 gap-y-0.5">
    <SeverityBadge v-for="s in found" :key="s" :severity="s" :count="row.security[s]" />
  </span>
  <span v-else-if="row.scanned_at" class="inline-flex items-center gap-1.5 text-xs font-medium text-success">
    <CheckCircleIcon class="h-3.5 w-3.5" aria-hidden="true" />{{ t('rl.security.clean') }}
  </span>
  <span v-else class="text-xs text-muted">{{ t('rl.security.unscanned') }}</span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { CheckCircleIcon } from '@heroicons/vue/20/solid'
import SeverityBadge from '../ui/SeverityBadge.vue'
import type { PackageGroup } from '../../api/repositories'
import { t } from '../../i18n'

const props = defineProps<{ row: Pick<PackageGroup, 'security' | 'scanned_at'> }>()

const SEVERITIES = ['critical', 'high', 'medium', 'low'] as const
const found = computed(() => SEVERITIES.filter((s) => props.row.security[s] > 0))
</script>
