// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/pglock"
)

// VulnStore owns vulnerability scan results, the vulnerability overview and the security findings views.
type VulnStore struct{ *core }

// ErrInvalidVulnScanFilter is returned by ListVulnScanOverview for a severity,
// status, scanner, sort or priority it does not know, and for a page size below 1.
var ErrInvalidVulnScanFilter = errors.New("invalid vulnerability scan filter")

// ErrVulnScanConflict is returned when a scan result changed after an attempt
// read it, or another scan is already running for the same scanner.
var ErrVulnScanConflict = errors.New("vulnerability scan attempt conflict")

// vulnOverviewFrom joins a scan result to its job, artifact and repository.
const vulnOverviewFrom = `FROM vuln_results vr
	JOIN scan_jobs sj ON sj.id = vr.scan_job_id
	JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
	JOIN repositories r ON r.id = ref.repository_id
	WHERE sj.scan_type = 'vuln'`

// vulnOverviewSortAt is the keyset time of a scan: completion, else creation.
const vulnOverviewSortAt = `COALESCE(sj.completed_at, sj.created_at)`

// vulnOverviewKeys are the descending sort keys; the id breaks the remaining
// ties ascending.
const vulnOverviewKeys = `vr.critical_count, vr.high_count, vr.medium_count, vr.low_count, ` + vulnOverviewSortAt

// vulnRankSQL is the priority rank (6..0, see exploit.Priority.Rank) of a scan
// result row; threshold is the placeholder of the EPSS threshold (a float8).
func vulnRankSQL(threshold string) string {
	return `(CASE WHEN vr.kev_count > 0 THEN 6 WHEN vr.max_epss >= ` + threshold + `::float8 THEN 5
		WHEN vr.critical_count > 0 THEN 4 WHEN vr.high_count > 0 THEN 3
		WHEN vr.medium_count > 0 THEN 2 WHEN vr.low_count > 0 THEN 1 ELSE 0 END)`
}

// vulnThresholdArg is the placeholder of the EPSS threshold: the first argument
// of every query that ranks (see vulnNeedsRank).
const vulnThresholdArg = "$1"

// vulnNeedsRank reports whether the query ranks scans by priority.
func vulnNeedsRank(params models.VulnScanListParams) bool {
	return params.Sort == models.VulnSortPriority || params.Priority != ""
}

// vulnOverviewOrder is the ORDER BY of the severity sort.
const vulnOverviewOrder = `vr.critical_count DESC, vr.high_count DESC, vr.medium_count DESC, vr.low_count DESC, ` +
	vulnOverviewSortAt + ` DESC, vr.id`

// vulnSeverityPredicate returns the predicate "at least one finding of this
// severity or worse", or "" for an unknown severity.
func vulnSeverityPredicate(severity string) string {
	switch severity {
	case "critical":
		return "vr.critical_count > 0"
	case "high":
		return "vr.critical_count + vr.high_count > 0"
	case "medium":
		return "vr.critical_count + vr.high_count + vr.medium_count > 0"
	case "low":
		return "vr.critical_count + vr.high_count + vr.medium_count + vr.low_count > 0"
	}

	return ""
}

// vulnOverviewWhere builds the filter predicates appended to vulnOverviewFrom.
// Values are always bound arguments; the text is built from constant clauses.
func vulnOverviewWhere(params models.VulnScanListParams, args []any) (string, []any, error) {
	where := ""

	if params.Repo != "" {
		args = append(args, params.Repo)
		where += fmt.Sprintf(" AND r.name = $%d", len(args))
	}

	if params.Severity != "" {
		pred := vulnSeverityPredicate(params.Severity)
		if pred == "" {
			return "", nil, fmt.Errorf("%w: severity %q", ErrInvalidVulnScanFilter, params.Severity)
		}

		where += " AND " + pred
	}

	switch params.Status {
	case "":
	case "completed", "partial", "failed":
		args = append(args, params.Status)
		where += fmt.Sprintf(" AND sj.status = $%d", len(args))
	case "scanning":
		where += " AND sj.status IN ('pending', 'running')"
	default:
		return "", nil, fmt.Errorf("%w: status %q", ErrInvalidVulnScanFilter, params.Status)
	}

	switch params.Scanner {
	case "":
	case "osv", "trivy", "grype":
		// sj.scanner holds one name or several joined by ",".
		args = append(args, params.Scanner)
		where += fmt.Sprintf(" AND $%d = ANY(string_to_array(sj.scanner, ','))", len(args))
	default:
		return "", nil, fmt.Errorf("%w: scanner %q", ErrInvalidVulnScanFilter, params.Scanner)
	}

	if params.Quarantined != nil {
		args = append(args, *params.Quarantined)
		where += fmt.Sprintf(" AND vr.quarantined = $%d", len(args))
	}

	if params.MetadataOnly != nil {
		args = append(args, *params.MetadataOnly)
		where += fmt.Sprintf(" AND vr.metadata_only = $%d", len(args))
	}

	exploitWhere, args, err := vulnExploitWhere(params, args)
	if err != nil {
		return "", nil, err
	}

	return where + exploitWhere, args, nil
}

// vulnExploitWhere builds the predicates of the exploitation filters (kev,
// epss_min, priority). kev=true is "kev_count > 0", the predicate of the
// partial index on that column.
func vulnExploitWhere(params models.VulnScanListParams, args []any) (string, []any, error) {
	where := ""

	if params.KEV != nil {
		if *params.KEV {
			where += " AND vr.kev_count > 0"
		} else {
			where += " AND vr.kev_count = 0"
		}
	}

	if params.EPSSMin != nil {
		args = append(args, *params.EPSSMin)
		where += fmt.Sprintf(" AND vr.max_epss >= $%d", len(args))
	}

	if params.Priority != "" {
		p, ok := exploit.ParsePriority(params.Priority)
		if !ok || p == exploit.PriorityNone {
			return "", nil, fmt.Errorf("%w: priority %q", ErrInvalidVulnScanFilter, params.Priority)
		}

		where += fmt.Sprintf(" AND %s = %d", vulnRankSQL(vulnThresholdArg), p.Rank())
	}

	return where, args, nil
}

