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

// A re-match that completed a scan that was waiting raises that scan's
// completion (scan.completed, the scan hook), besides the finding events; one
// that met no scan raises only the finding events; one a newer scan owns
// raises nothing, as it stored nothing.
func TestRematchRaisesTheCompletionOfTheScanItTookOver(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		outcome  database.OSVSaveOutcome
		want     []string
		wantHook bool
	}{
		{"no scan waited", database.OSVSaved, []string{webhook.EventVulnerabilityNew}, false},
		{
			"a waiting scan was taken over", database.OSVCompletedScan,
			[]string{webhook.EventScanCompleted, webhook.EventVulnerabilityFound, webhook.EventVulnerabilityNew}, true,
		},
		{"a newer scan owns the result", database.OSVScanNewer, nil, false},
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

			var hooked []string

			w.SetScanHook(func(_, artifactID string) { hooked = append(hooked, artifactID) })

			run := &rematchRun{eco: "npm", format: "npm", repos: map[string]*models.Repository{}, seen: map[uint64]struct{}{}}
			pkg := models.StoredPackage{RepositoryID: testMavenRepo, ArtifactID: "left-pad@1.0.0", Name: "left-pad", Version: "1.0.0"}
			found := []models.Vulnerability{{ID: "GHSA-new", Severity: "HIGH"}}

			if err := w.reconcile(context.Background(), run, pkg, nil, found, time.Now()); err != nil {
				t.Fatal(err)
			}

			if !slices.Equal(events.events, tt.want) {
				t.Errorf("events = %v, want %v", events.events, tt.want)
			}

			if wantHooked := tt.wantHook; (len(hooked) == 1 && hooked[0] == pkg.ArtifactID) != wantHooked || len(hooked) > 1 {
				t.Errorf("scan hook calls = %v, want one for %s: %t", hooked, pkg.ArtifactID, wantHooked)
			}
		})
	}
}
