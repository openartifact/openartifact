<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div class="space-y-4">
    <SectionActions>
      <AppButton size="sm" class="max-md:h-11" @click="openCreate">
        <PlusIcon class="h-4 w-4" aria-hidden="true" />
        {{ t('admin.users.create') }}
      </AppButton>
    </SectionActions>

    <FilterBar
      :search="list.text.q"
      :search-label="t('adm.users.search')"
      :placeholder="t('adm.users.search')"
      :active="list.filtered.value"
      @update:search="list.setFilter('q', $event)"
      @clear="list.clear()"
    >
      <select
        :value="list.filters.value.status"
        :aria-label="t('adm.users.filter')"
        class="h-9 rounded-lg border border-border-strong bg-surface px-2 text-sm text-foreground max-md:h-11"
        @change="list.setFilter('status', ($event.target as HTMLSelectElement).value as StatusFilter)"
      >
        <option value="all">{{ t('adm.users.filter.all') }}</option>
        <option value="active">{{ t('adm.users.filter.active') }}</option>
        <option value="disabled">{{ t('adm.users.filter.disabled') }}</option>
      </select>
      <template v-if="counts" #after>
        <span class="text-xs text-muted" data-testid="user-counts">{{ tp('settings.users.counts', { total: counts.total, active: counts.active, disabled: counts.disabled }) }}</span>
      </template>
    </FilterBar>

    <ListTable :columns="columns" :caption="t('adm.users.listTitle')" :query="list" :empty-title="t('adm.users.empty')" :empty-hint="t('settings.users.emptyHint')">
      <template #cell-username="{ row }">
        <div class="flex items-center gap-2">
          <span class="flex h-7 w-7 items-center justify-center rounded-full bg-primary/20 text-xs font-bold text-primary" aria-hidden="true">{{ (row.username || '?')[0]!.toUpperCase() }}</span>
          <span class="truncate font-mono text-ui font-medium" :title="row.username">{{ row.username }}</span>
        </div>
      </template>
      <template #cell-email="{ row }"><span class="block max-w-64 truncate text-muted" :title="row.email ?? undefined">{{ row.email || '—' }}</span></template>
      <template #cell-status="{ row }">
        <span
          class="inline-flex items-center gap-1.5 rounded-full px-2 py-0.5 text-caption font-medium"
          :class="row.disabled ? 'bg-danger-soft/40 text-danger' : 'bg-success-soft/40 text-success'"
        >
          <span class="h-1.5 w-1.5 rounded-full" :class="row.disabled ? 'bg-danger' : 'bg-success'" aria-hidden="true" />
          {{ row.disabled ? t('adm.users.statusDisabled') : t('adm.users.statusActive') }}
        </span>
      </template>
      <template #cell-permissions="{ row }"><NameSummary :names="targetNamesHeldBy(permissions, 'user', row.id)" /></template>
      <template #cell-created_at="{ row }"><RelativeTime :value="row.created_at" /></template>
      <template #cell-actions="{ row }">
        <RowActions :actions="rowActions(row)" :subject="row.username" @action="(key) => onAction(key, row)" />
      </template>
    </ListTable>

    <Drawer :open="drawerOpen" :busy="saving" :eyebrow="t('adm.users.eyebrow')" :title="editingUser ? t('adm.users.editTitle') : t('adm.users.addTitle')" @close="closeDrawer">
      <form id="user-form" class="space-y-5" @submit.prevent="submitForm">
        <div>
          <label for="user-full-name" class="mb-1.5 block text-sm font-medium text-foreground">{{ t('adm.users.field.name') }}</label>
          <input id="user-full-name" v-model="form.full_name" type="text" :placeholder="t('adm.users.field.namePlaceholder')" :class="inputClass" />
        </div>
        <div>
          <label for="user-username" class="mb-1.5 block text-sm font-medium text-foreground">{{ t('admin.users.column.username') }}</label>
          <input id="user-username" v-model="form.username" type="text" placeholder="username" :disabled="!!editingUser" :class="[inputClass, 'disabled:cursor-not-allowed disabled:opacity-50']" />
        </div>
        <div>
          <label for="user-email" class="mb-1.5 block text-sm font-medium text-foreground">{{ t('admin.users.column.email') }}</label>
          <input id="user-email" v-model="form.email" type="email" placeholder="user@example.com" :class="inputClass" />
        </div>
        <div v-if="!editingUser">
          <label for="user-password" class="mb-1.5 block text-sm font-medium text-foreground">{{ t('auth.password') }}</label>
          <input id="user-password" v-model="form.password" type="password" autocomplete="new-password" :placeholder="t('auth.passwordMin')" :class="inputClass" />
        </div>
        <label v-if="!editingUser || canForcePasswordChange(editingUser)" class="flex min-h-11 cursor-pointer items-center gap-2 text-sm text-foreground">
          <input v-model="form.must_change_password" type="checkbox" class="rounded" />
          <span>{{ t('adm.users.field.forceChange') }}</span>
        </label>
      </form>
      <UserSsoLogin v-if="editingUser" :key="editingUser.id" class="mt-5" :user-id="editingUser.id" />
      <template #footer>
        <AppButton variant="secondary" size="sm" :disabled="saving" @click="closeDrawer">{{ t('common.cancel') }}</AppButton>
        <AppButton variant="primary" size="sm" type="submit" form="user-form" :loading="saving">
          {{ editingUser ? t('adm.users.update') : t('common.create') }}
        </AppButton>
      </template>
    </Drawer>

    <ConfirmDialog
      :open="deleteTarget !== null"
      :title="t('adm.users.confirmDelete')"
      :description="deleteTarget ? `${deleteTarget.username}: ${t('adm.users.confirmDeleteBody')}` : ''"
      :confirm-label="t('common.delete')"
      :busy="deleting"
      @confirm="confirmDelete"
      @close="deleteTarget = null"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { PlusIcon } from '@heroicons/vue/24/outline'