// vulnOverviewQuery builds the page query and its arguments: worst first
// (critical, high, medium, low counts descending, newest first, id ASC; with the
// priority sort the priority rank leads), Limit+1 rows so the caller learns
// whether more follow without a COUNT(*), and never the findings payload.
func vulnOverviewQuery(params models.VulnScanListParams) (string, []any, error) {
	if params.Limit < 1 {
		return "", nil, fmt.Errorf("%w: page limit %d", ErrInvalidVulnScanFilter, params.Limit)
	}

	switch params.Sort {
	case "", models.VulnSortSeverity, models.VulnSortPriority:
	default:
		return "", nil, fmt.Errorf("%w: sort %q", ErrInvalidVulnScanFilter, params.Sort)
	}

	args := []any{}
	if vulnNeedsRank(params) {
		args = append(args, params.EPSSThreshold)
	}

	where, args, err := vulnOverviewWhere(params, args)
	if err != nil {
		return "", nil, err
	}

	keys, order := vulnOverviewKeys, vulnOverviewOrder
	if params.Sort == models.VulnSortPriority {
		rank := vulnRankSQL(vulnThresholdArg)
		keys, order = rank+", "+keys, rank+" DESC, "+order
	}

	if c := params.After; c != nil {
		var cursorArgs []any

		if params.Sort == models.VulnSortPriority {
			cursorArgs = append(cursorArgs, c.Rank)
		}

		// Every sort key descends, so one row comparison expresses "after the
		// cursor"; the equality branch trims the rows tied with it.
		cursorArgs = append(cursorArgs, c.CriticalCount, c.HighCount, c.MediumCount, c.LowCount, c.SortAt)
		first := len(args) + 1
		args = append(args, cursorArgs...)
		args = append(args, c.ID)
		last := len(args)

		marks := make([]string, 0, len(cursorArgs))
		for i := first; i < last; i++ {
			marks = append(marks, fmt.Sprintf("$%d", i))
		}

		tuple := "(" + strings.Join(marks, ", ") + ")"
		if params.Sort == models.VulnSortPriority {
			tuple = strings.Replace(tuple, fmt.Sprintf("$%d", first), fmt.Sprintf("$%d::int", first), 1)
		}

		where += fmt.Sprintf(` AND ((%[1]s) < %[2]s OR ((%[1]s) = %[2]s AND vr.id > $%[3]d::uuid))`, keys, tuple, last)
	}

	args = append(args, params.Limit+1)
	query := fmt.Sprintf(
		`SELECT vr.id, ref.repository_id, r.name, r.format, ref.artifact_path, vr.package_name, vr.package_version, vr.ecosystem,
		COALESCE(sj.scanner, ''), sj.status, vr.vuln_count, vr.critical_count, vr.high_count, vr.medium_count, vr.low_count,
		vr.quarantined, sj.error_message, vr.failed_scanners, sj.completed_at, sj.created_at, sj.updated_at, %s,
		vr.kev_count, vr.max_epss, vr.metadata_only
		%s%s
		ORDER BY %s
		LIMIT $%d`,
		vulnOverviewSortAt,
		vulnOverviewFrom,
		where,
		order,
		len(args),
	)

	return query, args, nil
}

// ListVulnScanOverview returns one page of vulnerability scans across all
// repositories, worst first. See vulnOverviewQuery.
func (p *VulnStore) ListVulnScanOverview(ctx context.Context, params models.VulnScanListParams) (*models.VulnScanOverviewPage, error) {
	query, args, err := vulnOverviewQuery(params)
	if err != nil {
		return nil, err
	}

	rows, err := p.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list vuln scan overview: %w", err)
	}
	defer func() { _ = rows.Close() }()

	scans := make([]*models.VulnScanOverviewRow, 0, params.Limit+1)

	for rows.Next() {
		row, err := scanVulnOverviewRow(rows)
		if err != nil {
			return nil, fmt.Errorf("scan vuln scan overview row: %w", err)
		}

		scans = append(scans, row)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list vuln scan overview: %w", err)
	}

	page := &models.VulnScanOverviewPage{Scans: scans}

	if len(scans) > params.Limit {
		page.Scans = scans[:params.Limit]
		last := page.Scans[params.Limit-1]
		page.Next = &models.VulnScanCursor{
			Rank:          vulnRowRank(last, params.EPSSThreshold),
			CriticalCount: last.CriticalCount,
			HighCount:     last.HighCount,
			MediumCount:   last.MediumCount,
			LowCount:      last.LowCount,
			SortAt:        last.SortAt,
			ID:            last.ID,
		}
	}

	return page, nil
}

// vulnRowRank is the priority rank of a row, as vulnRankSQL computes it.
func vulnRowRank(row *models.VulnScanOverviewRow, threshold float64) int {
	severity := exploit.SeverityRankOfCounts(row.CriticalCount, row.HighCount, row.MediumCount, row.LowCount)

	return exploit.RowPriority(row.KEVCount, row.MaxEPSS, severity, threshold).Rank()
}

func scanVulnOverviewRow(row rowScanner) (*models.VulnScanOverviewRow, error) {
	out := &models.VulnScanOverviewRow{}
	res := &out.VulnScanResult

	var (
		scannedAt sql.NullTime
		errMsg    sql.NullString
		maxEPSS   sql.NullFloat64
		jobStatus string
	)

	if err := row.Scan(
		&res.ID,
		&res.RepositoryID,
		&out.RepositoryName,
		&out.RepositoryFormat,
		&res.ArtifactID,
		&res.PackageName,
		&res.PackageVersion,
		&res.Ecosystem,
		&res.Scanner,
		&jobStatus,
		&res.VulnCount,
		&res.CriticalCount,
		&res.HighCount,
		&res.MediumCount,
		&res.LowCount,
		&res.Quarantined,
		&errMsg,
		&res.FailedScanners,
		&scannedAt,
		&res.CreatedAt,
		&res.UpdatedAt,
		&out.SortAt,
		&res.KEVCount,
		&maxEPSS,
		&res.MetadataOnly,
	); err != nil {
		return nil, err //nolint:wrapcheck // the caller wraps it
	}

	res.ScanStatus = vulnScanStatusFromJob(jobStatus)
	res.ScanError = errMsg.String

	if maxEPSS.Valid {
		res.MaxEPSS = &maxEPSS.Float64
	}

	if scannedAt.Valid {
		res.ScannedAt = &scannedAt.Time
	}

	return out, nil
}

// VulnScanOverviewSummary counts the overview's scans in one pass, all of them
// or those of one repository.
func (p *VulnStore) VulnScanOverviewSummary(ctx context.Context, repoName string) (*models.VulnScanSummary, error) {
	where, args := "", []any{}

	if repoName != "" {
		where, args = " AND r.name = $1", append(args, repoName)
	}

	query := `SELECT count(*),
		count(*) FILTER (WHERE sj.status = 'completed'),
		count(*) FILTER (WHERE sj.status = 'partial'),
		count(*) FILTER (WHERE sj.status = 'failed'),
		count(*) FILTER (WHERE sj.status IN ('pending', 'running')),
		count(*) FILTER (WHERE vr.quarantined),
		count(*) FILTER (WHERE ` + vulnSeverityPredicate("critical") + `),
		count(*) FILTER (WHERE ` + vulnSeverityPredicate("high") + `),
		count(*) FILTER (WHERE ` + vulnSeverityPredicate("medium") + `),
		count(*) FILTER (WHERE ` + vulnSeverityPredicate("low") + `)
		` + vulnOverviewFrom + where

	s := &models.VulnScanSummary{}

	err := p.db.QueryRowContext(ctx, query, args...).Scan(&s.Total, &s.Completed, &s.Partial, &s.Failed, &s.Scanning,
		&s.Quarantined, &s.WithCritical, &s.WithHigh, &s.WithMedium, &s.WithLow)
	if err != nil {
		return nil, fmt.Errorf("vuln scan overview summary: %w", err)
	}

	return s, nil
}

// vulnScanStatusToJob/FromJob map VulnScanResult.ScanStatus's "scanning" onto
// scan_jobs' "running" (the CHECK-constrained vocabulary), and back.
func vulnScanStatusToJob(status string) string {
	if status == "scanning" {
		return "running"
	}

	return status
}

// CreateVulnScanResult creates or updates a vulnerability scan result.
func (p *VulnStore) CreateVulnScanResult(ctx context.Context, result *models.VulnScanResult) error {
	return p.writeVulnScanResult(ctx, result, false, nil)
}

