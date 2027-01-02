<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <p v-if="!findings.length" class="text-sm text-muted">{{ t('security.vuln.noFindings') }}</p>
  <template v-else>
    <div class="mb-3 flex flex-wrap items-center gap-2">
      <input v-model="search" type="search" :aria-label="t('security.filter.search')" :placeholder="t('security.filter.searchPlaceholder')"
        class="w-full max-w-xs rounded-md border border-border bg-surface px-3 py-2 text-sm" data-testid="finding-search" />
      <select v-model="severity" :aria-label="t('security.filter.severity')" class="rounded-md border border-border bg-surface px-3 py-2 text-sm" data-testid="finding-severity">
        <option value="">{{ t('security.filter.allSeverities') }}</option>
        <option v-for="s in severities" :key="s" :value="s">{{ s }}</option>
      </select>
    </div>
    <p v-if="!filtered.length" class="text-sm text-muted" role="status">{{ t('ui.state.filtered.title') }}</p>
    <TableScroller v-else>
    <table class="w-full text-sm">
      <thead class="border-b border-border">
        <tr>
          <th scope="col" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vuln.finding.id') }}</th>
          <th v-if="hasPackage" scope="col" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.common.package') }}</th>
          <th scope="col" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vuln.finding.severity') }}</th>
          <th scope="col" data-drop-order="3" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vuln.finding.exploit') }}</th>
          <th scope="col" data-drop-order="2" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vuln.finding.cvss') }}</th>
          <th scope="col" data-drop-order="1" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vuln.finding.fixedIn') }}</th>
          <th scope="col" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vuln.finding.summary') }}</th>
          <th scope="col" class="text-left py-2 pr-3 text-muted font-medium">{{ t('security.vex.eyebrow') }}</th>
          <th v-if="canDecide" scope="col" class="py-2 pl-3" :class="ACTIONS_HEAD"><span class="sr-only">{{ t('common.actions') }}</span></th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="f in visibleFindings" :key="f.rowKey" class="group/row border-b border-border last:border-0 align-top" data-testid="finding-row">
          <td class="py-2 pr-3 font-mono text-xs">
            <a v-if="f.advisory" :href="f.advisory" target="_blank" rel="noopener noreferrer" class="break-all text-primary underline" data-testid="finding-advisory">{{ f.id }}</a>
            <template v-else>{{ f.id }}</template>
            <div v-if="f.cve && f.cve !== f.id" class="text-muted" data-testid="finding-cve">{{ f.cve }}</div>
          </td>
          <td v-if="hasPackage" class="break-all py-2 pr-3 text-xs font-mono" data-testid="finding-package">{{ f.package || '—' }}</td>
          <td class="py-2 pr-3 text-xs">{{ f.severity || 'UNKNOWN' }}</td>
          <td class="py-2 pr-3" data-testid="finding-exploit">
            <div class="flex flex-wrap items-center gap-1">
              <KevBadge v-if="f.kev" :date-added="f.kev_date_added" :due-date="f.kev_due_date" :ransomware="f.kev_ransomware" />
              <EpssBadge v-if="f.epss !== null" :score="f.epss" :percentile="f.epss_percentile" :date="f.epss_date" :elevated="f.priority === 'epss'" />
              <span v-if="!f.kev && f.epss === null" class="text-xs text-muted">—</span>
            </div>
          </td>
          <td class="py-2 pr-3 text-xs font-mono">{{ f.cvss > 0 ? f.cvss : '—' }}</td>
          <td class="py-2 pr-3 text-xs font-mono">{{ f.fixed_in || '—' }}</td>
          <td class="whitespace-normal break-words py-2 pr-3 text-xs text-muted" :class="GROW_CELL" data-testid="finding-summary">{{ f.summary || '—' }}</td>
          <td class="py-2 pr-3">
            <div v-if="vexByVuln.get(f.id)" class="flex flex-col items-start gap-1">
              <VexStatusBadge :status="vexByVuln.get(f.id)!.status" data-testid="finding-vex-status" />
              <VexSourceBadge :record="vexByVuln.get(f.id)!" />
            </div>
          </td>
          <td v-if="canDecide" class="py-2 pl-3" :class="ACTIONS_CELL">
            <RowActions :actions="decisionActions(f.id)" @action="emit('decide', f.id)" />
          </td>
        </tr>
      </tbody>
    </table>
    </TableScroller>
    <Pagination v-if="filtered.length > PAGE_SIZE" :total="filtered.length" :page="page" :limit="PAGE_SIZE" @change="page = $event" />
  </template>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { CheckBadgeIcon } from '@heroicons/vue/20/solid'
