// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"slices"
	"testing"
	"time"
)

// The delete of a selected group judges it against the state at delete time: a
// manifest that has to stay keeps everything that depends on it, however far.
func TestDockerGCKeepsWholeGroupWhenAMemberStays(t *testing.T) {
	const trash = `UPDATE docker_manifests SET deleted_at = now() WHERE repository_id = $1 AND digest = $2`

	idx, child, sbom := digestFor("idx"), digestFor("child"), digestFor("sbom")
	top, mid, leaf := digestFor("top"), digestFor("mid"), digestFor("leaf")
	sig := digestFor("sig")

	cases := []struct {
		name string
		// seed stores the manifests; change runs after GC selected them.
		seed     func(s *dockerSeed)
		change   func(s *dockerSeed)
		selected []string
		deleted  []string
	}{
		{
			name: "index pushed again after selection keeps its child",
			seed: func(s *dockerSeed) {
				s.manifest("app", idx, "", nil)
				s.manifest("app", child, "", nil)
				s.listChild(idx, child)
			},
			change: func(s *dockerSeed) {
				s.exec(`UPDATE docker_manifests SET updated_at = now() WHERE repository_id = $1 AND digest = $2`, s.repo.ID, idx)
			},
			selected: []string{idx, child},
		},
		{
			name: "index tagged after selection keeps its child",
			seed: func(s *dockerSeed) {
				s.manifest("app", idx, "", nil)
				s.manifest("app", child, "", nil)
				s.listChild(idx, child)
			},
			change:   func(s *dockerSeed) { s.tag("app", "v1", idx, 0) },
			selected: []string{idx, child},
		},
		{
			name: "index trashed after selection keeps its child",
			seed: func(s *dockerSeed) {
				s.manifest("app", idx, "", nil)
				s.manifest("app", child, "", nil)
				s.listChild(idx, child)
			},
			change:   func(s *dockerSeed) { s.exec(trash, s.repo.ID, idx) },
			selected: []string{idx, child},
		},
		{
			name: "child of a trashed index keeps its referrer",
			seed: func(s *dockerSeed) {
				s.manifest("app", idx, "", nil)
				s.manifest("app", child, "", nil)
				s.manifest("app", sbom, child, nil)
				s.listChild(idx, child)
				s.exec(trash, s.repo.ID, idx)
			},
			selected: []string{child, sbom},
		},
		{
			name: "a trashed index keeps the whole chain below it, and nothing else",
			seed: func(s *dockerSeed) {
				s.manifest("app", top, "", nil)
				s.manifest("app", mid, "", nil)
				s.manifest("app", leaf, "", nil)
				s.manifest("app", sbom, leaf, nil)
				s.manifest("app", sig, "", nil)
				s.manifest("app", child, "", nil)
				s.listChild(top, mid)
				s.listChild(mid, leaf)
				s.tag("app", "sha256-"+sbom[len("sha256:"):]+".sig", sig, 30)
				s.exec(trash, s.repo.ID, top)
			},
			selected: []string{mid, leaf, sbom, sig, child},
			deleted:  []string{child},
		},
	}

	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			s := newDockerSeed(t, "gc-group")
			tt.seed(s)

			ids := make([]string, len(tt.selected))
			for i, digest := range tt.selected {
				if err := s.pg.GetDB().QueryRowContext(context.Background(),
					`SELECT id FROM docker_manifests WHERE repository_id = $1 AND digest = $2`, s.repo.ID, digest).
					Scan(&ids[i]); err != nil {
					t.Fatal(err)
				}
			}

			if tt.change != nil {
				tt.change(s)
			}

			rows, err := s.pg.DeleteDockerManifestsForGC(context.Background(), s.repo.ID, ids, time.Hour)
			if err != nil {
				t.Fatal(err)
			}

			var got []string
			for _, r := range rows {
				got = append(got, r.Digest)
			}

			if !slices.Equal(got, tt.deleted) {
				t.Errorf("deleted %v, want %v", got, tt.deleted)
			}

			for _, digest := range tt.selected {
				want := !slices.Contains(tt.deleted, digest)
				if n := s.count(
					`SELECT COUNT(*) FROM docker_manifests WHERE repository_id = $1 AND digest = $2`,
					s.repo.ID,
					digest,
				); (n == 1) != want {
					t.Errorf("%s stored = %v, want %v", digest, n == 1, want)
				}
			}
		})
	}
}
