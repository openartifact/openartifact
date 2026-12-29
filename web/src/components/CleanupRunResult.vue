<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- What the last run of a cleanup policy removed, and what went wrong; nothing for a policy that never ran. -->
<template>
  <div v-if="policy.last_run_at" class="text-xs">
    <p v-if="policy.last_run_deleted != null" class="text-muted">{{ tp('cleanup.lastRun.removed', { n: formatNumber(policy.last_run_deleted) }) }}</p>
    <p v-if="policy.last_run_error" class="max-w-xs line-clamp-2 break-words text-danger" :title="policy.last_run_error" data-testid="cleanup-run-error">
      {{ policy.last_run_error }}
    </p>
  </div>
</template>

<script setup lang="ts">
import { tp } from '../i18n'
import type { CleanupPolicyView } from '../lib/cleanupPolicy'
import { formatNumber } from '../lib/intl'

defineProps<{ policy: CleanupPolicyView }>()
</script>