import RowActions, { type RowAction } from './ui/RowActions.vue'
import TableScroller from './ui/TableScroller.vue'
import Pagination from './Pagination.vue'
import { ACTIONS_CELL, ACTIONS_HEAD, GROW_CELL } from './ui/tableStyles'
import VexSourceBadge from './VexSourceBadge.vue'
import VexStatusBadge from './VexStatusBadge.vue'
import EpssBadge from './security/EpssBadge.vue'
import KevBadge from './security/KevBadge.vue'
import { vulnFindings, type VulnScan } from '../api/security'
import type { VexRecord } from '../api/vex'
import { sortVulns } from '../lib/exploitPriority'
import { safeHttpUrl } from '../lib/artifactLinks'
import { t, tp } from '../i18n'

const props = withDefaults(defineProps<{
  scan: VulnScan
  /** The caller may record VEX decisions (administrators); otherwise the recorded status is shown only. */
  canDecide?: boolean
  /** Decisions of the open scan's artifact, by vulnerability id. */
  vexByVuln: Map<string, VexRecord>
}>(), { canDecide: true })

const emit = defineEmits<{ decide: [vulnId: string] }>()

function decisionActions(vulnId: string): RowAction[] {
  return [{ key: 'decide', label: tp('security.vuln.rowAction', { action: t('security.vex.decision'), name: vulnId }), icon: CheckBadgeIcon }]
}

/** Most urgent first: KEV, high EPSS, then severity and CVSS. */
const PAGE_SIZE = 50
const search = ref('')
const severity = ref('')
const page = ref(1)
const severities = ['CRITICAL', 'HIGH', 'MEDIUM', 'LOW', 'UNKNOWN']

/** Stored advisory URLs are publisher/scanner data, not trusted HTML or navigations. */
function advisoryLink(references: readonly string[]): string | undefined {
  for (const ref of references) {
    const safe = safeHttpUrl(ref)
    if (safe !== undefined) {
      const url = new URL(safe)
      if (!url.username && !url.password) return url.href
    }
  }
  return undefined
}

const findings = computed(() => sortVulns(vulnFindings(props.scan).map((f, i) => ({
  ...f,
  rowKey: JSON.stringify([f.id, f.package, i]),
  advisory: advisoryLink(f.references),
}))))
const hasPackage = computed(() => findings.value.some(f => !!f.package))
const severityKey = (s: string) => severities.includes(s.toUpperCase()) ? s.toUpperCase() : 'UNKNOWN'
const filtered = computed(() => {
  const query = search.value.trim().toLowerCase()
  return findings.value.filter(f => (!severity.value || severityKey(f.severity) === severity.value) &&
    (!query || [f.id, f.cve, f.package, f.summary].some(v => v.toLowerCase().includes(query))))
})
const visibleFindings = computed(() => filtered.value.slice((page.value - 1) * PAGE_SIZE, page.value * PAGE_SIZE))
watch([search, severity], () => { page.value = 1 })
watch(() => props.scan.id, () => { search.value = ''; severity.value = ''; page.value = 1 })
watch(filtered, () => { page.value = Math.min(page.value, Math.max(1, Math.ceil(filtered.value.length / PAGE_SIZE))) })
</script>
