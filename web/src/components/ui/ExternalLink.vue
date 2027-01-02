<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- A link to another site, opened in a new tab; plain text when there is no address. -->
<template>
  <a v-if="href" :href="href" target="_blank" rel="noopener noreferrer" class="break-all text-primary hover:underline">
    <slot /><ArrowTopRightOnSquareIcon class="ml-0.5 inline h-3 w-3" aria-hidden="true" /><span class="sr-only"> {{ t('security.vex.source.newTab') }}</span>
  </a>
  <span v-else class="break-all"><slot /></span>
</template>

<script setup lang="ts">
import { ArrowTopRightOnSquareIcon } from '@heroicons/vue/20/solid'
import { t } from '../../i18n'

defineProps<{ href: string }>()
</script>
