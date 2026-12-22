<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div
    class="bg-surface rounded-xl border border-border p-5 relative overflow-hidden group"
  >
    <div
      class="absolute left-0 top-0 bottom-0 w-[3px]"
      :class="provider.enabled ? 'bg-success' : 'bg-muted'"
    />
    <div class="pl-2">
      <div class="flex items-start justify-between gap-2 mb-3">
        <div class="flex min-w-0 items-center gap-2.5">
          <SsoIcon :icon="provider.resolved_icon" size="lg" class="shrink-0 text-foreground" />
          <div class="min-w-0">
            <h3 class="font-semibold text-foreground truncate" :title="provider.display_name">{{ provider.display_name }}</h3>
            <p class="text-caption text-muted truncate" data-testid="sso-vendor">{{ ssoVendorLabel(provider) }}</p>
          </div>
        </div>
        <span class="font-mono text-micro px-1.5 py-0.5 rounded bg-surface-hover text-muted">
          {{ provider.kind.toUpperCase() }}
        </span>
      </div>

      <p class="text-caption font-mono text-muted mb-3">{{ provider.slug }}</p>

      <div class="flex items-center justify-between mb-4">
        <span
          class="inline-flex items-center px-2 py-1 rounded-full text-xs font-medium"
          :class="provider.enabled ? 'bg-success/20 text-success' : 'bg-muted/20 text-muted'"
        >
          {{ provider.enabled ? t('adm.sso.enabled') : t('adm.sso.disabled') }}
        </span>
        <p class="text-caption text-muted" :class="testResult?.ok === false ? 'text-danger' : ''">
          <template v-if="testResult">
            {{ testResult.ok ? t('adm.sso.testOkAt') : t('adm.sso.testFailedAt') }}
            {{ testResult.at }}
          </template>
          <template v-else>{{ t('adm.sso.updated') }} {{ timeAgo(provider.updated_at, { maxDays: 7 }) }}</template>
        </p>
      </div>

      <p
        v-if="testResult?.ok === false && testResult.message"
        class="mb-3 text-xs text-danger break-words"
        role="alert"
      >
        {{ testResult.message }}
      </p>

      <ul v-if="mapped.length" class="mb-4 space-y-1 font-mono text-xs text-foreground" :aria-label="t('adm.sso.mapping.title')" data-testid="sso-mappings">
        <li v-for="m in mapped.slice(0, MAX_MAPPINGS)" :key="m.idpGroup" class="break-words">{{ describe(m) }}</li>
        <li v-if="mapped.length > MAX_MAPPINGS" class="text-muted">+{{ mapped.length - MAX_MAPPINGS }}</li>
      </ul>
      <p v-else-if="provisionsWithoutGroups(provider)" class="mb-4 text-xs text-warning" data-testid="sso-mapping-none">{{ t('adm.sso.mapping.none') }}</p>

      <div class="flex items-center gap-2">
        <AppButton variant="secondary" size="xs" :loading="testing" @click="emit('test')">
          <BoltIcon class="w-3.5 h-3.5" aria-hidden="true" />
          {{ t('adm.sso.test') }}
        </AppButton>
        <AppButton variant="secondary" size="xs" @click="emit('edit')">
          <PencilIcon class="w-3.5 h-3.5" aria-hidden="true" />
          {{ t('common.edit') }}
        </AppButton>
        <AppToggle
          class="ml-auto"
          size="sm"
          :model-value="provider.enabled"
          :label="`${provider.enabled ? t('adm.sso.disable') : t('adm.sso.enable')}: ${provider.display_name}`"
          @update:model-value="emit('toggle')"
        />
        <AppButton
          variant="danger-outline"
          size="xs"
          :title="t('common.delete')"
          :aria-label="`${t('common.delete')}: ${provider.display_name}`"
          @click="emit('delete')"
        >
          <TrashIcon class="w-3.5 h-3.5" aria-hidden="true" />
        </AppButton>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { BoltIcon, PencilIcon, TrashIcon } from '@heroicons/vue/24/outline'
import AppButton from '../../../components/AppButton.vue'
import AppToggle from '../../../components/AppToggle.vue'
import SsoIcon from '../../../components/SsoIcon.vue'
import type { SSOProvider } from '../../../api/sso'
import { t } from '../../../i18n'
import { timeAgo } from '../../../lib/datetime'
import { mappedGroups, provisionsWithoutGroups, type MappedGroup } from '../../../lib/ssoMappings'
import { ssoVendorLabel, type SSOTestOutcome } from '../../../lib/ssoProviderForm'

const props = defineProps<{ provider: SSOProvider; testResult?: SSOTestOutcome; testing: boolean }>()
const emit = defineEmits<{ test: []; edit: []; toggle: []; delete: [] }>()

/** Mappings listed on the card; the edit form shows them all. */
const MAX_MAPPINGS = 5
const mapped = computed(() => mappedGroups(props.provider))
const describe = (m: MappedGroup): string => [m.idpGroup, m.localGroup, m.target].filter(Boolean).join(' → ')
</script>
