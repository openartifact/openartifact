<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Release bundle settings of the global Dependency-Track configuration. -->
<template>
  <section class="bg-surface rounded-xl border border-border p-5 space-y-4" :aria-label="t('adm.dt.bundles')">
    <h2 class="text-sm font-semibold text-foreground">{{ t('adm.dt.bundles') }}</h2>

    <div class="flex items-start gap-4">
      <AppToggle v-model="form.bundle_push" labelledby="dt-bundle-push-label" class="mt-0.5" />
      <div class="min-w-0">
        <p id="dt-bundle-push-label" class="text-sm font-semibold text-foreground leading-tight">{{ t('adm.dt.bundlePush') }}</p>
        <p class="text-xs text-muted mt-0.5">{{ t('adm.dt.bundlePushHint') }}</p>
      </div>
    </div>
    <div class="flex items-start gap-4">
      <AppToggle v-model="form.bundle_latest" labelledby="dt-bundle-latest-label" class="mt-0.5" />
      <div class="min-w-0">
        <p id="dt-bundle-latest-label" class="text-sm font-semibold text-foreground leading-tight">{{ t('adm.dt.bundleLatest') }}</p>
        <p class="text-xs text-muted mt-0.5">{{ t('adm.dt.bundleLatestHint') }}</p>
      </div>
    </div>

    <div class="grid grid-cols-2 gap-x-4 gap-y-4">
      <div class="col-span-2 sm:col-span-1">
        <label for="dt-bundle-parent" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.bundleParentName') }}</label>
        <input id="dt-bundle-parent" v-model="form.bundle_parent_name" type="text" :class="MONO_INPUT_CLASS" />
      </div>
      <div class="col-span-2 sm:col-span-1">
        <label for="dt-bundle-parent-version" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.bundleParentVersion') }}</label>
        <input id="dt-bundle-parent-version" v-model="form.bundle_parent_version" type="text" :class="MONO_INPUT_CLASS" />
      </div>
      <div class="col-span-2">
        <label for="dt-bundle-tags" class="block text-xs font-semibold text-foreground mb-1.5">{{ t('adm.dt.bundleTags') }}</label>
        <input id="dt-bundle-tags" v-model="tags" type="text" :class="MONO_INPUT_CLASS" />
        <p class="text-caption text-muted mt-1">{{ t('adm.dt.bundleTagsHint') }}</p>
      </div>
    </div>
  </section>
</template>

<script setup lang="ts">
import AppToggle from '../../../components/AppToggle.vue'
import { MONO_INPUT_CLASS } from '../../../lib/formClasses'
import { t } from '../../../i18n'

interface BundleSettingsForm {
  bundle_push: boolean
  bundle_latest: boolean
  bundle_parent_name: string
  bundle_parent_version: string
}

const form = defineModel<BundleSettingsForm>('form', { required: true })
const tags = defineModel<string>('tags', { required: true })
</script>
