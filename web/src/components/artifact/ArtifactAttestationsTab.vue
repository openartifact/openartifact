<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!-- Attestations tab of a docker image: all that is attached to it and its platforms, then the signed attachments of the shown tag's manifest. -->
<template>
  <div class="space-y-8">
    <ImageAttachments v-if="ctx.imageDigests.value.length > 0 && ctx.repository.value?.repo_type !== 'group'" />
    <ImageAttestationsPanel :repo="ctx.repoName.value" :image="image" :subject="subject" :can-admin="ctx.caps.value.maintain" />
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import ImageAttachments from './ImageAttachments.vue'
import ImageAttestationsPanel from '../ImageAttestationsPanel.vue'
import { useArtifactContext } from '../../composables/useArtifact'
import { imageInRepo, subjectDigest } from '../../lib/attestations'

const ctx = useArtifactContext()
const image = computed(() => imageInRepo(ctx.repoName.value, ctx.pkgName.value))
const subject = computed(() => subjectDigest(ctx.detail.value?.sha256))
</script>
