// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package search

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/openartifact/openartifact/internal/database"
)

// MaxSearchResults is the largest match count a search may have; broader
// queries are rejected so cost stays bounded.
const MaxSearchResults = 10000

type SearchResult struct {
	Repository string            `json:"repository"`
	Format     string            `json:"format"`
	Name       string            `json:"name"`
	Version    string            `json:"version"`
	Path       string            `json:"path"`
	SHA256     string            `json:"sha256"`
	Size       int64             `json:"size"`
	CreatedAt  time.Time         `json:"created_at"`
	Metadata   map[string]string `json:"metadata,omitempty"`
	// VersionCount is the number of matching versions of the package; only set
	// by a group=package search.
	VersionCount int `json:"version_count,omitempty"`
}

// RepositoryResult is a repository whose own name matched the query (as
// opposed to SearchResult, which is a package/artifact inside a repository).
type RepositoryResult struct {
	Name        string `json:"name"`
	Format      string `json:"format"`
	Description string `json:"description"`
}

type Executor struct {
	db *sql.DB
}

func NewExecutor(db *sql.DB) *Executor {
	return &Executor{db: db}
}

// Every branch of the search view yields the same columns, in this order: the
// row's identity and sort key (repository_id, created_at, id), the fields shown
// in a result (format, name, version, path; group_id and artifact_id_coord are
// populated only for maven, scope only for npm) and the two locators of its
// size/checksum, blob_id (blobs row) and manifest_image/manifest_digest (docker: the digest and
// size come from the manifest).

// searchBlobJoins resolves a view row's sha256 and size. A row has either a
// blob_id (every format but docker) or a manifest_digest (docker), so the
// COALESCEs pick whichever join matched; rows with neither report ” and 0.
const searchBlobJoins = `LEFT JOIN blobs b ON b.id = %[1]s.blob_id
		LEFT JOIN docker_manifests dm ON dm.repository_id = %[1]s.repository_id AND dm.image = %[1]s.manifest_image
			AND dm.digest = %[1]s.manifest_digest AND dm.deleted_at IS NULL`

const (
	searchSHA256Expr = `COALESCE(b.sha256, regexp_replace(dm.digest, '^sha256:', ''), '')`
	searchSizeExpr   = `COALESCE(b.size_bytes, dm.size, 0)`
)

// narrowSearchView is the union of every format table reduced to
// searchColumns, without touching the blobs table: no row is widened by a join
// until the caller has filtered and paged the union. With flagged each branch
// keeps its flagged rows only: the scans of a docker tag are found by its id and
// by its digest, those of any other row by its id.
func narrowSearchView(flagged bool) string {
	branches := unifiedSearchBranches()
	if flagged {
		branches = []string{
			genericSearchBranch + " AND " + database.FlaggedArtifactPredicate("f.repository_id", "f.id"),
			dockerSearchBranch + " AND " + database.FlaggedTagPredicate("dt"),
		}
	}

	return `(` + strings.Join(branches, "\n\tUNION ALL\n\t") + `)`
}

// searchSource returns the FROM source of the filter's predicates, aliased s,
// and whether the repositories table must be joined as r to evaluate them.
// Only a sha256 prefix needs checksums, so only then is the union enriched
// with them for every row; otherwise the filter, the count and the page
// selection all run on the narrow union and blobs is joined for one page only.
// repositories is joined only for a repo: filter: every row's repository_id
// already references an existing repository and is scoped in SQL to the
// readable set.
func searchSource(filter SearchFilter) (string, bool) {
	joinRepo := len(filter.Repos) > 0

	if filter.SHA256Prefix == "" {
		return narrowSearchView(filter.Flagged), joinRepo
	}

	//nolint:unqueryvet // n.* is the narrow view above: its columns are the fixed, documented search columns
	return `(SELECT n.*, ` + searchSHA256Expr + ` AS sha256, ` + searchSizeExpr + ` AS size
		FROM ` + narrowSearchView(filter.Flagged) + ` AS n ` + fmt.Sprintf(searchBlobJoins, "n") + `)`, joinRepo
}

