// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/group"
	"github.com/openartifact/openartifact/internal/repotype"
)

// emptyGroupStore serves one group and its members; generate returns before
// any other store method when nothing is serving.
type emptyGroupStore struct {
	GroupMetadataStore

	repo    *models.Repository
	members []*models.Repository
	listed  atomic.Int32
}

func (s *emptyGroupStore) GetRepositoryByID(_ context.Context, id string) (*models.Repository, error) {
	if s.repo != nil && s.repo.ID == id {
		return s.repo, nil
	}

	return nil, nil
}

func (s *emptyGroupStore) ListGroupMemberRepositories(_ context.Context, _ string) ([]*models.Repository, error) {
	s.listed.Add(1)

	return s.members, nil
}

func newEmptyGroupWorker(t *testing.T, members []*models.Repository) (*GroupMetadataWorker, *emptyGroupStore) {
	t.Helper()

	st := &emptyGroupStore{
		repo: &models.Repository{
			ID: "g1", Name: "rpm-group", Format: "rpm", RepoType: repotype.Group,
		},
		members: members,
	}
	w := NewGroupMetadataWorker(st, nil, nil, nil, nil, testLogger(t))
	w.q.setDebounce(time.Millisecond)
	t.Cleanup(w.Stop)

	return w, st
}

// A group with nothing to merge is a valid state. The queued regeneration
// finishes instead of failing and being retried.
func TestEmptyGroupRegenerationIsNotAFailure(t *testing.T) {
	t.Parallel()

	blocked := &models.Repository{
		ID: "m1", Name: "blocked", Format: "rpm", RepoType: repotype.Hosted, Blocked: true,
	}

	for _, tc := range []struct {
		name    string
		members []*models.Repository
	}{
		{"no members", nil},
		{"only blocked members", []*models.Repository{blocked}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w, st := newEmptyGroupWorker(t, tc.members)
			w.q.Notify("g1")

			pollUntil(t, "the empty-group regeneration to finish", w.q.idle)

			if err := w.q.failure(); err != nil {
				t.Fatalf("queue failure = %v, want none", err)
			}

			if n := st.listed.Load(); n != 1 {
				t.Errorf("listed members %d times, want 1", n)
			}

			if err := w.Generate(context.Background(), "g1", "", nil); !errors.Is(err, group.ErrDistNotFound) {
				t.Errorf("Generate = %v, want ErrDistNotFound", err)
			}
		})
	}
}
