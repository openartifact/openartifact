<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  "Defaults applied": the collapsed rows of the create drawer and the repository settings,
  each with a live summary. `mode="edit"` locks what cannot change after creation (type,
  format) and drops the quota (it has its own editor in the settings).
-->
<template>
  <div class="overflow-hidden rounded-lg border border-border bg-surface" data-testid="defaults-rows">
    <FormRow id="type" :label="t('rl.row.type')" :summary="typeSummary(form)">
      <p v-if="mode === 'edit'" class="text-sm text-muted">{{ t('wizard.immutable') }}</p>
      <div v-else class="grid gap-2 sm:grid-cols-3" role="radiogroup" :aria-label="t('rl.row.type')">
        <button
          v-for="ty in TYPES"
          :key="ty"
          type="button"
          role="radio"
          :aria-checked="form.type === ty"
          :disabled="!policyAllowsType(policy, ty)"
          class="min-h-11 rounded-lg border px-3 py-2 text-left transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary disabled:opacity-50"
          :class="form.type === ty ? 'border-primary bg-primary-soft' : 'border-border-strong bg-surface hover:bg-surface-hover'"
          @click="form.type = ty"
        >
          <span class="block text-sm font-medium text-foreground">{{ t(`repos.new.type.${ty}` as 'repos.new.type.hosted') }}</span>
          <span class="block text-xs text-muted">
            {{ policyAllowsType(policy, ty) ? t(`repos.new.type.${ty}Desc` as 'repos.new.type.hostedDesc') : t('repos.project.typeBlocked') }}
          </span>
        </button>
      </div>
    </FormRow>

    <FormRow id="vis" :label="t('rl.row.visibility')" :summary="visibilitySummary(form)">
      <label class="flex min-h-11 items-center gap-3 text-sm text-foreground">
        <input v-model="form.isPublic" type="checkbox" :disabled="!publicAllowed" class="h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        {{ t('repos.new.public') }}
      </label>
      <p class="text-xs text-muted">{{ publicAllowed ? t('wizard.publicHint') : t('repos.project.publicBlocked') }}</p>
    </FormRow>

    <FormRow id="project" :label="t('rl.row.project')" :summary="projectSummary(form)">
      <ProjectSelect v-if="mode === 'create' || isAdmin" id="rl-project" v-model="form.project" @select="emit('project', $event)" />
      <p v-else class="text-sm text-muted">{{ t('rl.project.moveHint') }}</p>
    </FormRow>

    <FormRow v-if="mode === 'create' && form.type === 'proxy'" v-model:open="upstreamOpen" id="upstream" :label="t('rl.row.upstream')" :summary="upstreamSummary(form, upstreamUrlRequired(form.format))">
      <FormField :label="t('repos.new.upstreamUrl')" id="rl-upstream-url" :hint="upstreamHint">
        <input id="rl-upstream-url" v-model="form.upstreamUrl" type="url" :placeholder="upstreamUrlPlaceholder(form.format)" :class="INPUT_CLASS" />
      </FormField>
      <div class="grid gap-3 sm:grid-cols-2">
        <FormField :label="t('repos.new.upstreamUsername')" id="rl-upstream-user">
          <input id="rl-upstream-user" v-model="form.upstreamUsername" type="text" autocomplete="off" :class="INPUT_CLASS" />
        </FormField>
        <FormField :label="t('repos.new.upstreamPassword')" id="rl-upstream-pass">
          <input id="rl-upstream-pass" v-model="form.upstreamPassword" type="password" autocomplete="new-password" :class="INPUT_CLASS" />
        </FormField>
      </div>
      <FormField v-if="form.format === 'deb'" :label="t('repos.new.upstreamKeyUrls')" id="rl-upstream-key-urls" :hint="t('repos.new.upstreamKeyUrlsHint')">
        <textarea id="rl-upstream-key-urls" v-model="form.upstreamKeyUrls" rows="3" spellcheck="false" :class="MONO_INPUT_CLASS" />
      </FormField>
      <UpstreamProxyFields
        v-if="isAdmin"
        v-model:mode="form.proxyMode"
        v-model:url="form.proxyUrl"
        v-model:username="form.proxyUsername"
        v-model:password="form.proxyPassword"
        :editable="isAdmin"
        id-prefix="rl"
      />
    </FormRow>

    <FormRow v-if="form.type === 'group'" id="members" :label="t('rl.row.members')" :summary="membersSummary(form)">
      <p v-if="membersState === 'loading'" class="text-sm text-muted" role="status" data-testid="members-loading">{{ t('rl.members.loading') }}</p>
      <div v-else-if="membersState === 'failed'" class="flex flex-wrap items-center gap-3" data-testid="members-unknown">
        <p role="alert" class="text-sm text-danger">{{ t('rl.members.unknown') }}</p>
        <AppButton variant="secondary" size="sm" data-testid="members-retry" @click="emit('retryMembers')">{{ t('rl.members.retry') }}</AppButton>
      </div>
      <RepoMembersEditor v-else v-model="form.members" :candidates="candidates" />
      <div v-if="catalogError" class="flex flex-wrap items-center gap-3" data-testid="catalog-failed">
        <p role="alert" class="text-sm text-danger">{{ t('ui.state.error.title') }}: {{ catalogError }}</p>
        <AppButton variant="secondary" size="sm" @click="emit('retryCatalog')">{{ t('ui.state.retry') }}</AppButton>
      </div>
      <FormField v-if="deployShown && membersState === 'ready'" :label="t('rl.deploy.label')" id="rl-deploy-target" :hint="t('rl.deploy.hint')">
        <select id="rl-deploy-target" v-model="form.deployTarget" :class="INPUT_CLASS">
          <option value="">{{ t('rl.deploy.none') }}</option>
          <option v-for="n in deployChoices" :key="n" :value="n">{{ n }}</option>
        </select>
      </FormField>
    </FormRow>

    <FormRow id="retention" :label="mode === 'create' ? t('rl.row.retentionQuota') : t('rl.row.retention')" :summary="retentionSummary(form, mode === 'create')">
      <FormField :label="t('repos.settings.trashRetention')" id="rl-retention" :hint="t('repos.settings.trashRetentionHint')" :error="retentionError(form.retentionDays)">
        <input
          id="rl-retention"
          v-model="form.retentionDays"
          type="number"
          min="0"
          step="1"
          :placeholder="t('repos.settings.trashRetentionPlaceholder')"
          :class="INPUT_CLASS"
        />
      </FormField>
      <FormField v-if="mode === 'create'" :label="t('quota.maxSize')" id="rl-quota" :hint="t('rl.quota.hint')">
        <div class="flex gap-2">
          <input id="rl-quota" v-model="form.quotaValue" type="number" min="0" step="any" :placeholder="t('quota.unlimited')" :class="INPUT_CLASS" />
          <select v-model="form.quotaUnit" :aria-label="t('rl.quota.unit')" :class="[INPUT_CLASS, 'w-24']">
            <option v-for="u in SIZE_UNITS" :key="u.label" :value="u.label">{{ u.label }}</option>
          </select>
        </div>
      </FormField>
      <CacheRetentionFields v-if="form.type === 'proxy'" v-model="form" :repo="mode === 'edit' ? form.name : ''" />
    </FormRow>

    <FormRow id="policies" :label="t('rl.row.policies')" :summary="policiesSummary(form)">
      <label v-if="signable" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.signPackages" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.signPackages') }}<span class="block text-xs text-muted">{{ t('repos.settings.signPackagesHint') }}</span></span>
      </label>
      <label v-if="quayExpirable" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.honourQuayExpiry" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.honourQuayExpiry') }}<span class="block text-xs text-muted">{{ t('repos.settings.honourQuayExpiryHint') }}</span></span>
      </label>
      <label v-if="fullUnpublishable(form.type, form.format)" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.allowFullUnpublish" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.allowFullUnpublish') }}<span class="block text-xs text-muted">{{ t('repos.settings.allowFullUnpublishHint') }}</span></span>
      </label>
      <label v-if="retainable(form.type, form.format)" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.retainCachedFiles" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.retainCachedFiles') }}<span class="block text-xs text-muted">{{ t('repos.settings.retainCachedFilesHint') }}</span></span>
      </label>
      <label v-if="metadataOnlyFindable(form.type, form.format)" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.skipMetadataOnlyFindings" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.skipMetadataOnlyFindings') }}<span class="block text-xs text-muted">{{ t('repos.settings.skipMetadataOnlyFindingsHint') }}</span></span>
      </label>
      <label v-if="auditForwardable(form.type, form.format)" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.npmAuditUpstream" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.npmAuditUpstream') }}<span class="block text-xs text-muted">{{ t('repos.settings.npmAuditUpstreamHint') }}</span></span>
      </label>
      <label class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.immutableReleases" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.immutableReleases') }}<span class="block text-xs text-muted">{{ t('repos.settings.immutableReleasesHint') }}</span></span>
      </label>
      <label v-if="form.type === 'group'" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.mergeProxyVersions" type="checkbox" :disabled="!isAdmin" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>
          {{ t('repos.settings.mergeProxyVersions') }}
          <span class="block text-xs text-muted">{{ t('repos.settings.mergeProxyVersionsHint') }}</span>
          <span v-if="!isAdmin" class="block text-xs text-muted">{{ t('repos.settings.mergeProxyVersionsAdminOnly') }}</span>
        </span>
      </label>
      <label v-if="form.type === 'group'" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.loginChallenge" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('repos.settings.loginChallenge') }}<span class="block text-xs text-muted">{{ t('repos.settings.loginChallengeHint') }}</span></span>
      </label>
      <label v-if="mode === 'create' && canFederate" class="flex min-h-11 items-start gap-3 text-sm text-foreground">
        <input v-model="form.federated" type="checkbox" class="mt-0.5 h-4 w-4 rounded accent-[rgb(var(--color-primary))]" />
        <span>{{ t('federation.create.label') }}<span class="block text-xs text-muted">{{ t('federation.create.hint') }}</span></span>
      </label>
      <FormField v-if="mode === 'edit'" :label="t('repos.settings.presign')" id="rl-presign" :hint="t('repos.settings.presign.hint')">
        <select id="rl-presign" v-model="form.presign" :class="INPUT_CLASS">
          <option value="inherit">{{ t('repos.settings.presign.inherit') }}</option>
          <option value="always">{{ t('repos.settings.presign.always') }}</option>
          <option value="never">{{ t('repos.settings.presign.never') }}</option>
        </select>
      </FormField>
    </FormRow>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import AppButton from '../AppButton.vue'
