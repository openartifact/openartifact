// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package dtrack

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/webhook"
)

func TestFiltersSelectAutomaticallyPushedArtifacts(t *testing.T) {
	releases := Settings{ReleasesOnly: true}

	for _, tt := range []struct {
		name     string
		format   string
		settings Settings
		id       string
		want     bool
	}{
		{"no filter", "maven", Settings{}, "g:a@1.2.0-SNAPSHOT", true},
		{"no filter, untagged digest", "docker", Settings{}, imageDigest, true},
		{"maven snapshot", "maven", releases, "g:a@1.2.0-SNAPSHOT", false},
		{"maven release", "maven", releases, "g:a@1.2.0", true},
		{"npm pre-release", "npm", releases, "@acme/x@1.0.0-rc.1", false},
		{"every docker tag is a release", "docker", releases, "libs/app@1.1-rc1", true},
		{"untagged digest", "docker", releases, imageDigest, false},
		{"name match", "npm", Settings{NamePattern: "@Acme/*"}, "@acme/x@1.0.0", true},
		{"name mismatch", "npm", Settings{NamePattern: "@acme/*"}, "left-pad@1.0.0", false},
		{"docker name is the image", "docker", Settings{NamePattern: "app*"}, "libs/app@1.0", true},
		{"docker default image has no name", "docker", Settings{NamePattern: "libs*"}, "libs@1.0", false},
		{"docker default image, any name", "docker", Settings{NamePattern: "*"}, "libs@1.0", true},
		{"version match", "npm", Settings{VersionPattern: "1.?"}, "a@1.0", true},
		{"version mismatch", "npm", Settings{VersionPattern: "1.?"}, "a@1.10", false},
		{"no version", "raw", Settings{VersionPattern: "1*"}, "dir/file", false},
		{"every filter must match", "npm", Settings{NamePattern: "a", VersionPattern: "2.*"}, "a@1.0.0", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			checkEqual(t, tt.want, tt.settings.allows(&models.Repository{Name: "libs", Format: tt.format}, tt.id))
		})
	}
}

// saveFiltered enables auto-push with the filters of s.
func saveFiltered(t *testing.T, st *fakeStore, url string, s Settings) {
	t.Helper()

	s.Enabled, s.AutoPush, s.BaseURL, s.APIKey = true, true, url, testKey
	mustNoErr(t, SaveGlobal(context.Background(), st, s))
}

func TestFilteredUploadTakesNoQueuePlace(t *testing.T) {
	useEncryption(t)

	st := newFakeStore()
	st.repos["r1"].Format = "maven"
	saveFiltered(t, st, "https://dt.example.com", Settings{ReleasesOnly: true})

	p := NewPusher(st, &fakeSources{}, testLogger(t)) // no workers: queued jobs stay
	pub := NewUploadPublisher(nil, p)

	for _, version := range []string{"1.2.0-SNAPSHOT", "1.2.0"} {
		pub.Dispatch(context.Background(), "r1", webhook.EventArtifactUploaded, webhook.ArtifactPayload(webhook.EventArtifactUploaded,
			webhook.Artifact{Repository: "libs", Format: "maven", Name: "g:a", Version: version}))
	}

	mustEqual(t, 1, len(p.jobs))
	checkEqual(t, "g:a@1.2.0", (<-p.jobs).ArtifactID)
}

func TestImageDigestIsFilteredByItsTags(t *testing.T) {
	const other = "sha256:other"

	tags := []string{"libs/app@1.0", "libs/app@1.1-rc1"}

	for _, tt := range []struct {
		name    string
		filters Settings
		digest  string
		queued  int
		pushed  []string
	}{
		{"version pattern keeps one tag", Settings{VersionPattern: "1.0"}, imageDigest, 1, []string{"libs/app@1.0"}},
		{"releases only keeps every tag", Settings{ReleasesOnly: true}, imageDigest, 1, []string{"libs/app@1.0", "libs/app@1.1-rc1"}},
		{"no tag passes", Settings{VersionPattern: "2.*"}, imageDigest, 0, nil},
		{"untagged", Settings{ReleasesOnly: true}, other, 0, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeSources{tags: map[string][]string{imageDigest: slices.Clone(tags)}}
			_, st, dt := newDockerPusher(t, src)
			saveFiltered(t, st, dt.srv.URL, tt.filters)

			p := NewPusher(st, src, testLogger(t)).WithTimings(time.Millisecond, 5*time.Second) // no workers
			p.EnqueueIfEnabled(context.Background(), Job{RepoID: "r1", ArtifactID: tt.digest, Trigger: TriggerScan})
			mustEqual(t, tt.queued, len(p.jobs))

			for len(p.jobs) > 0 {
				p.finish(context.Background(), <-p.jobs)
			}

			var pushed []string

			for _, id := range tags {
				if st.push("r1", id) != nil {
					pushed = append(pushed, id)
				}
			}

			checkEqual(t, tt.pushed, pushed)
		})
	}
}

// brokenConfigStore cannot read the Dependency-Track settings.
type brokenConfigStore struct{ *fakeStore }

func (brokenConfigStore) GetRepositoryDependencyTrack(context.Context, string) (*models.RepositoryDependencyTrack, error) {
	return nil, errors.New("database is down")
}

// The filters cannot be read when the job of a digest runs: none of its tags
// may be pushed, as some of them could be filtered out.
func TestDigestWithUnreadableFiltersPushesNoTag(t *testing.T) {
	src := &fakeSources{tags: map[string][]string{imageDigest: {"libs/app@1.0", "libs/app@1.1-rc1"}}}
	_, st, dt := newDockerPusher(t, src)
	saveFiltered(t, st, dt.srv.URL, Settings{VersionPattern: "1.0"})

	p := NewPusher(brokenConfigStore{st}, src, testLogger(t)) // no workers
	p.finish(context.Background(), Job{RepoID: "r1", ArtifactID: imageDigest, Trigger: TriggerScan})

	checkEqual(t, 0, len(p.jobs))

	rec := st.push("r1", imageDigest)
	checkNotNil(t, rec)
	checkEqual(t, models.DTrackPushFailed, rec.State)
}

func TestManualPushIsNotFiltered(t *testing.T) {
	for _, tt := range []struct {
		name   string
		before []Trigger // queued for the same digest ahead of the manual push
		after  []Trigger
	}{
		{name: "alone"},
		{name: "after an event is queued", before: []Trigger{TriggerScan}},
		{name: "before an event is queued", after: []Trigger{TriggerScan}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeSources{tags: map[string][]string{imageDigest: {"libs/app@1.0", "libs/app@1.1-rc1"}}}
			_, st, dt := newDockerPusher(t, src)
			saveFiltered(t, st, dt.srv.URL, Settings{VersionPattern: "1.0"})

			p := NewPusher(st, src, testLogger(t)).WithTimings(time.Millisecond, 5*time.Second) // no workers

			for _, trigger := range slices.Concat(tt.before, []Trigger{TriggerManual}, tt.after) {
				j := Job{RepoID: "r1", ArtifactID: imageDigest, Trigger: trigger}
				if trigger == TriggerManual {
					p.Enqueue(j) // what the push endpoint does
				} else {
					p.EnqueueIfEnabled(context.Background(), j)
				}
			}

			for len(p.jobs) > 0 {
				p.finish(context.Background(), <-p.jobs)
			}

			checkNotNil(t, st.push("r1", "libs/app@1.1-rc1"))
		})
	}
}
