<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Shown by a tab in place of its contents when the tag points to another image than the one the page was opened for (?digest). -->
<template>
  <StateBlock v-if="movedFrom" variant="empty" :title="untagged ? t('artifact.untagged.title') : t('artifact.security.moved.title')" :hint="untagged ? tp('artifact.untagged.hint', { digest: movedFrom, name: ctx.pkgName.value }) : tp('artifact.security.moved.hint', { digest: movedFrom })" data-testid="sec-tag-moved">
    <template #action>
      <AppButton v-if="ctx.caps.value.maintain" :to="{ path: '/security', query: { repo: ctx.repoName.value, q: movedFrom, tags: 'all' } }" data-testid="sec-moved-finding">{{ t('artifact.security.moved.openFinding') }}</AppButton>
      <AppButton variant="secondary" :to="{ path: route.path, query: { tab } }" data-testid="sec-moved-current">{{ t('artifact.security.moved.showCurrent') }}</AppButton>
    </template>
  </StateBlock>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import AppButton from '../AppButton.vue'
import StateBlock from '../ui/StateBlock.vue'
import { useArtifactContext } from '../../composables/useArtifact'
import { t, tp } from '../../i18n'

/** The tab to show the current image in. */
defineProps<{ tab: string }>()

const ctx = useArtifactContext()
const route = useRoute()
const movedFrom = computed(() => ctx.movedFrom.value)
const untagged = computed(() => ctx.untaggedDigest.value !== null)
</script>
