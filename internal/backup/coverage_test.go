// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package backup

import (
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/migrations"
)

// archivedTables are the tables whose rows a backup carries.
const archivedTables = `
	artifact_refs ai_results auth_groups auth_sso_providers auth_tokens auth_user_groups auth_users blobs
	bundle_checks bundle_promotions cleanup_policies conan_files curation_rules deb_files debian_architectures
	debian_components debian_distributions docker_blob_images docker_blobs docker_manifests docker_tags
	license_policies license_results maven_files package_files package_tags package_versions packages
	pacman_files permission_assignments permission_targets project_groups project_members project_quotas
	projects promotion_pipelines release_bundle_boms release_bundle_items release_bundles repositories
	repository_attestation_attach repository_attestation_trust repository_dependency_track
	repository_group_members rpm_files rpm_repos sbom_results secret_results storage_backends storage_policies
	storage_quotas storage_tiers system_settings vex_feeds vex_statements vuln_results webhooks`

// leftOutTables are the tables a backup does not carry: secrets, operational
// history, and state the server derives or fetches again. The operator-visible
// ones are listed in docs/operations/backup.md.
const leftOutTables = `
	apk_signing_keys artifact_properties audit_logs auth_saml_assertions auth_session_sso auth_sessions
	backup_jobs backup_leases blob_deletions blob_replication blob_replication_state declarative_objects
	dependency_track_pushes docker_downloads docker_manifest_refs docker_uploads download_tracking epss_scores
	exploit_feeds federation_deferred federation_instance federation_peer_tokens federation_peers
	federation_repos federation_units gpg_key_repositories gpg_keys group_metadata_state group_package_owners
	kev_entries maven_pulled_in maven_pulled_in_build nix_pending_nars nix_signing_keys oci_attestations
	oidc_trust_policies osv_advisories osv_advisory_aliases osv_affected osv_mirror_state package_deltas
	package_dependencies package_dependency_sources presigned_uploads proxy_cache_entries quay_notifications
	quay_repositories quay_robots quay_teams quota_pending recovery_dirty recovery_reconcile recovery_sidecars
	recovery_state release_bundle_dependency_track_pushes repo_stats repo_stats_dirty repository_metadata
	scan_jobs storage_tier_mover_state storage_tier_moves vex_feed_statements vex_suggestions webhook_deliveries worker_requests
	xbps_signing_keys`

var tableStatement = regexp.MustCompile(
	`(?mi)^\s*(CREATE|DROP) (?:UNLOGGED )?TABLE (?:IF (?:NOT )?EXISTS )?(?:public\.)?"?([a-z0-9_]+)`)

// Every table a migration creates is either archived or deliberately left out.
func TestEveryTableIsArchivedOrLeftOut(t *testing.T) {
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}

	slices.Sort(names)

	tables := map[string]bool{}

	for _, name := range names {
		body, err := fs.ReadFile(migrations.FS, name)
		if err != nil {
			t.Fatal(err)
		}

		for _, m := range tableStatement.FindAllStringSubmatch(string(body), -1) {
			if strings.EqualFold(m[1], "DROP") {
				delete(tables, m[2])
			} else {
				tables[m[2]] = true
			}
		}
	}

	classified := map[string]bool{}

	for table := range strings.FieldsSeq(archivedTables + " " + leftOutTables) {
		if classified[table] || !tables[table] {
			t.Errorf("%s is listed twice or is not a table", table)
		}

		classified[table] = true
	}

	for table := range tables {
		if !classified[table] {
			t.Errorf("table %s is neither archived nor listed as left out of backups", table)
		}
	}

	for table := range slices.Values(slices.Concat(repoConfigTables, linkedConfigTables)) {
		if !slices.Contains(strings.Fields(archivedTables), table) {
			t.Errorf("%s is exported but not listed as archived", table)
		}
	}
}
