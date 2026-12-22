<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<template>
  <div v-if="oidc.type !== 'github'">
    <label for="client-auth" class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.field.clientAuth') }}</label>
    <select id="client-auth" v-model="oidc.client_auth" :class="inputClass" aria-describedby="client-auth-hint">
      <option v-for="method in CLIENT_AUTH_METHODS" :key="method" :value="method">{{ t(`adm.sso.clientAuth.${method}`) }}</option>
    </select>
    <p id="client-auth-hint" class="text-xs text-muted mt-1">{{ t(`adm.sso.clientAuth.${oidc.client_auth}Hint`) }}</p>
  </div>

  <div v-if="oidc.client_auth === 'client_secret' || oidc.type === 'github'">
    <label for="client-secret" class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.field.clientSecret') }}</label>
    <input
      id="client-secret"
      v-model="oidc.client_secret"
      type="password"
      autocomplete="new-password"
      :required="!editing"
      :class="inputClass"
      placeholder="••••••••••••••••"
    />
    <p v-if="editing" class="text-xs text-muted mt-1">{{ t('adm.sso.field.secretEditHint') }}</p>
  </div>

  <template v-else-if="oidc.client_auth === 'private_key_jwt'">
    <div>
      <label for="client-key" class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.field.clientKey') }}</label>
      <textarea
        id="client-key"
        v-model="oidc.client_key"
        rows="4"
        autocomplete="off"
        spellcheck="false"
        :class="`${inputClass} resize-none`"
        placeholder="-----BEGIN PRIVATE KEY-----"
      />
      <p class="text-xs text-muted mt-1">
        {{ editing?.oidc_config?.has_client_key ? t('adm.sso.field.clientKeyStoredHint') : t('adm.sso.field.clientKeyHint') }}
      </p>
    </div>
    <div v-if="info?.client_certificate" data-testid="sso-client-cert">
      <span class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.clientCert.title') }}</span>
      <div class="flex items-start gap-1 rounded-lg border border-border-strong bg-bg pl-3">
        <pre class="min-w-0 flex-1 overflow-x-auto py-2 font-mono text-xs text-foreground">{{ info.client_certificate }}</pre>
        <CopyButton :text="info.client_certificate" :label="t('adm.sso.clientCert.copy')" />
      </div>
      <dl class="mt-2 space-y-1 text-xs text-muted">
        <div v-if="info.client_cert_sha1_thumbprint" class="flex items-center gap-1">
          <dt>{{ t('adm.sso.clientCert.thumbprint') }}</dt>
          <dd class="min-w-0 truncate font-mono text-foreground" :title="info.client_cert_sha1_thumbprint">{{ info.client_cert_sha1_thumbprint }}</dd>
          <CopyButton :text="info.client_cert_sha1_thumbprint" :label="t('adm.sso.clientCert.copyThumbprint')" />
        </div>
        <div v-if="info.client_key_id" class="flex items-center gap-1">
          <dt>{{ t('adm.sso.clientCert.keyId') }}</dt>
          <dd class="min-w-0 truncate font-mono text-foreground" :title="info.client_key_id">{{ info.client_key_id }}</dd>
          <CopyButton :text="info.client_key_id" :label="t('adm.sso.clientCert.copyKeyId')" />
        </div>
        <div v-if="jwks" class="flex items-center gap-1">
          <dt>{{ t('adm.sso.clientCert.jwks') }}</dt>
          <CopyButton :text="jwks" :label="t('adm.sso.clientCert.copyJwks')" />
        </div>
      </dl>
      <p class="text-xs text-muted mt-1">{{ t('adm.sso.clientCert.hint') }}</p>
    </div>
    <p v-else class="text-xs text-muted">{{ t('adm.sso.clientCert.saveFirst') }}</p>
  </template>

  <template v-else>
    <div>
      <label for="federated-source" class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.field.federatedSource') }}</label>
      <select id="federated-source" v-model="oidc.federated_source" :class="inputClass">
        <option v-for="source in FEDERATED_SOURCES" :key="source" :value="source">{{ t(`adm.sso.federatedSource.${source}`) }}</option>
      </select>
    </div>
    <div v-if="oidc.federated_source === 'file'">
      <label for="federated-token-file" class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.field.federatedTokenFile') }}</label>
      <input
        id="federated-token-file"
        v-model="oidc.federated_token_file"
        type="text"
        required
        :class="inputClass"
        placeholder="/var/run/secrets/tokens/oidc-token"
      />
      <p class="text-xs text-muted mt-1">{{ t('adm.sso.field.federatedTokenFileHint') }}</p>
    </div>
    <div v-else>
      <label for="federated-audience" class="block text-sm font-medium text-foreground mb-2">{{ t('adm.sso.field.federatedAudience') }}</label>
      <input
        id="federated-audience"
        v-model="oidc.federated_audience"
        type="text"
        required
        :class="inputClass"
        placeholder="api://AzureADTokenExchange"
      />
      <p class="text-xs text-muted mt-1">{{ t('adm.sso.field.federatedAudienceHint') }}</p>
    </div>
  </template>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import CopyButton from '../../../components/ui/CopyButton.vue'
import type { OIDCClientAuth, OIDCFederatedSource, SSOProvider } from '../../../api/sso'
import { t } from '../../../i18n'
import type { SSOFormState } from '../../../lib/ssoProviderForm'

// How the client authenticates at the token endpoint, and what the admin registers at the identity provider.
const props = defineProps<{ editing: SSOProvider | null }>()
const form = defineModel<SSOFormState>({ required: true })

const CLIENT_AUTH_METHODS: OIDCClientAuth[] = ['client_secret', 'private_key_jwt', 'federated']
const FEDERATED_SOURCES: Exclude<OIDCFederatedSource, ''>[] = ['file', 'aws_sts']

const oidc = computed(() => form.value.oidc_config)
// The certificate of the saved provider; only meaningful while the saved method is the one being edited.
const info = computed(() => (props.editing?.oidc_config?.client_auth === 'private_key_jwt' ? props.editing.oidc_config : undefined))
const jwks = computed(() => (info.value?.client_jwks ? JSON.stringify(info.value.client_jwks, null, 2) : ''))

const inputClass =
  'w-full px-3 py-2 bg-bg border border-border-strong rounded-lg text-sm font-mono text-foreground placeholder-muted focus:ring-2 focus:ring-primary focus:border-primary'
</script>