// genericSearchBranch is every format but docker: one row per live, listed
// package_files row, named after its package (P.name) at its version. The
// listed flag keeps one row per artifact (go: the zip, not the .mod; conan: the
// recipe manifest). group_id/artifact_id_coord are the maven coordinates held in
// packages.attrs and are reported for maven only (sbt keeps the same attrs keys
// but never showed them); scope is npm's. The trigram index of packages.name
// serves the name predicates.
const genericSearchBranch = `SELECT f.repository_id, p.format::text AS format, p.name::text AS name, v.version::text AS version,
			f.created_at, f.id, f.filename::text AS path,
			CASE WHEN p.format = 'maven' THEN p.attrs ->> 'group_id' END::text AS group_id,
			CASE WHEN p.format = 'maven' THEN p.attrs ->> 'artifact_id' END::text AS artifact_id_coord,
			CASE WHEN p.format = 'npm' THEN NULLIF(p.attrs ->> 'scope', '') END::text AS scope,
			f.blob_id::uuid AS blob_id, NULL::text AS manifest_image, NULL::text AS manifest_digest
		FROM package_files f
		JOIN package_versions v ON v.id = f.version_id
		JOIN packages p ON p.id = v.package_id
		WHERE f.deleted_at IS NULL AND f.listed`

// dockerSearchBranch is the one explicit docker special case: docker keeps its
// own tables, a tag is the result and its size/digest come from the manifest.
const dockerSearchBranch = `SELECT dt.repository_id, 'docker'::text AS format, dt.name::text AS name, ''::text AS version,
			dt.created_at, dt.id, ''::text AS path,
			NULL::text AS group_id, NULL::text AS artifact_id_coord, NULL::text AS scope,
			NULL::uuid AS blob_id, dt.image::text AS manifest_image, dt.manifest_digest::text AS manifest_digest
		FROM docker_tags dt WHERE dt.deleted_at IS NULL`

func unifiedSearchBranches() []string {
	return []string{genericSearchBranch, dockerSearchBranch}
}

// CountResults returns how many rows the filter matches (capped at
// MaxSearchResults+1), scoped to the caller's readable repositories. An empty
// readableRepos set (no permission on anything) always yields 0 — it must never
// fall back to counting all rows. SearchPage already returns the count with its
// page; this stands alone for the one case that cannot (a page past the end).
func (e *Executor) CountResults(ctx context.Context, filter SearchFilter, readableRepos map[uuid.UUID]struct{}) (int64, error) {
	return e.countResults(ctx, filter, readableRepos, PageOptions{})
}

// countResults is CountResults for the page shape of opts: with GroupByPackage
// it counts packages instead of rows, except that a match set above
// MaxSearchResults rows is reported by its row count so the caller can reject
// the query exactly as for an ungrouped search.
func (e *Executor) countResults(
	ctx context.Context,
	filter SearchFilter,
	readableRepos map[uuid.UUID]struct{},
	opts PageOptions,
) (int64, error) {
	if len(readableRepos) == 0 {
		return 0, nil
	}

	filter, err := e.planProps(ctx, filter)
	if err != nil {
		return 0, err
	}

	where, readableJoin, args := buildWhereClause(filter, readableRepos)

	source, joinRepo := searchSource(filter)

	// Bounded: callers only need to know whether the count exceeds
	// MaxSearchResults, so counting stops one row past it instead of
	// scanning every matching artifact.
	limit := strconv.Itoa(MaxSearchResults + 1)

	cols := "1"
	if opts.GroupByPackage {
		cols = "s.repository_id, s.format, s.name"
	}

	inner := `SELECT ` + cols + ` FROM ` + source + ` AS s` + repoJoin(joinRepo, readableJoin)
	if where != "" {
		inner += " WHERE " + where
	}

	q := `SELECT COUNT(*) FROM (` + inner + ` LIMIT ` + limit + `) AS c`

	if opts.GroupByPackage {
		q = `WITH m AS MATERIALIZED (` + inner + ` LIMIT ` + limit + `)
	SELECT CASE WHEN (SELECT count(*) FROM m) > ` + strconv.Itoa(MaxSearchResults) + `
		THEN (SELECT count(*) FROM m)
		ELSE (SELECT count(*) FROM (SELECT DISTINCT repository_id, format, name FROM m) AS g) END`
	}

	var count int64
	if err := e.db.QueryRowContext(ctx, q, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count query: %w", err)
	}

	return count, nil
}

// repoJoin renders the joins of a match: the readable-set join of a large
// scope (see whereBuilder.addReadable) and, for repo: filters, repositories.
func repoJoin(join bool, readableJoin string) string {
	if !join {
		return readableJoin
	}

	return readableJoin + " JOIN repositories r ON r.id = s.repository_id AND r.deleted_at IS NULL"
}