// StartVulnScanAttempt stores a queued scan only if the result still matches
// the version read before the attempt began. A nil expectedUpdatedAt means no
// result existed when the caller read it.
func (p *VulnStore) StartVulnScanAttempt(
	ctx context.Context,
	result *models.VulnScanResult,
	expectedUpdatedAt *time.Time,
) error {
	return p.writeVulnScanResult(ctx, result, true, expectedUpdatedAt)
}

func (p *VulnStore) writeVulnScanResult(
	ctx context.Context,
	result *models.VulnScanResult,
	conditional bool,
	expectedUpdatedAt *time.Time,
) error {
	vulnsJSON, err := json.Marshal(result.Vulnerabilities)
	if err != nil {
		return fmt.Errorf("failed to marshal vulnerabilities: %w", err)
	}

	// A nil ScannedAt (a job still scanning) is stored as NULL, not the zero time.
	scannedAt := sql.NullTime{}
	if result.ScannedAt != nil {
		scannedAt = sql.NullTime{Time: *result.ScannedAt, Valid: true}
	}

	// A start based on a version it read only updates that row: an UPDATE
	// re-checks a row a concurrent delete removed and leaves it gone, where an
	// INSERT whose snapshot still showed it would create the scan again. Any
	// other write inserts, or upserts unless it is a start that read no row.
	err = p.db.QueryRowContext(ctx, `
		WITH held AS MATERIALIZED (
			-- The artifact is locked before its scan, as the writers of scans do.
			SELECT id FROM artifact_refs
			WHERE $21::boolean AND $22::timestamptz IS NOT NULL AND repository_id = $1 AND artifact_path = $2
			FOR NO KEY UPDATE
		), versioned AS (
			UPDATE scan_jobs sj SET status = $4, error_message = NULLIF($5, ''), completed_at = $6,
				scan_attempt_id = NULLIF($20, '')::uuid, updated_at = now(),
				-- The lease of a new attempt counts from its start (abandoned, ListVulnRescans).
				attempt_started_at = CASE WHEN NULLIF($20, '') IS NOT NULL THEN now() END,
				-- A new attempt reads the newest SBOM: an earlier request for a rescan is met.
				rescan_requested = false
			FROM held
			WHERE held.id = sj.artifact_ref_id AND sj.scan_type = 'vuln' AND sj.scanner = $3::text AND sj.updated_at = $22
			RETURNING sj.id
		), ref AS (
			INSERT INTO artifact_refs (repository_id, artifact_path, format)
			SELECT $1, $2, COALESCE((SELECT format FROM repositories WHERE id = $1), 'unknown')
			WHERE NOT $21::boolean OR $22::timestamptz IS NULL
			ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path
			RETURNING id
		), inserted AS (
			INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, error_message, completed_at, scan_attempt_id,
				attempt_started_at)
			SELECT ref.id, 'vuln', $3::text, $4, NULLIF($5, ''), $6, NULLIF($20, '')::uuid,
				CASE WHEN NULLIF($20, '') IS NOT NULL THEN now() END
			FROM ref
			ON CONFLICT (artifact_ref_id, scan_type, scanner) DO UPDATE SET
				status = EXCLUDED.status, error_message = EXCLUDED.error_message,
				completed_at = EXCLUDED.completed_at, scan_attempt_id = EXCLUDED.scan_attempt_id, updated_at = now(),
				attempt_started_at = EXCLUDED.attempt_started_at,
				rescan_requested = false
			-- A start that read no row is a conflict when one exists now.
			WHERE NOT $21::boolean
			RETURNING id
		), job AS (
			SELECT id FROM versioned UNION ALL SELECT id FROM inserted
		)
		INSERT INTO vuln_results (scan_job_id, vulnerabilities, vuln_count, critical_count, high_count, medium_count, low_count,
			quarantined, package_name, package_version, ecosystem, failed_scanners, kev_count, max_epss)
		SELECT job.id, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19 FROM job
		ON CONFLICT (scan_job_id) DO UPDATE SET
			vulnerabilities = EXCLUDED.vulnerabilities, vuln_count = EXCLUDED.vuln_count,
			critical_count = EXCLUDED.critical_count, high_count = EXCLUDED.high_count,
			medium_count = EXCLUDED.medium_count, low_count = EXCLUDED.low_count,
			-- The start of an attempt keeps the live flag: its copy may predate an admin's release.
			quarantined = CASE WHEN $21::boolean THEN vuln_results.quarantined
				ELSE vuln_results.quarantined OR EXCLUDED.quarantined END,
			package_name = EXCLUDED.package_name,
			package_version = EXCLUDED.package_version, ecosystem = EXCLUDED.ecosystem,
			failed_scanners = EXCLUDED.failed_scanners, kev_count = EXCLUDED.kev_count, max_epss = EXCLUDED.max_epss
		RETURNING id, quarantined`,
		result.RepositoryID, result.ArtifactID, result.Scanner, vulnScanStatusToJob(result.ScanStatus), result.ScanError, scannedAt,
		vulnsJSON, result.VulnCount, result.CriticalCount, result.HighCount, result.MediumCount, result.LowCount,
		result.Quarantined, result.PackageName, result.PackageVersion, result.Ecosystem, nonNilStrings(result.FailedScanners),
		toInt32(result.KEVCount), result.MaxEPSS, result.AttemptID, conditional, expectedUpdatedAt,
	).Scan(&result.ID, &result.Quarantined)
	if err != nil {
		if conditional && errors.Is(err, sql.ErrNoRows) {
			return ErrVulnScanConflict
		}

		return fmt.Errorf("failed to create vuln scan result: %w", err)
	}

	return nil
}

// RequestVulnRescan asks the running scan of an artifact by scanner to be
// followed by another one, for an SBOM committed while it ran. It reports false
// when no such scan is running (it finished meanwhile): the caller starts the
// next scan itself. Only a running scan takes the request, and only the start
// of the next attempt (StartVulnScanAttempt) clears it, so a request is never
// lost between the end of one scan and the start of the next.
func (p *VulnStore) RequestVulnRescan(ctx context.Context, repoID, artifactID, scanner string) (bool, error) {
	res, err := p.db.ExecContext(ctx, `
		UPDATE scan_jobs sj SET rescan_requested = true
		FROM artifact_refs ref
		WHERE ref.id = sj.artifact_ref_id AND ref.repository_id = $1 AND ref.artifact_path = $2
		  AND sj.scan_type = 'vuln' AND sj.scanner = $3 AND sj.status = 'running'`,
		repoID, artifactID, scanner)

	return changedRows(res, err, "request vuln rescan")
}

