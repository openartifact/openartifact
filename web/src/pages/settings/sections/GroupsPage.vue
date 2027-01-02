<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div class="space-y-4">
    <SectionActions>
      <AppButton size="sm" class="max-md:h-11" @click="openCreate">
        <PlusIcon class="h-4 w-4" aria-hidden="true" />
        {{ t('admin.groups.create') }}
      </AppButton>
    </SectionActions>

    <FilterBar
      :search="list.text.q"
      :search-label="t('settings.groups.search')"
      :placeholder="t('settings.groups.search')"
      :active="list.filtered.value"
      @update:search="list.setFilter('q', $event)"
      @clear="list.clear()"
    >
      <template v-if="all.length && all.every((g) => memberCounts[String(g.id)] !== undefined)" #after>
        <span class="text-xs text-muted" data-testid="group-counts">{{ tp('settings.groups.counts', { groups: all.length, memberships: totalMembers }) }}</span>
      </template>
    </FilterBar>

    <ListTable :columns="columns" :caption="t('adm.groups.listTitle')" :query="list" :empty-title="t('adm.groups.empty')" :empty-hint="t('settings.groups.emptyHint')">
      <template #cell-name="{ row }"><span class="block truncate font-semibold text-foreground" :title="row.name">{{ row.name }}</span></template>
      <template #cell-members="{ row }">
        <button
          type="button"
          :aria-label="`${t('admin.groups.manageMembers')}: ${row.name}`"
          class="inline-flex min-h-8 items-center gap-1.5 rounded-full bg-surface-hover px-2 py-0.5 font-mono text-xs text-foreground hover:bg-surface-hover/80 max-md:min-h-11"
          @click="openMembers(row)"
        >
          {{ memberCounts[String(row.id)] ?? '—' }}
        </button>
      </template>
      <template #cell-permissions="{ row }"><NameSummary :names="targetNamesHeldBy(permissions, 'group', row.id)" /></template>
      <template #cell-sso="{ row }"><NameSummary :names="ssoProviders && groupSources(ssoProviders, row.name)" :max="1" /></template>
      <template #cell-created_at="{ row }"><RelativeTime :value="row.created_at" /></template>
      <template #cell-actions="{ row }">
        <RowActions :actions="rowActions" :subject="row.name" @action="(key) => onAction(key, row)" />
      </template>
    </ListTable>

    <!-- Create Drawer -->
    <Drawer
      :open="createDrawerOpen"
      :busy="saving"
      :eyebrow="t('adm.groups.eyebrow')"
      :title="t('adm.groups.createTitle')"
      @close="closeCreateDrawer"
    >
      <form id="group-form" class="space-y-5" @submit.prevent="submitCreate">
        <div>
          <label for="group-name" class="block text-sm font-medium text-foreground mb-1.5">{{ t('adm.groups.field.name') }}</label>
          <input
            id="group-name"
            v-model="newGroupName"
            type="text"
            required
            :placeholder="t('adm.groups.field.namePlaceholder')"
            class="w-full px-3 py-2 border border-border-strong rounded-lg bg-surface-hover/40 text-foreground placeholder-muted focus:ring-2 focus:ring-primary/50"
          />
          <p class="text-xs text-muted mt-1">{{ t('adm.groups.field.nameHint') }}</p>
        </div>
      </form>
      <template #footer>
        <AppButton variant="secondary" size="sm" @click="closeCreateDrawer">
          {{ t('common.cancel') }}
        </AppButton>
        <AppButton variant="primary" size="sm" type="submit" form="group-form" :loading="saving">
          {{ t('common.create') }}
        </AppButton>
      </template>
    </Drawer>

    <!-- Members Drawer -->
    <Drawer
      :open="membersDrawerOpen"
      :eyebrow="t('admin.groups.column.members')"
      :title="selectedGroup?.name ?? ''"
      @close="closeMembersDrawer"
    >
      <div class="space-y-5">
        <div>
          <label for="group-member-search" class="block text-sm font-medium text-foreground mb-1.5">{{ t('adm.groups.addMember') }}</label>
          <div class="relative">
            <MagnifyingGlassIcon class="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-muted" aria-hidden="true" />
            <input
              id="group-member-search"
              v-model="memberSearch"
              type="search"
              :placeholder="t('adm.groups.searchUsers')"
              :disabled="membersLoading || membersError !== null || busyMember !== null"
              class="w-full pl-9 pr-3 h-9 text-sm rounded-lg bg-surface-hover/40 border border-border-strong text-foreground placeholder-muted focus:ring-2 focus:ring-primary/50"
            />
          </div>
          <div v-if="memberSearch && !membersLoading && membersError === null" class="mt-2 space-y-1 max-h-40 overflow-y-auto">
            <button
              v-for="user in filteredAvailableUsers"
              :key="user.id"
              type="button"
              :disabled="busyMember !== null"
              @click="addMember(user)"
              class="w-full text-left px-3 py-2 rounded-lg text-sm hover:bg-surface-hover transition-colors text-foreground disabled:opacity-50"
            >
              {{ user.username }}
            </button>
            <p v-if="filteredAvailableUsers.length === 0" class="px-3 py-2 text-sm text-muted">{{ t('adm.groups.noMatches') }}</p>
          </div>
        </div>

        <div>
          <h3 class="block text-sm font-medium text-foreground mb-1.5">{{ t('adm.groups.currentMembers') }}</h3>
          <div v-if="membersLoading" class="text-sm text-muted" role="status">{{ t('common.loading') }}</div>
          <div v-else-if="membersError !== null" role="alert" class="space-y-2" data-testid="group-members-error">
            <p class="text-sm text-danger">{{ membersError }}</p>
            <AppButton variant="secondary" size="sm" :disabled="busyMember !== null" @click="retryMembers">{{ t('ui.state.retry') }}</AppButton>
          </div>
          <div v-else-if="currentMembers.length === 0" class="text-sm text-muted">{{ t('adm.groups.noMembers') }}</div>
          <ul v-else class="space-y-1">
            <li
              v-for="member in currentMembers"
              :key="member.id"
              class="flex items-center justify-between px-3 py-2 rounded-lg bg-surface-hover/40 border border-border"
            >
              <span class="text-sm text-foreground">{{ member.full_name || member.username }}</span>
              <button
                type="button"
                :disabled="busyMember !== null"
                @click="removeMember(member)"
                :aria-label="`${t('adm.groups.removeMember')}: ${member.username}`"
                class="p-1 rounded text-muted hover:text-danger hover:bg-danger/10 transition-colors disabled:opacity-50"
              >
                <XMarkIcon class="w-4 h-4" aria-hidden="true" />
              </button>
            </li>
          </ul>
        </div>
      </div>
      <template #footer>
        <AppButton variant="secondary" size="sm" @click="closeMembersDrawer">
          {{ t('common.close') }}
        </AppButton>
      </template>
    </Drawer>

    <ConfirmDialog
      :open="deleteTarget !== null"
      :title="t('adm.groups.confirmDelete')"
      :description="deleteTarget?.name ?? ''"
      :confirm-label="t('common.delete')"
      :busy="deleting"
      @confirm="confirmDelete"
      @close="deleteTarget = null"
    />
  </div>
