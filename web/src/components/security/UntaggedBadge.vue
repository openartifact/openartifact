<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- A finding of a Docker image no tag points to: the tag was moved or deleted, the image can still be pulled by digest. -->
<template>
  <span
    class="inline-flex items-center whitespace-nowrap rounded border border-border px-1.5 py-px text-caption text-muted"
    :title="t('security.untagged.title')"
    data-testid="untagged-badge"
  >
    {{ t('security.untagged.badge') }}
  </span>
</template>

<script setup lang="ts">
import { t } from '../../i18n'
</script>
