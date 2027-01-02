// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
)

// maxChartUnpacked caps the unpacked size of a chart given to trivy, which
// unpacks it in memory, together with that of every packed subchart in it. Trivy
// itself does not: helm before 4.3.3 starts a new limit for each subchart.
const maxChartUnpacked = 256 << 20

// maxChartDepth is how deep packed subcharts may nest, as in helm 4.3.3.
const maxChartDepth = 30

// maxChartFiles is how many templates the summary of a finding names.
const maxChartFiles = 3

var (
	errChartUnread   = errors.New("no stored chart to read")
	errChartTooLarge = errors.New("the unpacked chart exceeds the size limit")
	errChartTooDeep  = errors.New("the subcharts of the chart nest too deep")
	errChartNoResult = errors.New("trivy checked no template of the chart")
)

// ConfigScanned reports whether a scan checks the configuration in the
// package's own file (a Helm chart) instead of looking its name and version up
// in advisories. Only trivy does that.
func ConfigScanned(ecosystem string) bool {
	s, _ := repotype.Lookup(strings.ToLower(ecosystem))

	return s.ConfigScan
}

// trivyConfigOutput is the part of the JSON report of `trivy config` a scan reads.
type trivyConfigOutput struct {
	Results []struct {
		Target            string `json:"Target"`
		Misconfigurations []struct {
			ID         string   `json:"ID"`
			Title      string   `json:"Title"`
			Resolution string   `json:"Resolution"`
			Severity   string   `json:"Severity"`
			PrimaryURL string   `json:"PrimaryURL"`
			References []string `json:"References"`
			Status     string   `json:"Status"`
		} `json:"Misconfigurations"`
	} `json:"Results"`
}

// scanChart runs `trivy config` on the stored chart of pkg. It renders the
// chart with its default values and applies the checks built into the binary,
// so it needs neither the vulnerability database nor the network.
func (s *TrivyScanner) scanChart(ctx context.Context, pkg Package, dir string) ([]models.Vulnerability, error) {
	bin, err := s.tool.lookup()
	if err != nil {
		return nil, newScanError(s.Name(), FailureUnavailable, err)
	}

	if err := s.writeChart(ctx, filepath.Join(dir, "chart.tgz"), pkg.File); err != nil {
		if ctx.Err() != nil {
			return nil, ctxFailure(s.Name(), ctx.Err())
		}

		return nil, newScanError(s.Name(), FailureChart, err)
	}

	stdout, stderr, err := runScanner(ctx, nil, bin, "config", "--format", "json", "--quiet",
		"--misconfig-scanners", "helm", "--skip-check-update", "--skip-version-check", "--cache-dir="+s.tool.cacheDir, dir)
	if err != nil {
		// Run logs the failure: the error carries what trivy printed.
		failure := runFailure(ctx, s.Name(), err, stderr)
		if stderr = strings.TrimSpace(stderr); stderr != "" {
			failure.Err = fmt.Errorf("%w: %s", failure.Err, stderr)
		}

		return nil, failure
	}

	return s.parseTrivyConfig(stdout)
}

// writeChart copies the stored chart to path. A file that is no chart archive,
// or unpacks to too much, is refused.
func (s *TrivyScanner) writeChart(ctx context.Context, path, blob string) error {
	if s.blobs == nil || blob == "" {
		return errChartUnread
	}

	src, err := s.blobs.Get(ctx, blob)
	if err != nil {
		return fmt.Errorf("open the stored chart: %w", err)
	}
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create the chart file: %w", err)
	}
	defer func() { _ = dst.Close() }()

	if err := checkChartSize(io.TeeReader(src, dst), maxChartUnpacked); err != nil {
		return fmt.Errorf("read the stored chart: %w", err)
	}

	if err := dst.Close(); err != nil {
		return fmt.Errorf("write the chart file: %w", err)
	}

	return nil
}

// chartBudget is what a chart and its packed subcharts may still unpack to.
type chartBudget struct {
	stream int64 // bytes out of gzip
	files  int64 // file sizes, which a sparse entry does not show in the stream
}

// chartReader charges what it reads from r to the budget.
type chartReader struct {
	r      io.Reader
	budget *chartBudget
}

func (c chartReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if c.budget.stream -= int64(n); c.budget.stream < 0 {
		return 0, errChartTooLarge
	}

	return n, err //nolint:wrapcheck // io.Reader: io.EOF must stay as it is
}

