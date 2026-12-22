<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- What the groups of the identity provider give: IdP group -> local group, and local group -> permission target. -->
<template>
  <section class="space-y-5 border-t border-border pt-5" aria-labelledby="sso-mapping-title">
    <div>
      <h3 id="sso-mapping-title" class="text-sm font-semibold text-foreground">{{ t('adm.sso.mapping.title') }}</h3>
      <p class="mt-1 text-xs text-muted">{{ t('adm.sso.mapping.hint') }}</p>
      <p v-if="vendorHint" class="mt-1 text-xs text-foreground" data-testid="sso-mapping-vendor-hint">{{ vendorHint }}</p>
      <p v-if="noGroups" class="mt-1 text-xs text-warning" data-testid="sso-mapping-none">{{ t('adm.sso.mapping.none') }}</p>
    </div>

    <SSOMappingRows
      v-model="form.group_mapping"
      name="sso-group"
      :legend="t('adm.sso.mapping.groups')"
      :hint="t('adm.sso.mapping.groupsHint')"
      :from-label="t('adm.sso.mapping.idpGroup')"
      :to-label="t('adm.sso.mapping.localGroup')"
      :add-label="t('adm.sso.mapping.addGroup')"
    >
      <template #default="{ row, label }">
        <input
          v-model="row.to"
          type="text"
          list="sso-local-groups"
          :maxlength="LOCAL_GROUP_MAX"
          :aria-label="label"
          :placeholder="t('adm.sso.mapping.localGroup')"
          :class="MAPPING_INPUT"
        />
      </template>
    </SSOMappingRows>

    <SSOMappingRows
      v-model="form.permission_mapping"
      name="sso-permission"
      :legend="t('adm.sso.mapping.permissions')"
      :hint="t('adm.sso.mapping.permissionsHint')"
      :from-label="t('adm.sso.mapping.localGroup')"
      :to-label="t('adm.sso.mapping.target')"
      :add-label="t('adm.sso.mapping.addPermission')"
      from-list="sso-local-groups"
    >
      <template #default="{ row, label }">
        <select v-if="targets" v-model="row.to" :aria-label="label" :class="MAPPING_INPUT">
          <option value="">{{ t('adm.sso.mapping.chooseTarget') }}</option>
          <option v-if="row.to && !targets.includes(row.to)" :value="row.to">{{ tp('adm.sso.mapping.targetMissing', { name: row.to }) }}</option>
          <option v-for="name in targets" :key="name" :value="name">{{ name }}</option>
        </select>
        <input v-else v-model="row.to" type="text" :aria-label="label" :placeholder="t('adm.sso.mapping.target')" :class="MAPPING_INPUT" />
      </template>
    </SSOMappingRows>
    <p v-for="name in unreachable" :key="name" class="text-xs text-warning" data-testid="sso-mapping-unreachable">
      {{ tp('adm.sso.mapping.unreachable', { name }) }}
    </p>

    <datalist id="sso-local-groups">
      <option v-for="name in groupNames" :key="name" :value="name" />
    </datalist>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { listGroups, listPermissions } from '../../../api/admin'
import { t, tp } from '../../../i18n'
import { compareText } from '../../../lib/intl'
import { LOCAL_GROUP_MAX, unreachableGroups } from '../../../lib/ssoMappings'
import type { SSOFormState } from '../../../lib/ssoProviderForm'
import SSOMappingRows from './SSOMappingRows.vue'
import { MAPPING_INPUT } from './ssoMappingStyles'

const form = defineModel<SSOFormState>({ required: true })

// Suggestions only: when they cannot be loaded the names are typed.
const existingGroups = ref<string[]>([])
const targets = ref<string[] | null>(null)

const names = (items: { name?: string }[]): string[] => items.flatMap((i) => (i.name ? [i.name] : [])).sort(compareText)

onMounted(() => {
  listGroups().then((res) => (existingGroups.value = names(res.items))).catch(() => {})
  listPermissions().then((res) => (targets.value = names(res.items))).catch(() => {})
})

const groupNames = computed(() => {
  const typed = form.value.group_mapping.map((r) => r.to.trim()).filter(Boolean)
  return [...new Set([...typed, ...existingGroups.value])].sort(compareText)
})
const unreachable = computed(() => unreachableGroups(form.value.group_mapping, form.value.permission_mapping))
const noGroups = computed(() => form.value.auto_provision_users && !form.value.group_mapping.some((r) => r.from.trim() && r.to.trim()))

// The preset is not stored, so a saved Entra or Google provider is recognized by its issuer.
const vendorHint = computed(() => {
  if (form.value.kind !== 'oidc') return ''
  const { preset, issuer } = form.value.oidc_config
  if (preset === 'entra' || issuer.startsWith('https://login.microsoftonline.com/')) return t('adm.sso.mapping.entraHint')
  if (preset === 'google' || issuer === 'https://accounts.google.com') return t('adm.sso.mapping.googleHint')
  return preset === 'github' ? t('adm.sso.mapping.githubHint') : ''
})
</script>
