<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Scan state of a package in a list: its findings by severity, held or with secrets, clean, or never scanned. -->
<template>
  <span v-if="found" class="flex flex-wrap items-center gap-x-3 gap-y-0.5">
    <span v-if="quarantined" class="text-xs font-medium text-danger">{{ t('artifact.badge.quarantined') }}</span>
    <SeverityBadge v-for="s in severities" :key="s" :severity="s" :count="security[s]" />
    <span v-if="secrets" class="text-xs font-medium text-danger">{{ tpn('rl.security.secrets', secrets) }}</span>
  </span>
  <span v-else-if="scannedAt" class="inline-flex items-center gap-1.5 text-xs font-medium text-success">
    <CheckCircleIcon class="h-3.5 w-3.5" aria-hidden="true" />{{ t('rl.security.clean') }}
  </span>
  <span v-else class="whitespace-nowrap text-xs text-muted">{{ t('rl.security.unscanned') }}</span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { CheckCircleIcon } from '@heroicons/vue/20/solid'
import SeverityBadge from '../ui/SeverityBadge.vue'
import type { PackageGroup } from '../../api/repositories'
import { t, tpn } from '../../i18n'

const props = defineProps<{ security: PackageGroup['security']; scannedAt?: string; secrets?: number; quarantined?: boolean }>()

const severities = computed(() => (['critical', 'high', 'medium', 'low'] as const).filter((s) => props.security[s] > 0))
const found = computed(() => severities.value.length > 0 || props.quarantined || (props.secrets ?? 0) > 0)
</script>