import CacheRetentionFields from './CacheRetentionFields.vue'
import FormField from '../FormField.vue'
import UpstreamProxyFields from './UpstreamProxyFields.vue'
import ProjectSelect from '../ProjectSelect.vue'
import FormRow from './FormRow.vue'
import RepoMembersEditor from './RepoMembersEditor.vue'
import type { Project } from '../../api/projects'
import { INPUT_CLASS, MONO_INPUT_CLASS } from '../../lib/formClasses'
import { SIZE_UNITS } from '../../lib/quota'
import { policyAllowsPublic, policyAllowsType, type RepoPolicy } from '../../lib/projectPolicy'
import {
  membersSummary,
  policiesSummary,
  projectSummary,
  retentionError,
  fullUnpublishable,
  auditForwardable, metadataOnlyFindable,
  retainable,
  retentionSummary,
  typeSummary,
  upstreamSummary,
  visibilitySummary,
  type RepoForm,
} from '../../lib/repoForm'
import { federationAvailable, groupDeployAvailable, upstreamUrlPlaceholder, upstreamUrlRequired, type RepoType } from '../../lib/repoTypes'
import { t } from '../../i18n'

const TYPES: RepoType[] = ['hosted', 'proxy', 'group']

const props = withDefaults(defineProps<{
  mode: 'create' | 'edit'
  isAdmin: boolean
  /** Project policy that narrows the choices of a non-admin; null when none applies. */
  policy: RepoPolicy | null
  /** Names a group may take as members (same format, not a group). */
  candidates: string[]
  /** Names among the candidates that are hosted repositories: what a group can publish to. */
  hosted: string[]
  /** Edit mode of a group: whether the complete member list is known. Members are not editable until it is. */
  membersState?: 'ready' | 'loading' | 'failed'
  /** Whether `hosted` comes from a loaded repository catalog; false while it loads or after it failed. */
  catalogReady?: boolean
  /** Why the catalog the candidates come from could not be loaded; '' when it could. */
  catalogError?: string
}>(), { membersState: 'ready', catalogReady: true, catalogError: '' })
const form = defineModel<RepoForm>({ required: true })
const emit = defineEmits<{ project: [project: Project | null]; retryMembers: []; retryCatalog: [] }>()