</template>

<script setup lang="ts">
import AppButton from '../../../components/AppButton.vue'
import ConfirmDialog from '../../../components/ConfirmDialog.vue'
import SectionActions from '../../../components/SectionActions.vue'
import { ref, shallowRef, computed, watch } from 'vue'
import {
  listGroups,
  createGroup,
  deleteGroup,
  listGroupMembers,
  addGroupMember,
  removeGroupMember,
  listAllUsers,
  type GroupItem,
  type UserItem,
} from '../../../api/admin'
import { listAdminSSOProviders, type SSOProvider } from '../../../api/sso'
import NameSummary from '../../../components/permissions/NameSummary.vue'
import Drawer from '../../../components/ui/Drawer.vue'
import FilterBar from '../../../components/ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../../../components/ui/ListTable.vue'
import RelativeTime from '../../../components/ui/RelativeTime.vue'
import { useLocalList } from '../../../composables/useLocalList'
import { useUrlFlag } from '../../../composables/useUrlFlag'
import { strParam } from '../../../composables/useUrlState'
import { useToastStore } from '../../../stores/toast'
import { t, tp } from '../../../i18n'
import {
  PlusIcon,
  XMarkIcon,
  MagnifyingGlassIcon,
} from '@heroicons/vue/24/outline'
import { TrashIcon, UsersIcon } from '@heroicons/vue/20/solid'
import RowActions, { type RowAction } from '../../../components/ui/RowActions.vue'
import { compareText } from '../../../lib/intl'
import { compareTimestamps } from '../../../lib/datetime'
import { tryLoadPermissionOverview, targetNamesHeldBy, type PermissionOverview } from '../../../lib/permissionAssignments'
import { groupSources } from '../../../lib/ssoMappings'
import { latestOnly } from '../../../lib/latest'
import { paced, retryOn429 } from '../../../lib/paced'

