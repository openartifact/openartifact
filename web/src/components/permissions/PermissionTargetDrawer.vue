<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Create (no `target`) or edit (`target`) a permission target; creating can assign it to a user or group at once. -->
<template>
  <Drawer
    :open="open"
    :busy="saving"
    :eyebrow="t('adm.permissions.eyebrow')"
    :title="target ? t('adm.permissions.editTitle') : t('adm.permissions.createTitle')"
    @close="emit('close')"
  >
    <form id="permission-form" class="space-y-5" @submit.prevent="submit">
      <div>
        <label for="perm-name" class="block text-sm font-medium text-foreground mb-1.5">{{ t('adm.permissions.field.name') }}</label>
        <input id="perm-name" v-model="form.name" type="text" required :class="INPUT_CLASS" />
      </div>
      <div>
        <label for="perm-repos" class="block text-sm font-medium text-foreground mb-1.5">{{ t('adm.permissions.field.repositories') }}</label>
        <input id="perm-repos" v-model="form.repository_filter" type="text" placeholder="^docker-.*$" :class="[INPUT_CLASS, 'font-mono']" />
        <p class="mt-1 text-xs text-muted">{{ t('adm.permissions.field.regexHint') }}</p>
      </div>
      <div>
        <label for="perm-paths" class="block text-sm font-medium text-foreground mb-1.5">{{ t('adm.permissions.field.paths') }}</label>
        <input id="perm-paths" v-model="form.path_pattern" type="text" placeholder=".*" :class="[INPUT_CLASS, 'font-mono']" />
        <p class="mt-1 text-xs text-muted">{{ t('adm.permissions.field.regexHint') }}</p>
      </div>
      <fieldset>
        <legend class="block text-sm font-medium text-foreground mb-2">{{ t('adm.permissions.field.actions') }}</legend>
        <div class="flex flex-wrap gap-4">
          <label v-for="action in PERMISSION_ACTIONS" :key="action" class="flex items-center gap-2 text-sm text-foreground cursor-pointer">
            <input v-model="form.actions" :value="action" type="checkbox" class="rounded border-border-strong" />
            <span>{{ action }}</span>
          </label>
        </div>
        <p v-if="form.actions.includes('security_read')" class="mt-2 text-xs text-muted">{{ t('adm.permissions.securityReadHint') }}</p>
      </fieldset>
      <fieldset v-if="!target" class="space-y-3">
        <legend class="block text-sm font-medium text-foreground mb-1">
          {{ t('adm.permissions.field.assignTo') }} <span class="text-muted font-normal">({{ t('common.optional') }})</span>
        </legend>
        <div class="flex gap-4">
          <label class="flex items-center gap-2 text-sm text-foreground cursor-pointer">
            <input v-model="form.principal_type" value="user" type="radio" class="border-border-strong" />
            <span>{{ t('adm.permissions.principalUser') }}</span>
          </label>
          <label class="flex items-center gap-2 text-sm text-foreground cursor-pointer">
            <input v-model="form.principal_type" value="group" type="radio" class="border-border-strong" />
            <span>{{ t('adm.permissions.principalGroup') }}</span>
          </label>
        </div>
        <select v-model="form.principal_id" :aria-label="t('adm.permissions.field.principal')" :class="INPUT_CLASS">
          <option value="">{{ t('adm.permissions.noPrincipal') }}</option>
          <option v-for="p in principalOptions" :key="p.id" :value="p.id">{{ p.label }}</option>
        </select>
      </fieldset>
    </form>
    <template #footer>
      <AppButton variant="secondary" size="sm" :disabled="saving" @click="emit('close')">{{ t('common.cancel') }}</AppButton>
      <AppButton variant="primary" size="sm" type="submit" form="permission-form" :loading="saving" :disabled="form.actions.length === 0">
        {{ target ? t('common.save') : t('common.create') }}
      </AppButton>
    </template>
  </Drawer>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import {
  assignPermissionTarget,
  createPermissionTarget,
  updatePermissionTarget,
  PERMISSION_ACTIONS,
  type GroupItem,
  type PermissionAction,
  type PermissionItem,
  type UserItem,
} from '../../api/admin'
import AppButton from '../AppButton.vue'
import Drawer from '../ui/Drawer.vue'
import { INPUT_CLASS } from '../../lib/formClasses'
import { useToastStore } from '../../stores/toast'
import { t } from '../../i18n'