const upstreamOpen = ref(false)
// A proxy whose format has no default upstream cannot be created without one: put the field in front of the user.
watch(
  () => [form.value.type, form.value.format] as const,
  ([type, format]) => {
    if (type === 'proxy' && upstreamUrlRequired(format) && form.value.upstreamUrl.trim() === '') upstreamOpen.value = true
  },
)

const publicAllowed = computed(() => policyAllowsPublic(props.policy))
const signable = computed(() => form.value.type === 'hosted' && form.value.format === 'rpm')
const quayExpirable = computed(() => form.value.type === 'hosted' && form.value.format === 'docker')
const deployShown = computed(() => form.value.type === 'group' && groupDeployAvailable(form.value.format))
// The deploy target is one of the group's hosted members.
const deployChoices = computed(() => form.value.members.filter((n) => props.hosted.includes(n)))
// A target is only dropped once both the members and the catalog are known: before that, its absence
// from the choices says nothing.
watch(deployChoices, (names) => {
  if (props.membersState !== 'ready' || !props.catalogReady) return
  if (form.value.deployTarget !== '' && !names.includes(form.value.deployTarget)) form.value.deployTarget = ''
})
const canFederate = computed(() => federationAvailable(form.value.type, form.value.format))
const upstreamHint = computed(() => {
  if (form.value.format === 'pacman') return t('rl.upstream.pacman')
  return upstreamUrlRequired(form.value.format) ? t('rl.upstream.required') : t('rl.upstream.optional')
})
</script>