// changedRows reports whether the write whose result is res changed a row;
// what names the write in its errors.
func changedRows(res sql.Result, err error, what string) (bool, error) {
	if err != nil {
		return false, fmt.Errorf("%s: %w", what, err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("%s: count the changed rows: %w", what, err)
	}

	return n > 0, nil
}

// DeferVulnScan records that the scan of an artifact by scanner is owed but
// could not be started (no free scan slot, or a failed start): the rescan
// recovery starts it later (ListVulnRescans). An artifact never scanned gets a
// "pending" result holding the request; a stored result keeps its findings and
// state and only takes the request, which the next attempt meets. As any write
// of scan_jobs it moves updated_at (trigger), so a start that read the row just
// before is refused as a conflict, as for RequestVulnRescan.
func (p *VulnStore) DeferVulnScan(ctx context.Context, repoID, artifactID, scanner, packageName, ecosystem string) error {
	_, err := p.db.ExecContext(ctx, `
		WITH ref AS (
			INSERT INTO artifact_refs (repository_id, artifact_path, format)
			VALUES ($1, $2, COALESCE((SELECT format FROM repositories WHERE id = $1), 'unknown'))
			ON CONFLICT (repository_id, artifact_path) DO UPDATE SET artifact_path = EXCLUDED.artifact_path
			RETURNING id
		), job AS (
			INSERT INTO scan_jobs (artifact_ref_id, scan_type, scanner, status, rescan_requested)
			SELECT ref.id, 'vuln', $3::text, 'pending', true FROM ref
			ON CONFLICT (artifact_ref_id, scan_type, scanner) DO UPDATE SET rescan_requested = true
			RETURNING id
		)
		INSERT INTO vuln_results (scan_job_id, package_name, package_version, ecosystem)
		SELECT job.id, $4, '', $5 FROM job
		ON CONFLICT (scan_job_id) DO NOTHING`,
		repoID, artifactID, scanner, packageName, ecosystem)
	if err != nil {
		return fmt.Errorf("defer vuln scan: %w", err)
	}

	return nil
}

// PendingVulnRescan reports whether the scan result, whose scan is over, has a
// rescan request: the caller then starts the next scan. The request is not
// cleared here: it stays until the next attempt starts (StartVulnScanAttempt
// clears it in the same statement), so a start that fails leaves it in place.
func (p *VulnStore) PendingVulnRescan(ctx context.Context, resultID string) (bool, error) {
	var pending bool

	err := p.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM scan_jobs sj
			JOIN vuln_results vr ON vr.scan_job_id = sj.id
			WHERE vr.id = $1 AND sj.scan_type = 'vuln'
			  AND sj.rescan_requested AND sj.status <> 'running'
		)`,
		resultID).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("read vuln rescan request: %w", err)
	}

	return pending, nil
}

// LockVulnScanAttempt takes the lock that lets one process at a time run the
// scan of attemptID, held on a pinned connection until release is called or the
// session ends (the process stopped). acquired is false while another process
// runs that attempt: a scan request delivered twice (its claim lapsed while the
// scan ran) does not run the scan twice. The pinned connection takes one of the
// lock slots (see core.lockSlots) for as long as the lock is held, so that the
// scans holding one never pin every connection their results are written
// through; acquired is false, without waiting, when every slot is taken.
func (p *VulnStore) LockVulnScanAttempt(ctx context.Context, attemptID string) (func(), bool, error) {
	freeSlot := func() {}

	if p.lockSlots != nil {
		select {
		case p.lockSlots <- struct{}{}:
			freeSlot = func() { <-p.lockSlots }
		default:
			return func() {}, false, nil
		}
	}

	release, acquired, err := pglock.Try(ctx, p.db, "vuln-scan-attempt:"+attemptID)
	if err != nil || !acquired {
		freeSlot()

		if err != nil {
			return release, false, fmt.Errorf("lock vuln scan attempt: %w", err)
		}

		return release, false, nil
	}

	return func() {
		release()
		freeSlot()
	}, true, nil
}

// RenewVulnScanAttempt restarts the lease of the running attempt attemptID of
// the result id when a worker begins its scan: a forwarded scan records its
// start when it is queued, and the time it waited for a worker must not count
// against its scan (ListVulnRescans, an abandoned start). It reports false when
// the attempt no longer owns the running row (a newer attempt took it over, it
// was deleted or finished): the worker then runs nothing. As any write of
// scan_jobs it moves updated_at, so a takeover that read the row before is
// refused as a conflict.
func (p *VulnStore) RenewVulnScanAttempt(ctx context.Context, repoID, id, attemptID string) (bool, error) {
	res, err := p.db.ExecContext(ctx, `
		UPDATE scan_jobs sj SET attempt_started_at = now()
		FROM vuln_results vr, artifact_refs ref
		WHERE vr.id = $1 AND vr.scan_job_id = sj.id AND ref.id = sj.artifact_ref_id AND ref.repository_id = $2
		  AND sj.scan_type = 'vuln' AND sj.status = 'running' AND sj.scan_attempt_id = $3::uuid`,
		id, repoID, attemptID)

	return changedRows(res, err, "renew vuln scan attempt")
}

// DeleteVulnScanResultForAttempt removes a result only when attemptID still
// owns its scan job. A superseding scan makes this a no-op. A rescan request
// taken while the attempt held the row (ScanImage) keeps it: the row becomes
// "pending" without an attempt, as DeferVulnScan records a scan that could not
// start, for the rescan recovery. The row is locked before the choice, so a
// request committed meanwhile is seen.
func (p *VulnStore) DeleteVulnScanResultForAttempt(ctx context.Context, repoID, id, attemptID string) error {
	_, err := p.db.ExecContext(ctx, `
		WITH held AS MATERIALIZED (
			-- The artifact is locked before its scan, as the writers of scans do.
			SELECT sj.id
			FROM artifact_refs ref
			JOIN scan_jobs sj ON sj.artifact_ref_id = ref.id AND sj.scan_type = 'vuln'
			JOIN vuln_results vr ON vr.scan_job_id = sj.id
			WHERE vr.id = $1 AND ref.repository_id = $2
			FOR NO KEY UPDATE OF ref
		), target AS (
			SELECT sj.id, sj.rescan_requested
			FROM held JOIN scan_jobs sj ON sj.id = held.id
			WHERE sj.scan_attempt_id = $3::uuid
			FOR UPDATE OF sj
		), kept AS (
			UPDATE scan_jobs sj SET status = 'pending', error_message = NULL, completed_at = NULL,
			       scan_attempt_id = NULL
			FROM target
			WHERE sj.id = target.id AND target.rescan_requested
		)
		DELETE FROM scan_jobs sj
		USING target
		WHERE sj.id = target.id AND NOT target.rescan_requested`,
		id, repoID, attemptID)
	if err != nil {
		return fmt.Errorf("delete vuln scan result for attempt: %w", err)
	}

	return nil
}

// lockScanOfResult selects the scan job of the vulnerability result $1 and locks
// its artifact. A write that ends a scan re-elects the artifact's latest scan
// (the scan_jobs_latest_finished trigger), so it locks the artifact before the
// scan, as the other writers of scans do.
const lockScanOfResult = `
			SELECT sj.id
			FROM vuln_results vr
			JOIN scan_jobs sj ON sj.id = vr.scan_job_id
			JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
			WHERE vr.id = $1
			FOR NO KEY UPDATE OF ref`

// RestoreVulnScanResultForAttempt restores before only while attemptID still
// owns the row. A superseding scan makes this a no-op. The quarantine flag is
// the administrator's and keeps its live value. A rescan request the start of
// the attempt met comes back, with any taken while it ran: the attempt that
// would have met it never ran.
func (p *VulnStore) RestoreVulnScanResultForAttempt(ctx context.Context, before *models.VulnScanResult, attemptID string) error {
	vulnsJSON, err := json.Marshal(before.Vulnerabilities)
	if err != nil {
		return fmt.Errorf("marshal vulnerabilities for scan restore: %w", err)
	}

	scannedAt := sql.NullTime{}
	if before.ScannedAt != nil {
		scannedAt = sql.NullTime{Time: *before.ScannedAt, Valid: true}
	}

	_, err = p.db.ExecContext(ctx, `
		WITH held AS MATERIALIZED (`+lockScanOfResult+`
		), job AS (
			UPDATE scan_jobs sj SET scanner = $3, status = $4, error_message = NULLIF($5, ''),
			       completed_at = $6, scan_attempt_id = NULL, updated_at = now(),
			       rescan_requested = sj.rescan_requested OR $20::boolean
			FROM held
			WHERE sj.id = held.id AND sj.scan_attempt_id = $2::uuid
			RETURNING sj.id
		)
		UPDATE vuln_results vr SET vulnerabilities = $7, vuln_count = $8, critical_count = $9,
		       high_count = $10, medium_count = $11, low_count = $12,
		       package_name = $13, package_version = $14, ecosystem = $15, failed_scanners = $16,
		       kev_count = $17, max_epss = $18, metadata_only = $19
		WHERE vr.id = $1 AND vr.scan_job_id IN (SELECT id FROM job)`,
		before.ID, attemptID, before.Scanner, vulnScanStatusToJob(before.ScanStatus), before.ScanError, scannedAt,
		vulnsJSON, before.VulnCount, before.CriticalCount, before.HighCount, before.MediumCount, before.LowCount,
		before.PackageName, before.PackageVersion, before.Ecosystem, nonNilStrings(before.FailedScanners),
		toInt32(before.KEVCount), before.MaxEPSS, before.MetadataOnly, before.RescanRequested)
	if err != nil {
		return fmt.Errorf("restore vuln scan result for attempt: %w", err)
	}

	return nil
}

// ListVulnRescans returns up to limit image scans that need to be started
// again: those that ended with a rescan request no follow-up met (its start
// failed, or the process stopped before it), and those still "running" with
// an attempt started before abandonedBefore, which can no longer finish (its
// process stopped) and whose request, if any, the attempt already met. The
// lease counts from the start of the attempt, not from updated_at: a write to
// a running row (a rescan request) moves updated_at and would renew it.
func (p *VulnStore) ListVulnRescans(
	ctx context.Context, ecosystem string, abandonedBefore time.Time, limit int,
) ([]models.VulnRescanTarget, error) {
	rows, err := p.db.QueryContext(ctx, `
		SELECT ref.repository_id, ref.artifact_path, sj.scanner
		FROM scan_jobs sj
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		JOIN vuln_results vr ON vr.scan_job_id = sj.id
		WHERE sj.scan_type = 'vuln' AND lower(vr.ecosystem) = lower($1)
		  AND ((sj.rescan_requested AND sj.status <> 'running')
		    OR (sj.status = 'running' AND COALESCE(sj.attempt_started_at, sj.updated_at) < $2))
		ORDER BY sj.updated_at
		LIMIT $3`,
		ecosystem, abandonedBefore, limit)
	if err != nil {
		return nil, fmt.Errorf("list vuln rescans: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []models.VulnRescanTarget

	for rows.Next() {
		var t models.VulnRescanTarget
		if err := rows.Scan(&t.RepositoryID, &t.ArtifactID, &t.Scanner); err != nil {
			return nil, fmt.Errorf("scan vuln rescan: %w", err)
		}

		out = append(out, t)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list vuln rescans: %w", err)
	}

	return out, nil
}

// UpdateVulnScanResultForAttempt completes a result only while attemptID owns
// the scan job. It reports false when a newer attempt superseded this scan. The
// rescan request is never cleared here (the start of the attempt met the one it
// read): one taken while the scan ran stays, and result.RescanRequested adds one
// for a scan that could not run and is owed again.
func (p *VulnStore) UpdateVulnScanResultForAttempt(ctx context.Context, result *models.VulnScanResult) (bool, error) {
	vulnsJSON, err := json.Marshal(result.Vulnerabilities)
	if err != nil {
		return false, fmt.Errorf("marshal vulnerabilities for scan update: %w", err)
	}

	scannedAt := sql.NullTime{}
	if result.ScannedAt != nil {
		scannedAt = sql.NullTime{Time: *result.ScannedAt, Valid: true}
	}

	res, err := p.db.ExecContext(ctx, `
		WITH held AS MATERIALIZED (`+lockScanOfResult+`
		), job AS (
			UPDATE scan_jobs sj SET scanner = $2, status = $3, error_message = NULLIF($4, ''),
			       completed_at = $5, scan_attempt_id = NULL, updated_at = now(),
			       rescan_requested = sj.rescan_requested OR $16::boolean
			FROM held
			WHERE sj.id = held.id AND sj.scan_attempt_id = $6::uuid
			RETURNING sj.id
		)
		UPDATE vuln_results vr SET vulnerabilities = $7, vuln_count = $8, critical_count = $9,
		       high_count = $10, medium_count = $11, low_count = $12, failed_scanners = $13,
		       kev_count = $14, max_epss = $15
		WHERE vr.id = $1 AND vr.scan_job_id IN (SELECT id FROM job)`,
		result.ID, result.Scanner, vulnScanStatusToJob(result.ScanStatus), result.ScanError, scannedAt, result.AttemptID,
		vulnsJSON, result.VulnCount, result.CriticalCount, result.HighCount, result.MediumCount, result.LowCount,
		nonNilStrings(result.FailedScanners), toInt32(result.KEVCount), result.MaxEPSS, result.RescanRequested)
	if err != nil {
		return false, fmt.Errorf("update vuln scan result for attempt: %w", err)
	}

	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("count updated vuln scan result: %w", err)
	}

	return n > 0, nil
}

// GetVulnScanResult gets the vulnerability scan result that is the evidence for
// an artifact (the digest gate, the SBOM policy input). scan_jobs'
// UNIQUE(artifact_ref_id, scan_type, scanner) allows more than one scanner
// (osv/trivy/grype/...) to have scanned the same artifact, so this takes the
// row whose scan finished last (completed_at; a failed scan too: a rescan
// reuses its row, so the creation time says nothing of when it last ran), and a
// row that never did (a first scan pending or running, a scan DeferVulnScan
// recorded) only when there is no other: a scan that has not run yet does not
// hide the evidence of another scanner.
func (p *VulnStore) GetVulnScanResult(ctx context.Context, repoID, artifactID string) (*models.VulnScanResult, error) {
	result, err := scanVulnResult(p.db.QueryRowContext(ctx, `
		SELECT `+vulnResultColumns+`
		FROM vuln_results vr
		JOIN scan_jobs sj ON sj.id = vr.scan_job_id
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sj.scan_type = 'vuln' AND ref.repository_id = $1 AND ref.artifact_path = $2
		ORDER BY sj.completed_at DESC NULLS LAST, sj.created_at DESC, vr.id
		LIMIT 1`,
		repoID, artifactID,
	))

	return orNotFound(result, err, "get vuln scan result")
}

// GetFinishedVulnScanResult gets the newest finished (completed or partial)
// vulnerability scan result of an artifact: the findings an SBOM or VEX
// document carries. A rescan keeps its row's last completion time, so without
// the status filter a scanner that is scanning again would hide the finished
// result of another; the digest gate reads GetVulnScanResult, which keeps it.
func (p *VulnStore) GetFinishedVulnScanResult(ctx context.Context, repoID, artifactID string) (*models.VulnScanResult, error) {
	result, err := scanVulnResult(p.db.QueryRowContext(ctx, `
		SELECT `+vulnResultColumns+`
		FROM vuln_results vr
		JOIN scan_jobs sj ON sj.id = vr.scan_job_id
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sj.scan_type = 'vuln' AND ref.repository_id = $1 AND ref.artifact_path = $2
		  AND sj.status IN ('completed', 'partial')
		ORDER BY sj.completed_at DESC NULLS LAST, sj.created_at DESC, vr.id
		LIMIT 1`,
		repoID, artifactID,
	))

	return orNotFound(result, err, "get finished vuln scan result")
}

// HasVulnQuarantine reports whether the vulnerability scan of any scanner holds
// the artifact in quarantine, whatever the state of that scan.
func (p *VulnStore) HasVulnQuarantine(ctx context.Context, repoID, artifactID string) (bool, error) {
	var held bool

	err := p.db.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM vuln_results vr
			JOIN scan_jobs sj ON sj.id = vr.scan_job_id
			JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
			WHERE sj.scan_type = 'vuln' AND ref.repository_id = $1 AND ref.artifact_path = $2 AND vr.quarantined
		)`, repoID, artifactID).Scan(&held)
	if err != nil {
		return false, fmt.Errorf("check vuln quarantine: %w", err)
	}

	return held, nil
}

