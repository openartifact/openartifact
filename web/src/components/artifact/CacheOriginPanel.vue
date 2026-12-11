<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Who made a proxy repository fetch a file from its upstream: the first fill of
  the cache entry (the time, the user or token, the client address and the user
  agent) and when the file was last served. Shown to repository administrators only.
-->
<template>
  <section :aria-label="t('artifact.cacheOrigin.title')" data-testid="cache-origin">
    <h3 class="text-xs font-semibold text-muted">{{ t('artifact.cacheOrigin.title') }}</h3>
    <p v-if="!origin.filled_at" class="mt-1 text-sm text-muted" data-testid="cache-origin-unknown">{{ t('artifact.cacheOrigin.unknown') }}</p>
    <dl v-else class="mt-1 grid grid-cols-[auto_1fr] gap-x-3 gap-y-1 text-sm">
      <dt class="text-muted">{{ t('artifact.cacheOrigin.filledAt') }}</dt>
      <dd><time :datetime="origin.filled_at">{{ formatDateTime(origin.filled_at) }}</time></dd>
      <dt class="text-muted">{{ t('artifact.cacheOrigin.by') }}</dt>
      <dd class="break-words" data-testid="cache-origin-actor">{{ actor }}</dd>
      <template v-if="origin.client_ip">
        <dt class="text-muted">{{ t('artifact.cacheOrigin.ip') }}</dt>
        <dd class="break-all font-mono text-xs">{{ origin.client_ip }}</dd>
      </template>
      <template v-if="origin.user_agent">
        <dt class="text-muted">{{ t('artifact.cacheOrigin.userAgent') }}</dt>
        <dd class="break-words font-mono text-xs">{{ origin.user_agent }}</dd>
      </template>
    </dl>
    <p v-if="origin.last_downloaded_at" class="mt-1 text-sm">
      <span class="text-muted">{{ t('artifact.cacheOrigin.lastDownloaded') }}</span>
      <time :datetime="origin.last_downloaded_at" class="ml-2">{{ formatDateTime(origin.last_downloaded_at) }}</time>
    </p>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import type { ProxyCacheOrigin } from '../../api/generated/types.gen'
import { formatDateTime } from '../../lib/datetime'
import { t, tDynamic, tp } from '../../i18n'

const props = defineProps<{ origin: ProxyCacheOrigin }>()

/** `ci-bot (token abc)`, `jan`, Anonymous or System. */
const actor = computed(() => {
  const o = props.origin
  if (!o.actor_type) return ''
  if (o.actor_type === 'token') return tp('artifact.cacheOrigin.actor.token', { name: o.username || '—', id: o.token_id || '—' })
  if (o.actor_type === 'user') return o.username
  return tDynamic(`artifact.cacheOrigin.actor.${o.actor_type}`)
})
</script>
