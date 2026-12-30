// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"context"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

type evrDB struct {
	GeneratorStore

	comps []*models.Component
}

func (d evrDB) SearchComponents(context.Context, string, database.ComponentListOptions) ([]*models.Component, int, error) {
	return d.comps, len(d.comps), nil
}

func (d evrDB) GetRepoComponentBlob(_ context.Context, _, id string) (*models.ComponentBlob, error) {
	for _, c := range d.comps {
		if c.ID == id {
			return &models.ComponentBlob{Format: c.Format, Name: c.Name, Version: c.Version, Release: c.Release, Epoch: c.Epoch}, nil
		}
	}

	return nil, nil
}

func TestRPMFixedVersionsComparedByRelease(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"

	rpm := func(release string, epoch int) *models.Component {
		return &models.Component{ID: id, Format: "rpm", Name: "curl", Version: "7.61.1", Release: release, Epoch: epoch}
	}

	tests := []struct {
		name    string
		id      string
		rows    []*models.Component
		fixedIn string
		fixed   bool
	}{
		{"older release by row id", id, []*models.Component{rpm("22.el8", 0)}, "0:7.61.1-25.el8_7.1", false},
		{"fixed release by row id", id, []*models.Component{rpm("25.el8_7.1", 0)}, "0:7.61.1-25.el8_7.1", true},
		{"older release by name and version", "curl@7.61.1", []*models.Component{rpm("22.el8", 0)}, "7.61.1-25.el8_7.1", false},
		{"newer release by name and version", "curl@7.61.1", []*models.Component{rpm("30.el8", 0)}, "7.61.1-25.el8_7.1", true},
		{"several releases", "curl@7.61.1", []*models.Component{rpm("30.el8", 0), rpm("22.el8", 0)}, "7.61.1-25.el8", false},
		{"older epoch", id, []*models.Component{rpm("30.el8", 0)}, "1:7.61.1-25.el8", false},
		{"one fix per line with epoch", id, []*models.Component{rpm("30.el8", 1)}, "1:7.61.1-25.el8, 1:8.0.0-1.el8", true},
		{"release unknown", "curl@7.61.1", nil, "7.61.1-25.el8", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := &Generator{db: evrDB{comps: tc.rows}}
			in := newInput("rpm", tc.id, nil)

			if _, err := g.identify(context.Background(), "repo", in); err != nil {
				t.Fatal(err)
			}

			if err := g.loadHash(context.Background(), "repo", in); err != nil {
				t.Fatal(err)
			}

			got := in.finding(models.Vulnerability{ID: "CVE-2026-1", FixedIn: tc.fixedIn}, time.Time{})
			if (got.Status == models.VEXFixed) != tc.fixed {
				t.Fatalf("status = %s for %s fixed in %s", got.Status, in.installedVersion(), tc.fixedIn)
			}
		})
	}
}

func TestFixedByAnyAcrossEpochs(t *testing.T) {
	tests := []struct {
		format, version, fixedIn string
		fixed                    bool
	}{
		{"rpm", "1:1.0-1", "1:1.0-2, 0:1.0-1", false},
		{"pacman", "1:1.0-1", "1:1.0-2, 1.0-1", false},
		{"deb", "1:1.0-1", "1:1.0-2, 1.0-1", false},
		{"rpm", "1:7.61.1-30.el8", "7.61.1-25.el8", true},
		{"rpm", "1:7.61.1-30.el8", "7.61.1-25.el8, 7.61.1-20.el8", true},
		{"rpm", "1:2.0.1-1", "1:2.1-1, 0:2.0.1-5", true},
	}

	for _, tc := range tests {
		if got := fixedByAny(tc.format, tc.version, tc.fixedIn); got != tc.fixed {
			t.Errorf("fixedByAny(%s, %s, %q) = %v, want %v", tc.format, tc.version, tc.fixedIn, got, tc.fixed)
		}
	}
}
