// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package osv

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// record is the subset of an OSV record (OSV schema 1.x) the mirror keeps.
type record struct {
	ID        string          `json:"id"`
	Modified  time.Time       `json:"modified"`
	Published *time.Time      `json:"published"`
	Withdrawn *time.Time      `json:"withdrawn"`
	Aliases   []string        `json:"aliases"`
	Upstream  []string        `json:"upstream"`
	Summary   string          `json:"summary"`
	Details   string          `json:"details"`
	Severity  json.RawMessage `json:"severity"`
	Affected  []struct {
		Package struct {
			Ecosystem string `json:"ecosystem"`
			Name      string `json:"name"`
		} `json:"package"`
		Ranges   json.RawMessage `json:"ranges"`
		Versions []string        `json:"versions"`
	} `json:"affected"`
	References []struct {
		URL string `json:"url"`
	} `json:"references"`
	DatabaseSpecific struct {
		Severity string   `json:"severity"`
		CWEIDs   []string `json:"cwe_ids"`
	} `json:"database_specific"`
}

var errNoRecordID = errors.New("record has no id")

// maxRefs bounds the references kept per advisory.
const maxRefs = 50

// Aliases returns the other names of the vulnerability a record describes. An
// Alpine record ("ALPINE-CVE-...") states its CVE as "upstream", not as an
// alias; without it the findings of the scanners, which name the CVE, would not
// be recognised as one.
func Aliases(id string, aliases, upstream []string) []string {
	if !strings.HasPrefix(id, "ALPINE-") || len(upstream) == 0 {
		return aliases
	}

	return slices.Concat(aliases, upstream)
}

// AdvisorySummary uses the publisher's summary when present. For records such as
// distro CVE entries that carry only details, keep a bounded, whitespace-normalized
// excerpt rather than discarding the advisory description. Existing stored scans
// can still be read via their references; no missing detail is invented.
func AdvisorySummary(summary, details string) string {
	if summary = strings.TrimSpace(summary); summary != "" {
		return summary
	}

	const maxRunes = 512
	text := make([]rune, 0, maxRunes)
	for word := range strings.FieldsSeq(details) {
		if len(text) > 0 {
			if len(text) == maxRunes {
				return strings.TrimSpace(string(text[:maxRunes-1])) + "…"
			}
			text = append(text, ' ')
		}

		for _, r := range word {
			if len(text) == maxRunes {
				return strings.TrimSpace(string(text[:maxRunes-1])) + "…"
			}
			text = append(text, r)
		}
	}

	return string(text)
}

// ParseRecord decodes one OSV record. Only the affected packages of the wanted
// ecosystems are kept, with their names normalized for matching. wanted maps
// an OSV ecosystem name to true; "Alpine" keeps every "Alpine:v<release>".
func ParseRecord(raw []byte, wanted map[string]bool) (*models.OSVAdvisory, error) {
	var rec record
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("decode osv record: %w", err)
	}

	if rec.ID == "" {
		return nil, errNoRecordID
	}

	adv := &models.OSVAdvisory{
		ID: rec.ID,
		// The database keeps microseconds; a finer time would compare as newer
		// than its own stored copy.
		Modified:   rec.Modified.Truncate(time.Microsecond),
		Published:  rec.Published,
		Withdrawn:  rec.Withdrawn,
		Summary:    AdvisorySummary(rec.Summary, rec.Details),
		Severity:   rec.Severity,
		DBSeverity: rec.DatabaseSpecific.Severity,
		CWEIDs:     rec.DatabaseSpecific.CWEIDs,
	}

	for _, alias := range Aliases(rec.ID, rec.Aliases, rec.Upstream) {
		if alias != "" && alias != rec.ID {
			adv.Aliases = append(adv.Aliases, alias)
		}
	}

	for _, ref := range rec.References {
		if ref.URL != "" && len(adv.Refs) < maxRefs {
			adv.Refs = append(adv.Refs, ref.URL)
		}
	}

	for _, a := range rec.Affected {
		if !wanted[BaseEcosystem(a.Package.Ecosystem)] || a.Package.Name == "" {
			continue
		}

		adv.Affected = append(adv.Affected, models.OSVAffected{
			Ecosystem: a.Package.Ecosystem,
			Name:      a.Package.Name,
			NameNorm:  NormalizeName(a.Package.Ecosystem, a.Package.Name),
			Ranges:    a.Ranges,
			Versions:  a.Versions,
		})
	}

	return adv, nil
}