const toasts = useToastStore()

const permissions = shallowRef<PermissionOverview | null>(null)
// The providers whose group mapping can feed a group; null when they could not be read.
const ssoProviders = shallowRef<SSOProvider[] | null | undefined>()
const memberCounts = ref<Record<string, number>>({})
const allUsers = ref<UserItem[]>([])
const saving = ref(false)
const membersDrawerOpen = ref(false)
const membersLoading = ref(false)
const membersError = ref<string | null>(null)
const busyMember = ref<string | null>(null)
const selectedGroup = ref<GroupItem | null>(null)
const newGroupName = ref('')
const memberSearch = ref('')
const currentMembers = ref<UserItem[]>([])

const rowActions = computed<RowAction[]>(() => [
  { key: 'members', label: t('admin.groups.manageMembers'), icon: UsersIcon },
  { key: 'delete', label: t('common.delete'), icon: TrashIcon, tone: 'danger' },
])

function onAction(key: string, row: GroupItem): void {
  if (key === 'members') openMembers(row)
  else if (key === 'delete') deleteTarget.value = row
}
const columns: ListColumn[] = [
  { key: 'name', label: t('admin.groups.column.name'), sortable: true, grow: true },
  { key: 'members', label: t('admin.groups.column.members') },
  { key: 'permissions', label: t('adm.groups.column.permissions'), dropOrder: 2 },
  { key: 'sso', label: t('adm.groups.column.sso'), dropOrder: 3 },
  { key: 'created_at', label: t('admin.groups.column.created'), sortable: true, dropOrder: 1 },
  { key: 'actions', label: t('common.actions'), actions: true },
]

// /groups returns every group at once and carries no member count, so the page loads the groups, the users
// (for the member picker), one membership list per group and the permission targets with their assignments, then
// filters and sorts in memory. The permission columns load beside the list and never hold it back: if they fail they
// read "Unavailable" and the rows keep their actions. A load that is superseded while it runs publishes nothing.
const nextLoad = latestOnly()
const { list, all, refresh: load } = useLocalList({
  filters: { q: strParam() },
  debounce: ['q'],
  sorts: ['name', 'created_at'],
  limit: 25,
  async load() {
    const current = nextLoad()
    void tryLoadPermissionOverview().then((overview) => {
      if (current()) permissions.value = overview
    })
    void listAdminSSOProviders().catch(() => null).then((providers) => {
      if (current()) ssoProviders.value = providers
    })
    const [groupsRes, usersRes] = await Promise.all([retryOn429(listGroups), retryOn429(listAllUsers)])
    const lists = await Promise.all(groupsRes.items.map((g) => paced(() => listGroupMembers(String(g.id)))))
    if (current()) {
      allUsers.value = usersRes.items
      memberCounts.value = Object.fromEntries(groupsRes.items.map((g, i) => [String(g.id), lists[i]!.items.length]))
    }
    return groupsRes.items
  },
  match: (g, f) => !f.q.trim() || (g.name ?? '').toLowerCase().includes(f.q.trim().toLowerCase()),
  compare: (a, b, sort) => {
    const key = sort === 'created_at' ? 'created_at' : 'name'
    return key === 'name' ? compareText(a.name, b.name) : compareTimestamps(a.created_at, b.created_at)
  },
})

const totalMembers = computed(() => Object.values(memberCounts.value).reduce((sum, n) => sum + n, 0))

const filteredAvailableUsers = computed(() => {
  if (!memberSearch.value || membersLoading.value || membersError.value !== null) return []
  const query = memberSearch.value.toLowerCase()
  const memberIds = new Set(currentMembers.value.map((m) => m.id))
  return allUsers.value.filter(
    (u) =>
      !memberIds.has(u.id) &&
      !u.disabled &&
      (u.username?.toLowerCase().includes(query) || u.full_name?.toLowerCase().includes(query)),
  )
})

