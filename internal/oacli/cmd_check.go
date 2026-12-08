// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/openartifact/openartifact/pkg/lockfile"
)

const (
	// checkBatch is the most package versions one availability request carries
	// (the server's limit).
	checkBatch = 1000
	// maxLockfileBytes bounds the lockfile oa check reads.
	maxLockfileBytes = 64 << 20

	statusAvailable = "available"
	statusHeld      = "held"
	statusNotFound  = "not_found"
	statusUnknown   = "unknown"

	// Values of checkReport.Vulnerabilities.
	vulnsChecked     = "checked"
	vulnsUnavailable = "unavailable"
)

var (
	errCheckLockfile      = errors.New("--lockfile is required")
	errLockfileSize       = fmt.Errorf("lockfile larger than %d MiB", maxLockfileBytes>>20)
	errCheckResponse      = errors.New("unexpected availability response")
	errCheckUnknownStatus = errors.New("unexpected availability response: unknown status (a newer server? update oa)")
	errNoDev              = errors.New("--no-dev: the lockfile does not record which dependencies are development-only")
	// errNoFetch: a CRAN proxy lists no versions, so the check answers unknown for
	// what it proxies whatever it has cached; warming it would change nothing.
	errNoFetch = errors.New("--fetch: a CRAN proxy cannot tell which versions its upstream has, " +
		"so fetching changes no answer; check without --fetch")
)

// checkReason is one reason of an availability result.
type checkReason struct {
	Source string `json:"source"`
	Detail string `json:"detail"`
	Until  string `json:"until,omitempty"`
	RuleID string `json:"rule_id,omitempty"`
}

// checkResult is the server's verdict on one package version.
type checkResult struct {
	Package     string        `json:"package"`
	Version     string        `json:"version"`
	Status      string        `json:"status"`
	Repository  string        `json:"repository"`
	Available   bool          `json:"available"`
	Reasons     []checkReason `json:"reasons"`
	MinAge      string        `json:"min_age,omitempty"`
	PublishedAt string        `json:"published_at,omitempty"`
	Dev         bool          `json:"dev,omitempty"`
	// RequiredBy names the locked packages that depend on this one; empty for a
	// direct dependency. It comes from the lockfile, not from the server.
	RequiredBy []string `json:"required_by,omitempty"`
	// Vulnerabilities are the advisories of the server's OSV mirror that affect
	// the version (--vulnerabilities).
	Vulnerabilities []checkAdvisory `json:"vulnerabilities,omitempty"`
}

// checkAdvisory is an advisory that affects a dependency.
type checkAdvisory struct {
	ID       string   `json:"id"`
	Aliases  []string `json:"aliases,omitempty"`
	Severity string   `json:"severity"`
	Summary  string   `json:"summary,omitempty"`
	FixedIn  string   `json:"fixed_in,omitempty"`
}

// checkQuery is one package version of an availability request: only what the
// server reads.
type checkQuery struct {
	Package string `json:"package"`
	Version string `json:"version"`
}

// fetchSummary reports --fetch: how many packages' metadata was requested and
// how many requests did not answer 200.
type fetchSummary struct {
	Packages int `json:"packages"`
	Failed   int `json:"failed"`
}

// checkReport is what `oa check` prints with --format json.
type checkReport struct {
	Repository string `json:"repository"`
	Lockfile   string `json:"lockfile"`
	Kind       string `json:"kind"`
	// Graph is false when the lockfile does not record which package requires
	// which (a pylock.toml of uv export or pip lock): an empty required_by then
	// says nothing.
	Graph   bool           `json:"dependency_graph"`
	Summary map[string]int `json:"summary"`
	Fetched *fetchSummary  `json:"fetched,omitempty"`
	// Vulnerabilities is "checked" or "unavailable" (the server did not match the
	// dependencies against its OSV mirror) with --vulnerabilities, absent
	// otherwise; Vulnerable counts the dependencies an advisory affects.
	Vulnerabilities string        `json:"vulnerabilities,omitempty"`
	Vulnerable      int           `json:"vulnerable,omitempty"`
	Results         []checkResult `json:"results"`
}