// Search runs the filter scoped to readableRepos. Repo scoping is enforced
// twice: at the SQL level (repository_id = ANY($n)) and again in Go after
// scanning, so a caller with no readable repositories always gets an empty
// result set even if the SQL-level filter were ever bypassed or misapplied.
//
// The query is staged: the page (best match first, then newest, id as final
// tiebreak so paging is stable; see relevanceExpr) is selected from the narrow
// union, and only those rows are joined to repositories (name) and blobs
// (sha256, size).
func (e *Executor) Search(
	ctx context.Context,
	filter SearchFilter,
	limit, offset int,
	readableRepos map[uuid.UUID]struct{},
) ([]SearchResult, error) {
	results, _, err := e.runSearch(ctx, filter, limit, offset, readableRepos, false, PageOptions{})

	return results, err
}

// PageOptions shapes the page SearchPage returns.
type PageOptions struct {
	// GroupByPackage returns one row per package (repository, format, name):
	// its latest version. Offset and total then count packages. A match set
	// above MaxSearchResults rows is still reported as too broad: the returned
	// total is then the capped row count, not a package count.
	GroupByPackage bool
}

// SearchPage is Search plus the number of matches, from one scan of the union.
// The matches are read once, capped at MaxSearchResults+1 rows (a total above
// MaxSearchResults is only ever used to reject the query), and both the page
// and the count come from that set; a count query beside a page query would
// scan the union twice. When the total exceeds MaxSearchResults the returned
// page is an arbitrary slice of the capped set and must be discarded by the
// caller. A page past the last match carries no row to read the total from, so
// that one case asks for it separately. The page is ranked only while the
// total is within the cap.
func (e *Executor) SearchPage(
	ctx context.Context,
	filter SearchFilter,
	opts PageOptions,
	limit, offset int,
	readableRepos map[uuid.UUID]struct{},
) ([]SearchResult, int64, error) {
	if len(readableRepos) > 0 {
		var err error
		if filter, err = e.planProps(ctx, filter); err != nil { // once, for the page and the count
			return nil, 0, err
		}
	}

	results, total, err := e.runSearch(ctx, filter, limit, offset, readableRepos, true, opts)
	if err != nil {
		return nil, 0, err
	}

	if len(results) == 0 && offset > 0 && len(readableRepos) > 0 {
		total, err = e.countResults(ctx, filter, readableRepos, opts)
		if err != nil {
			return nil, 0, err
		}
	}

	return results, total, nil
}

