<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

<!--
  Actions on the shown version: download, permalink, quarantine / release and delete.
  Quarantine and release run at once and are reversible from the toast; deleting asks
  first because it removes the version for clients.
-->
<template>
  <div v-if="entry" class="flex items-center gap-2">
    <AppButton v-if="primary" variant="secondary" :loading="downloading" @click="download">
      <ArrowDownTrayIcon class="h-4 w-4 text-muted" aria-hidden="true" />
      {{ t('artifact.action.download') }}
    </AppButton>

    <Menu as="div">
      <MenuButton
        ref="menuButton"
        v-tooltip="t('artifact.action.more')"
        class="inline-flex h-9 w-9 items-center justify-center rounded-lg border border-border text-muted hover:bg-surface-hover hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-primary max-md:h-11 max-md:w-11"
        :aria-label="t('artifact.action.more')"
        data-testid="artifact-menu"
      >
        <EllipsisHorizontalIcon class="h-5 w-5" aria-hidden="true" />
      </MenuButton>
      <!-- Teleported and fixed (useFloating): the page's scroll container must not clip the menu. -->
      <Teleport to="body">
        <PopupTransition>
          <MenuItems
            ref="menuItems"
            class="z-50 w-60 rounded-md border border-border bg-surface py-1 shadow-lg focus:outline-none"
            :style="menuStyle"
            data-testid="artifact-menu-items"
          >
            <MenuItem v-slot="{ active }">
              <button type="button" :class="[ITEM, active && 'bg-surface-hover']" @click="copyPermalink">
                <LinkIcon class="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />{{ t('artifact.action.permalink') }}
              </button>
            </MenuItem>
            <MenuItem v-if="transferable" v-slot="{ active }">
              <button type="button" :class="[ITEM, active && 'bg-surface-hover']" data-testid="action-copy" @click="transferMode = 'copy'">
                <DocumentDuplicateIcon class="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />{{ t('artifact.action.copyTo') }}
              </button>
            </MenuItem>
            <MenuItem v-if="transferable && ctx.caps.value.remove" v-slot="{ active }">
              <button type="button" :class="[ITEM, active && 'bg-surface-hover']" data-testid="action-move" @click="transferMode = 'move'">
                <ArrowRightCircleIcon class="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />{{ t('artifact.action.moveTo') }}
              </button>
            </MenuItem>
            <MenuItem v-if="canQuarantine" v-slot="{ active }">
              <button type="button" :class="[ITEM, active && 'bg-surface-hover']" data-testid="action-quarantine" @click="toggleQuarantine">
                <component :is="quarantined ? ArrowUturnLeftIcon : LockClosedIcon" class="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />
                {{ quarantined ? t('artifact.action.release') : t('artifact.action.quarantine') }}
              </button>
            </MenuItem>
            <MenuItem v-if="canDelete" v-slot="{ active }">
              <button type="button" :class="[ITEM, 'text-danger', active && 'bg-surface-hover']" data-testid="action-delete" @click="confirmOpen = true">
                <TrashIcon class="h-4 w-4 shrink-0" aria-hidden="true" />{{ t('artifact.action.delete') }}
              </button>
            </MenuItem>
          </MenuItems>
        </PopupTransition>
      </Teleport>
    </Menu>

    <ArtifactTransferDialog
      :open="transferMode !== null"
      :mode="transferMode ?? 'copy'"
      :repo="ctx.repoName.value"
      :format="ctx.format.value"
      :is-admin="session.isAdmin"
      :label="`${pkgName} ${entry.version}`"
      :items="transferItems"
      @close="transferMode = null"
      @done="transferDone"
    />

    <ConfirmDialog
      :open="confirmOpen"
      :title="tp('artifact.delete.title', { name: pkgName, version: entry.version })"
      :description="deleteDescription"
      :confirm-label="t('artifact.action.delete')"
      :busy-label="t('artifact.delete.busy')"
      :busy="deleting"
      @confirm="remove"
      @close="confirmOpen = false"
    />
  </div>
</template>