// `?new=1` opens the create drawer (palette link, reload; Back closes it).
const newFlag = useUrlFlag('new')
const createDrawerOpen = computed(() => newFlag.on.value)
watch(newFlag.on, (on) => {
  if (on) newGroupName.value = ''
})

function openCreate(): void {
  void newFlag.set(true)
}

function closeCreateDrawer(): void {
  void newFlag.set(false)
  newGroupName.value = ''
}

async function submitCreate(): Promise<void> {
  const name = newGroupName.value.trim()
  if (!name) {
    toasts.error(t('adm.groups.nameRequired'))
    return
  }
  saving.value = true
  try {
    await createGroup({ name })
    toasts.success(t('adm.groups.created'))
    closeCreateDrawer()
    await load()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.groups.createFailed'))
  } finally {
    saving.value = false
  }
}

const nextMembers = latestOnly()

// Only the latest read of the currently selected group may change the drawer or count.
async function refreshMembers(group: GroupItem): Promise<void> {
  if (selectedGroup.value?.id !== group.id) return
  const current = nextMembers()
  const active = () => current() && selectedGroup.value?.id === group.id
  membersLoading.value = true
  membersError.value = null
  try {
    const res = await listGroupMembers(String(group.id))
    if (!active()) return
    currentMembers.value = res.items
    memberCounts.value = { ...memberCounts.value, [String(group.id)]: res.items.length }
  } catch (err) {
    if (active()) membersError.value = err instanceof Error && err.message ? err.message : t('adm.groups.loadMembersFailed')
  } finally {
    if (active()) membersLoading.value = false
  }
}

function retryMembers(): void {
  const group = selectedGroup.value
  if (group && !membersLoading.value && busyMember.value === null) void refreshMembers(group)
}

async function openMembers(group: GroupItem): Promise<void> {
  selectedGroup.value = group
  currentMembers.value = []
  memberSearch.value = ''
  membersDrawerOpen.value = true
  await refreshMembers(group)
}

function closeMembersDrawer(): void {
  nextMembers()
  membersDrawerOpen.value = false
  selectedGroup.value = null
  currentMembers.value = []
  memberSearch.value = ''
  membersLoading.value = false
  membersError.value = null
}

function invalidateMemberCount(group: GroupItem): void {
  const counts = { ...memberCounts.value }
  delete counts[String(group.id)]
  memberCounts.value = counts
}

// Membership changes use the single-member endpoints so concurrent edits and
// members this page has not loaded are never overwritten.
async function addMember(user: UserItem): Promise<void> {
  const group = selectedGroup.value
  if (!group || !user.id || membersLoading.value || membersError.value !== null || busyMember.value !== null) return
  busyMember.value = user.id
  try {
    try {
      await addGroupMember(String(group.id), user.id)
    } catch (err) {
      toasts.error(err instanceof Error ? err.message : t('adm.groups.memberAddFailed'))
      return
    }
    toasts.success(t('adm.groups.memberAdded'))
    invalidateMemberCount(group)
    if (selectedGroup.value?.id === group.id) {
      memberSearch.value = ''
      await refreshMembers(group)
    }
  } finally {
    busyMember.value = null
  }
}

async function removeMember(member: UserItem): Promise<void> {
  const group = selectedGroup.value
  if (!group || !member.id || membersLoading.value || membersError.value !== null || busyMember.value !== null) return
  busyMember.value = member.id
  try {
    try {
      await removeGroupMember(String(group.id), member.id)
    } catch (err) {
      toasts.error(err instanceof Error ? err.message : t('adm.groups.memberRemoveFailed'))
      return
    }
    toasts.success(t('adm.groups.memberRemoved'))
    invalidateMemberCount(group)
    if (selectedGroup.value?.id === group.id) await refreshMembers(group)
  } finally {
    busyMember.value = null
  }
}

const deleteTarget = ref<GroupItem | null>(null)
const deleting = ref(false)

async function confirmDelete(): Promise<void> {
  const group = deleteTarget.value
  if (!group) return
  deleting.value = true
  try {
    await deleteGroup(String(group.id))
    toasts.success(t('adm.groups.deleted'))
    deleteTarget.value = null
    await load()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.groups.deleteFailed'))
  } finally {
    deleting.value = false
  }
}
</script>