// GetVulnScanResultByScanner gets the result for one scanner and artifact.
func (p *VulnStore) GetVulnScanResultByScanner(
	ctx context.Context,
	repoID, artifactID, scanner string,
) (*models.VulnScanResult, error) {
	result, err := scanVulnResult(p.db.QueryRowContext(ctx, `
		SELECT `+vulnResultColumns+`
		FROM vuln_results vr
		JOIN scan_jobs sj ON sj.id = vr.scan_job_id
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sj.scan_type = 'vuln' AND ref.repository_id = $1 AND ref.artifact_path = $2 AND sj.scanner = $3
		LIMIT 1`,
		repoID, artifactID, scanner,
	))

	return orNotFound(result, err, "get vuln scan result by scanner")
}

// UpdateVulnScanResult updates a vulnerability scan result. It locks the artifact
// before the scan job (see lockScanOfResult) and the job before the result, like
// every writer of both (see setVulnQuarantineSQL).
func (p *VulnStore) UpdateVulnScanResult(ctx context.Context, result *models.VulnScanResult) error {
	vulnsJSON, err := json.Marshal(result.Vulnerabilities)
	if err != nil {
		return fmt.Errorf("failed to marshal vulnerabilities: %w", err)
	}

	// A nil ScannedAt (a job still scanning) is stored as NULL, not the zero time.
	scannedAt := sql.NullTime{}
	if result.ScannedAt != nil {
		scannedAt = sql.NullTime{Time: *result.ScannedAt, Valid: true}
	}

	_, err = p.db.ExecContext(ctx, `
		WITH held AS MATERIALIZED (`+lockScanOfResult+`
		), job AS (
			UPDATE scan_jobs sj SET scanner = $8, status = $9, error_message = NULLIF($10, ''), completed_at = $11, updated_at = now()
			FROM held WHERE sj.id = held.id
			RETURNING sj.id
		)
		UPDATE vuln_results vr SET vulnerabilities = $2, vuln_count = $3, critical_count = $4,
		       high_count = $5, medium_count = $6, low_count = $7,
		       failed_scanners = $12, kev_count = $13, max_epss = $14
		FROM job WHERE vr.scan_job_id = job.id`,
		result.ID, vulnsJSON, result.VulnCount, result.CriticalCount, result.HighCount, result.MediumCount, result.LowCount,
		result.Scanner, vulnScanStatusToJob(result.ScanStatus), result.ScanError, scannedAt,
		nonNilStrings(result.FailedScanners), toInt32(result.KEVCount), result.MaxEPSS,
	)
	if err != nil {
		return fmt.Errorf("failed to update vuln scan result: %w", err)
	}

	return nil
}