<script setup lang="ts">
import { effectiveRetention } from '../../lib/trash'
import { computed, ref } from 'vue'
import { useRouter } from 'vue-router'
import { Menu, MenuButton, MenuItem, MenuItems } from '@headlessui/vue'
import { ArrowDownTrayIcon, ArrowRightCircleIcon, ArrowUturnLeftIcon, DocumentDuplicateIcon, EllipsisHorizontalIcon, LinkIcon, LockClosedIcon, TrashIcon } from '@heroicons/vue/24/outline'
import AppButton from '../AppButton.vue'
import PopupTransition from '../ui/PopupTransition.vue'
import ConfirmDialog from '../ConfirmDialog.vue'
import ArtifactTransferDialog from './ArtifactTransferDialog.vue'
import type { CopyItem, TransferOperation } from '../../api/transfer'
import { useSessionStore } from '../../stores/session'
import { deleteVersionFiles, setVersionQuarantine, undoVersionQuarantine, type QuarantineChange } from '../../api/artifact'
import { downloadPackage } from '../../api/repositories'
import { useArtifactContext } from '../../composables/useArtifact'
import { useFloating, type ElementRef } from '../../composables/useFloating'
import { vTooltip } from '../../lib/tooltip'
import { publicOrigin } from '../../lib/basePath'
import { artifactPath } from '../../lib/artifactPath'
import { primaryFile } from '../../lib/artifactVersions'
import { supportsPackageDelete } from '../../lib/formats'
import { useToastStore, type ToastAction } from '../../stores/toast'
import { t, tp } from '../../i18n'
import { formatNumber } from '../../lib/intl'

const ITEM = 'flex w-full items-center gap-2 px-3 py-2 text-left text-sm text-foreground max-md:min-h-11'

const menuButton = ref<ElementRef>(null)
const menuItems = ref<ElementRef>(null)
const { style: menuStyle } = useFloating(menuButton, menuItems, { placement: 'bottom-end' })

const ctx = useArtifactContext()
const router = useRouter()
const toasts = useToastStore()

const entry = computed(() => ctx.entry.value)
const pkgName = computed(() => ctx.pkgName.value)
const primary = computed(() => (entry.value ? primaryFile(entry.value) : undefined))
const quarantined = computed(() => ctx.summary.value?.quarantined === true)
// Opened from a finding of an image the tag no longer points to: quarantining would hit the other image.
const canQuarantine = computed(() => ctx.caps.value.admin && !ctx.movedFrom.value)
const canDelete = computed(
  () => ctx.caps.value.remove && ctx.repository.value?.repo_type === 'hosted' && supportsPackageDelete(ctx.format.value),
)
const fileIds = computed(() => entry.value?.files.map((f) => f.id) ?? [])
const quarantineIds = computed(() => [...fileIds.value, ...ctx.imageDigests.value])

// Releasing clears the flags of this version's own scans. The registry also refuses an image for other holds, such as
// a scan of another tag of the same manifest, so the page never promises that downloads work again.
const releasedHint = computed(() => (ctx.format.value === 'docker' ? 'artifact.quarantine.releasedHintImage' : 'artifact.quarantine.releasedHint'))

const downloading = ref(false)
async function download(): Promise<void> {
  const file = primary.value
  if (!file) return
  downloading.value = true
  try {
    await downloadPackage(ctx.repoName.value, file)
  } catch (err) {
    toasts.error(t('artifact.action.downloadFailed'), err instanceof Error ? err.message : undefined)
  } finally {
    downloading.value = false
  }
}

async function copyPermalink(): Promise<void> {
  if (!entry.value) return
  const url = publicOrigin() + artifactPath(ctx.repoName.value, pkgName.value, entry.value.version)
  try {
    await navigator.clipboard.writeText(url)
    toasts.success(t('artifact.action.permalinkCopied'))
  } catch {
    toasts.error(t('artifact.action.permalinkFailed'))
  }
}

const changedTitle = (flag: boolean, version: string): string => tp(flag ? 'artifact.quarantine.done' : 'artifact.quarantine.released', { version })

// What both the action and its Undo report first; true when there were failed writes. `undo` takes back the writes
// that did land, so a partial failure still offers the way back. `kept` (Undo only) counts the results left alone
// because they changed since: the error toast says so too, as no kept warning follows it.
function reportFailed(out: { applied: number; failed: number; kept?: number; error?: unknown }, undo?: ToastAction): boolean {
  if (out.failed === 0) return false
  const counts = { applied: formatNumber(out.applied), failed: formatNumber(out.failed) }
  toasts.push({
    level: 'error',
    title: out.kept
      ? tp('artifact.quarantine.partialKept', { ...counts, kept: formatNumber(out.kept) })
      : tp('artifact.quarantine.partial', counts),
    description: out.error instanceof Error ? out.error.message : undefined,
    action: undo,
  })
  return true
}

