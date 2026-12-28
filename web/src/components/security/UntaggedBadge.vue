<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- A finding of a Docker image no tag points to; the image can still be pulled by its digest. -->
<template>
  <span
    class="inline-flex items-center rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary border border-border px-1.5 py-px text-caption text-muted"
    v-tooltip="t('security.untagged.title')"
    tabindex="0"
    data-testid="untagged-badge"
  >
    {{ t('security.untagged.badge') }}
  </span>
</template>

<script setup lang="ts">
import { t } from '../../i18n'
import { vTooltip } from '../../lib/tooltip'
</script>
