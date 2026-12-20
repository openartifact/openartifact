// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
)

const changedKey = "g/a/1.0/a-1.0.jar"

// A fetch that started before the upstream of a repository changed belongs to
// the old upstream: a request made after the change neither waits for it nor
// is answered from what it stores when it ends.
func TestAnUpstreamChangeLeavesTheRunningFetchBehind(t *testing.T) {
	password, err := crypto.Encrypt("new-password")
	if err != nil {
		t.Fatalf("encrypt: %v", err)
	}

	for name, change := range map[string]func(*models.Repository){
		"url":      func(r *models.Repository) { r.UpstreamURL += "other/" },
		"username": func(r *models.Repository) { r.UpstreamUsername = "svc2" },
		"password": func(r *models.Repository) { r.UpstreamPasswordEnc = password },
	} {
		t.Run(name, func(t *testing.T) { checkUpstreamChange(t, change) })
	}
}

// checkUpstreamChange applies change while the first fetch is running. The
// upstream answers that fetch with "old" and every later one with "new".
func checkUpstreamChange(t *testing.T, change func(*models.Repository)) {
	t.Helper()

	var calls atomic.Int32

	arrived := make(chan struct{})
	release := make(chan struct{})

	f := newFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) > 1 {
			_, _ = io.WriteString(w, "new")
			return
		}

		close(arrived)
		<-release

		_, _ = io.WriteString(w, "old")
	})

	before := *f.repo
	before.UpstreamUsername = "svc"
	after := before
	change(&after)

	first := make(chan *httptest.ResponseRecorder, 1)

	go func() { first <- f.doRepo(&before, changedKey) }()

	<-arrived
	f.db.changeUpstream(&after)

	second := make(chan *httptest.ResponseRecorder, 1)

	go func() { second <- f.doRepo(&after, changedKey) }()

	select {
	case w := <-second:
		if w.Code != http.StatusOK || w.Body.String() != "new" {
			t.Errorf("during the old fetch: status %d body %q, want the new upstream's file", w.Code, w.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Error("a request made after the change waits for the fetch from the old upstream")
	}

	close(release)

	if w := <-first; w.Code != http.StatusOK || w.Body.String() != "old" {
		t.Errorf("request from before the change: status %d body %q, want the file it asked for", w.Code, w.Body.String())
	}

	if w := f.doRepo(&after, changedKey); w.Code != http.StatusOK || w.Body.String() != "new" {
		t.Errorf("after the old fetch: status %d body %q, want the new upstream's file", w.Code, w.Body.String())
	}
}

// doRepo serves path for a given copy of the repository, as a request that
// loaded it at that moment.
func (f *fixture) doRepo(repo *models.Repository, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	f.svc.Serve(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil), repo, path)

	return w
}

// changeUpstream saves repo with another upstream: like the database, it drops
// the repository's cache entries and from then on refuses writes from the old one.
func (d *memDB) changeUpstream(repo *models.Repository) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.cleared++
	d.upstreams[repo.ID] = upstreamOf(repo)
	maps.DeleteFunc(d.entries, func(_ string, e *models.ProxyCacheEntry) bool { return e.RepositoryID == repo.ID })
}
