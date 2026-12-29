<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Chains of declared dependencies, from a hosted package down to `target`. -->
<template>
  <ul class="space-y-1.5" data-testid="dependent-paths">
    <li v-for="(chain, i) in paths" :key="i" class="flex flex-wrap items-center gap-x-1.5 gap-y-1 text-xs">
      <template v-for="(step, j) in chain" :key="j">
        <span class="min-w-0 break-all">
          <RouterLink :to="dependentPath(step)" class="font-mono text-primary hover:underline">{{ step.name }}@{{ step.version }}</RouterLink>
          <span class="ml-1 text-caption text-muted">{{ step.repository }}</span>
          <span v-if="step.scope !== 'compile' || step.optional" class="ml-1 text-caption text-muted">({{ scopeLabel(step, t('artifact.dependents.optional')) }})</span>
          <span v-if="!step.resolved" class="ml-1 text-caption text-warning">{{ t('artifact.dependents.unresolved') }}</span>
        </span>
        <span class="text-muted" aria-hidden="true">→</span>
      </template>
      <span class="break-all font-mono">{{ target }}</span>
    </li>
  </ul>
</template>

<script setup lang="ts">
import type { PackageDependent } from '../../api/artifact'
import { dependentPath, scopeLabel } from '../../lib/dependents'
import { t } from '../../i18n'

defineProps<{ paths: PackageDependent[][]; target: string }>()
</script>
