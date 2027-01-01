// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/pkg/logger"
)

// chartBlobs serves one stored file under the key "chart".
type chartBlobs []byte

var errNoBlob = errors.New("no such blob")

func (b chartBlobs) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if key != "chart" {
		return nil, errNoBlob
	}

	return io.NopCloser(bytes.NewReader(b)), nil
}

func gzipped(t *testing.T, content string) []byte {
	t.Helper()

	var buf bytes.Buffer

	w := gzip.NewWriter(&buf)
	if _, err := io.WriteString(w, content); err != nil {
		t.Fatal(err)
	}

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// The script fails unless it gets the stored chart, so a pass shows the file
// reached trivy. The registry has no vulnerability database: none is needed.
func scanChartWith(t *testing.T, report string, stored []byte, file string) Outcome {
	t.Helper()
	installFakeScanner(t, "trivy", `for dir; do :; done
[ "$1" = config ] && [ "$(gzip -dc "$dir/chart.tgz")" = "the chart" ] || { echo "no such chart" >&2; exit 9; }
cat <<'END'
`+report+`
END`)

	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	backend := NewRegistry(log, Options{CacheDir: t.TempDir()}).WithBlobs(chartBlobs(stored)).Backend("trivy")

	return Run(context.Background(), log, []ScannerBackend{backend},
		Package{Name: "app", Version: "1.0.0", Ecosystem: "helm", File: file})
}

func TestTrivyChart_Findings(t *testing.T) {
	out := scanChartWith(t, `{"Results":[
{"Target":"chart.tgz:templates/a.yaml","Misconfigurations":[
 {"ID":"KSV-0017","Title":"Privileged","Resolution":"Set privileged to false.","Severity":"HIGH","PrimaryURL":"https://x/17","References":["https://y"],"Status":"FAIL"},
 {"ID":"KSV-0017","Title":"Privileged","Severity":"HIGH","Status":"FAIL"},
 {"ID":"KSV-0001","Title":"Passed","Severity":"HIGH","Status":"PASS"},
 {"ID":"KSV-0011","Title":"CPU not limited","Severity":"LOW","Status":"FAIL"}]},
{"Target":"chart.tgz:templates/b.yaml","Misconfigurations":[{"ID":"KSV-0017","Severity":"HIGH","Status":"FAIL"}]},
{"Target":"chart.tgz:templates/c.yaml","Misconfigurations":[{"ID":"KSV-0017","Severity":"HIGH","Status":"FAIL"}]},
{"Target":"chart.tgz:templates/d.yaml","Misconfigurations":[{"ID":"KSV-0017","Severity":"HIGH","Status":"FAIL"}]}]}`,
		gzipped(t, "the chart"), "chart")

	if out.Status != StatusCompleted || len(out.Vulnerabilities) != 2 {
		t.Fatalf("status = %s (%s), findings = %+v", out.Status, out.PublicError(), out.Vulnerabilities)
	}

	first, second := out.Vulnerabilities[0], out.Vulnerabilities[1]
	if want := "Privileged: Set privileged to false. (templates/a.yaml, templates/b.yaml, templates/c.yaml and 1 more)"; first.Summary != want {
		t.Errorf("summary = %q, want %q", first.Summary, want)
	}

	if first.ID != "KSV-0017" || first.Severity != "HIGH" || !slices.Equal(first.References, []string{"https://x/17", "https://y"}) {
		t.Errorf("finding = %+v", first)
	}

	if want := "CPU not limited (templates/a.yaml)"; second.Summary != want {
		t.Errorf("summary = %q, want %q", second.Summary, want)
	}
}

func TestTrivyChart_Clean(t *testing.T) {
	out := scanChartWith(t, `{"Results":[{"Target":"chart.tgz:templates/a.yaml"}]}`, gzipped(t, "the chart"), "chart")
	if out.Status != StatusCompleted || len(out.Vulnerabilities) != 0 {
		t.Errorf("status = %s (%s), findings = %+v; want a clean scan", out.Status, out.PublicError(), out.Vulnerabilities)
	}
}

// Trivy exits with 0 and reports nothing for a chart it cannot read or render;
// that, like a chart that cannot be handed to it, must never look clean.
func TestTrivyChart_Failures(t *testing.T) {
	const clean = `{"Results":[{"Target":"chart.tgz:templates/a.yaml"}]}`

	for _, tt := range []struct {
		name, report string
		stored       []byte
		file         string
		want         FailureKind
	}{
		{"nothing checked", `{"SchemaVersion":2}`, gzipped(t, "the chart"), "chart", FailureChart},
		{"not JSON", "oops", gzipped(t, "the chart"), "chart", FailureInvalidOutput},
		{"trivy fails", clean, gzipped(t, "another chart"), "chart", FailureExecution},
		{"not an archive", clean, []byte("plain text"), "chart", FailureChart},
		{"file gone", clean, nil, "missing", FailureChart},
		{"no file named", clean, nil, "", FailureChart},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := scanChartWith(t, tt.report, tt.stored, tt.file)
			if out.Status != StatusFailed || len(out.Failures) != 1 || out.Failures[0].Kind != tt.want {
				t.Errorf("status = %s, failures = %v; want %s", out.Status, out.Failures, tt.want)
			}

			if tt.want == FailureExecution &&
				(!strings.Contains(out.Failures[0].Error(), "no such chart") || strings.Contains(out.PublicError(), "no such chart")) {
				t.Errorf("error = %v, public = %q; want trivy's stderr in the error only", out.Failures[0], out.PublicError())
			}
		})
	}
}

func TestConfigScan_OnlyTrivy(t *testing.T) {
	for _, tt := range []struct {
		name, scanner string
		want          bool
	}{
		{"trivy checks charts", "trivy", true},
		{"osv does not", "osv", false},
		{"grype does not", "grype", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := SupportsEcosystem(tt.scanner, "Helm"); got != tt.want {
				t.Errorf("%s supports helm = %v, want %v", tt.scanner, got, tt.want)
			}
		})
	}

	if got := ScannersFor([]string{"grype", "osv", "trivy"}, Package{Ecosystem: "helm"}); !slices.Equal(got, []string{"trivy"}) {
		t.Errorf("scanners = %s, want trivy", strings.Join(got, ","))
	}
}
