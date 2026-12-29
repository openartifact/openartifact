// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package database

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/openartifact/openartifact/internal/database/models"
)

// TestAuditProjectActivityUsesBitmapOr guards the project-activity predicate:
// "project_id = $1 OR repository_id = ANY(ARRAY(subquery))" must be served by
// a BitmapOr of the two partial indexes, not a scan of the whole table.
func TestAuditProjectActivityUsesBitmapOr(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	db := pg.GetDB()

	var projectID string
	if err := db.QueryRowContext(ctx, `INSERT INTO projects (name, slug) VALUES ('acme', 'acme') RETURNING id`).
		Scan(&projectID); err != nil {
		t.Fatalf("insert project: %v", err)
	}

	var otherID string
	if err := db.QueryRowContext(ctx, `INSERT INTO projects (name, slug) VALUES ('other', 'other') RETURNING id`).
		Scan(&otherID); err != nil {
		t.Fatalf("insert other project: %v", err)
	}

	// 2000 repositories; the project owns the first two.
	if _, err := db.ExecContext(ctx, `INSERT INTO repositories (id, name, format, project_id)
		SELECT gen_random_uuid(), 'r' || i, 'raw', CASE WHEN i <= 2 THEN $1::uuid ELSE $2::uuid END FROM generate_series(1, 2000) i`, projectID, otherID); err != nil {
		t.Fatalf("insert repositories: %v", err)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO audit_logs (action, repository_id, created_at)
		SELECT 'repository.updated', r.id, now() - (g || ' seconds')::interval
		FROM (SELECT id, row_number() OVER () AS n FROM repositories) r, generate_series(1, 40) g`); err != nil {
		t.Fatalf("insert audit rows: %v", err)
	}

	if _, err := db.ExecContext(
		ctx,
		`INSERT INTO audit_logs (action, project_id) SELECT 'project.updated', $1::uuid FROM generate_series(1, 10)`,
		projectID,
	); err != nil {
		t.Fatalf("insert project audit rows: %v", err)
	}

	if _, err := db.ExecContext(ctx, `ANALYZE audit_logs; ANALYZE repositories`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	where, args := auditFilterWhere(models.AuditListParams{ProjectID: projectID})

	// The filter alone (no ORDER BY .. LIMIT, which lets the planner prefer a
	// created_at walk on a table this small) must be index-addressable.
	if plan := explain(t, db, `EXPLAIN SELECT count(*) FROM audit_logs `+where, args...); !strings.Contains(plan, "BitmapOr") {
		t.Errorf("plan does not use BitmapOr:\n%s", plan)
	}

	// Behavior: the 10 project rows plus the 2 owned repositories' 80 rows.
	page, err := pg.ListAuditLogs(ctx, models.AuditListParams{ProjectID: projectID, Limit: 500, NoTotal: true})
	if err != nil {
		t.Fatalf("ListAuditLogs: %v", err)
	}

	if len(page.Logs) != 90 {
		t.Errorf("project activity rows = %d, want 90", len(page.Logs))
	}

	page, err = pg.ListAuditLogs(ctx, models.AuditListParams{ProjectID: projectID, Limit: 500, NoTotal: true, HideProjectTokenEvents: true})
	if err != nil || len(page.Logs) != 90 {
		t.Errorf("hide-token listing = %v, %v", page, err)
	}
}

// TestAuditHideProjectTokenEvents checks the maintainer-only filter.
func TestAuditHideProjectTokenEvents(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	db := pg.GetDB()

	var projectID string
	if err := db.QueryRowContext(ctx, `INSERT INTO projects (name, slug) VALUES ('acme', 'acme') RETURNING id`).
		Scan(&projectID); err != nil {
		t.Fatalf("insert project: %v", err)
	}

	for _, a := range []string{"project.token_created", "project.token_revoked", "project.updated"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO audit_logs (action, project_id) VALUES ($1, $2::uuid)`, a, projectID); err != nil {
			t.Fatalf("insert %s: %v", a, err)
		}
	}

	for hide, want := range map[bool]int{false: 3, true: 1} {
		page, err := pg.ListAuditLogs(
			ctx,
			models.AuditListParams{ProjectID: projectID, Limit: 50, NoTotal: true, HideProjectTokenEvents: hide},
		)
		if err != nil || len(page.Logs) != want {
			t.Errorf("hide=%v: rows = %v, err = %v, want %d", hide, page, err, want)
		}
	}
}

func explain(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()

	rows, err := db.QueryContext(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()

	var plan strings.Builder

	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}

		plan.WriteString(line + "\n")
	}

	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	return plan.String()
}