// buildSearchQuery renders the staged page query and its arguments; see Search.
func buildSearchQuery(
	filter SearchFilter,
	limit, offset int,
	readableRepos map[uuid.UUID]struct{},
	capped bool,
	opts PageOptions,
) (string, []any) {
	where, readableJoin, args := buildWhereClause(filter, readableRepos)

	// The capped paths rank the matched rows as they come out of the match
	// (only when the set is within the cap: above it the page is discarded),
	// the uncapped one ranks while matching.
	nameCol, rankIf := "s.name", ""
	if capped {
		nameCol, rankIf = "name", fmt.Sprintf("count(*) OVER () <= %d", MaxSearchResults)
	}

	rank := packageRanking(nameCol, relevanceTerm(filter), len(args)+1, rankIf)
	args = append(args, rank.args...)

	limitN := len(args) + 1
	offsetN := len(args) + 2
	args = append(args, limit, offset)

	source, joinRepo := searchSource(filter)

	const (
		// The columns of a match, unqualified: as the capped CTEs expose them.
		matchColumns = `repository_id, format, name, version, created_at, id, path,
			group_id, artifact_id_coord, scope, blob_id, manifest_image, manifest_digest`
		// The same columns qualified by the union alias, as the uncapped path reads them.
		sourceColumns = `s.repository_id, s.format, s.name, s.version, s.created_at, s.id, s.path,
			s.group_id, s.artifact_id_coord, s.scope, s.blob_id, s.manifest_image, s.manifest_digest`
	)

	matches := fmt.Sprintf(`FROM %s AS s%s
		%s`, source, repoJoin(joinRepo, readableJoin), whereClause(where))

	var pageCTE, totalExpr string

	// Only the grouped page counts the versions of a package.
	versionCountExpr := "0::bigint"

	switch {
	case capped && opts.GroupByPackage:
		// One row per package, its latest version; the window count then counts
		// packages. Above the cap nothing is grouped or ranked (that would sort
		// and regex-match thousands of rows to build a page that is discarded):
		// an arbitrary slice of the capped rows stands in, and every row of it
		// carries the capped row count, which is how the caller sees that the
		// query is too broad.
		pageCTE = fmt.Sprintf(`WITH matched AS MATERIALIZED (
		SELECT %[1]s, count(*) OVER () AS matched_total%[9]s
		FROM (SELECT %[2]s %[3]s LIMIT %[4]d) AS capped
	), latest AS (
		SELECT DISTINCT ON (repository_id, format, name) %[1]s%[10]s
		FROM matched
		WHERE matched_total <= %[7]d
		ORDER BY repository_id, format, name, created_at DESC, id
	), counts AS (
		SELECT repository_id, format, name, count(DISTINCT version) AS version_count
		FROM matched
		WHERE matched_total <= %[7]d
		GROUP BY repository_id, format, name
	), page AS (
		(SELECT %[1]s, %[8]s AS relevance, count(*) OVER () AS total, version_count
		FROM latest JOIN counts USING (repository_id, format, name)
		ORDER BY relevance, created_at DESC, id
		LIMIT $%[5]d OFFSET $%[6]d)
		UNION ALL
		(SELECT %[1]s, 0::int AS relevance, matched_total AS total, 0::bigint AS version_count
		FROM matched
		WHERE matched_total > %[7]d
		LIMIT $%[5]d)
	)`, matchColumns, sourceColumns, matches, MaxSearchResults+1, limitN, offsetN, MaxSearchResults, rank.expr, rank.cols, rank.names)
		totalExpr, versionCountExpr = "p.total", "p.version_count"
	case capped:
		// The window count is evaluated before ORDER BY/LIMIT, over the capped
		// set; above the cap the rows are not ranked, as above.
		pageCTE = fmt.Sprintf(`WITH matched AS MATERIALIZED (
		SELECT %[1]s, count(*) OVER () AS matched_total%[9]s
		FROM (SELECT %[2]s %[3]s LIMIT %[4]d) AS capped
	), page AS (
		SELECT %[1]s,
			CASE WHEN matched_total > %[7]d THEN 0::int ELSE %[8]s END AS relevance,
			matched_total AS total
		FROM matched
		ORDER BY relevance, created_at DESC, id
		LIMIT $%[5]d OFFSET $%[6]d
	)`, matchColumns, sourceColumns, matches, MaxSearchResults+1, limitN, offsetN, MaxSearchResults, rank.expr, rank.cols)
		totalExpr = "p.total"
	default:
		// The rank columns come from a subquery of their own, fenced by
		// OFFSET 0: inlined, their expressions would be evaluated again at
		// every use in the rank.
		from := matches
		if rank.cols != "" {
			from = fmt.Sprintf("FROM (SELECT %s%s %s OFFSET 0) AS s", sourceColumns, rank.cols, matches)
		}

		pageCTE = fmt.Sprintf(`WITH page AS (
		SELECT %s, %s AS relevance
		%s
		ORDER BY relevance, s.created_at DESC, s.id
		LIMIT $%d OFFSET $%d
	)`, sourceColumns, rank.expr, from, limitN, offsetN)
		totalExpr = "0::bigint"
	}

	q := fmt.Sprintf(`%s
	SELECT
		p.repository_id,
		r.name AS repository,
		p.format,
		p.name,
		p.version,
		p.path,
		%s AS sha256,
		%s AS size,
		p.created_at,
		p.group_id,
		p.artifact_id_coord,
		p.scope,
		%s AS total,
		%s AS version_count
	FROM page AS p
	JOIN repositories r ON r.id = p.repository_id AND r.deleted_at IS NULL
	%s
	ORDER BY p.relevance, p.created_at DESC, p.id`,
		pageCTE,
		searchSHA256Expr,
		searchSizeExpr,
		totalExpr,
		versionCountExpr,
		fmt.Sprintf(searchBlobJoins, "p"),
	)

	return q, args
}

