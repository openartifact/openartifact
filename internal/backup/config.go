// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"archive/tar"
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// Configuration tables carried row by row (database.ExportConfigRows).
const (
	tableVEXFeeds        = "vex_feeds"
	tableStorageTiers    = "storage_tiers"
	tableStoragePolicies = "storage_policies"
	tableBundleChecks    = "bundle_checks"
	tableSystemSettings  = "system_settings"
	tableDependencyTrack = "repository_dependency_track"
)

var (
	// repoConfigTables depend on repositories only. They are archived before
	// the rows that reference them (VEX statements reference feeds).
	repoConfigTables = []string{ //nolint:gochecknoglobals // immutable table list
		tableVEXFeeds, "curation_rules", "license_policies", "repository_attestation_trust",
		"repository_attestation_attach",
		// The global settings decide which repository overrides are safe.
		tableSystemSettings, tableDependencyTrack,
	}
	// linkedConfigTables reference storage backends or release bundles, so they
	// are archived after them. Tiers come before the policies naming them.
	linkedConfigTables = []string{tableStorageTiers, tableStoragePolicies, tableBundleChecks} //nolint:gochecknoglobals // immutable
)

func (e *exporter) exportConfig(ctx context.Context, tw *tar.Writer, manifest *BackupManifest, tables []string) error {
	for _, table := range tables {
		rows := []json.RawMessage{}

		if err := e.db.ExportConfigRows(ctx, table, func(row []byte) error {
			rows = append(rows, row)
			return nil
		}); err != nil {
			return fmt.Errorf("failed to export %s: %w", table, err)
		}

		if err := e.writeTable(tw, manifest, table, rows, len(rows)); err != nil {
			return err
		}
	}

	return nil
}

// configRefs names the columns of a configuration row that hold ids the restore
// replaced, with the map from archived to restored id.
func (st *restoreState) configRefs(table string) map[string]map[string]string {
	switch table {
	case tableStorageTiers:
		return map[string]map[string]string{"backend_id": st.backendIDMap}
	case tableStoragePolicies:
		return map[string]map[string]string{"target_tier_id": st.tierIDMap, "from_tier_id": st.tierIDMap}
	case tableBundleChecks:
		return map[string]map[string]string{"bundle_id": st.bundleIDMap}
	}

	return map[string]map[string]string{"repository_id": st.repoIDMap}
}

// remapRow rewrites the referencing columns of row. It returns the column whose
// target was not restored, if any.
func remapRow(row map[string]json.RawMessage, refs map[string]map[string]string) string {
	for column, ids := range refs {
		var old *string
		if raw, ok := row[column]; !ok || json.Unmarshal(raw, &old) != nil || old == nil {
			continue
		}

		id, ok := ids[*old]
		if !ok {
			return column
		}

		row[column], _ = json.Marshal(id) //nolint:errchkjson // a string always marshals
	}

	return ""
}

func (e *Engine) restoreConfig(table string) restoreFunc {
	return func(ctx context.Context, r io.Reader, st *restoreState) error {
		for row, decodeErr := range decodeEach[map[string]json.RawMessage](r) {
			if decodeErr != nil {
				return fmt.Errorf("failed to decode %s: %w", table, decodeErr)
			}

			if row == nil {
				continue
			}

			if table == tableDependencyTrack {
				e.guardDependencyTrackOverride(ctx, row)
			}

			e.restoreConfigRow(ctx, st, table, row)
		}

		return nil
	}
}

func (e *Engine) restoreConfigRow(ctx context.Context, st *restoreState, table string, row map[string]json.RawMessage) {
	var oldID string
	_ = json.Unmarshal(row["id"], &oldID)

	if column := remapRow(row, st.configRefs(table)); column != "" {
		e.restoreWarn("skipping configuration row: what it refers to was not restored", "table", table, "column", column)
		return
	}

	raw, err := json.Marshal(row)
	if err != nil {
		e.restoreWarn("failed to encode configuration row", "table", table, "error", err)
		return
	}

	id, err := e.db.RestoreConfigRow(ctx, table, raw)
	if err != nil {
		e.restoreWarn("failed to restore configuration row", "table", table, "error", err)
		return
	}

	switch table {
	case tableStorageTiers:
		st.tierIDMap[oldID] = id
	case tableVEXFeeds:
		st.feedIDMap[oldID] = id
	}
}