func newCheckCmd(a *app) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "check <repo> --lockfile FILE",
		Short: "Check a lockfile's dependencies against a repository before installing",
		Long: "Read the package versions a lockfile pins (composer.lock, package-lock.json, npm-shrinkwrap.json, " +
			"pnpm-lock.yaml, yarn.lock, poetry.lock, uv.lock, pylock.toml, Cargo.lock, Gemfile.lock, packages.lock.json, go.sum, " +
			"Package.resolved, pubspec.lock, renv.lock or Podfile.lock) " +
			"and ask " +
			"the repository, usually the group your package manager uses, whether it will serve each of them: available, " +
			"held (by a curation rule, the minimum age, a quarantine or the license policy, with the reason), not_found (no such " +
			"version; also a package the upstream of a proxy answered 404 or 410 for, which the proxy remembers) or " +
			"unknown (a proxy that has not cached the package's metadata yet and has no such answer). Local, linked, bundled and git or file " +
			"dependencies are skipped. REQUIRED BY lists the locked packages that require a dependency (\"-\" when none does, " +
			"so the project requires it itself); a package the project also requires directly is not marked as such, and a " +
			"pylock.toml that lists no dependencies (uv export, pip lock), a go.sum, a Package.resolved, a pubspec.lock or an " +
			"renv.lock of renv before 1.0 has no REQUIRED BY column. " +
			"Reading needs read access on the repository.\n\n" +
			"A proxy only knows the packages it has fetched, so on a fresh proxy most answers are unknown. --fetch first " +
			"requests each package's metadata through the repository, as the package manager would, so the proxies " +
			"behind it fetch and cache it from their upstreams, and remember an upstream's 404 or 410 as not_found; then it " +
			"checks. The server itself never asks an upstream, so one it cannot reach leaves a dependency unknown. " +
			"A CRAN proxy cannot tell which versions its " +
			"upstream has, so --fetch refuses a renv.lock.\n\n" +
			"--vulnerabilities also lists the dependencies an advisory of the server's local OSV mirror affects, with the " +
			"highest severity and the versions that fix them. The mirror covers cargo, go, maven, npm, nuget, pypi and " +
			"rubygems; for another format, or a server whose mirror is off, the dependencies are reported as not checked.\n\n" +
			"The exit status is 1 when a dependency is held or not found (or unknown, with --fail-on-unknown; or affected " +
			"by an advisory or not checked for vulnerabilities, with --fail-on-vulnerable) and 0 " +
			"otherwise; the result is printed either way (--format json for every dependency).",
		Example: "  oa check php --lockfile composer.lock\n  oa check npm-all --lockfile package-lock.json --no-dev\n" +
			"  oa check php --lockfile composer.lock --fetch\n  oa check pypi-all --lockfile uv.lock --no-dev\n" +
			"  oa check gems --lockfile Gemfile.lock\n  oa check npm-all --lockfile package-lock.json --fail-on-vulnerable",
		Args:              usageArgs(1, 1),
		ValidArgsFunction: positional(a.repoNames()),
	}

	path := cmd.Flags().
		String("lockfile", "", "Lockfile to check: composer.lock, package-lock.json, npm-shrinkwrap.json, pnpm-lock.yaml, "+
			"yarn.lock, poetry.lock, uv.lock, pylock.toml, Cargo.lock, Gemfile.lock, packages.lock.json, go.sum, Package.resolved, "+
			"pubspec.lock, renv.lock or Podfile.lock")
	noDev := cmd.Flags().Bool("no-dev", false,
		"Skip the dependencies the lockfile marks as development only "+
			"(not with yarn.lock, Cargo.lock, Gemfile.lock, packages.lock.json, pylock.toml, go.sum, Package.resolved, renv.lock, "+
			"Podfile.lock or a poetry.lock of Poetry 1.5 to 1.8)")
	failUnknown := cmd.Flags().Bool("fail-on-unknown", false, "Exit 1 also when the repository cannot tell (unknown)")
	fetch := cmd.Flags().Bool("fetch", false, "First request each package's metadata through the repository, so its proxies cache it")
	vulns := cmd.Flags().Bool("vulnerabilities", false, "Also list the dependencies an advisory of the server's local OSV mirror affects")
	failVulnerable := cmd.Flags().Bool("fail-on-vulnerable", false,
		"Exit 1 also when an advisory affects a dependency, or when the server cannot check (implies --vulnerabilities)")

	flagValues(cmd, "lockfile", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return []string{"lock", "locked", "json", "yaml"}, cobra.ShellCompDirectiveFilterFileExt
	})

	cmd.RunE = func(c *cobra.Command, args []string) error {
		if *path == "" {
			return errCheckLockfile
		}

		opts := checkOptions{noDev: *noDev, fetch: *fetch, vulnerabilities: *vulns || *failVulnerable}

		report, err := runCheck(c.Context(), newCIAPI(a.client), args[0], *path, opts)
		if err != nil {
			return err
		}

		ciPrint(a.outFmt, report, report.text())

		if report.Summary[statusHeld]+report.Summary[statusNotFound] > 0 || (*failUnknown && report.Summary[statusUnknown] > 0) ||
			(*failVulnerable && len(report.Results) > 0 && (report.Vulnerable > 0 || report.Vulnerabilities != vulnsChecked)) {
			return exitWith(1)
		}

		return nil
	}

	return cmd
}

