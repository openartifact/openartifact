// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/logger"
)

// eventLog records the event types dispatched.
type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) Dispatch(_ context.Context, _, eventType string, _ map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.events = append(l.events, eventType)
}

// A re-match raises the finding events of what it stored, and nothing for a row
// a scan kept. The completion of a scan it took over is not raised here but from
// the request stored with the result.
func TestRematchAnnouncesOnlyTheFindingsItStored(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		outcome database.OSVSaveOutcome
		want    []string
	}{
		{"no scan waited", database.OSVSaved, []string{webhook.EventVulnerabilityNew}},
		{"a waiting scan was taken over", database.OSVCompletedScan, []string{webhook.EventVulnerabilityNew}},
		{"a scan kept the result", database.OSVScanKept, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			log, err := logger.New("error", "json", "stderr")
			if err != nil {
				t.Fatal(err)
			}

			store := newFakeOSVStore()
			store.outcome = tt.outcome
			events := &eventLog{}
			repo := &models.Repository{ID: testMavenRepo, Name: "libs", Format: "npm", RepoType: "hosted"}

			w := &OSVMirrorWorker{lifecycle: newLifecycle(), db: &fakeOSVDB{repo: repo}, store: store, log: log, publisher: events}

			run := &rematchRun{eco: "npm", format: "npm", repos: map[string]*models.Repository{}, seen: map[uint64]struct{}{}}
			pkg := models.StoredPackage{RepositoryID: testMavenRepo, ArtifactID: "left-pad@1.0.0", Name: "left-pad", Version: "1.0.0"}
			found := []models.Vulnerability{{ID: "GHSA-new", Severity: "HIGH"}}

			if err := w.reconcile(context.Background(), run, pkg, nil, found, time.Now()); err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(events.events, tt.want) {
				t.Errorf("events = %v, want %v", events.events, tt.want)
			}
		})
	}
}