import { CheckIcon, KeyIcon, NoSymbolIcon, PencilSquareIcon, TrashIcon } from '@heroicons/vue/20/solid'
import { createUser, deleteUser, forceUserPasswordReset, listAllUsers, setUserDisabled, updateUser } from '../../../api/admin'
import type { User } from '../../../api/generated/types.gen'
import AppButton from '../../../components/AppButton.vue'
import ConfirmDialog from '../../../components/ConfirmDialog.vue'
import SectionActions from '../../../components/SectionActions.vue'
import UserSsoLogin from '../../../components/users/UserSsoLogin.vue'
import NameSummary from '../../../components/permissions/NameSummary.vue'
import Drawer from '../../../components/ui/Drawer.vue'
import FilterBar from '../../../components/ui/FilterBar.vue'
import ListTable, { type ListColumn } from '../../../components/ui/ListTable.vue'
import RelativeTime from '../../../components/ui/RelativeTime.vue'
import RowActions, { type RowAction } from '../../../components/ui/RowActions.vue'
import { useLocalList } from '../../../composables/useLocalList'
import { useUrlFlag } from '../../../composables/useUrlFlag'
import { enumParam, strParam } from '../../../composables/useUrlState'
import { matchesUser, userCounts, type StatusFilter } from '../../../lib/users'
import { useToastStore } from '../../../stores/toast'
import { t, tp } from '../../../i18n'
import { compareText } from '../../../lib/intl'
import { compareTimestamps } from '../../../lib/datetime'
import { tryLoadPermissionOverview, targetNamesHeldBy, type PermissionOverview } from '../../../lib/permissionAssignments'
import { latestOnly } from '../../../lib/latest'
import { retryOn429 } from '../../../lib/paced'

type UserItem = User & { id: string }

const toasts = useToastStore()
// Permission targets assigned to each user directly; group grants are not resolved here.
const permissions = shallowRef<PermissionOverview | null>(null)
const resetting = ref(new Set<string>())
const inputClass = 'w-full rounded-lg border border-border-strong bg-surface px-3 py-2 text-foreground placeholder:text-muted focus:ring-2 focus:ring-primary/50 max-md:min-h-11'

function canForcePasswordChange(user: UserItem): boolean {
  return user.has_local_password === true
}

function rowActions(row: UserItem): RowAction[] {
  return [
    { key: 'edit', label: t('common.edit'), icon: PencilSquareIcon, disabled: resetting.value.has(row.id) },
    row.disabled
      ? { key: 'toggle', label: t('admin.users.enable'), icon: CheckIcon }
      : { key: 'toggle', label: t('admin.users.disable'), icon: NoSymbolIcon },
    { key: 'reset', label: t('admin.users.forceReset'), icon: KeyIcon, hidden: !canForcePasswordChange(row), disabled: resetting.value.has(row.id) },
    { key: 'delete', label: t('adm.users.deleteTitle'), icon: TrashIcon, tone: 'danger' },
  ]
}

function onAction(key: string, row: UserItem): void {
  if ((key === 'edit' || key === 'reset') && resetting.value.has(row.id)) return
  if (key === 'edit') openEdit(row)
  else if (key === 'toggle') toggleDisable(row)
  else if (key === 'reset' && canForcePasswordChange(row)) forceReset(row)
  else if (key === 'delete') deleteTarget.value = row
}

const columns: ListColumn[] = [
  { key: 'username', label: t('admin.users.column.username'), sortable: true, grow: true },
  { key: 'email', label: t('admin.users.column.email'), dropOrder: 2 },
  { key: 'status', label: t('adm.users.column.status') },
  { key: 'permissions', label: t('adm.users.column.permissions'), dropOrder: 3 },
  { key: 'created_at', label: t('admin.users.column.created'), sortable: true, dropOrder: 1 },
  { key: 'actions', label: t('common.actions'), actions: true },
]

