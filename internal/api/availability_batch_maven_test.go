// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/curation"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/proxy"
)

// TestAvailabilityBatchMaven: a maven proxy, alone or in a group, answers from
// its cached version list and cached POMs.
func TestAvailabilityBatchMaven(t *testing.T) {
	central := &models.Repository{ID: "m-p", Name: "central", Format: "maven", RepoType: "proxy", CurationMode: "denylist"}
	all := &models.Repository{ID: "g", Name: "maven", Format: "maven", RepoType: "group"}

	// g:listed has a cached list, g:gone a cached 404, g:unseen nothing; the
	// POM of version 3 of each of g:listed, g:gone and g:unseen is cached.
	cache := &batchCache{
		fakePublished: fakePublished{"g:listed@3": {}, "g:gone@3": {}, "g:unseen@3": {}},
		versions:      map[string]map[string][]proxy.DatedVersion{central.ID: {"g:listed": {{Version: "1"}, {Version: "2"}}}},
		missing:       map[string]map[string]bool{central.ID: {"g:gone": true}},
	}

	query := q("g:listed", "1", "g:listed", "2", "g:listed", "9", "g:listed", "3",
		"g:gone", "1", "g:gone", "3", "g:unseen", "1", "g:unseen", "3")

	for _, tt := range []struct {
		name string
		repo *models.Repository
		// absent is the repository that answers not_found.
		absent string
	}{
		{"proxy", central, "central"},
		{"group with a proxy member", all, "maven"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := &batchStore{
				members: map[string][]*models.Repository{all.ID: {central}},
			}
			st.rules = map[string][]curation.Rule{central.ID: {{ID: "r", Action: curation.ActionBlock, Package: "g:listed", Version: "2"}}}

			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			got, err := ExplainAvailabilityBatch(ctx, st, cache, tt.repo, query, readable)
			if err != nil {
				t.Fatal(err)
			}

			check(t, got, []wantResult{
				{StatusAvailable, "central", ""}, {StatusHeld, "central", curation.SourceCuration},
				{StatusNotFound, tt.absent, sourceNotFound}, {StatusAvailable, "central", ""},
				{StatusNotFound, tt.absent, sourceNotFound}, {StatusAvailable, "central", ""},
				{StatusUnknown, "central", sourceUnknown}, {StatusAvailable, "central", ""},
			})
		})
	}
}

// brokenPOMCache is a cache whose lookup of a single version fails.
type brokenPOMCache struct{ *batchCache }

func (brokenPOMCache) CachedVersion(context.Context, *models.Repository, string, string) (time.Time, bool, error) {
	return time.Time{}, false, errors.New("database is down")
}

// TestAvailabilityBatchMavenLookupFails: a failed lookup of the POM does not
// prove that the version is missing.
func TestAvailabilityBatchMavenLookupFails(t *testing.T) {
	central := &models.Repository{ID: "m-p", Name: "central", Format: "maven", RepoType: "proxy"}
	cache := brokenPOMCache{&batchCache{
		versions: map[string]map[string][]proxy.DatedVersion{central.ID: {"g:listed": {{Version: "1"}}}},
		missing:  map[string]map[string]bool{central.ID: {"g:gone": true}},
	}}

	got, err := ExplainAvailabilityBatch(
		t.Context(),
		&batchStore{},
		cache,
		central,
		q("g:listed", "1", "g:listed", "9", "g:gone", "1"),
		readable,
	)
	if err != nil {
		t.Fatal(err)
	}

	check(t, got, []wantResult{
		{StatusAvailable, "central", ""}, {StatusUnknown, "central", sourceUnknown}, {StatusUnknown, "central", sourceUnknown},
	})
}