// ListVulnScanResults lists all vulnerability scan results for a repository.
func (p *VulnStore) ListVulnScanResults(ctx context.Context, repoID string, vulnerableOnly bool) ([]*models.VulnScanResult, error) {
	query := `
		SELECT ` + vulnResultColumns + `
		FROM vuln_results vr
		JOIN scan_jobs sj ON sj.id = vr.scan_job_id
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sj.scan_type = 'vuln' AND ref.repository_id = $1`
	if vulnerableOnly {
		query += ` AND vr.vuln_count > 0`
	}

	return p.queryVulnResults(ctx, query+` ORDER BY sj.created_at DESC`, repoID)
}

// ListVulnScanResultsPage lists one page of a repository's vulnerability scan
// results, newest first, with the number of results params select.
func (p *VulnStore) ListVulnScanResultsPage(
	ctx context.Context, params models.VulnScanResultParams,
) ([]*models.VulnScanResult, int, error) {
	from := `
		FROM vuln_results vr
		JOIN scan_jobs sj ON sj.id = vr.scan_job_id
		JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
		WHERE sj.scan_type = 'vuln' AND ref.repository_id = $1`
	args := []any{params.RepositoryID}

	if len(params.ArtifactIDs) > 0 {
		args = append(args, params.ArtifactIDs)
		from += ` AND ref.artifact_path = ANY($2::text[])`
	}

	if params.VulnerableOnly {
		from += ` AND vr.vuln_count > 0`
	}

	var total int
	if err := p.db.QueryRowContext(ctx, `SELECT count(*)`+from, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("failed to count vuln scan results: %w", err)
	}

	columns := vulnResultSummaryColumns
	if params.WithFindings {
		columns = vulnResultColumns
	}

	n := len(args)
	query := `SELECT ` + columns + from +
		fmt.Sprintf(` ORDER BY sj.created_at DESC, vr.id LIMIT $%d OFFSET $%d`, n+1, n+2)

	results, err := p.queryVulnResults(ctx, query, append(args, params.Limit, params.Offset)...)
	if err != nil {
		return nil, 0, err
	}

	return results, total, nil
}

func (p *VulnStore) queryVulnResults(ctx context.Context, query string, args ...any) ([]*models.VulnScanResult, error) {
	rows, err := p.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list vuln scan results: %w", err)
	}
	defer rows.Close()

	results := make([]*models.VulnScanResult, 0)

	for rows.Next() {
		result, err := scanVulnResult(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan vuln scan result: %w", err)
		}

		results = append(results, result)
	}

	return results, rows.Err()
}

