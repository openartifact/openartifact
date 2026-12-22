<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- The groups the identity provider sent at a user's last SSO sign-in, and what each was mapped to. Nothing for a user without one. -->
<template>
  <p v-if="failed" class="text-xs text-danger" role="alert">{{ t('adm.users.sso.loadFailed') }}</p>
  <section v-else-if="login" class="space-y-2 border-t border-border pt-5" aria-labelledby="user-sso-title" data-testid="user-sso-login">
    <h3 id="user-sso-title" class="text-sm font-medium text-foreground">{{ t('adm.users.sso.title') }}</h3>
    <p class="text-xs text-muted"><span class="font-mono">{{ login.provider_slug }}</span> · {{ formatDateTime(login.signed_in_at) }}</p>
    <p v-if="!login.claim_present" class="text-xs text-warning">{{ t('adm.users.sso.noClaim') }}</p>
    <p v-else-if="login.total === 0" class="text-xs text-muted">{{ t('adm.users.sso.empty') }}</p>
    <template v-else>
      <p v-if="!login.groups.some((g) => g.local_group)" class="text-xs text-warning">{{ t('adm.users.sso.noMatch') }}</p>
      <ul class="max-h-60 space-y-1 overflow-y-auto">
        <li v-for="(g, i) in login.groups" :key="i" class="flex items-center justify-between gap-3 text-xs">
          <span class="truncate font-mono text-foreground" :title="g.name">{{ g.name }}</span>
          <span v-if="g.local_group" class="shrink-0 font-mono text-foreground">→ {{ g.local_group }}</span>
          <span v-else class="shrink-0 text-muted">{{ t('adm.users.sso.unmapped') }}</span>
        </li>
      </ul>
      <p v-if="login.total > login.groups.length" class="text-xs text-muted">+{{ formatNumber(login.total - login.groups.length) }}</p>
    </template>
  </section>
</template>

<script setup lang="ts">
import { onMounted, ref } from 'vue'
import { getUserSSOLogin } from '../../api/admin'
import type { SsoLoginGroups } from '../../api/generated/types.gen'
import { t } from '../../i18n'
import { formatDateTime } from '../../lib/datetime'
import { formatNumber } from '../../lib/intl'

const props = defineProps<{ userId: string }>()
const login = ref<SsoLoginGroups | null>(null)
const failed = ref(false)

onMounted(async () => {
  try {
    login.value = await getUserSSOLogin(props.userId)
  } catch {
    failed.value = true
  }
})
</script>