// checkOptions are the flags of oa check that shape the run.
type checkOptions struct {
	noDev           bool
	fetch           bool
	vulnerabilities bool
}

// runCheck parses the lockfile and asks repo about its dependencies, at most
// checkBatch per request; with fetch it first warms the repository's proxies.
func runCheck(ctx context.Context, api *ciAPI, repo, path string, opts checkOptions) (checkReport, error) {
	kind, err := lockfile.KindOf(path)
	if err != nil {
		return checkReport{}, err
	}

	data, err := readLockfile(path)
	if err != nil {
		return checkReport{}, err
	}

	if opts.noDev && !lockfile.DevRecorded(kind, data) {
		return checkReport{}, fmt.Errorf("%w: %s", errNoDev, path)
	}

	if opts.fetch && kind == lockfile.CRAN {
		return checkReport{}, fmt.Errorf("%w: %s", errNoFetch, path)
	}

	deps, err := lockfile.Parse(kind, data)
	if err != nil {
		return checkReport{}, fmt.Errorf("%s: %w", path, err)
	}

	report := checkReport{
		Repository: repo, Lockfile: path, Kind: string(kind), Graph: lockfile.GraphRecorded(kind, data),
		Summary: map[string]int{statusAvailable: 0, statusHeld: 0, statusNotFound: 0, statusUnknown: 0},
		Results: []checkResult{},
	}

	var queries []lockfile.Dep

	for _, d := range deps {
		if !opts.noDev || !d.Dev {
			queries = append(queries, d)
		}
	}

	if ctx == nil {
		ctx = context.Background()
	}

	if opts.fetch {
		report.Fetched = warmMetadata(ctx, api, repo, kind, queries)
	}

	for start := 0; start < len(queries); start += checkBatch {
		chunk := queries[start:min(start+checkBatch, len(queries))]

		var out struct {
			Results         []checkResult `json:"results"`
			Vulnerabilities string        `json:"vulnerabilities"`
		}

		body := map[string]any{"packages": checkQueries(chunk)}
		if opts.vulnerabilities {
			body["vulnerabilities"] = true
		}

		if err := api.call(ctx, http.MethodPost, repoPath(repo, "availability"), body, &out); err != nil {
			return checkReport{}, err
		}

		// A server that did not check (an older one ignores the field) must not
		// pass as "nothing vulnerable"; one unchecked request leaves the whole
		// report unchecked.
		if opts.vulnerabilities && (report.Vulnerabilities == "" || report.Vulnerabilities == vulnsChecked) {
			report.Vulnerabilities = vulnsUnavailable
			if out.Vulnerabilities == vulnsChecked {
				report.Vulnerabilities = vulnsChecked
			}
		}

		if len(out.Results) != len(chunk) {
			return checkReport{}, fmt.Errorf("%w: %d results for %d dependencies", errCheckResponse, len(out.Results), len(chunk))
		}

		for i, r := range out.Results {
			// The server answers one result per entry, in request order.
			if r.Package != chunk[i].Name || r.Version != chunk[i].Version {
				return checkReport{}, fmt.Errorf("%w: result %d is %s %s, want %s %s",
					errCheckResponse, start+i, r.Package, r.Version, chunk[i].Name, chunk[i].Version)
			}

			// A status this oa does not know must not pass as "nothing held".
			if _, known := report.Summary[r.Status]; !known {
				return checkReport{}, fmt.Errorf("%w: %q for %s %s", errCheckUnknownStatus, r.Status, r.Package, r.Version)
			}

			r.Dev, r.RequiredBy = chunk[i].Dev, chunk[i].RequiredBy
			report.Summary[r.Status]++
			report.Results = append(report.Results, r)
		}
	}

	report.countVulnerable()

	return report, nil
}

