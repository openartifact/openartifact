<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- The users and groups a permission target is assigned to, with the add and remove controls. -->
<template>
  <Drawer :open="target !== null" :eyebrow="t('adm.permissions.eyebrow')" :title="target?.name ?? ''" @close="emit('close')">
    <AccessPanel
      :title="t('adm.permissions.assignments.title')"
      :description="t('adm.permissions.assignments.desc')"
      :rows="rows"
      :options="options"
      :add-label="t('adm.permissions.assignments.add')"
      :remove-label="t('adm.permissions.assignments.remove')"
      :empty-text="t('adm.permissions.assignments.empty')"
      :no-options-text="t('adm.permissions.assignments.noPrincipals')"
      :loading="loading"
      :error="error"
      @add="assign"
      @remove="unassign"
    />
    <template #footer>
      <AppButton variant="secondary" size="sm" @click="emit('close')">{{ t('common.close') }}</AppButton>
    </template>
  </Drawer>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  assignPermissionTarget,
  listPermissionAssignments,
  unassignPermissionTarget,
  type GroupItem,
  type PermissionItem,
  type UserItem,
} from '../../api/admin'
import type { PermissionAssignment } from '../../api/generated/types.gen'
import AppButton from '../AppButton.vue'
import AccessPanel from '../serviceAccounts/AccessPanel.vue'
import Drawer from '../ui/Drawer.vue'
import { useAccountAccess } from '../../composables/useAccountAccess'
import { t, tp } from '../../i18n'

const props = defineProps<{
  /** The target whose assignments are shown; null keeps the drawer closed. */
  target: PermissionItem | null
  users: UserItem[]
  groups: GroupItem[]
}>()
const emit = defineEmits<{ close: []; changed: [] }>()

const assignments = ref<PermissionAssignment[]>([])
const loading = ref(false)
const error = ref('')
let latest = 0

async function load(): Promise<void> {
  const target = props.target
  if (!target) return
  const call = ++latest
  loading.value = true
  error.value = ''
  try {
    const list = await listPermissionAssignments(String(target.id))
    if (call === latest) assignments.value = list
  } catch (err) {
    if (call === latest) error.value = err instanceof Error ? err.message : String(err)
  } finally {
    if (call === latest) loading.value = false
  }
}

watch(
  () => props.target?.id,
  () => {
    assignments.value = []
    void load()
  },
  { immediate: true },
)

// Row and option ids are `<type>:<id>`, so one select and one list cover users and groups.
const key = (type: string, id: string): string => `${type}:${id}`
const typeLabel = (type: string): string => (type === 'group' ? t('adm.permissions.principalGroup') : t('adm.permissions.principalUser'))

const rows = computed(() =>
  assignments.value.map((a) => ({
    id: key(a.principal_type, a.principal_id),
    label: a.principal_name || a.principal_id,
    hint: typeLabel(a.principal_type),
  })),
)
const options = computed(() => {
  const held = new Set(assignments.value.map((a) => key(a.principal_type, a.principal_id)))
  return [
    ...props.users.map((u) => ({ type: 'user', id: String(u.id), name: u.username ?? String(u.id) })),
    ...props.groups.map((g) => ({ type: 'group', id: String(g.id), name: g.name ?? String(g.id) })),
  ]
    .filter((p) => !held.has(key(p.type, p.id)))
    .map((p) => ({ value: key(p.type, p.id), label: `${typeLabel(p.type)}: ${p.name}` }))
})

async function reload(): Promise<void> {
  await load()
  emit('changed')
}
const change = useAccountAccess(reload)

const split = (value: string): { principal_type: 'user' | 'group'; principal_id: string } => {
  const at = value.indexOf(':')
  return { principal_type: value.slice(0, at) as 'user' | 'group', principal_id: value.slice(at + 1) }
}
const nameOf = (value: string): string => {
  const { principal_type, principal_id } = split(value)
  const held = assignments.value.find((a) => a.principal_type === principal_type && a.principal_id === principal_id)
  if (held?.principal_name) return held.principal_name
  const pool: { id?: string; username?: string; name?: string }[] = principal_type === 'group' ? props.groups : props.users
  const found = pool.find((p) => p.id === principal_id)
  return found?.username ?? found?.name ?? principal_id
}

const assign = (value: string): Promise<void> =>
  change(() => assignPermissionTarget(String(props.target?.id), split(value)), tp('adm.permissions.assignments.added', { name: nameOf(value) }))
const unassign = (value: string): Promise<void> =>
  change(() => unassignPermissionTarget(String(props.target?.id), split(value)), tp('adm.permissions.assignments.removed', { name: nameOf(value) }))
</script>
