// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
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

// chartTgz packs files, given as name and content in turn, as a chart archive.
func chartTgz(t *testing.T, files ...string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	w := tar.NewWriter(gz)

	for i := 0; i < len(files); i += 2 {
		if err := w.WriteHeader(&tar.Header{Name: files[i], Mode: 0o644, Size: int64(len(files[i+1]))}); err != nil {
			t.Fatal(err)
		}

		if _, err := io.WriteString(w, files[i+1]); err != nil {
			t.Fatal(err)
		}
	}

	if err := errors.Join(w.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

// The script fails unless it gets the stored chart, so a pass shows the file
// reached trivy. The registry has no vulnerability database: none is needed.
func scanChartWith(t *testing.T, report string, stored []byte, file string) Outcome {
	t.Helper()
	installFakeScanner(t, "trivy", `for dir; do :; done
[ "$1" = config ] && [ "$(tar -xzOf "$dir/chart.tgz" app/Chart.yaml)" = "the chart" ] || { echo "no such chart" >&2; exit 9; }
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
		chartTgz(t, "app/Chart.yaml", "the chart"), "chart")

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
	out := scanChartWith(t, `{"Results":[{"Target":"chart.tgz:templates/a.yaml"}]}`, chartTgz(t, "app/Chart.yaml", "the chart"), "chart")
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
		{"nothing checked", `{"SchemaVersion":2}`, chartTgz(t, "app/Chart.yaml", "the chart"), "chart", FailureChart},
		{"not JSON", "oops", chartTgz(t, "app/Chart.yaml", "the chart"), "chart", FailureInvalidOutput},
		{"trivy fails", clean, chartTgz(t, "app/Chart.yaml", "another chart"), "chart", FailureExecution},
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

// Trivy gives every packed subchart a size limit of its own, so the one on the
// chart has to cover them all.
func TestCheckChartSize(t *testing.T) {
	const limit = 1 << 20

	half := strings.Repeat("0", limit/2)
	sub := string(chartTgz(t, "sub/values.yaml", half))
	small := string(chartTgz(t, "sub/Chart.yaml", "name: sub"))

	nested := func(levels int) []byte {
		chart := chartTgz(t, "sub/Chart.yaml", "name: sub")
		for range levels {
			chart = chartTgz(t, "app/charts/sub.tgz", string(chart))
		}

		return chart
	}

	for _, tt := range []struct {
		name  string
		chart []byte
		want  error
	}{
		{"fits", chartTgz(t, "app/Chart.yaml", "name: app", "app/charts/a.tgz", sub), nil},
		{"too large itself", chartTgz(t, "app/a", half, "app/b", half), errChartTooLarge},
		{"subcharts too large together", chartTgz(t, "app/charts/a.tgz", sub, "app/charts/b.tgz", sub), errChartTooLarge},
		{"in a subchart directory", chartTgz(t, "app/a", half, "app/charts/dir/charts/b.tgz", sub), errChartTooLarge},
		{"in a packed subchart", chartTgz(t, "app/a", half, "app/charts/b.tgz", string(chartTgz(t, "b/charts/c.tgz", sub))), errChartTooLarge},
		{"backslashes", chartTgz(t, "app/a", half, `app\charts\b.tgz`, sub), errChartTooLarge},
		{"files helm does not unpack", chartTgz(t, "app/a", half, "app/files/b.tgz", sub, "app/charts/._b.tgz", "not an archive"), nil},
		{"unreadable subchart", chartTgz(t, "app/charts/a.tgz", "not an archive"), gzip.ErrHeader},
		{"deepest nesting", nested(maxChartDepth), nil},
		{"nested too deep", nested(maxChartDepth + 1), errChartTooDeep},
		{"small subcharts", chartTgz(t, "app/charts/a.tgz", small, "app/charts/b.tgz", small), nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := bytes.NewReader(tt.chart)
			if err := checkChartSize(r, limit); !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}

			if tt.want == nil && r.Len() != 0 {
				t.Errorf("%d bytes of the chart were not read", r.Len())
			}
		})
	}
}

// The holes of a sparse file take no space in the archive but do in memory.
func TestCheckChartSize_SparseFile(t *testing.T) {
	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)

	// An old GNU sparse header without data: 1 GiB, all of it a hole.
	archive := make([]byte, 3*512) // the header and the two empty blocks that end a tar
	header := archive[:512]
	copy(header, "app/values.yaml")
	copy(header[100:], "0000644\x00")
	copy(header[124:], "00000000000\x00")
	copy(header[136:], "00000000000\x00")
	copy(header[148:], "        ")
	header[156] = tar.TypeGNUSparse
	copy(header[257:], "ustar  \x00")
	copy(header[386:], "10000000000\x0000000000000\x00")
	copy(header[483:], "10000000000\x00")

	sum := 0
	for _, b := range header {
		sum += int(b)
	}

	copy(header[148:], fmt.Sprintf("%06o\x00 ", sum))

	if _, err := gz.Write(archive); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	if err := checkChartSize(&buf, 64<<10); !errors.Is(err, errChartTooLarge) {
		t.Errorf("error = %v, want %v", err, errChartTooLarge)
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