// runSearch builds and runs the staged page query. With capped the page is
// taken from the at most MaxSearchResults+1 matching rows and every returned
// row carries their count; otherwise the page is the best-ranked rows of all
// matches and the count is 0. opts.GroupByPackage requires capped.
func (e *Executor) runSearch(
	ctx context.Context,
	filter SearchFilter,
	limit, offset int,
	readableRepos map[uuid.UUID]struct{},
	capped bool,
	opts PageOptions,
) ([]SearchResult, int64, error) {
	if len(readableRepos) == 0 {
		return nil, 0, nil
	}

	filter, err := e.planProps(ctx, filter)
	if err != nil {
		return nil, 0, err
	}

	q, args := buildSearchQuery(filter, limit, offset, readableRepos, capped, opts)

	rows, err := e.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("search query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var (
		results []SearchResult
		total   int64
	)

	for rows.Next() {
		var (
			repoIDRaw  string
			sr         SearchResult
			groupID    sql.NullString
			artifactID sql.NullString
			scope      sql.NullString
		)

		if err := rows.Scan(&repoIDRaw, &sr.Repository, &sr.Format, &sr.Name, &sr.Version,
			&sr.Path, &sr.SHA256, &sr.Size, &sr.CreatedAt, &groupID, &artifactID, &scope, &total, &sr.VersionCount); err != nil {
			return nil, 0, fmt.Errorf("scan search result: %w", err)
		}

		repoID, err := uuid.Parse(repoIDRaw)
		if err != nil {
			continue
		}

		if _, ok := readableRepos[repoID]; !ok {
			continue
		}

		sr.Metadata = map[string]string{}
		if groupID.Valid {
			sr.Metadata["groupId"] = groupID.String
		}

		if artifactID.Valid {
			sr.Metadata["artifactId"] = artifactID.String
		}

		if scope.Valid {
			sr.Metadata["scope"] = scope.String
		}

		results = append(results, sr)
	}

	return results, total, rows.Err()
}

