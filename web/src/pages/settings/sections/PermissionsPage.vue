<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div class="space-y-4">
    <SectionActions>
      <AppButton size="sm" class="max-md:h-11" @click="openGrant">
        <PlusIcon class="h-4 w-4" aria-hidden="true" />
        {{ t('adm.permissions.create') }}
      </AppButton>
    </SectionActions>

    <FilterBar
      :search="list.text.q"
      :search-label="t('settings.permissions.search')"
      :placeholder="t('settings.permissions.search')"
      :active="list.filtered.value"
      @update:search="list.setFilter('q', $event)"
      @clear="list.clear()"
    />

    <ListTable :columns="columns" :caption="t('adm.permissions.listTitle')" :query="list" :empty-title="t('adm.permissions.empty')" :empty-hint="t('adm.permissions.emptyHint')">
      <template #empty-action><DocsLink :url="docsUrl">{{ t('docs.rbac') }}</DocsLink></template>
      <template #cell-name="{ row }"><span class="block truncate font-mono text-ui font-medium" :title="row.name">{{ row.name || '—' }}</span></template>
      <template #cell-repository_filter="{ row }">
        <span class="inline-block max-w-40 truncate rounded bg-surface-hover px-2 py-0.5 align-bottom font-mono text-xs text-foreground/80" :title="row.repository_filter">{{ row.repository_filter || '—' }}</span>
      </template>
      <template #cell-path_pattern="{ row }">
        <span class="inline-block max-w-40 truncate rounded bg-surface-hover px-2 py-0.5 align-bottom font-mono text-xs text-foreground/80" :title="row.path_pattern">{{ row.path_pattern || '—' }}</span>
      </template>
      <template #cell-actions_list="{ row }">
        <div class="flex flex-wrap gap-1.5">
          <span v-for="action in row.actions ?? []" :key="action" :class="getActionPillClasses(action)">{{ action }}</span>
        </div>
      </template>
      <template #cell-assigned="{ row }">
        <button
          type="button"
          :aria-label="`${t('adm.permissions.manageAssignments')}: ${row.name}`"
          class="inline-flex min-h-8 max-w-full items-center rounded-lg px-1 py-0.5 hover:bg-surface-hover max-md:min-h-11"
          @click="assigning = row"
        >
          <NameSummary :names="assignedNames(row)" />
        </button>
      </template>
      <template #cell-actions="{ row }">
        <RowActions :actions="rowActions(row)" :subject="row.name" @action="(key) => onAction(key, row)" />
      </template>
    </ListTable>

    <PermissionTargetDrawer :open="drawerOpen" :target="editing" :users="users" :groups="groups" @close="closeDrawer" @saved="load" />

    <PermissionAssignmentsDrawer :target="assigning" :users="users" :groups="groups" @close="assigning = null" @changed="load" />

    <ConfirmDialog
      :open="revokeTarget !== null"
      :title="t('adm.permissions.confirmRevoke')"
      :description="revokeTarget?.name ?? ''"
      :confirm-label="t('admin.permissions.revoke')"
      :busy="revoking"
      @confirm="confirmRevoke"
      @close="revokeTarget = null"
    />
  </div>
</template>

<script setup lang="ts">
import AppButton from '../../../components/AppButton.vue'
import ConfirmDialog from '../../../components/ConfirmDialog.vue'
import SectionActions from '../../../components/SectionActions.vue'
import { ref, shallowRef, computed } from 'vue'
import { revokePermission, listAllUsers, listGroups, type PermissionItem, type UserItem, type GroupItem } from '../../../api/admin'
import DocsLink from '../../../components/DocsLink.vue'
import NameSummary from '../../../components/permissions/NameSummary.vue'
import PermissionAssignmentsDrawer from '../../../components/permissions/PermissionAssignmentsDrawer.vue'
import PermissionTargetDrawer from '../../../components/permissions/PermissionTargetDrawer.vue'
import FilterBar from '../../../components/ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../../../components/ui/ListTable.vue'
import { useLocalList } from '../../../composables/useLocalList'
import { useUrlFlag } from '../../../composables/useUrlFlag'
import { strParam } from '../../../composables/useUrlState'
import { useDocsLink } from '../../../composables/useDocsLink'
import { useToastStore } from '../../../stores/toast'
import { t } from '../../../i18n'
import { PlusIcon } from '@heroicons/vue/24/outline'
import { NoSymbolIcon, PencilSquareIcon, UsersIcon } from '@heroicons/vue/20/solid'
import RowActions, { type RowAction } from '../../../components/ui/RowActions.vue'
import { compareText } from '../../../lib/intl'
import { isBuiltInTarget, loadPermissionOverview, type PermissionOverview } from '../../../lib/permissionAssignments'
import { latestOnly } from '../../../lib/latest'
import { retryOn429 } from '../../../lib/paced'