// TestAuditExportKeysetWalkAndRange walks the whole log with keyset pages
// (what the export does) and checks the since (inclusive) / until (exclusive)
// bounds, including rows that share one created_at.
func TestAuditExportKeysetWalkAndRange(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	db := pg.GetDB()

	// 50 rows, one per minute; rows 10 and 11 share a timestamp, so the
	// cursor's id tiebreak is exercised.
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_logs (action, created_at)
		SELECT 'repository.updated', TIMESTAMPTZ '2026-03-01 12:00:00+00' - (CASE WHEN i = 11 THEN 10 ELSE i END || ' minutes')::interval
		FROM generate_series(0, 49) i`); err != nil {
		t.Fatalf("insert audit rows: %v", err)
	}

	walk := func(params models.AuditListParams) []*models.AuditLog {
		t.Helper()

		params.Limit, params.NoTotal = 7, true

		var all []*models.AuditLog

		for {
			page, err := pg.ListAuditLogs(ctx, params)
			if err != nil {
				t.Fatalf("ListAuditLogs: %v", err)
			}

			all = append(all, page.Logs...)

			if page.Next == nil {
				return all
			}

			params.After = page.Next
		}
	}

	all := walk(models.AuditListParams{})
	if len(all) != 50 {
		t.Fatalf("walk returned %d rows, want 50", len(all))
	}

	seen := map[string]bool{}

	for i, l := range all {
		if seen[l.ID] {
			t.Fatalf("row %s returned twice", l.ID)
		}

		seen[l.ID] = true

		if i > 0 && l.CreatedAt.After(all[i-1].CreatedAt) {
			t.Fatalf("row %d is newer than its predecessor", i)
		}
	}

	since := time.Date(2026, 3, 1, 11, 30, 0, 0, time.UTC)
	until := time.Date(2026, 3, 1, 11, 50, 0, 0, time.UTC)

	// 11:30 (inclusive) .. 11:50 (exclusive): 11:49 down to 11:30 is 20
	// minutes, minus 11:49 (no row: its slot holds the duplicated 11:50), and
	// the two 11:50 rows are out.
	ranged := walk(models.AuditListParams{Since: &since, Until: &until})
	if len(ranged) != 19 {
		t.Errorf("range returned %d rows, want 19", len(ranged))
	}

	for _, l := range ranged {
		if l.CreatedAt.Before(since) || !l.CreatedAt.Before(until) {
			t.Errorf("row at %v outside [%v, %v)", l.CreatedAt, since, until)
		}
	}

	if open := walk(models.AuditListParams{Since: &until}); len(open) != 12 {
		t.Errorf("since-only returned %d rows, want 12", len(open))
	}
}

// TestAuditRepositoryTimeline checks the repository activity query: only that
// repository's entries, only the requested actions, keyset paging visits every
// row once, and the page comes from the (repository_id, created_at, id) index
// without sorting the repository's entries.
func TestAuditRepositoryTimeline(t *testing.T) {
	pg := newQuotaTestDB(t, 4)
	ctx := context.Background()
	db := pg.GetDB()

	var projectID, repoA, repoB string
	if err := db.QueryRowContext(ctx, `INSERT INTO projects (name, slug) VALUES ('acme', 'acme') RETURNING id`).
		Scan(&projectID); err != nil {
		t.Fatalf("insert project: %v", err)
	}

	if err := db.QueryRowContext(
		ctx, `INSERT INTO repositories (name, format, project_id) VALUES ('a', 'raw', $1) RETURNING id`, projectID,
	).Scan(&repoA); err != nil {
		t.Fatalf("insert repository a: %v", err)
	}

	if err := db.QueryRowContext(
		ctx, `INSERT INTO repositories (name, format, project_id) VALUES ('b', 'raw', $1) RETURNING id`, projectID,
	).Scan(&repoB); err != nil {
		t.Fatalf("insert repository b: %v", err)
	}

	// 3000 entries of A (uploads, plus a delete every tenth) and 500 of B, all
	// at distinct seconds except the last 20 of A, which tie.
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_logs (action, repository_id, created_at)
		SELECT CASE WHEN g % 10 = 0 THEN 'artifact.deleted' ELSE 'artifact.uploaded' END, $1::uuid,
			now() - (GREATEST(g, 21) || ' seconds')::interval
		FROM generate_series(1, 3000) g`, repoA); err != nil {
		t.Fatalf("insert A: %v", err)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO audit_logs (action, repository_id, created_at)
		SELECT 'artifact.uploaded', $1::uuid, now() - (g || ' seconds')::interval FROM generate_series(1, 500) g`, repoB); err != nil {
		t.Fatalf("insert B: %v", err)
	}

	if _, err := db.ExecContext(ctx, `ANALYZE audit_logs`); err != nil {
		t.Fatalf("analyze: %v", err)
	}

	list := func(p models.AuditListParams) *models.AuditPage {
		t.Helper()

		p.NoTotal = true

		page, err := pg.ListAuditLogs(ctx, p)
		if err != nil {
			t.Fatalf("ListAuditLogs: %v", err)
		}

		return page
	}

	deletes := list(models.AuditListParams{RepositoryID: repoA, Actions: []string{"artifact.deleted"}, Limit: 500})
	if len(deletes.Logs) != 300 || deletes.Next != nil {
		t.Errorf("deletes = %d rows, next = %v, want 300 and no next", len(deletes.Logs), deletes.Next)
	}

	both := list(models.AuditListParams{RepositoryID: repoA, Actions: []string{"artifact.deleted", "artifact.uploaded"}, Limit: 5000})
	if len(both.Logs) != 3000 {
		t.Errorf("both actions = %d rows, want 3000", len(both.Logs))
	}

	if none := list(models.AuditListParams{RepositoryID: repoA, Actions: []string{"artifact.purged"}, Limit: 10}); len(none.Logs) != 0 {
		t.Errorf("purged = %d rows, want 0", len(none.Logs))
	}

	seen := map[string]bool{}

	var after *models.AuditCursor

	for range 200 {
		page := list(models.AuditListParams{RepositoryID: repoA, Limit: 100, After: after})
		for _, l := range page.Logs {
			if seen[l.ID] {
				t.Fatalf("row %s returned twice", l.ID)
			}

			seen[l.ID] = true
		}

		if page.Next == nil {
			break
		}

		after = page.Next
	}

	if len(seen) != 3000 {
		t.Errorf("paging visited %d rows of repository a, want 3000", len(seen))
	}

	where, args := auditFilterWhere(models.AuditListParams{RepositoryID: repoA})

	plan := explain(t, db, `EXPLAIN SELECT id FROM audit_logs `+where+` ORDER BY created_at DESC, id LIMIT 26`, args...)
	if !strings.Contains(plan, "idx_audit_logs_repository_created") || strings.Contains(plan, "Sort") {
		t.Errorf("plan does not read the page from idx_audit_logs_repository_created:\n%s", plan)
	}
}

// auditProjectFixture is a log in which the project owns two repositories and
// has written nothing lately: the newest entries all belong to others. Some of
// its entries name the project and one of its repositories, and entries share
// their time in groups.
//
// It returns the database and the ids of the project and of one repository.
func auditProjectFixture(t *testing.T, others int) (*PostgresDB, string, string) {
	t.Helper()

	pg := newQuotaTestDB(t, 4)
	db := pg.GetDB()

	projectID := mustScan[string](t, db, `INSERT INTO projects (name, slug) VALUES ('acme', 'acme') RETURNING id`)
	otherID := mustScan[string](t, db, `INSERT INTO projects (name, slug) VALUES ('other', 'other') RETURNING id`)
	insertRepo := `INSERT INTO repositories (name, format, project_id) VALUES ($1, 'raw', $2) RETURNING id`
	repoID := mustScan[string](t, db, insertRepo, "acme-a", projectID)
	second := mustScan[string](t, db, insertRepo, "acme-b", projectID)
	foreign := mustScan[string](t, db, insertRepo, "other-a", otherID)

	mustExec(t, db, `INSERT INTO audit_logs (action, project_id, repository_id, details_json, created_at)
		SELECT CASE g % 4 WHEN 0 THEN 'artifact.uploaded' WHEN 1 THEN 'http.request' WHEN 2 THEN 'project.token_created' ELSE 'project.updated' END,
			CASE WHEN g % 3 <> 1 THEN $1::uuid END,
			CASE g % 3 WHEN 0 THEN NULL WHEN 1 THEN $2::uuid ELSE $3::uuid END,
			jsonb_build_object('actor', 'user' || g % 5),
			now() - interval '30 days' - (g / 4 || ' minutes')::interval
		FROM generate_series(1, 300) g`, projectID, repoID, second)
	mustExec(t, db, `INSERT INTO audit_logs (action, project_id, repository_id, created_at)
		SELECT 'http.request', CASE WHEN g % 2 = 0 THEN $1::uuid END, CASE WHEN g % 3 = 0 THEN $2::uuid END, now() - (g || ' seconds')::interval
		FROM generate_series(1, $3::int) g`, otherID, foreign, others)
	mustExec(t, db, `ANALYZE audit_logs`)
	mustExec(t, db, `ANALYZE repositories`)

	return pg, projectID, repoID
}

// The first page of a project's activity is read from the indexes of its two
// parts and not found by walking the newest entries of everybody.
func TestAuditProjectPageDoesNotWalkTheTable(t *testing.T) {
	pg, projectID, _ := auditProjectFixture(t, 50_000)

	filters, args := auditFilters(models.AuditListParams{ProjectID: projectID})
	query := auditPageQuery(true, filters, len(args)+1, len(args)+2)
	plan := explain(t, pg.GetDB(), "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF) "+query, append(args, 51, 0)...)

	for _, index := range []string{"idx_audit_logs_project_created", "idx_audit_logs_repository_created"} {
		if !strings.Contains(plan, index) {
			t.Errorf("the plan does not use %s", index)
		}
	}

	if strings.Contains(plan, "idx_audit_logs_created_at") || strings.Contains(plan, "Seq Scan on audit_logs") {
		t.Error("the plan walks the whole table")
	}

	if t.Failed() {
		t.Log(plan)
	}
}

// Every page of a project's activity holds the entries, in the order, that the
// plain predicate selects.
func TestAuditProjectPagesMatchThePredicate(t *testing.T) {
	pg, projectID, repoID := auditProjectFixture(t, 500)
	since, until := time.Now().Add(-30*24*time.Hour-50*time.Minute), time.Now().Add(-30*24*time.Hour-10*time.Minute)

	for name, params := range map[string]models.AuditListParams{
		"all":               {},
		"token events hid":  {HideProjectTokenEvents: true},
		"actions":           {Actions: []string{"artifact.uploaded", "http.request"}},
		"action substring":  {Action: "UPLOAD"},
		"actor":             {Actor: "user3"},
		"time range":        {Since: &since, Until: &until},
		"one repository":    {RepositoryID: repoID},
		"everything at all": {Actor: "user", Action: "project", Since: &since, HideProjectTokenEvents: true},
		"nothing":           {Actor: "nobody"},
	} {
		t.Run(name, func(t *testing.T) {
			params.ProjectID = projectID

			where, args := auditFilterWhere(params)

			var want []string
			if err := pg.GetDB().QueryRowContext(t.Context(),
				`SELECT COALESCE(array_agg(id::text ORDER BY created_at DESC, id), '{}') FROM audit_logs `+where, args...,
			).Scan(pgtype.NewMap().SQLScanner(&want)); err != nil {
				t.Fatalf("select by predicate: %v", err)
			}

			for _, limit := range []int{1, 7, 1000} {
				params.Limit = limit

				if got := auditOffsetWalk(t, pg, params, len(want)); !slices.Equal(got, want) {
					t.Errorf("limit %d, offset paging: %d entries, want %d in the same order", limit, len(got), len(want))
				}

				if got := auditKeysetWalk(t, pg, params); !slices.Equal(got, want) {
					t.Errorf("limit %d, keyset paging: %d entries, want %d in the same order", limit, len(got), len(want))
				}
			}
		})
	}
}

// auditOffsetWalk reads every page by offset and checks the total of each.
func auditOffsetWalk(t *testing.T, pg *PostgresDB, params models.AuditListParams, total int) []string {
	t.Helper()

	var ids []string

	for {
		params.Offset = len(ids)

		page, err := pg.ListAuditLogs(t.Context(), params)
		if err != nil {
			t.Fatalf("ListAuditLogs: %v", err)
		}

		if page.Total != total || !page.TotalExact {
			t.Fatalf("offset %d: total = %d (exact %v), want %d", params.Offset, page.Total, page.TotalExact, total)
		}

		for _, l := range page.Logs {
			ids = append(ids, l.ID)
		}

		if page.Next == nil {
			return ids
		}
	}
}

func auditKeysetWalk(t *testing.T, pg *PostgresDB, params models.AuditListParams) []string {
	t.Helper()

	params.NoTotal = true

	var ids []string

	for {
		page, err := pg.ListAuditLogs(t.Context(), params)
		if err != nil {
			t.Fatalf("ListAuditLogs: %v", err)
		}

		for _, l := range page.Logs {
			ids = append(ids, l.ID)
		}

		if page.Next == nil {
			return ids
		}

		params.After = page.Next
	}
}