// SearchRepositories returns the repositories themselves whose name matches the
// filter (case-insensitive substring, so "ui-kit" finds "ui-kit", "my-ui-kit-lib"
// and "ui-kit-docs"), best match first (exact name, prefix, substring; see
// relevanceExpr), then by name. The package-oriented terms of the filter
// apply to repositories as follows: name:/free text match the repository name,
// format: matches the repository format, repo: the repository name exactly.
// sha256:, flagged and prop identify artifacts, never a repository, so they yield no repositories.
// Like Search, the result is scoped to readableRepos in SQL and again in Go.
func (e *Executor) SearchRepositories(
	ctx context.Context,
	filter SearchFilter,
	limit, offset int,
	readableRepos map[uuid.UUID]struct{},
) ([]RepositoryResult, error) {
	if len(readableRepos) == 0 || filter.SHA256Prefix != "" || filter.Flagged || len(filter.Props) > 0 {
		return nil, nil
	}

	var b whereBuilder

	b.addNameMatch("r.name", filter)

	if len(filter.Formats) > 0 {
		b.addIn("r.format", filter.Formats)
	}

	if len(filter.Repos) > 0 {
		b.addIn("r.name", filter.Repos)
	}

	b.addReadable("r.id", readableRepos)

	rank, rankArgs := relevanceExpr("r.name", relevanceTerm(filter), len(b.args)+1)
	b.args = append(b.args, rankArgs...)

	limitN := len(b.args) + 1
	b.args = append(b.args, limit, offset)

	andWhere := ""
	if w := b.String(); w != "" {
		andWhere = " AND " + w
	}

	//nolint:gosec // G201: the predicate is built from constant fragments and $n placeholders only; every user value is a bound argument
	q := fmt.Sprintf(`SELECT r.id, r.name, r.format, COALESCE(r.description, '')
	FROM repositories r%s
	WHERE r.deleted_at IS NULL%s
	ORDER BY %s, r.name, r.id
	LIMIT $%d OFFSET $%d`, b.join, andWhere, rank, limitN, limitN+1)

	rows, err := e.db.QueryContext(ctx, q, b.args...)
	if err != nil {
		return nil, fmt.Errorf("repository search query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []RepositoryResult

	for rows.Next() {
		var (
			repoIDRaw string
			rr        RepositoryResult
		)

		if err := rows.Scan(&repoIDRaw, &rr.Name, &rr.Format, &rr.Description); err != nil {
			return nil, fmt.Errorf("scan repository result: %w", err)
		}

		repoID, err := uuid.Parse(repoIDRaw)
		if err != nil {
			continue
		}

		if _, ok := readableRepos[repoID]; !ok {
			continue
		}

		results = append(results, rr)
	}

	return results, rows.Err()
}

// relevanceTerm is the text results are ranked against: the name: qualifier if
// given, else the free text. Empty means nothing to rank by (a format:, repo: or
// sha256: only query).
func relevanceTerm(filter SearchFilter) string {
	if filter.Name != "" {
		return filter.Name
	}

	return filter.FreeText
}

// relevanceExpr returns a SQL expression ranking nameExpr against term, lowest
// first: 0 exact (case-insensitive) match, 1 prefix, 2 any other substring
// match. Without a term every row ranks 0, leaving the caller's recency
// tie-break in charge. It ranks repository names; packageRanking is the
// package counterpart.
//
// The expression binds two arguments starting at placeholder firstArg: the
// escaped term and the escaped term as a prefix pattern, returned as args.
func relevanceExpr(nameExpr, term string, firstArg int) (string, []any) {
	if term == "" {
		// Cast: a bare integer in ORDER BY is a column position, not a constant.
		return "0::int", nil
	}

	exact, prefix := fmt.Sprintf("$%d", firstArg), fmt.Sprintf("$%d", firstArg+1)
	escaped := escapeLike(term)

	return "CASE WHEN " + nameExpr + " ILIKE " + exact + " THEN 0 WHEN " + nameExpr + " ILIKE " + prefix + " THEN 1 ELSE 2 END",
		[]any{escaped, escaped + "%"}
}

// ranking is the SQL of a relevance rank: cols are select-list items (each
// led by a comma) that compute the rank's inputs, names the same columns to
// carry them through another select, expr the rank over those columns, and
// args the arguments they bind.
type ranking struct {
	cols  string
	names string
	expr  string
	args  []any
}

// packageRanking ranks a package name like relevanceExpr ranks a repository
// name (0 exact case-insensitive match, 1 prefix, 2 any other substring match)
// except that the last "/" or ":" segment of a qualified name counts as the
// name itself: "lodash" is an exact match for "@scope/lodash" and for
// "org.acme:lodash", the way a user types the artifact rather than the
// coordinate. Without a term every row ranks 0.
//
// It runs once per matching row, so it is built to be cheap. The lowered
// term lt, the lowered name ln and its segment tl are computed once per row,
// as columns, and compared with = and starts_with (ILIKE would lower the name
// and the pattern again for every comparison). The segment is cut out with a
// regular expression only for names that contain a separator; for the others
// tl is NULL, which makes the segment tests NULL (not true) and leaves the
// whole-name tests, the segment being the name.
//
// nameExpr is the name column of the select the columns go in; rankIf, when
// not empty, is a condition that rows must meet to be ranked: for the others
// the columns are NULL, the work skipped (the caller does not read their
// rank). The only argument, at placeholder firstArg, is the unescaped term.
func packageRanking(nameExpr, term string, firstArg int, rankIf string) ranking {
	if term == "" {
		return ranking{expr: "0::int"}
	}

	lt := fmt.Sprintf("lower($%d::text)", firstArg)
	ln := "lower(" + nameExpr + ")"
	separated := "strpos(" + nameExpr + ", '/') > 0 OR strpos(" + nameExpr + ", ':') > 0"
	tl := "CASE WHEN " + separated + " THEN substring(" + ln + ` from '[^/:]*$') END`

	if rankIf != "" {
		lt = "CASE WHEN " + rankIf + " THEN " + lt + " END"
		ln = "CASE WHEN " + rankIf + " THEN " + ln + " END"
		tl = "CASE WHEN (" + rankIf + ") AND (" + separated + ") THEN substring(lower(" + nameExpr + `) from '[^/:]*$') END`
	}

	return ranking{
		cols:  ",\n\t\t" + lt + " AS lt, " + ln + " AS ln, " + tl + " AS tl",
		names: ", lt, ln, tl",
		expr:  "CASE WHEN ln = lt OR tl = lt THEN 0 WHEN starts_with(ln, lt) OR starts_with(tl, lt) THEN 1 ELSE 2 END",
		args:  []any{term},
	}
}

func whereClause(where string) string {
	if where == "" {
		return ""
	}

	return "WHERE " + where
}

// whereBuilder accumulates AND-ed predicates and their positional arguments,
// so the package and repository queries share the same filter semantics.
type whereBuilder struct {
	clauses []string
	args    []any
	join    string // joins a large readable scope, set by addReadable
}

// add appends a predicate whose single %d is replaced by the placeholder
// number of arg.
func (b *whereBuilder) add(clause string, arg any) {
	b.clauses = append(b.clauses, fmt.Sprintf(clause, len(b.args)+1))
	b.args = append(b.args, arg)
}

// rowsOfRefs is the SQL of the search row ids that artifact_refs rows stand for:
// the package_files row or docker tag of the same repository whose id the ref's
// artifact_path holds (the id the web UI and oa use; a docker tag keeps its id when
// it is pushed again). from yields the refs as ar and where selects among them. Only
// artifact paths shaped like a UUID are cast, so ids written by external tools never
// reach the cast.
func rowsOfRefs(from, where string) string {
	branch := func(table string) string {
		return fmt.Sprintf(`SELECT t.id FROM %[1]s
		JOIN %[2]s t ON t.id = CASE WHEN ar.artifact_path ~ '%[3]s' THEN ar.artifact_path::uuid END
			AND t.repository_id = ar.repository_id
		WHERE %[4]s`, from, table, uuidPattern, where)
	}

	return branch("package_files") + "\n\t\tUNION ALL\n\t\t" + branch("docker_tags")
}

// matchedArtifacts is the SQL of the search row ids that carry the property bound to
// $k=$v.
func matchedArtifacts(k, v int) string {
	return rowsOfRefs(`artifact_properties ap JOIN artifact_refs ar ON ar.id = ap.artifact_ref_id`,
		fmt.Sprintf(`ap.key = $%d AND ap.value = $%d`, k, v))
}

// aiTagsLower is the lower-cased tags array of an ai_results row aliased air, the
// expression idx_ai_results_tags_lower indexes (migration 030). The index only serves
// a probe written exactly like this.
const aiTagsLower = `lower(air.tags::text)::jsonb`

// aiTaggedArtifacts is the SQL of the search row ids whose AI analysis has the tag
// bound to $t, compared case-insensitively and as a whole (a tag "web" is not
// found by "we"). One scan job per artifact and scan type is kept ("ai", no
// scanner), so there is no later analysis to look past; and since only a completed
// analysis writes tags (a pending, processing or failed one keeps those of the last
// completed run, see UpsertAIAnalysis) the status needs no test: the tags are
// always those of the latest completed analysis.
func aiTaggedArtifacts(t int) string {
	return rowsOfRefs(`ai_results air
		JOIN scan_jobs sj ON sj.id = air.scan_job_id AND sj.scan_type = 'ai'
		JOIN artifact_refs ar ON ar.id = sj.artifact_ref_id`,
		fmt.Sprintf(`%s @> jsonb_build_array(lower($%d::text))`, aiTagsLower, t))
}

// addFreeText appends the predicate of the free text: a case-insensitive substring
// of the package name, or the whole text equal to a tag of the artifact's AI
// analysis (aiTaggedArtifacts). The tag ids are collected once, as an array, and
// pushed into every branch of the search source, like addPropByID, so the name
// and the tag side can both use their indexes.
func (b *whereBuilder) addFreeText(nameExpr, text string) {
	if text == "" {
		return
	}

	b.args = append(b.args, "%"+escapeLike(text)+"%", text)
	b.clauses = append(b.clauses, fmt.Sprintf(`(%s ILIKE $%d OR s.id = ANY (ARRAY(SELECT m.id FROM (%s) m)))`,
		nameExpr, len(b.args)-1, aiTaggedArtifacts(len(b.args))))
}

// addPropByID applies a property filter with few matches: the matching row ids are
// collected once, as an array, and the array is pushed into every branch of the
// search source, so package_files and docker_tags are probed by primary key.
// (Postgres cannot push a join into the UNION ALL, so a semi-join would read every
// file.)
func (b *whereBuilder) addPropByID(key, value string) {
	b.args = append(b.args, key, value)
	b.clauses = append(b.clauses, `s.id = ANY (ARRAY(SELECT m.id FROM (`+matchedArtifacts(len(b.args)-1, len(b.args))+`) m))`)
}

// addPropExists applies a property filter with many matches as a correlated EXISTS,
// which the planner can stop early (the search is capped) or run only for the rows the
// other filters leave; a semi-join would first collect and de-duplicate every match.
// Measured on 300k tagged files: all of them tagged, 49 ms against 853 ms for the
// semi-join; with a selective name as well, 0.5 ms against 3.8 ms; 5,000 tagged,
// 59 ms against 103 ms. The probe uses artifact_refs (repository_id, artifact_path)
// and idx_artifact_properties_ref_id.
func (b *whereBuilder) addPropExists(key, value string) {
	b.args = append(b.args, key, value)
	b.clauses = append(b.clauses, fmt.Sprintf(`EXISTS (SELECT 1 FROM artifact_refs ar
		JOIN artifact_properties ap ON ap.artifact_ref_id = ar.id
		WHERE ar.repository_id = s.repository_id AND ar.artifact_path = s.id::text
		AND ap.key = $%d AND ap.value = $%d)`, len(b.args)-1, len(b.args)))
}

// uuidPattern matches the lowercase text form of a UUID, as uuid::text renders it,
// so both property shapes agree (artifact_refs.artifact_path holds
// the package_files or docker_tags id the web UI stores properties under, among
// other ids).
const uuidPattern = `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`

// addIn appends "expr IN ($n, ...)" over vals.
func (b *whereBuilder) addIn(expr string, vals []string) {
	placeholders := make([]string, len(vals))

	for i, v := range vals {
		placeholders[i] = fmt.Sprintf("$%d", len(b.args)+1)
		b.args = append(b.args, v)
	}

	b.clauses = append(b.clauses, fmt.Sprintf("%s IN (%s)", expr, strings.Join(placeholders, ",")))
}

// addNameMatch appends the substring predicates for the name: filter and the
// free-text terms against nameExpr. Matching is case-insensitive and literal:
// LIKE metacharacters in the query ('_', '%') never act as wildcards, so
// "ui_kit" does not match "ui-kit".
func (b *whereBuilder) addNameMatch(nameExpr string, filter SearchFilter) {
	for _, term := range []string{filter.Name, filter.FreeText} {
		if term != "" {
			b.add(nameExpr+" ILIKE $%d", "%"+escapeLike(term)+"%")
		}
	}
}

// readableJoinThreshold is the readable-set size above which the scope is a
// join rather than an ANY predicate. The planner prices a constant array
// element by element against the statistics of every table of the search view
// (about 5µs per id: ~10ms at 2000 repositories, ~50ms at 10000), but below
// this size that is cheap and it picks the repository_id index lookups that
// beat a join for a small scope.
//
//nolint:gochecknoglobals // a tunable constant; only the equivalence test reassigns it, to run one set through both forms
var readableJoinThreshold = 1000

// addReadable restricts repoIDExpr to the caller's readable repositories: an
// `= ANY($n::uuid[])` predicate for a small set, and for a large one a join
// over unnest($n::uuid[]) (b.join), which the planner prices as one function
// scan instead of one comparison per id. The set holds distinct ids, so the
// join never duplicates a row and both forms select the same rows.
func (b *whereBuilder) addReadable(repoIDExpr string, readableRepos map[uuid.UUID]struct{}) {
	idStrs := make([]string, 0, len(readableRepos))
	for id := range readableRepos {
		idStrs = append(idStrs, id.String())
	}

	arr := "{" + strings.Join(idStrs, ",") + "}"

	if len(readableRepos) <= readableJoinThreshold {
		b.add(repoIDExpr+" = ANY($%d::uuid[])", arr)

		return
	}

	b.args = append(b.args, arr)
	b.join = fmt.Sprintf(" JOIN unnest($%d::uuid[]) AS ru(id) ON ru.id = %s", len(b.args), repoIDExpr)
}

func (b *whereBuilder) String() string {
	return strings.Join(b.clauses, " AND ")
}

// likeEscaper is built once: a Replacer is safe for concurrent use and costs
// kilobytes to construct, which every search would otherwise pay per term.
//
//nolint:gochecknoglobals // immutable, built once
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// escapeLike escapes LIKE/ILIKE metacharacters so user input matches literally.
func escapeLike(s string) string {
	return likeEscaper.Replace(s)
}

// buildWhereClause returns the filter predicate (the flagged filter excepted,
// which searchSource applies) for both CountResults and
// Search, the join that scopes a large readable set (empty otherwise; see
// whereBuilder.addReadable) and the positional arguments of both.
// readableRepos must be non-empty (callers short-circuit before calling this)
// — its keys are always applied as an explicit repository_id scope so a caller
// can never see rows from a repository they can't read.
func buildWhereClause(filter SearchFilter, readableRepos map[uuid.UUID]struct{}) (string, string, []any) {
	var b whereBuilder

	// The name: qualifier matches names only; free text also matches the AI tags.
	b.addNameMatch("s.name", SearchFilter{Name: filter.Name})
	b.addFreeText("s.name", filter.FreeText)

	if filter.SHA256Prefix != "" {
		b.add("s.sha256 LIKE $%d", escapeLike(filter.SHA256Prefix)+"%")
	}

	if len(filter.Formats) > 0 {
		b.addIn("s.format", filter.Formats)
	}

	if len(filter.Repos) > 0 {
		b.addIn("r.name", filter.Repos)
	}

	b.addReadable("s.repository_id", readableRepos)

	// Property filters match the id the web UI and oa store properties under: the
	// package_files id of the generic branch, the docker_tags id of the docker branch
	// (the id of a tag's row in the package listing).
	if len(filter.Props) > 0 {
		for i, raw := range filter.Props {
			key, value, _ := splitProp(raw) // validated by CheckPropFilters
			if i < len(filter.propByID) && filter.propByID[i] {
				b.addPropByID(key, value)
			} else {
				b.addPropExists(key, value)
			}
		}
	}

	return b.String(), b.join, b.args
}
