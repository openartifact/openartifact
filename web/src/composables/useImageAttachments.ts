// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

import { ref, shallowRef, watch } from 'vue'
import { getImage } from '../api/images'
import { listSboms } from '../api/sbom'
import { listVexStatements } from '../api/vex'
import { attachedRows, type AttachedRow } from '../lib/imageAttachments'

interface Source {
  repo: () => string
  /** `sha256:<hex>` of the manifest or index the tag points at; null when unknown. */
  digest: () => string | null
  /** The ids of the tag's files: reports and decisions made on the page are kept under them. */
  fileIds: () => string[]
  /** SBOM reports and VEX decisions are served to administrators only. */
  admin: () => boolean
}

/** What is attached to an image and its platforms, with the SBOM reports and VEX decisions the server keeps for them. */
export function useImageAttachments(source: Source) {
  const rows = shallowRef<AttachedRow[]>([])
  const loading = ref(false)
  const error = ref('')

  let generation = 0
  async function load(): Promise<void> {
    const mine = ++generation
    const repo = source.repo()
    const digest = source.digest()
    rows.value = []
    error.value = ''
    loading.value = digest !== null
    if (!digest) return
    try {
      const image = await getImage(repo, digest)
      const ids = [...source.fileIds(), digest, ...image.platforms.map((p) => p.digest)]
      const [reports, decisions] = source.admin()
        ? await Promise.all([listSboms(repo, ids), Promise.all(ids.map((id) => listVexStatements(repo, id)))])
        : [[], []]
      if (mine === generation) rows.value = attachedRows(image, reports, decisions.flat())
    } catch (err) {
      if (mine === generation) error.value = err instanceof Error ? err.message : String(err)
    } finally {
      if (mine === generation) loading.value = false
    }
  }

  watch(() => [source.repo(), source.digest(), source.admin(), ...source.fileIds()].join('\n'), load, { immediate: true })

  return { rows, loading, error, load }
}
