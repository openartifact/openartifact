---
description: "Disaster-recovery row journal: the table registry, sidecar blobs and openartifact rebuild"
globs:
  - internal/recovery/**
  - migrations/**
alwaysApply: false
---
<!--
SPDX-FileCopyrightText: The OpenArtifact Authors

SPDX-License-Identifier: AGPL-3.0-or-later
-->

# Recovery journal

Docs: `docs/operations/rebuild-from-storage.md`.

- **A new format needs no journal entry.** `recovery.NewRegistry()` builds the registry from the head tables (generic package tables, docker, repositories, blobs, ...), the `SideTables` (`Name`, `Exclude`, `Refs`) of every registered `storage.Storage` descriptor, and the docker tables; the journal triggers of the generic tables are in the baseline. Register the formats (`formats.Register()`) **before** `NewJournal`/`NewRebuilder`, or their side tables are missing from the registry. A side table is parents-first, its id column is `id` (the trigger keys on it), and `Exclude` lists bulk or derivable columns (`control_fields`, `file_list`, `rpm_extra`).
- **A new non-package table** with a foreign key to `blobs` or `repositories` goes into `Tables` in `internal/recovery/tables.go` (parents before children, `Exclude` for generated columns, secrets and volatile counters, `BlobRefs` for every `blobs.id` column) and gets the `recovery_journal` trigger (`recovery_trg_*`) in a new migration (`002` and up). If it is deliberately not journaled, add it to `NotJournaled` with the reason. `TestRegistryCoversSchema` (integration) fails otherwise.
- **Triggers mark through `recovery_mark`** (migrations 012 and 079), which skips a row whose queue entry was already written by the current transaction (`xmin = pg_current_xact_id()::xid`), found through the primary key: the drain reads the row as committed, so later marks in the same transaction add nothing. Keep new triggers calling it instead of upserting `recovery_dirty` themselves; a mark in a later transaction must still bump `seq`.
- **The drain is I/O bound** (fsyncs per sidecar): chunks of a batch run concurrently (`chunkWorkers`) and `Concurrency` bounds the blobs in flight across all of them (`Journal.io`). Do not serialise chunks again; throughput scales with Concurrency on the filesystem store.
- **Idle passes stay cheap**: the reconcile loads every table's state in one query (`reconcileStates`) and `SetEnabled` only reads when the switch is unchanged. `TestIdleWorkerPassStatementBound` caps the statements of an idle pass.
- **Never put a secret in a sidecar.** Sidecars are plain JSON in the blob store. Encrypted or hashed secret columns go into `Exclude`.
- **Table and column names in dynamic SQL come from the registry only**, never from sidecar content. The rebuild intersects the keys of a sidecar row with the live columns of the registry table.
- **A column added to a journaled table** is picked up automatically (the sidecar is `to_jsonb` of the row). A column dropped or renamed later must keep old sidecars loadable: the rebuild ignores unknown keys, and a rename needs the new column to tolerate its default.
- **Sidecars have no `blobs` row**, so the journal deletes them directly with the blob store; that is the one exception to "delete blobs only via `storage.SafeDeleteBlob`".
- **Sidecar format changes** bump `SidecarMagic` (now 2: a 0.15 sidecar holds generic package rows; magic 1 sidecars of 0.14 give `ErrSidecarLegacy` and are not rebuilt, and `Run` fails when only legacy sidecars exist). Readers skip (and report) versions they do not know, they never guess. `packages.attrs.packument_stale` is journaled (whole columns only can be excluded).
- **The rebuild is merge-only.** It never UPDATEs or DELETEs a row. Do not add a code path that does.
- **Metadata names on the blob store** (`oakind`, `oatable`) are lowercase letters only; S3 lower-cases and Azure restricts user metadata names.
- **Row images are taken under `SET LOCAL TIME ZONE 'UTC'`**; keep that so the row hash is stable across replicas.
