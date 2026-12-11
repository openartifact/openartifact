<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  A finding of a proxy package version that is cached as metadata only (a Maven
  .pom without the jar): the match is on the descriptor, the vulnerable code may
  never have been downloaded.
-->
<template>
  <span
    class="inline-flex items-center whitespace-nowrap rounded border border-border px-1.5 py-px text-caption text-muted"
    :title="t('security.metadataOnly.title')"
    data-testid="metadata-only-badge"
  >
    {{ t('security.metadataOnly.badge') }}
  </span>
</template>

<script setup lang="ts">
import { t } from '../../i18n'
</script>