// QuarantineVulnArtifact updates the quarantine status of a vulnerable artifact.
func (p *VulnStore) QuarantineVulnArtifact(ctx context.Context, repoID, artifactID string, quarantined bool) error {
	_, err := p.db.ExecContext(ctx, `
		WITH target AS (
			SELECT vr.id AS result_id, sj.id AS job_id
			FROM vuln_results vr
			JOIN scan_jobs sj ON sj.id = vr.scan_job_id
			JOIN artifact_refs ref ON ref.id = sj.artifact_ref_id
			WHERE sj.scan_type = 'vuln' AND ref.repository_id = $2 AND ref.artifact_path = $3
		), upd1 AS (
			UPDATE vuln_results SET quarantined = $1
			WHERE id = (SELECT result_id FROM target)
			RETURNING id
		)
		UPDATE scan_jobs SET updated_at = now() WHERE id = (SELECT job_id FROM target)`,
		quarantined, repoID, artifactID,
	)
	if err != nil {
		return fmt.Errorf("failed to quarantine vuln artifact: %w", err)
	}

	return nil
}

// ErrInvalidFindingFilter is returned by ListSecurityFindings for a type,
// severity or status it does not know, and for a page size below 1.
var ErrInvalidFindingFilter = errors.New("invalid security finding filter")

// noScanTime is what the security queries return for "no scan": the Unix epoch.
// No scan finished then, so it never collides with a real time.
//
//nolint:gochecknoglobals // immutable sentinel
var noScanTime = time.Unix(0, 0)

// scanTimePtr maps a security query time to nil when it is the noScanTime sentinel.
func scanTimePtr(t time.Time) *time.Time {
	if !t.After(noScanTime) {
		return nil
	}

	return &t
}

// severityRanks maps a severity label to the rank the security_results view uses.
//
//nolint:gochecknoglobals // immutable lookup table
var severityRanks = map[string]int32{
	models.FindingSeverityCritical: 4,
	models.FindingSeverityHigh:     3,
	models.FindingSeverityMedium:   2,
	models.FindingSeverityLow:      1,
}

// vexStatusByRank is the inverse of the vex_rank column of the view.
//
//nolint:gochecknoglobals // immutable lookup table
var vexStatusByRank = map[int32]string{
	1: models.VEXAffected,
	2: models.VEXUnderInvestigation,
	3: models.VEXFixed,
	4: models.VEXNotAffected,
}

func optionalText(s string) *string {
	if s == "" {
		return nil
	}

	return &s
}

// scopeProjects returns the project ids as a non-nil slice (a nil slice would
// bind as SQL NULL, which matches nothing in ANY()).
func scopeProjects(s models.FindingScope) []string {
	if s.ProjectIDs == nil {
		return []string{}
	}

	return s.ProjectIDs
}

// scopeRepos is scopeProjects for the individually visible repositories.
func scopeRepos(s models.FindingScope) []string {
	if s.RepositoryIDs == nil {
		return []string{}
	}

	return s.RepositoryIDs
}

// ListSecurityRepositories returns the name of every repository not in the
// trash, keyed by id.
func (p *VulnStore) ListSecurityRepositories(ctx context.Context) (map[string]string, error) {
	rows, err := p.q.ListSecurityRepositories(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repository names: %w", err)
	}

	out := make(map[string]string, len(rows))
	for _, r := range rows {
		out[r.ID] = r.Name
	}

	return out, nil
}

// validFindingParams reports whether p only holds values the view knows.
func validFindingParams(p models.FindingListParams) (*int32, bool) {
	if p.Limit < 1 || len(p.Types) == 0 {
		return nil, false
	}

	switch p.Sort {
	case "", models.FindingSortSeverity, models.FindingSortPriority:
	default:
		return nil, false
	}

	for _, t := range p.Types {
		switch t {
		case models.FindingVuln, models.FindingLicense, models.FindingSecret, models.FindingAI:
		default:
			return nil, false
		}
	}

	switch p.Status {
	case "", models.FindingStatusOpen, models.FindingStatusQuarantined, models.FindingStatusSuppressed:
	default:
		return nil, false
	}

	if p.Severity == "" {
		return nil, true
	}

	rank, ok := severityRanks[p.Severity]
	if !ok {
		return nil, false
	}

	return &rank, true
}

// sortName is the order of a list: severity unless priority was asked for.
func sortName(s string) string {
	if s == models.FindingSortPriority {
		return s
	}

	return models.FindingSortSeverity
}

// ListSecurityFindings returns one keyset page of the findings of every
// requested type, worst first (by severity, or by exploit priority with
// Sort priority), then newest scan, then id.
func (p *VulnStore) ListSecurityFindings(ctx context.Context, params models.FindingListParams) (*models.FindingPage, error) {
	rank, ok := validFindingParams(params)
	if !ok {
		return nil, ErrInvalidFindingFilter
	}

	arg := dbsqlc.ListSecurityFindingsParams{
		Kinds:         params.Types,
		ScopeAll:      params.Scope.All,
		ScopeProjects: scopeProjects(params.Scope),
		ScopeRepos:    scopeRepos(params.Scope),
		Repo:          optionalText(params.Repo),
		Project:       optionalText(params.Project),
		SeverityRank:  rank,
		Status:        optionalText(params.Status),
		PageLimit:     int32(params.Limit + 1), //nolint:gosec // G115: the page size is bounded by the handler
		SortPriority:  params.Sort == models.FindingSortPriority,
		EpssThreshold: params.EPSSThreshold,
		Kev:           params.KEV,
		EpssMin:       params.EPSSMin,
		MetadataOnly:  params.MetadataOnly,
		Untagged:      params.Untagged,
		PulledIn:      params.PulledIn,
		Readable:      nonNil(params.Readable),
		PulledInKeys:  params.PulledInKeys,
		PulledInNames: nonNil(params.PulledInNames),
		// The cursor parameters are cast even when unused; a placeholder keeps the uuid cast valid.
		AfterID: "00000000-0000-0000-0000-000000000000",
		AfterAt: noScanTime,
	}

	if params.PriorityRank != nil {
		pr := int32(*params.PriorityRank) //nolint:gosec // G115: a rank is 0..6
		arg.PriorityRank = &pr
	}

	if params.Q != "" {
		like := "%" + escapeLike(params.Q) + "%"
		arg.Q = &like
	}

	if c := params.After; c != nil {
		arg.HasCursor = true
		arg.AfterRank = int32(c.Rank) //nolint:gosec // G115: a rank is 0..6
		arg.AfterAt = c.ScannedAt
		arg.AfterID = c.ID
	}

	rows, err := p.q.ListSecurityFindings(ctx, arg)
	if err != nil {
		return nil, fmt.Errorf("list security findings: %w", err)
	}

	page := &models.FindingPage{Findings: make([]*models.Finding, 0, len(rows))}

	for i, r := range rows {
		if i == params.Limit {
			last := page.Findings[len(page.Findings)-1]
			page.Next = &models.FindingCursor{
				Sort: sortName(params.Sort), Rank: last.SortRank, ScannedAt: last.ScannedAt, ID: last.ID,
			}

			break
		}

		page.Findings = append(page.Findings, findingFromRow(r))
	}

	// Before resolveFindingPackages: the coordinates are derived from the names
	// the view records.
	if params.Readable != nil {
		if err := p.pulledInBy(ctx, params.Readable, page.Findings); err != nil {
			return nil, err
		}
	}

	if err := p.resolveFindingPackages(ctx, page.Findings); err != nil {
		return nil, err
	}

	return page, nil
}

