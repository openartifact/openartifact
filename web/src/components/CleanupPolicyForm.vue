<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Fields of a cleanup policy (name, rule type and value, name pattern, enabled). Shared by
  the repository cleanup tab and the project cleanup defaults; the parent owns
  the form object (see lib/cleanupPolicy.ts) and the surrounding dialog.
-->
<template>
  <div class="space-y-5">
    <div>
      <label for="cleanup-name" class="block text-xs font-semibold text-foreground mb-1.5">
        {{ t('cleanup.name') }} <span class="text-danger ml-0.5">*</span>
      </label>
      <input
        id="cleanup-name"
        v-model="form.name"
        type="text"
        :placeholder="t('cleanup.namePlaceholder')"
        class="w-full px-3 py-2 rounded-lg border border-border-strong bg-bg text-foreground text-sm font-mono placeholder:text-muted focus:ring-2 focus:ring-primary transition-colors"
      />
    </div>

    <div>
      <label class="block text-xs font-semibold text-foreground mb-2">
        {{ t('cleanup.type') }} <span class="text-danger ml-0.5">*</span>
      </label>
      <div class="grid gap-2" :class="policyTypes.length > 2 ? 'grid-cols-3' : 'grid-cols-2'">
        <button
          v-for="opt in policyTypes"
          :key="opt.value"
          type="button"
          :aria-pressed="form.type === opt.value"
          class="relative text-left p-3 rounded-lg border overflow-hidden transition-all"
          :class="
            form.type === opt.value
              ? 'border-primary bg-primary/5 ring-1 ring-primary/30'
              : 'border-border bg-surface hover:bg-surface-hover cursor-pointer'
          "
          @click="form.type = opt.value"
        >
          <span class="absolute left-0 top-0 bottom-0 w-[3px] rounded-l-lg" :style="{ background: opt.color }" />
          <div class="pl-3">
            <component :is="opt.icon" class="w-4 h-4 mb-1" :style="{ color: opt.color }" />
            <p class="text-xs font-semibold text-foreground leading-tight">{{ opt.label }}</p>
            <p class="text-caption text-muted leading-snug mt-0.5">{{ opt.desc }}</p>
          </div>
        </button>
      </div>
    </div>

    <div v-if="form.type === 'keep-last-n'">
      <label for="cleanup-keep-count" class="block text-xs font-semibold text-foreground mb-1.5">
        {{ t('cleanup.keepCount') }} <span class="text-danger ml-0.5">*</span>
      </label>
      <div class="flex items-center gap-2">
        <input
          id="cleanup-keep-count"
          v-model.number="form.keep_count"
          type="number"
          min="1"
          max="9999"
          placeholder="10"
          class="w-28 px-3 py-2 rounded-lg border border-border-strong bg-bg text-foreground text-sm font-mono placeholder:text-muted focus:ring-2 focus:ring-primary transition-colors"
        />
        <span class="text-sm text-muted">{{ t('cleanup.perPackage') }}</span>
      </div>
    </div>

    <div v-else-if="form.type === 'keep-by-age'">
      <label for="cleanup-keep-days" class="block text-xs font-semibold text-foreground mb-1.5">
        {{ t('cleanup.retention') }} <span class="text-danger ml-0.5">*</span>
      </label>
      <div class="flex items-center gap-2">
        <input
          id="cleanup-keep-days"
          v-model.number="form.keep_days"
          type="number"
          min="1"
          max="3650"
          placeholder="30"
          class="w-28 px-3 py-2 rounded-lg border border-border-strong bg-bg text-foreground text-sm font-mono placeholder:text-muted focus:ring-2 focus:ring-primary transition-colors"
        />
        <span class="text-sm text-muted">{{ t('cleanup.days') }}</span>
      </div>
    </div>

    <div v-if="form.type === 'keep-last-n'">
      <label for="cleanup-combined-days" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('cleanup.alsoKeepDays') }}</label>
      <div class="flex items-center gap-2">
        <input
          id="cleanup-combined-days"
          v-model.number="form.combined_days"
          type="number"
          min="1"
          max="3650"
          placeholder="30"
          class="w-28 px-3 py-2 rounded-lg border border-border-strong bg-bg text-foreground text-sm font-mono placeholder:text-muted focus:ring-2 focus:ring-primary transition-colors"
        />
        <span class="text-sm text-muted">{{ t('cleanup.days') }}</span>
      </div>
    </div>

    <div v-if="recordsDownloads">
      <label for="cleanup-download-days" class="block text-xs font-semibold text-foreground mb-1.5">
        {{ form.type === 'keep-downloaded' ? t('cleanup.downloadDays') : t('cleanup.alsoDownloadDays') }}
        <span v-if="form.type === 'keep-downloaded'" class="text-danger ml-0.5">*</span>
      </label>
      <div class="flex items-center gap-2">
        <input
          id="cleanup-download-days"
          v-model.number="form.download_days"
          type="number"
          min="1"
          max="3650"
          placeholder="30"
          aria-describedby="cleanup-download-days-hint"
          class="w-28 px-3 py-2 rounded-lg border border-border-strong bg-bg text-foreground text-sm font-mono placeholder:text-muted focus:ring-2 focus:ring-primary transition-colors"
        />
        <span class="text-sm text-muted">{{ t('cleanup.days') }}</span>
      </div>
      <p id="cleanup-download-days-hint" class="text-caption text-muted mt-1">
        {{ format === undefined ? t('cleanup.downloadHintProject') : t('cleanup.downloadHint') }}
      </p>
    </div>

    <div>
      <label for="cleanup-name-pattern" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('cleanup.pattern') }}</label>
      <input
        id="cleanup-name-pattern"
        v-model="form.name_pattern"
        type="text"
        spellcheck="false"
        autocomplete="off"
        :placeholder="t('cleanup.patternPlaceholder')"
        :aria-invalid="!patternOk"
        aria-describedby="cleanup-name-pattern-hint"
        class="w-full px-3 py-2 rounded-lg border bg-bg text-foreground text-sm font-mono placeholder:text-muted focus:ring-2 transition-colors"
        :class="patternOk ? 'border-border-strong focus:ring-primary' : 'border-danger focus:ring-danger'"
      />
      <p v-if="!patternOk" id="cleanup-name-pattern-hint" class="text-caption text-danger mt-1" role="alert" data-testid="cleanup-pattern-error">
        {{ t('cleanup.patternInvalid') }}
      </p>
      <p v-else id="cleanup-name-pattern-hint" class="text-caption text-muted mt-1">{{ t('cleanup.patternHint') }}</p>
    </div>

    <div class="flex items-start gap-3 p-3.5 rounded-lg border border-border bg-surface-hover/30">
      <AppToggle v-model="form.enabled" size="sm" labelledby="cleanup-enable-label" class="mt-0.5" />
      <div>
        <p id="cleanup-enable-label" class="text-xs font-semibold text-foreground">{{ t('cleanup.enable') }}</p>
        <p class="text-caption text-muted mt-0.5 leading-relaxed">{{ t('cleanup.enableHint') }}</p>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ArrowDownTrayIcon, CalendarIcon, QueueListIcon } from '@heroicons/vue/24/outline'