// checkChartSize reads the chart archive r to its end and refuses it when it
// and its packed subcharts unpack to more than limit bytes.
func checkChartSize(r io.Reader, limit int64) error {
	unpacked, err := walkChart(r, &chartBudget{stream: limit, files: limit}, 0)
	if err != nil {
		return err
	}

	// What follows the end of the tar: the caller copies the whole file.
	if _, err := io.Copy(io.Discard, unpacked); err != nil {
		return fmt.Errorf("read the end of the archive: %w", err)
	}

	return nil
}

// walkChart reads the entries of a chart archive and of the subcharts packed in
// it, and returns the unpacked stream after the last entry. An archive it cannot
// read is refused: trivy might read it.
func walkChart(r io.Reader, budget *chartBudget, depth int) (io.Reader, error) {
	if depth > maxChartDepth {
		return nil, errChartTooDeep
	}

	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("unpack the archive: %w", err)
	}

	unpacked := chartReader{r: gz, budget: budget}
	archive := tar.NewReader(unpacked)

	for {
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return unpacked, nil
		}

		if err != nil {
			return nil, fmt.Errorf("read the archive: %w", err)
		}

		if budget.files -= entry.Size; budget.files < 0 {
			return nil, errChartTooLarge
		}

		if entry.FileInfo().IsDir() || !isPackedSubchart(entry.Name) {
			continue
		}

		if _, err := walkChart(archive, budget, depth+1); err != nil {
			return nil, err
		}
	}
}

// isPackedSubchart reports whether helm unpacks the file of this name in a chart
// archive: charts/<file>.tgz of the chart or of a subchart directory, unless the
// file name starts with "_" or ".".
func isPackedSubchart(name string) bool {
	dir, file := path.Split(path.Clean(strings.ReplaceAll(name, "\\", "/")))

	return path.Base(dir) == "charts" && path.Ext(file) == ".tgz" && !strings.HasPrefix(file, "_") && !strings.HasPrefix(file, ".")
}

// parseTrivyConfig returns one finding per failed check, with the templates it
// failed in. Trivy reports every template it checked, also one without
// findings, and reports none (with exit code 0) for a chart it cannot read or
// render: that is a failed scan, never a chart without findings.
func (s *TrivyScanner) parseTrivyConfig(data []byte) ([]models.Vulnerability, error) {
	var output trivyConfigOutput
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&output); err != nil {
		return nil, newScanError(s.Name(), FailureInvalidOutput, fmt.Errorf("failed to parse trivy output: %w", err))
	}

	if len(output.Results) == 0 {
		return nil, newScanError(s.Name(), FailureChart, errChartNoResult)
	}

	findings := []models.Vulnerability{}
	at := map[string]int{}         // check id → position in findings
	files := map[string][]string{} // check id → templates it failed in

	for _, result := range output.Results {
		_, file, ok := strings.Cut(result.Target, ":") // "chart.tgz:templates/a.yaml"
		if !ok {
			file = result.Target
		}

		for _, m := range result.Misconfigurations {
			if m.Status != "FAIL" {
				continue
			}

			if _, seen := at[m.ID]; !seen {
				at[m.ID] = len(findings)

				refs := m.References
				if m.PrimaryURL != "" && !slices.Contains(refs, m.PrimaryURL) {
					refs = append([]string{m.PrimaryURL}, refs...)
				}

				findings = append(findings, models.Vulnerability{
					ID:         m.ID,
					Summary:    strings.TrimSuffix(strings.TrimSpace(m.Title+": "+m.Resolution), ":"),
					Severity:   mapScannerSeverity(m.Severity, 0),
					References: refs,
				})
			}

			if !slices.Contains(files[m.ID], file) {
				files[m.ID] = append(files[m.ID], file)
			}
		}
	}

	for id, i := range at {
		findings[i].Summary += " (" + chartFiles(files[id]) + ")"
	}

	return findings, nil
}

// chartFiles lists the first templates and counts the others.
func chartFiles(files []string) string {
	if len(files) <= maxChartFiles {
		return strings.Join(files, ", ")
	}

	return fmt.Sprintf("%s and %d more", strings.Join(files[:maxChartFiles], ", "), len(files)-maxChartFiles)
}