const props = defineProps<{
  open: boolean
  /** The target being edited; null creates a new one. */
  target: PermissionItem | null
  /** Candidates of the "assign to" select (create only). */
  users: UserItem[]
  groups: GroupItem[]
}>()
const emit = defineEmits<{ close: []; saved: [] }>()

const toasts = useToastStore()
const saving = ref(false)

function blankForm() {
  return {
    name: '',
    repository_filter: '.*',
    path_pattern: '.*',
    actions: ['read'] as PermissionAction[],
    principal_type: 'user' as 'user' | 'group',
    principal_id: '',
  }
}
const form = ref(blankForm())
/** The target a previous submit created before its assignment failed; a retry updates it instead of creating another. */
let createdTarget: PermissionItem | null = null

// Every opening starts from the target being edited, or from a blank form.
watch(
  () => [props.open, props.target] as const,
  ([open, target]) => {
    if (!open) return
    createdTarget = null
    form.value = target
      ? {
          ...blankForm(),
          name: target.name ?? '',
          repository_filter: target.repository_filter ?? '',
          path_pattern: target.path_pattern ?? '',
          actions: [...(target.actions ?? [])],
        }
      : blankForm()
  },
  { immediate: true },
)

// A user's id means nothing among the groups: the picker starts over when the type changes.
watch(
  () => form.value.principal_type,
  () => {
    form.value.principal_id = ''
  },
)

const principalOptions = computed(() =>
  form.value.principal_type === 'user'
    ? props.users.map((u) => ({ id: String(u.id), label: u.username ?? String(u.id) }))
    : props.groups.map((g) => ({ id: String(g.id), label: g.name ?? String(g.id) })),
)

async function create(): Promise<void> {
  const f = form.value
  const fields = { name: f.name.trim(), repository_filter: f.repository_filter, path_pattern: f.path_pattern, actions: [...f.actions] }
  // Creating a target and binding it to a principal are separate calls; a failed binding keeps the target.
  if (createdTarget) await edit(createdTarget)
  const id = createdTarget?.id ?? (await createPermissionTarget(fields))?.id
  if (!id) return
  createdTarget = { id, ...fields }
  if (f.principal_id) await assignPermissionTarget(id, { principal_type: f.principal_type, principal_id: f.principal_id })
}

/** Sends only the fields that differ from the stored target. */
async function edit(target: PermissionItem): Promise<void> {
  const f = form.value
  const patch: Parameters<typeof updatePermissionTarget>[1] = {}
  if (f.name.trim() !== target.name) patch.name = f.name.trim()
  if (f.repository_filter !== target.repository_filter) patch.repository_filter = f.repository_filter
  if (f.path_pattern !== target.path_pattern) patch.path_pattern = f.path_pattern
  const before = [...(target.actions ?? [])].sort().join()
  if ([...f.actions].sort().join() !== before) patch.actions = f.actions
  if (Object.keys(patch).length > 0) await updatePermissionTarget(String(target.id), patch)
}

async function submit(): Promise<void> {
  if (saving.value) return
  if (!form.value.name.trim() || form.value.actions.length === 0) {
    toasts.error(t('adm.permissions.required'))
    return
  }
  saving.value = true
  const editing = props.target
  try {
    if (editing) await edit(editing)
    else await create()
    toasts.success(editing ? t('adm.permissions.updated') : t('adm.permissions.created'))
    emit('close')
    emit('saved')
  } catch (err) {
    toasts.error(err instanceof Error ? err.message : editing ? t('adm.permissions.updateFailed') : t('adm.permissions.createFailed'))
    // A created target exists even when its assignment failed.
    if (!editing && createdTarget) emit('saved')
  } finally {
    saving.value = false
  }
}
</script>