// pulledInBy sets Finding.PulledInBy of the Maven findings.
func (p *VulnStore) pulledInBy(ctx context.Context, readable []string, findings []*models.Finding) error {
	var (
		maven []*models.Finding
		coord []models.FindingCoordinates
	)

	for _, f := range findings {
		if f.Format == "maven" {
			maven = append(maven, f)
			coord = append(coord, models.FindingCoordinates{
				RepositoryID: f.RepositoryID, ArtifactID: f.ArtifactID,
				PackageName: f.PackageName, PackageVersion: f.PackageVersion,
			})
		}
	}

	if len(maven) == 0 {
		return nil
	}

	deps := PackageDependencyStore{core: p.core}

	found, err := deps.ListFindingPulledIn(ctx, readable, coord)
	if err != nil {
		return err
	}

	for i, by := range found {
		maven[i].PulledInBy = &by
	}

	return nil
}

// resolveFindingPackages replaces the package name of findings recorded against
// a package row id (scans started from a package page use the row id as
// artifact_id, and the view then has nothing but that id to show) with the
// row's name and version. An id that no longer resolves (purged package) is
// blanked: the API never returns a bare id as a package name.
func (p *VulnStore) resolveFindingPackages(ctx context.Context, findings []*models.Finding) error {
	var ids []string

	for _, f := range findings {
		if f.PackageName == f.ArtifactID && isUUID(f.ArtifactID) {
			ids = append(ids, f.ArtifactID)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	rows, err := p.q.ResolveComponentNames(ctx, ids)
	if err != nil {
		return fmt.Errorf("resolve finding packages: %w", err)
	}

	type key struct{ repo, id string }

	names := make(map[key]dbsqlc.ResolveComponentNamesRow, len(rows))
	for _, r := range rows {
		names[key{r.RepositoryID, r.ID}] = r
	}

	for _, f := range findings {
		if f.PackageName != f.ArtifactID || !isUUID(f.ArtifactID) {
			continue
		}

		r, ok := names[key{f.RepositoryID, f.ArtifactID}]
		if !ok {
			f.PackageName, f.PackageVersion = "", ""

			continue
		}

		f.PackageName, f.PackageVersion = r.Name, r.Version
	}

	return nil
}

func findingFromRow(r dbsqlc.ListSecurityFindingsRow) *models.Finding {
	return &models.Finding{
		ID:             r.ID,
		Type:           r.Kind,
		RepositoryID:   r.RepositoryID,
		Repository:     r.RepositoryName,
		Format:         r.RepositoryFormat,
		ArtifactID:     r.ArtifactID,
		PackageName:    r.PackageName,
		PackageVersion: r.PackageVersion,
		Scanner:        r.Scanner,
		ScanStatus:     r.ScanStatus,
		Critical:       int(r.Critical),
		High:           int(r.High),
		Medium:         int(r.Medium),
		Low:            int(r.Low),
		Quarantined:    r.Quarantined,
		Status:         r.Status,
		VEXStatus:      vexStatusByRank[r.VexRank],
		SeverityRank:   int(r.SeverityRank),
		KEVCount:       int(r.KevCount),
		MaxEPSS:        r.MaxEpss,
		MetadataOnly:   r.MetadataOnly,
		Untagged:       r.Untagged,
		SortRank:       int(r.SortRank),
		Title:          r.Title,
		ScannedAt:      r.ScannedAt,
	}
}

// SecurityFindingsSummary counts the findings of the filter's scope per type and
// how many of its repositories were scanned.
func (p *VulnStore) SecurityFindingsSummary(ctx context.Context, f models.FindingFilter) (*models.FindingsSummary, error) {
	rows, err := p.q.SecurityFindingsSummary(ctx, dbsqlc.SecurityFindingsSummaryParams{
		Untagged:      f.Untagged,
		PulledIn:      f.PulledIn,
		Readable:      nonNil(f.Readable),
		PulledInKeys:  f.PulledInKeys,
		PulledInNames: nonNil(f.PulledInNames),
		ScopeAll:      f.Scope.All,
		ScopeProjects: scopeProjects(f.Scope),
		ScopeRepos:    scopeRepos(f.Scope),
		Repo:          optionalText(f.Repo),
		Project:       optionalText(f.Project),
	})
	if err != nil {
		return nil, fmt.Errorf("security findings summary: %w", err)
	}

	out := &models.FindingsSummary{ByType: map[string]models.FindingTypeSummary{}}

	for _, t := range models.FindingTypes() {
		out.ByType[t] = models.FindingTypeSummary{}
	}

	for _, r := range rows {
		out.ByType[r.Kind] = models.FindingTypeSummary{
			Total: int(r.Total), Critical: int(r.Critical), High: int(r.High),
			Medium: int(r.Medium), Low: int(r.Low), Quarantined: int(r.Quarantined), Untagged: int(r.Untagged),
		}
	}

	cov, err := p.q.SecurityScanCoverage(ctx, dbsqlc.SecurityScanCoverageParams{
		ScopeAll:      f.Scope.All,
		ScopeProjects: scopeProjects(f.Scope),
		ScopeRepos:    scopeRepos(f.Scope),
		Repo:          optionalText(f.Repo),
		Project:       optionalText(f.Project),
	})
	if err != nil {
		return nil, fmt.Errorf("security scan coverage: %w", err)
	}

	out.TotalRepositories = int(cov.TotalRepositories)
	out.ScannedRepositories = int(cov.ScannedRepositories)
	out.LastScanAt = scanTimePtr(cov.LastScanAt)

	return out, nil
}

// SecurityHealthStats returns the instance-wide scan queue and coverage numbers.
func (p *VulnStore) SecurityHealthStats(ctx context.Context) (*models.SecurityHealthStats, error) {
	r, err := p.q.SecurityHealthStats(ctx)
	if err != nil {
		return nil, fmt.Errorf("security health stats: %w", err)
	}

	return &models.SecurityHealthStats{
		ScansPending:          int(r.ScansPending),
		ScansFailed24h:        int(r.ScansFailed24h),
		LastScanAt:            scanTimePtr(r.LastScanAt),
		UnscannedRepositories: int(r.UnscannedRepositories),
	}, nil
}

// RepoSecuritySummary returns the counts-only security state of a repository,
// narrowed to a package (and version) when given.
func (p *VulnStore) RepoSecuritySummary(
	ctx context.Context, repoID, packageName, version string, digests []string,
) (*models.RepoSecuritySummary, error) {
	if digests == nil {
		digests = []string{} // ANY of a NULL array matches nothing either, but keep the parameter typed
	}

	r, err := p.q.RepoSecuritySummary(ctx, dbsqlc.RepoSecuritySummaryParams{
		RepositoryID:   repoID,
		PackageName:    optionalText(packageName),
		PackageVersion: optionalText(version),
		ArtifactIds:    digests,
	})
	if err != nil {
		return nil, fmt.Errorf("repository security summary: %w", err)
	}

	return &models.RepoSecuritySummary{
		ScannedAt:               scanTimePtr(r.ScannedAt),
		VulnCritical:            int(r.VulnCritical),
		VulnHigh:                int(r.VulnHigh),
		VulnMedium:              int(r.VulnMedium),
		VulnLow:                 int(r.VulnLow),
		LicenseViolations:       int(r.LicenseViolations),
		SecretCount:             int(r.SecretCount),
		AIQuarantineRecommended: int(r.AiQuarantineRecommended),
		AIReviewRequired:        int(r.AiReviewRequired),
		Quarantined:             int(r.Quarantined),
	}, nil
}
