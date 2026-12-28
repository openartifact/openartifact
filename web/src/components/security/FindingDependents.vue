<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Who declares a dependency on the package version of a Maven finding, across the
  repositories the caller may read: the chains from hosted packages, then the
  direct dependents.
-->
<template>
  <section class="border-t border-border pt-4" data-testid="finding-dependents">
    <h3 class="text-sm font-semibold text-foreground">{{ t('security.dependents.title') }}</h3>
    <p class="mb-2 mt-0.5 text-caption text-muted">{{ t('artifact.dependents.note') }}</p>
    <p v-if="failed" class="text-sm text-danger" role="alert">{{ t('security.dependents.failed') }}</p>
    <p v-else-if="!result" class="text-sm text-muted">{{ t('security.detail.loading') }}</p>
    <p v-else-if="result.dependents.length === 0" class="text-sm text-muted">{{ t('security.dependents.none') }}</p>
    <div v-else class="space-y-3">
      <div v-if="result.paths?.length">
        <h4 class="mb-1 text-xs font-semibold text-muted">{{ t('artifact.dependents.paths') }}</h4>
        <DependentPaths :paths="result.paths" :target="target" />
        <p v-if="result.paths_truncated" class="mt-1 text-caption text-muted">{{ t('artifact.dependents.pathsTruncated') }}</p>
      </div>
      <div>
        <h4 class="mb-1 text-xs font-semibold text-muted">{{ t('security.dependents.direct') }}</h4>
        <ul class="space-y-1 text-xs">
          <li v-for="(d, i) in result.dependents" :key="i" class="break-all">
            <RouterLink :to="dependentPath(d)" class="font-mono text-primary hover:underline">{{ d.name }}@{{ d.version }}</RouterLink>
            <span class="ml-1 text-caption text-muted">{{ d.repository }} · {{ scopeLabel(d, t('artifact.dependents.optional')) }}</span>
            <span v-if="!d.resolved" class="ml-1 text-caption text-warning">{{ t('artifact.dependents.unresolved') }}</span>
          </li>
        </ul>
        <p v-if="result.has_more" class="mt-1 text-caption text-muted">{{ tp('artifact.dependents.more', { count: result.dependents.length }) }}</p>
      </div>
    </div>
    <p v-if="result && result.incomplete_sources > 0" class="mt-2 text-caption text-muted">{{ tpn('artifact.dependents.incomplete', result.incomplete_sources) }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import DependentPaths from '../artifact/DependentPaths.vue'
import { listDependentsByName } from '../../api/artifact'
import type { PackageDependents } from '../../api/generated/types.gen'
import type { SecurityFinding } from '../../api/security'
import { dependentPath, scopeLabel } from '../../lib/dependents'
import { findingArtifact } from '../../lib/securityFindings'
import { t, tp, tpn } from '../../i18n'

const props = defineProps<{ finding: SecurityFinding }>()

const result = ref<PackageDependents | null>(null)
const failed = ref(false)
const target = computed(() => findingArtifact(props.finding))

watch(
  () => props.finding.id,
  async () => {
    const { id, repository, package_name, package_version } = props.finding
    result.value = null
    failed.value = false
    try {
      const res = await listDependentsByName(repository, package_name, { version: package_version, paths: true, limit: 20 })
      if (id === props.finding.id) result.value = res
    } catch {
      if (id === props.finding.id) failed.value = true
    }
  },
  { immediate: true },
)
</script>