const toasts = useToastStore()
const docsUrl = useDocsLink('settings-permissions')

const users = ref<UserItem[]>([])
const groups = ref<GroupItem[]>([])
const overview = shallowRef<PermissionOverview | null>(null)

// The server refuses to change the built-in targets, so they offer no edit.
const rowActions = (row: PermissionItem): RowAction[] => [
  { key: 'edit', label: t('common.edit'), icon: PencilSquareIcon, hidden: isBuiltInTarget(row) },
  { key: 'assignments', label: t('adm.permissions.manageAssignments'), icon: UsersIcon },
  { key: 'revoke', label: t('admin.permissions.revoke'), icon: NoSymbolIcon, tone: 'danger' },
]

function onAction(key: string, row: PermissionItem): void {
  if (key === 'edit') editing.value = row
  else if (key === 'assignments') assigning.value = row
  else if (key === 'revoke') revokeTarget.value = row
}

// undefined while the overview loads, null when the assignments of this target could not be read.
const assignedNames = (row: PermissionItem): string[] | null | undefined => {
  if (!overview.value) return undefined
  return overview.value.assignments[String(row.id)]?.map((a) => a.principal_name || a.principal_id) ?? null
}

const columns: ListColumn[] = [
  { key: 'name', label: t('adm.permissions.column.name'), sortable: true, grow: true },
  { key: 'repository_filter', label: t('adm.permissions.column.repositories'), dropOrder: 2 },
  { key: 'path_pattern', label: t('adm.permissions.column.paths'), dropOrder: 1 },
  { key: 'actions_list', label: t('adm.permissions.column.actions') },
  { key: 'assigned', label: t('adm.permissions.column.assignedTo'), dropOrder: 3 },
  { key: 'actions', label: t('common.actions'), actions: true },
]

// /permission-targets returns every target at once; the assignments of each one are read beside it, and users and
// groups feed the assign-to selects. A refresh that is superseded while it runs publishes nothing, so the rows and
// the assignments shown always come from the same refresh; the users and groups are optional for the table, so
// failing to read them reports the error and keeps the list and its actions.
const nextLoad = latestOnly()
const { list, refresh: load } = useLocalList({
  filters: { q: strParam() },
  debounce: ['q'],
  sorts: ['name'],
  limit: 25,
  async load() {
    const current = nextLoad()
    const principalsFailed = (err: unknown) => {
      toasts.error(err instanceof Error ? err.message : t('adm.users.operationFailed'))
      return null
    }
    const [res, usersRes, groupsRes] = await Promise.all([loadPermissionOverview(), retryOn429(listAllUsers).catch(principalsFailed), retryOn429(listGroups).catch(principalsFailed)])
    if (current()) {
      overview.value = res
      if (usersRes) users.value = usersRes.items
      if (groupsRes) groups.value = groupsRes.items
    }
    return res.targets
  },
  match: (p, f) => {
    const q = f.q.trim().toLowerCase()
    return !q || [p.name, p.repository_filter, p.path_pattern].some((v) => v?.toLowerCase().includes(q))
  },
  compare: (a, b) => compareText(a.name, b.name),
})

function getActionPillClasses(action: string): string {
  const base = 'inline-flex items-center px-2 py-0.5 rounded-full text-caption font-medium'
  if (action === 'manage' || action === 'delete') return `${base} bg-danger-soft/40 text-danger`
  if (action === 'write') return `${base} bg-warning-soft/40 text-warning`
  if (action === 'read') return `${base} bg-success-soft/40 text-success`
  return `${base} bg-surface-hover text-foreground`
}

// `?new=1` opens the create drawer (palette link, reload; Back closes it); editing is page state.
const newFlag = useUrlFlag('new')
const editing = ref<PermissionItem | null>(null)
const assigning = ref<PermissionItem | null>(null)
const drawerOpen = computed(() => newFlag.on.value || editing.value !== null)

function openGrant(): void {
  void newFlag.set(true)
}

function closeDrawer(): void {
  editing.value = null
  if (newFlag.on.value) void newFlag.set(false)
}

const revokeTarget = ref<PermissionItem | null>(null)
const revoking = ref(false)

async function confirmRevoke(): Promise<void> {
  const perm = revokeTarget.value
  if (!perm?.id) return
  revoking.value = true
  try {
    await revokePermission(perm.id)
    toasts.success(t('adm.permissions.revoked'))
    revokeTarget.value = null
    await load()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.permissions.revokeFailed'))
  } finally {
    revoking.value = false
  }
}
</script>
