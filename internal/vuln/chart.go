// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/repotype"
)

// maxChartUnpacked caps the unpacked size of a chart given to trivy, which
// unpacks it in memory.
const maxChartUnpacked = 256 << 20

// maxChartFiles is how many templates the summary of a finding names.
const maxChartFiles = 3

var (
	errChartUnread   = errors.New("no stored chart to read")
	errChartTooLarge = errors.New("the unpacked chart exceeds the size limit")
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

// writeChart copies the stored chart to path. A file that is no gzip archive,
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

	unpacked, err := gzip.NewReader(io.TeeReader(src, dst))
	if err != nil {
		return fmt.Errorf("read the stored chart: %w", err)
	}

	n, err := io.Copy(io.Discard, io.LimitReader(unpacked, maxChartUnpacked+1))
	if err != nil {
		return fmt.Errorf("read the stored chart: %w", err)
	}

	if n > maxChartUnpacked {
		return errChartTooLarge
	}

	if err := dst.Close(); err != nil {
		return fmt.Errorf("write the chart file: %w", err)
	}

	return nil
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