// countVulnerable sets Vulnerable; when the server did not check every request,
// no result keeps advisories: a partial answer would read as "the rest is clean".
func (r *checkReport) countVulnerable() {
	for i := range r.Results {
		if r.Vulnerabilities != vulnsChecked {
			r.Results[i].Vulnerabilities = nil
		} else if len(r.Results[i].Vulnerabilities) > 0 {
			r.Vulnerable++
		}
	}
}

// checkQueries is the request body of deps: the package and version only.
func checkQueries(deps []lockfile.Dep) []checkQuery {
	out := make([]checkQuery, len(deps))
	for i, d := range deps {
		out[i] = checkQuery{Package: d.Name, Version: d.Version}
	}

	return out
}

// readLockfile reads path, refusing a file over maxLockfileBytes.
func readLockfile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read lockfile: %w", err)
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxLockfileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read lockfile: %w", err)
	}

	if len(data) > maxLockfileBytes {
		return nil, errLockfileSize
	}

	return data, nil
}

// text is the table of the dependencies that are not available, a summary and,
// with --vulnerabilities, the table of the vulnerable ones.
func (r checkReport) text() string {
	var b strings.Builder

	if r.Fetched != nil {
		fmt.Fprintf(&b, "Fetched the metadata of %d packages through %s", r.Fetched.Packages, r.Repository)
		if r.Fetched.Failed > 0 {
			fmt.Fprintf(&b, " (%d did not answer 200)", r.Fetched.Failed)
		}

		b.WriteString(".\n\n")
	}

	r.writeAvailability(&b)
	r.writeVulnerabilities(&b)

	return b.String()
}

// writeAvailability writes the table of the dependencies that are not
// available, and a summary.
func (r checkReport) writeAvailability(b *strings.Builder) {
	total := len(r.Results)

	if total == 0 {
		fmt.Fprintf(b, "No registry dependencies to check in %s.", r.Lockfile)
		return
	}

	if r.Summary[statusAvailable] == total {
		fmt.Fprintf(b, "All %s of %s are available from %s.", dependencies(total), r.Lockfile, r.Repository)
		return
	}

	w := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)

	if r.Graph {
		_, _ = fmt.Fprintln(w, "STATUS\tPACKAGE\tVERSION\tFROM\tREQUIRED BY\tREASON")
	} else {
		_, _ = fmt.Fprintln(w, "STATUS\tPACKAGE\tVERSION\tFROM\tREASON")
	}

	for _, res := range r.Results {
		if res.Status == statusAvailable {
			continue
		}

		if r.Graph {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", res.Status, printable(res.Package), printable(res.Version),
				printable(res.Repository), printable(requiredByLine(res.RequiredBy)), printable(reasonLine(res.Reasons)))
		} else {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", res.Status, printable(res.Package), printable(res.Version),
				printable(res.Repository), printable(reasonLine(res.Reasons)))
		}
	}

	_ = w.Flush()

	fmt.Fprintf(b, "\n%s: %d available, %d held, %d not found, %d unknown.", dependencies(total),
		r.Summary[statusAvailable], r.Summary[statusHeld], r.Summary[statusNotFound], r.Summary[statusUnknown])

	if !r.Graph {
		fmt.Fprintf(b, "\n%s does not record which package requires which, so what pulls a dependency in is not shown.", r.Lockfile)
	}
}