import AppToggle from './AppToggle.vue'
import { computed } from 'vue'
import { cleanupPatternValid, type CleanupPolicyForm } from '../lib/cleanupPolicy'
import { DOWNLOAD_RECORDING_FORMATS } from '../lib/formats.generated'
import { t } from '../i18n'

const form = defineModel<CleanupPolicyForm>({ required: true })

/** Format of the repository the policy belongs to; absent for a project default. */
const props = defineProps<{ format?: string }>()

const recordsDownloads = computed(() => props.format === undefined || DOWNLOAD_RECORDING_FORMATS.some((f) => f === props.format))
const policyTypes = computed(() => POLICY_TYPES.filter((o) => o.value !== 'keep-downloaded' || recordsDownloads.value))

const patternOk = computed(() => cleanupPatternValid(form.value.name_pattern))

const POLICY_TYPES = [
  {
    value: 'keep-last-n',
    label: t('cleanup.type.lastN'),
    desc: t('cleanup.type.lastNDesc'),
    icon: QueueListIcon,
    color: 'rgb(var(--color-primary))',
  },
  {
    value: 'keep-by-age',
    label: t('cleanup.type.age'),
    desc: t('cleanup.type.ageDesc'),
    icon: CalendarIcon,
    color: 'rgb(var(--color-severity-medium))',
  },
  {
    value: 'keep-downloaded',
    label: t('cleanup.type.downloaded'),
    desc: t('cleanup.type.downloadedDesc'),
    icon: ArrowDownTrayIcon,
    color: 'rgb(var(--color-info))',
  },
] as const
</script>