// The server pages /users but does not filter by status or sort, so the page walks every user once and
// filters, sorts and pages in memory: user lists are short and the counts stay exact. The permission columns load
// beside the list and never hold it back: if they fail they read "Unavailable" and the rows keep their actions.
const nextLoad = latestOnly()
const { list, all, refresh } = useLocalList({
  filters: { q: strParam(), status: enumParam(['all', 'active', 'disabled'] as const, 'all') },
  debounce: ['q'],
  sorts: ['username', 'created_at'],
  limit: 25,
  load: async () => {
    const current = nextLoad()
    void tryLoadPermissionOverview().then((overview) => {
      if (current()) permissions.value = overview
    })
    return (await retryOn429(listAllUsers)).items as UserItem[]
  },
  match: (u, f) => matchesUser(u, f.q, f.status),
  compare: (a, b, sort) => {
    const key = sort === 'created_at' ? 'created_at' : 'username'
    return key === 'username' ? compareText(a.username, b.username) : compareTimestamps(a.created_at, b.created_at)
  },
})
const counts = computed(() => (all.value.length ? userCounts(all.value) : null))

// Create / edit drawer. `?new=1` opens the create form (palette action, reload, Back closes it).
const newFlag = useUrlFlag('new')
const editingUser = ref<UserItem | null>(null)
const editOpen = ref(false)
const drawerOpen = computed(() => newFlag.on.value || editOpen.value)
const saving = ref(false)
const form = ref({ username: '', full_name: '', email: '', password: '', must_change_password: false })
const originalMustChange = ref(false)

watch(
  newFlag.on,
  (on) => {
    if (on) resetForm()
  },
  { immediate: true },
)

function resetForm(): void {
  editingUser.value = null
  originalMustChange.value = false
  form.value = { username: '', full_name: '', email: '', password: '', must_change_password: false }
}
function openCreate(): void {
  void newFlag.set(true)
}
function openEdit(user: UserItem): void {
  editingUser.value = user
  originalMustChange.value = !!user.must_change_password
  form.value = {
    username: user.username || '',
    full_name: user.full_name || '',
    email: user.email || '',
    password: '',
    must_change_password: !!user.must_change_password,
  }
  editOpen.value = true
}
function closeDrawer(): void {
  editOpen.value = false
  if (newFlag.on.value) void newFlag.set(false)
}

async function submitForm(): Promise<void> {
  if (saving.value) return
  saving.value = true
  const f = form.value
  try {
    if (editingUser.value) {
      await updateUser(editingUser.value.id, {
        // An empty string clears the field on the server; leaving it out keeps it.
        full_name: f.full_name,
        email: f.email,
        // Only an explicit change for a local-password account updates the policy.
        ...(canForcePasswordChange(editingUser.value) && f.must_change_password !== originalMustChange.value ? { must_change_password: f.must_change_password } : {}),
      })
      toasts.success(t('adm.users.updated'))
    } else {
      if (!f.username || !f.password) {
        toasts.error(t('adm.users.credentialsRequired'))
        return
      }
      await createUser({
        username: f.username,
        full_name: f.full_name || undefined,
        email: f.email || undefined,
        password: f.password,
        must_change_password: f.must_change_password,
      })
      toasts.success(t('adm.users.created'))
    }
    closeDrawer()
    await refresh()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.users.operationFailed'))
  } finally {
    saving.value = false
  }
}

// Reversible: a toast, no confirmation.
async function toggleDisable(user: UserItem): Promise<void> {
  try {
    await setUserDisabled(user.id, !user.disabled)
    toasts.success(user.disabled ? t('adm.users.enabled') : t('adm.users.disabledToast'))
    await refresh()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.users.operationFailed'))
  }
}

async function forceReset(user: UserItem): Promise<void> {
  if (!canForcePasswordChange(user) || resetting.value.has(user.id)) return
  resetting.value.add(user.id)
  try {
    await forceUserPasswordReset(user.id)
    toasts.success(t('adm.users.resetRequired'))
    await refresh()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.users.operationFailed'))
  } finally {
    resetting.value.delete(user.id)
  }
}

// DELETE /users/{id} removes the account for good; Disable keeps it. Only this one asks.
const deleteTarget = ref<UserItem | null>(null)
const deleting = ref(false)

async function confirmDelete(): Promise<void> {
  const user = deleteTarget.value
  if (!user) return
  deleting.value = true
  try {
    await deleteUser(user.id)
    toasts.success(t('adm.users.deletedToast'))
    deleteTarget.value = null
    await refresh()
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : t('adm.users.operationFailed'))
  } finally {
    deleting.value = false
  }
}
</script>