// writeVulnerabilities writes, when vulnerabilities were asked for, the table
// of the dependencies the advisories of the server's OSV mirror affect, or why
// they were not checked.
func (r checkReport) writeVulnerabilities(b *strings.Builder) {
	switch {
	case r.Vulnerabilities == "" || len(r.Results) == 0:
		return
	case r.Vulnerabilities != vulnsChecked:
		b.WriteString("\n\nVulnerabilities were not checked: the server's OSV mirror is off, does not cover this format " +
			"or has not finished importing it.")

		return
	case r.Vulnerable == 0:
		b.WriteString("\n\nNo dependency is affected by an advisory of the server's OSV mirror.")
		return
	}

	b.WriteString("\n\n")

	w := tabwriter.NewWriter(b, 0, 0, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "SEVERITY\tPACKAGE\tVERSION\tADVISORIES\tFIXED IN")

	for _, res := range r.Results {
		if len(res.Vulnerabilities) == 0 {
			continue
		}

		var ids, fixed []string

		for _, v := range res.Vulnerabilities {
			ids = append(ids, v.ID)

			if v.FixedIn != "" && !slices.Contains(fixed, v.FixedIn) {
				fixed = append(fixed, v.FixedIn)
			}
		}

		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", highestSeverity(res.Vulnerabilities), printable(res.Package),
			printable(res.Version), printable(shortList(ids)), printable(shortList(fixed)))
	}

	_ = w.Flush()

	fmt.Fprintf(b, "\n%d of %s affected by advisories of the server's OSV mirror.", r.Vulnerable, dependencies(len(r.Results)))
}

// severityRank orders the severities of an advisory, most severe last.
//
//nolint:gochecknoglobals // constant table
var severityRank = map[string]int{"LOW": 1, "MEDIUM": 2, "HIGH": 3, "CRITICAL": 4}

// highestSeverity is the most severe severity of advisories, UNKNOWN when none
// states a known one.
func highestSeverity(advisories []checkAdvisory) string {
	best := "UNKNOWN"

	for _, v := range advisories {
		if severityRank[v.Severity] > severityRank[best] {
			best = v.Severity
		}
	}

	return best
}

// printable is s with every control and invisible formatting character (an
// escape sequence, a bidirectional override) replaced: names and reasons come
// from the lockfile, the upstream and the rules, and must not drive the
// terminal or redraw a line of the table. JSON output escapes them itself.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == unicode.ReplacementChar {
			return '?'
		}

		return r
	}, s)
}

// requiredByLine is the locked packages that pull a dependency in, up to three
// and how many more; "-" when no locked package requires it. The lockfile does
// not say whether the project also requires a package itself, so a list does
// not mean the dependency is only indirect.
func requiredByLine(by []string) string { return shortList(by) }

// shortList is up to three items and how many more; "-" when there are none.
func shortList(items []string) string {
	const shown = 3

	switch {
	case len(items) == 0:
		return "-"
	case len(items) <= shown:
		return strings.Join(items, ", ")
	default:
		return strings.Join(items[:shown], ", ") + fmt.Sprintf(" +%d more", len(items)-shown)
	}
}

// dependencies is "1 dependency" or "n dependencies".
func dependencies(n int) string {
	if n == 1 {
		return "1 dependency"
	}

	return fmt.Sprintf("%d dependencies", n)
}

// reasonLine is the first reason of a result, with when a minimum-age hold ends.
func reasonLine(reasons []checkReason) string {
	if len(reasons) == 0 {
		return ""
	}

	r := reasons[0]

	line := r.Detail
	if r.Until != "" {
		line += " (until " + r.Until + ")"
	}

	if len(reasons) > 1 {
		line += fmt.Sprintf(" (+%d more)", len(reasons)-1)
	}

	return strings.Join(strings.Fields(line), " ")
}
