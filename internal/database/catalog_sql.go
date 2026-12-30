// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"fmt"
	"strings"
)

// The "flagged" rule of the catalog: an artifact is flagged when its latest scan
// of any type found a critical or high vulnerability or a secret, or when any of
// its scans is quarantined, as that blocks the download. The aggregates of queries/catalog_security.sql apply the same
// rule; this is its predicate form, for the filters (flagged=true).
//
// Only the findings of the latest job of each type count (scan_jobs is unique per scanner, so
// a configuration change adds a job); the NOT EXISTS keeps the newest.
//
// An image has two places for its scans, the id of its tag and its manifest
// digest, so a docker tag has a predicate of its own (FlaggedTagPredicate).
const (
	flaggedScanFrom = `scan_jobs fj
		LEFT JOIN vuln_results fv ON fj.scan_type = 'vuln' AND fv.scan_job_id = fj.id
		LEFT JOIN secret_results fs ON fj.scan_type = 'secret' AND fs.scan_job_id = fj.id
		LEFT JOIN license_results fl ON fj.scan_type = 'license' AND fl.scan_job_id = fj.id`

	flaggedScanWhere = `fj.artifact_ref_id = fr.id
		AND (fv.quarantined OR fs.quarantined OR fl.quarantined
			OR ((fv.critical_count + fv.high_count > 0 OR fs.finding_count > 0)
				AND NOT EXISTS (SELECT 1 FROM scan_jobs fn WHERE fn.artifact_ref_id = fj.artifact_ref_id
					AND fn.scan_type = fj.scan_type AND fn.created_at > fj.created_at)))`
)