// Both directions apply at once; the toast carries the way back.
async function toggleQuarantine(): Promise<void> {
  const current = entry.value
  if (!current) return
  const flag = !quarantined.value
  const { version } = current
  const repo = ctx.repoName.value
  try {
    const out = await setVersionQuarantine(repo, quarantineIds.value, flag)
    if (out.applied + out.failed === 0) {
      toasts.warning(t(flag ? 'artifact.quarantine.nothingScanned' : 'artifact.quarantine.nothingQuarantined'))
      return
    }
    // Some writes may have landed even when others failed: show the real state either way.
    await ctx.reloadSecurity()
    const undo: ToastAction | undefined =
      out.changes.length > 0 ? { label: t('artifact.undo'), run: () => void undoQuarantine(repo, out.changes, !flag, version) } : undefined
    if (reportFailed(out, undo)) return
    toasts.push({
      level: 'success',
      title: changedTitle(flag, version),
      description: t(flag ? 'artifact.quarantine.doneHint' : releasedHint.value),
      action: undo,
      timeoutMs: 10000,
    })
  } catch (err) {
    toasts.error(t('artifact.quarantine.failed'), err instanceof Error ? err.message : undefined)
  }
}

// The Undo toast outlives the page: it takes back the changes captured by the action, whatever the page shows by now.
async function undoQuarantine(repo: string, changes: QuarantineChange[], flag: boolean, version: string): Promise<void> {
  const out = await undoVersionQuarantine(repo, changes, flag)
  await ctx.reloadSecurity()
  if (reportFailed(out)) return
  if (out.kept > 0) {
    toasts.warning(
      t('artifact.quarantine.undoKept'),
      tp('artifact.quarantine.undoKeptHint', { applied: formatNumber(out.applied), kept: formatNumber(out.kept) }),
    )
    return
  }
  toasts.success(changedTitle(flag, version))
}

// Copy and move work on hosted repositories; a docker image is named by its manifest digest and tag.
const session = useSessionStore()
const transferMode = ref<TransferOperation | null>(null)
const transferable = computed(() => {
  if (ctx.repository.value?.repo_type !== 'hosted') return false
  return ctx.format.value !== 'docker' || !!ctx.detail.value?.sha256
})
const transferItems = computed<CopyItem[]>(() => {
  const version = entry.value?.version ?? ''
  if (ctx.format.value === 'docker') return [{ sha256: ctx.detail.value?.sha256 ?? '', path: version }]
  return [{ package: pkgName.value, version }]
})

function transferDone(target: string): void {
  const move = transferMode.value === 'move'
  transferMode.value = null
  const vars = { name: `${pkgName.value} ${entry.value?.version ?? ''}`, repo: target }
  toasts.push({
    level: 'success',
    title: tp(move ? 'artifact.transfer.moved' : 'artifact.transfer.copied', vars),
    action: { label: tp('artifact.transfer.open', { repo: target }), run: () => void router.push(`/repos/${encodeURIComponent(target)}`) },
    timeoutMs: 8000,
  })
  if (move) void ctx.reload()
}

const confirmOpen = ref(false)
const deleting = ref(false)

const deleteDescription = computed(() => {
  const days = effectiveRetention(ctx.repository.value)
  if (days === 0) return t('artifact.delete.permanent')
  if (days !== null) return tp('artifact.delete.trashDays', { repo: ctx.repoName.value, days: days })
  return tp('artifact.delete.trash', { repo: ctx.repoName.value })
})

async function remove(): Promise<void> {
  const current = entry.value
  if (!current) return
  deleting.value = true
  const out = await deleteVersionFiles(ctx.repoName.value, fileIds.value)
  if (out.failed > 0) {
    toasts.error(t('artifact.delete.failed'), out.error instanceof Error ? out.error.message : undefined)
    // Some files may be gone: show what is left of the version, so that a retry deletes only that.
    await ctx.reload()
    deleting.value = false
    return
  }
  deleting.value = false
  confirmOpen.value = false
  const repo = ctx.repoName.value
  const keeps = effectiveRetention(ctx.repository.value) !== 0
  toasts.push({
    level: 'success',
    title: tp('artifact.delete.done', { name: pkgName.value, version: current.version }),
    action: keeps ? { label: t('artifact.delete.openTrash'), run: () => void router.push({ path: `/repos/${encodeURIComponent(repo)}`, query: { tab: 'trash' } }) } : undefined,
    timeoutMs: 8000,
  })
  const remaining = ctx.versions.value.filter((v) => v.version !== current.version)
  if (remaining.length === 0) {
    await router.push({ path: `/repos/${encodeURIComponent(repo)}`, query: { tab: 'packages' } })
    return
  }
  await router.push(artifactPath(repo, pkgName.value))
  await ctx.reload()
}
</script>
