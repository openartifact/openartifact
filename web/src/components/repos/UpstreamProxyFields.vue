<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  The upstream forward proxy of a proxy repository: a mode select (editable by global administrators,
  read-only for everyone else) and, for the custom mode, the proxy URL and credentials. The password is
  write-only: an empty field keeps the stored one.
-->
<template>
  <div class="space-y-3" data-testid="upstream-proxy">
    <FormField :label="t('repos.proxy.mode')" :id="`${idPrefix}-proxy-mode`" :hint="editable ? t('repos.proxy.hint') : t('repos.proxy.adminOnly')">
      <select v-if="editable" :id="`${idPrefix}-proxy-mode`" v-model="mode" :class="INPUT_CLASS">
        <option v-for="m in MODES" :key="m" :value="m">{{ t(`repos.proxy.mode.${m}` as 'repos.proxy.mode.inherit') }}</option>
      </select>
      <p v-else :id="`${idPrefix}-proxy-mode`" class="text-sm text-foreground" data-testid="proxy-mode-readonly">{{ t(`repos.proxy.mode.${mode}` as 'repos.proxy.mode.inherit') }}<span v-if="mode === 'custom' && url" class="font-mono text-muted"> · {{ url }}</span></p>
    </FormField>
    <template v-if="editable && mode === 'custom'">
      <FormField :label="t('repos.proxy.url')" :id="`${idPrefix}-proxy-url`" :error="errors?.url">
        <input :id="`${idPrefix}-proxy-url`" v-model="url" type="url" placeholder="http://proxy.internal:3128" :class="MONO_INPUT_CLASS" :aria-invalid="!!errors?.url" />
      </FormField>
      <div class="grid gap-3 sm:grid-cols-2">
        <FormField :label="t('repos.proxy.username')" :id="`${idPrefix}-proxy-user`">
          <input :id="`${idPrefix}-proxy-user`" v-model="username" type="text" autocomplete="off" :class="INPUT_CLASS" />
        </FormField>
        <FormField :label="t('repos.proxy.password')" :id="`${idPrefix}-proxy-pass`" :error="errors?.password">
          <input :id="`${idPrefix}-proxy-pass`" v-model="password" type="password" autocomplete="new-password" :placeholder="passwordSet ? t('repos.proxy.passwordSet') : ''" :class="INPUT_CLASS" />
        </FormField>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import FormField from '../FormField.vue'
import { INPUT_CLASS, MONO_INPUT_CLASS } from '../../lib/formClasses'
import { UPSTREAM_PROXY_MODES as MODES, type UpstreamProxyMode } from '../../lib/upstreamProxy'
import { t } from '../../i18n'

defineProps<{
  editable: boolean
  idPrefix: string
  /** A proxy password is stored (edit only). */
  passwordSet?: boolean
  errors?: { url?: string; password?: string }
}>()
const mode = defineModel<UpstreamProxyMode>('mode', { required: true })
const url = defineModel<string>('url', { required: true })
const username = defineModel<string>('username', { required: true })
const password = defineModel<string>('password', { required: true })
</script>