// FlaggedArtifactPredicate is the SQL predicate "the package row idExpr of the
// repository repoExpr is flagged", for every row but a docker tag
// (FlaggedTagPredicate). Both are SQL expressions of the caller's query
// (idExpr is the row's uuid; artifact_refs.artifact_path holds it as text). It
// probes artifact_refs by its (repository_id, artifact_path) unique index once
// per row it is evaluated for, so apply it after the cheaper predicates.
func FlaggedArtifactPredicate(repoExpr, idExpr string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM artifact_refs fr, %s WHERE fr.repository_id = %s AND fr.artifact_path = %s::text AND %s)`,
		flaggedScanFrom, repoExpr, idExpr, flaggedScanWhere)
}

// FlaggedTagPredicate is FlaggedArtifactPredicate of the docker_tags row with the
// alias tag. Its scans are those recorded under its id and under its manifest
// digest, read as ArtifactSecurityByPath does: a quarantine of any job of
// either holds, and the findings are those of the newest job of each type over
// both that has a result. A newer job still without one (pending, running or
// failed) hides nothing, as the counts the list shows keep the older result.
func FlaggedTagPredicate(tag string) string {
	return fmt.Sprintf(`EXISTS (SELECT 1 FROM artifact_refs fr, %[2]s
		WHERE fr.repository_id = %[1]s.repository_id AND fr.artifact_path IN (%[1]s.id::text, %[1]s.manifest_digest)
		AND fj.artifact_ref_id = fr.id
		AND (fv.quarantined OR fs.quarantined OR fl.quarantined
			OR ((fv.critical_count + fv.high_count > 0 OR fs.finding_count > 0)
				AND NOT EXISTS (SELECT 1 FROM artifact_refs nr JOIN scan_jobs nj ON nj.artifact_ref_id = nr.id
					LEFT JOIN vuln_results nv ON nj.scan_type = 'vuln' AND nv.scan_job_id = nj.id
					LEFT JOIN secret_results ns ON nj.scan_type = 'secret' AND ns.scan_job_id = nj.id
					WHERE nr.repository_id = %[1]s.repository_id AND nr.artifact_path IN (%[1]s.id::text, %[1]s.manifest_digest)
					AND nj.scan_type = fj.scan_type AND nj.created_at > fj.created_at
					AND (nv.scan_job_id IS NOT NULL OR ns.scan_job_id IS NOT NULL)))))`, tag, flaggedScanFrom)
}

// flaggedArtifactIDs is the SQL of the artifact paths (package row ids as text)
// of the flagged artifacts of the repository bound to the placeholder repoParam.
// Where one repository is read this beats FlaggedArtifactPredicate: the scan
// tables are walked once instead of probed per package row. Docker tags come from
// FlaggedTagPredicate alone.
func flaggedArtifactIDs(repoParam string) string {
	return fmt.Sprintf(`SELECT fr.artifact_path FROM artifact_refs fr, %[1]s WHERE fr.repository_id = %[2]s AND %[3]s
			AND fr.artifact_path NOT IN (SELECT dt.id::text FROM docker_tags dt WHERE dt.repository_id = %[2]s AND dt.deleted_at IS NULL)
		UNION ALL
		SELECT dt.id::text FROM docker_tags dt WHERE dt.repository_id = %[2]s AND dt.deleted_at IS NULL AND %[4]s`,
		flaggedScanFrom, repoParam, flaggedScanWhere, FlaggedTagPredicate("dt"))
}

// rollupSizesQuery is the second stage of the rollup: every row (file) of the
// packages named in $2, with its version and its size by the rules of the
// listing. Row version and size let the caller pick the latest version's files.
// $1 is the repository.
func rollupSizesQuery(repoFormat string) string {
	rows := unionOf(branchesForFormat(repoFormat), func(b catalogBranch) string {
		return b.wide(b.repo + " = $1 AND " + b.name + " = ANY($2::text[])")
	})

	return fmt.Sprintf(`SELECT u.format, u.name, u.version, u.id::text,
		COALESCE(u.pref_size, bi.size_bytes, bs.size_bytes, u.fb_size, 0)::bigint AS size
	FROM (
		%s
	) u
	LEFT JOIN LATERAL (SELECT size_bytes FROM blobs WHERE id = u.blob_id) AS bi ON true
	LEFT JOIN LATERAL (SELECT size_bytes FROM blobs WHERE sha256 = u.blob_key) AS bs ON true`, rows)
}

// lastPublishedQuery is the time of the newest row of every repository in $1.
// Each branch is probed by its (repository_id, created_at DESC, id) index, and
// only for the repositories it applies to.
func lastPublishedQuery() string {
	parts := make([]string, 0, len(catalogBranches()))

	for _, b := range catalogBranches() {
		scope := ""
		if c := b.repoScope(); c != "" {
			scope = " WHERE " + c
		}

		parts = append(parts, fmt.Sprintf(
			`SELECT (SELECT t.created_at FROM %s WHERE %s AND %s = cr.id ORDER BY t.created_at DESC LIMIT 1) AS c%s`,
			b.from, b.live, b.repo, scope))
	}

	return `SELECT cr.id::text, (SELECT max(c) FROM (` + strings.Join(parts, "\n\t\tUNION ALL\n\t\t") + `) m)
	FROM repositories cr WHERE cr.id = ANY($1::uuid[])`
}

// packageCountQuery is the number of distinct package names of every repository
// in $1: one scalar subquery per branch and repository, so a repository costs
// what its own packages cost (the hosted branch counts packages rows, not the
// files of the repository) and a repository without rows costs an index probe.
func packageCountQuery() string {
	parts := make([]string, 0, len(catalogBranches()))

	for _, b := range catalogBranches() {
		count := b.packageCount
		if count == "" {
			count = fmt.Sprintf("(SELECT count(DISTINCT %s) FROM %s WHERE %s AND %s = cr.id)", b.name, b.from, b.live, b.repo)
		}

		if scope := b.repoScope(); scope != "" {
			count = fmt.Sprintf("(CASE WHEN %s THEN %s ELSE 0 END)", scope, count)
		}

		parts = append(parts, count)
	}

	return `SELECT cr.id::text, (` + strings.Join(parts, "\n\t\t+ ") + `)::bigint
	FROM repositories cr WHERE cr.id = ANY($1::uuid[])`
}

// proxyCacheSizeQuery is the size of the cached files of every repository in $1
// that has any. A blob cached under several keys (a docker manifest under its
// tag and its digest) is stored once, so it counts once.
func proxyCacheSizeQuery() string {
	b := proxyBranch()

	return fmt.Sprintf(`SELECT c.repository_id::text, SUM(c.size_bytes)::bigint
	FROM (SELECT %[1]s AS repository_id, MAX(%[2]s) AS size_bytes
		FROM %[3]s WHERE %[4]s AND %[1]s = ANY($1::uuid[])
		GROUP BY %[1]s, %[5]s) c
	GROUP BY c.repository_id`, b.repo, b.fbSize, b.from, b.live, b.blobKey)
}

// recentPackagesQuery is the newest package versions of the repositories in $1:
// each branch contributes its newest $2 rows per repository it applies to (its
// (repository_id, created_at DESC, id) index serves that), and the union is cut
// to the newest $3 distinct (repository, name, version). Proxy cache entries
// are fetched files, not publications, so they are left out.
func recentPackagesQuery() string {
	var hosted []catalogBranch

	for _, b := range catalogBranches() {
		if b.scope != scopeProxy {
			hosted = append(hosted, b)
		}
	}

	rows := unionOf(hosted, func(b catalogBranch) string {
		return fmt.Sprintf(`SELECT cr.id AS repository_id, cr.name AS repository, x.format, x.name, x.version, x.created_at
			FROM repositories cr
			CROSS JOIN LATERAL (
				SELECT %s AS format, %s::text AS name, %s::text AS version, t.created_at AS created_at
				FROM %s WHERE %s AND %s = cr.id
				ORDER BY t.created_at DESC, t.id LIMIT $2
			) x
			WHERE cr.id = ANY($1::uuid[]) AND %s`,
			b.formatExpr(), b.name, b.version, b.from, b.live, b.repo, b.repoScope())
	})

	return `SELECT repository, format, name, version, max(created_at) AS created_at
	FROM (
		` + rows + `
	) u
	GROUP BY repository_id, repository, format, name, version
	ORDER BY max(created_at) DESC, repository, name, version
	LIMIT $3`
}
