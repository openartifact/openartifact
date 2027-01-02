// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"testing"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
)

// namedHolds answers PackageVersionHolds from the stored versions of batchStore.
type namedHolds struct{ *batchStore }

func (s namedHolds) PackageVersionHolds(_ context.Context, repoID, pkg, version string) (models.VersionHolds, error) {
	return s.stored[repoID][models.NameVersion{Name: pkg, Version: version}], nil
}

// TestAvailabilityOfHostedNameInAnySpelling: a hosted repository stores the
// names of some formats folded, so a name spelled as the client or a lockfile
// writes it finds the stored package: in the single check, in the batch, and for
// the "hosted wins" rule of a group with a proxy that lists the same version.
func TestAvailabilityOfHostedNameInAnySpelling(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		format, stored, asked string
		found                 bool
	}{
		{"nuget", "acme.core", "Acme.Core", true},
		{"pypi", "typing-extensions", "typing_extensions", true},
		{"pypi", "pyyaml", "PyYAML", true},
		{"cargo", "serde", "Serde", true},
		{"swift", "mona.linkedlist", "mona.LinkedList", true},
		{"npm", "jsonstream", "JSONStream", false},
	} {
		t.Run(tc.format+" "+tc.asked, func(t *testing.T) {
			t.Parallel()

			hosted := &models.Repository{ID: "h", Name: "hosted", Format: tc.format, RepoType: "hosted"}
			upstream := &models.Repository{ID: "p", Name: "upstream", Format: tc.format, RepoType: "proxy"}
			all := &models.Repository{ID: "g", Name: "all", Format: tc.format, RepoType: "group"}

			st := namedHolds{&batchStore{
				members: map[string][]*models.Repository{"g": {upstream, hosted}},
				stored: map[string]map[models.NameVersion]models.VersionHolds{
					"h": {{Name: tc.stored, Version: "1.2.0"}: {Quarantined: true}},
				},
			}}
			cache := &batchCache{versions: map[string]map[string][]proxy.DatedVersion{"p": {tc.asked: {{Version: "1.2.0"}}}}}

			single, err := ExplainAvailability(t.Context(), st, cache, hosted, tc.asked, "1.2.0")
			if err != nil {
				t.Fatal(err)
			}

			if single.Available == tc.found {
				t.Errorf("single check: available = %v, want the hold to be found: %v", single.Available, tc.found)
			}

			wantHosted, wantGroup := StatusHeld+" hosted", StatusHeld+" hosted"
			if !tc.found {
				wantHosted, wantGroup = StatusNotFound+" hosted", StatusAvailable+" upstream"
			}

			for repo, want := range map[*models.Repository]string{hosted: wantHosted, all: wantGroup} {
				got, err := ExplainAvailabilityBatch(t.Context(), st, cache, repo,
					[]responses.AvailabilityQuery{{Package: tc.asked, Version: "1.2.0"}}, readable)
				if err != nil {
					t.Fatal(err)
				}

				if res := got.Results[0]; res.Status+" "+res.Repository != want || res.Package != tc.asked {
					t.Errorf("%s: %s in %s = %s %s, want %s", repo.Name, tc.asked, res.Package, res.Status, res.Repository, want)
				}
			}
		})
	}
}
