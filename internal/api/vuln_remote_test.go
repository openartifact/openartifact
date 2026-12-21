// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/internal/workq"
)

const forwardScanBody = `{"artifact_id":"left-pad@1.0.0","package_name":"left-pad","package_version":"1.0.0","ecosystem":"npm","scanner":"osv"}`

// scanRemoteDB adds the reads and the delete of a scan request to scanPolicyDB.
// With fenced set, the completion of a scan keeps the database's rule: only the
// attempt that owns the stored row completes it.
type scanRemoteDB struct {
	*scanPolicyDB

	mu      sync.Mutex
	stored  *models.VulnScanResult
	deleted []string
	fenced  bool

	// locks are the attempts whose scan runs, as the advisory lock holds them;
	// lockErr fails the lock.
	locks   map[string]bool
	lockErr error

	// renewed counts the leases restarted; renewErr fails the renewal.
	renewed  int
	renewErr error
	// takeOverOnRenew, when set, is the attempt that takes the row over just
	// before the renewal.
	takeOverOnRenew string
	// updateErr fails the attempt's result write.
	updateErr error
}

func (db *scanRemoteDB) LockVulnScanAttempt(_ context.Context, attemptID string) (func(), bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	if db.lockErr != nil {
		return func() {}, false, db.lockErr
	}

	if db.locks[attemptID] {
		return func() {}, false, nil
	}

	if db.locks == nil {
		db.locks = map[string]bool{}
	}

	db.locks[attemptID] = true

	return func() {
		db.mu.Lock()
		defer db.mu.Unlock()

		delete(db.locks, attemptID)
	}, true, nil
}

// RenewVulnScanAttempt restarts the lease of the stored row while attemptID
// still owns it running, as the database does; renewed counts the calls.
func (db *scanRemoteDB) RenewVulnScanAttempt(_ context.Context, _, _, attemptID string) (bool, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	if db.renewErr != nil {
		return false, db.renewErr
	}

	if db.takeOverOnRenew != "" { // a newer attempt takes the row over after it was read
		db.stored.AttemptID = db.takeOverOnRenew
	}

	if db.stored == nil || db.stored.ScanStatus != "scanning" || db.stored.AttemptID != attemptID {
		return false, nil
	}

	now := time.Now()
	db.stored.AttemptStartedAt = &now
	db.renewed++

	return true, nil
}

// held reports whether the scan of attemptID holds its lock.
func (db *scanRemoteDB) held(attemptID string) bool {
	db.mu.Lock()
	defer db.mu.Unlock()

	return db.locks[attemptID]
}

func (db *scanRemoteDB) GetVulnScanResultByID(context.Context, string, string) (*models.VulnScanResult, error) {
	db.mu.Lock()
	defer db.mu.Unlock()

	if db.stored == nil {
		return nil, nil
	}

	cp := *db.stored

	return &cp, nil
}

func (db *scanRemoteDB) UpdateVulnScanResultForAttempt(ctx context.Context, r *models.VulnScanResult) (bool, error) {
	db.mu.Lock()
	owned := !db.fenced || db.stored != nil && db.stored.AttemptID == r.AttemptID
	updateErr := db.updateErr
	db.mu.Unlock()

	if updateErr != nil {
		return false, updateErr
	}

	if !owned {
		return false, nil
	}

	return db.scanPolicyDB.UpdateVulnScanResultForAttempt(ctx, r)
}

// StartVulnScanAttempt takes the stored row over for r's attempt, only while
// it is still the version read, as the database does.
func (db *scanRemoteDB) StartVulnScanAttempt(ctx context.Context, r *models.VulnScanResult, expected *time.Time) error {
	if expected == nil { // a first scan: a new row
		return db.scanPolicyDB.StartVulnScanAttempt(ctx, r, nil)
	}

	db.mu.Lock()
	defer db.mu.Unlock()

	if db.stored == nil || !db.stored.UpdatedAt.Equal(*expected) {
		return database.ErrVulnScanConflict
	}

	cp := *r
	cp.UpdatedAt = time.Now()
	db.stored = &cp

	return nil
}

// takeOver stands for a newer attempt taking the stored row over.
func (db *scanRemoteDB) takeOver(attemptID string) {
	db.mu.Lock()
	defer db.mu.Unlock()

	db.stored.AttemptID = attemptID
}

func (db *scanRemoteDB) DeleteVulnScanResult(_ context.Context, _, id string) error {
	db.deleted = append(db.deleted, id)
	return nil
}

func (db *scanRemoteDB) DeleteVulnScanResultForAttempt(_ context.Context, _, id, _ string) error {
	db.deleted = append(db.deleted, id)
	return nil
}

// scanRequestArg matches the payload of the scan request of testScanID. The
// attempt id is random: it must be set, and is kept in attempt for the caller.
type scanRequestArg struct {
	want    vulnScanRequest
	attempt *string
}

func (m scanRequestArg) Match(v driver.Value) bool {
	b, ok := v.([]byte)
	if !ok {
		return false
	}

	var got vulnScanRequest
	if json.Unmarshal(b, &got) != nil || got.AttemptID == "" {
		return false
	}

	*m.attempt = got.AttemptID
	got.AttemptID = ""

	return got == m.want
}

func newForwardingScanHandler(t *testing.T, db *scanRemoteDB) (*VulnHandler, sqlmock.Sqlmock) {
	t.Helper()

	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatalf("sqlmock: %v", err)
	}

	t.Cleanup(func() { _ = sqlDB.Close() })

	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, nil)
	h.db = db

	return h.ForwardScansTo(workq.NewStore(sqlDB)), mock
}

func TestForwardingScanHandlerQueuesTheScanForAWorker(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB()}
	h, mock := newForwardingScanHandler(t, db)

	var attempt, key string

	mock.ExpectExec("INSERT INTO worker_requests").
		WithArgs(VulnScanRequestKind, capturedArg{&key}, scanRequestArg{want: vulnScanRequest{
			RepoID: testRepoID, ResultID: testScanID,
			Package: vuln.Package{Name: "left-pad", Version: "1.0.0", Ecosystem: "npm"},
		}, attempt: &attempt}).
		WillReturnResult(sqlmock.NewResult(0, 1))

	register := func(r chi.Router) { h.RegisterRoutes(r, "/api/v1/repositories/{name}") }

	rw := serveAs(register, http.MethodPost, "/api/v1/repositories/repo/vuln/scan", forwardScanBody)
	if rw.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rw.Code, rw.Body.String())
	}

	if len(db.created) != 1 || db.created[0].ScanStatus != "scanning" {
		t.Fatalf("created = %+v, want one scan in the scanning state", db.created)
	}

	if attempt != db.created[0].AttemptID {
		t.Fatalf("request attempt = %q, want the stored attempt %q", attempt, db.created[0].AttemptID)
	}

	if key != testScanID+"/"+attempt {
		t.Fatalf("request key = %q, want the scan and its attempt", key)
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	select {
	case r := <-db.updated:
		t.Fatalf("a forwarding handler ran the scan itself: %+v", r)
	default:
	}

	if len(h.scanSem) != 0 {
		t.Fatal("a forwarding handler reserved a scan slot")
	}
}

func TestForwardingScanHandlerRemovesTheScanItCouldNotQueue(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB()}
	h, mock := newForwardingScanHandler(t, db)

	mock.ExpectExec("INSERT INTO worker_requests").WillReturnError(errors.New("connection refused"))

	register := func(r chi.Router) { h.RegisterRoutes(r, "/api/v1/repositories/{name}") }

	rw := serveAs(register, http.MethodPost, "/api/v1/repositories/repo/vuln/scan", forwardScanBody)
	if rw.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rw.Code)
	}

	if len(db.deleted) != 1 || db.deleted[0] != testScanID {
		t.Fatalf("deleted = %v, want the scan row that nobody will run", db.deleted)
	}
}

func scanRequestFor(t *testing.T) workq.Request {
	t.Helper()

	payload, err := json.Marshal(vulnScanRequest{
		RepoID: testRepoID, ResultID: testScanID, AttemptID: testAttemptID,
		Package: vuln.Package{Name: "left-pad", Version: "1.0.0", Ecosystem: "npm"},
	})
	if err != nil {
		t.Fatal(err)
	}

	return workq.Request{Kind: VulnScanRequestKind, Key: testScanID, Payload: payload}
}

func newScanningResult() *models.VulnScanResult {
	return &models.VulnScanResult{
		ID: testScanID, RepositoryID: testRepoID, ArtifactID: "left-pad@1.0.0",
		PackageName: "left-pad", PackageVersion: "1.0.0", Ecosystem: "npm",
		Scanner: "osv", ScanStatus: "scanning", AttemptID: testAttemptID,
	}
}

// testAttemptID is the attempt the scan request of testScanID names.
const testAttemptID = "9b2f4c1e-3d5a-4e6b-8c7d-0a1b2c3d4e5f"

func TestHandleScanRequestRunsTheScanAndSettlesIt(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: newScanningResult()}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{
		"osv": stubScanner{name: "osv", vulns: []models.Vulnerability{{ID: "GHSA-1", Severity: "HIGH"}}},
	})
	h.db = db

	settled := make(chan bool, 1)

	res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(done bool) { settled <- done })
	if res != workq.Later {
		t.Fatalf("result = %v, want Later: the scan outlives the handler", res)
	}

	stored := waitVulnUpdate(t, db.scanPolicyDB)
	if stored.ScanStatus != "completed" || stored.VulnCount != 1 {
		t.Fatalf("stored status=%q vulns=%d, want completed/1", stored.ScanStatus, stored.VulnCount)
	}

	if done := <-settled; !done {
		t.Fatal("a finished scan must settle as done")
	}
}

// A scan whose result could not be stored keeps its request: the attempt still
// owns the row, and a package scan has no other recovery than the retry of the
// request. It publishes nothing and gives its slot and lock back.
func TestHandleScanRequestRetriesAResultItCouldNotStore(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: newScanningResult(), updateErr: errors.New("database unavailable")}
	pub := &recordingPublisher{}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{
		"osv": stubScanner{name: "osv", vulns: []models.Vulnerability{{ID: "GHSA-1", Severity: "HIGH"}}},
	})
	h.db = db
	h.WithPublisher(pub)
	h.WithScanHook(func(string, string) { t.Error("the scan hook ran for a result that was not stored") })

	settled := make(chan bool, 1)

	if res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(done bool) { settled <- done }); res != workq.Later {
		t.Fatalf("result = %v, want Later", res)
	}

	if done := <-settled; done {
		t.Fatal("a scan whose result was not stored must settle as not done, so its request is retried")
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the scan did not finish")
	}

	if events := pub.all(); len(events) != 0 {
		t.Fatalf("an unstored scan published %d events", len(events))
	}

	if len(h.scanSem) != 0 || db.held(testAttemptID) {
		t.Fatal("the scan slot or the attempt lock was not released")
	}
}

func TestHandleScanRequestSkipsAScanThatIsNotPendingAnymore(t *testing.T) {
	for name, stored := range map[string]*models.VulnScanResult{
		"deleted meanwhile":    nil,
		"already scanned":      {ID: testScanID, ScanStatus: "completed"},
		"failed by an earlier": {ID: testScanID, ScanStatus: "failed"},
		"taken over by a newer attempt": {
			ID: testScanID, ScanStatus: "scanning", AttemptID: "0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f",
		},
	} {
		t.Run(name, func(t *testing.T) {
			db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: stored}
			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, nil)
			h.db = db

			res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(bool) { t.Fatal("nothing was started") })
			if res != workq.Done {
				t.Fatalf("result = %v, want Done", res)
			}

			if len(h.scanSem) != 0 {
				t.Fatal("the scan slot was not released")
			}
		})
	}
}

func TestHandleScanRequestRetriesWhenEverySlotIsTaken(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: newScanningResult()}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, nil)
	h.db = db

	for range maxConcurrentVulnScans {
		h.scanSem <- struct{}{}
	}

	if res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(bool) {}); res != workq.Retry {
		t.Fatalf("result = %v, want Retry", res)
	}
}

func TestHandleScanRequestDropsAMalformedPayload(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB()}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, nil)

	if res := h.handleScanRequest(
		context.Background(),
		workq.Request{Key: "x", Payload: []byte("nope")},
		func(bool) {},
	); res != workq.Done {
		t.Fatalf("result = %v, want Done", res)
	}
}

// A request written before scan attempts existed (an older web process during
// an upgrade) names no attempt. Its row, which names none either, is taken over
// by a new attempt and scanned fenced; a row an attempt owns is left to its
// owner. A row that changed meanwhile without being taken over is retried:
// the next delivery reads it again and adopts it.
func TestHandleScanRequestWithoutAnAttempt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		rowOwner string
		changed  bool
		wantScan bool
	}{
		{name: "a legacy scan is adopted and run", wantScan: true},
		{name: "a redelivered legacy request resumes its adopted attempt", rowOwner: legacyAttemptID(testScanID), wantScan: true},
		{name: "a row an attempt owns is left to it", rowOwner: testAttemptID},
		{name: "a row that changed meanwhile is adopted on the next delivery", changed: true, wantScan: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := newScanningResult()
			stored.AttemptID = tc.rowOwner
			stored.UpdatedAt = time.Now().Add(-time.Minute)

			db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: stored, fenced: true}
			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{
				"osv": stubScanner{name: "osv", vulns: []models.Vulnerability{{ID: "GHSA-1", Severity: "HIGH"}}},
			})
			h.db = db

			payload, err := json.Marshal(vulnScanRequest{
				RepoID: testRepoID, ResultID: testScanID,
				Package: vuln.Package{Name: "left-pad", Version: "1.0.0", Ecosystem: "npm"},
			})
			if err != nil {
				t.Fatal(err)
			}

			settled := make(chan bool, 1)
			req := workq.Request{Kind: VulnScanRequestKind, Key: testScanID, Payload: payload}

			if tc.changed {
				// The row is rewritten (no new owner) between the read and the
				// adoption: the request is kept, and nothing runs or is written.
				h.db = &changingRemoteDB{scanRemoteDB: db}

				res := h.handleScanRequest(context.Background(), req, func(bool) { t.Fatal("nothing was started") })
				if res != workq.Retry || len(h.scanSem) != 0 || len(db.updated) != 0 {
					t.Fatalf("result = %v, slots %d, writes %d; want Retry, released, nothing written",
						res, len(h.scanSem), len(db.updated))
				}

				h.db = db
			}

			res := h.handleScanRequest(context.Background(), req, func(done bool) { settled <- done })

			if !tc.wantScan {
				if res != workq.Done || len(h.scanSem) != 0 || len(db.updated) != 0 {
					t.Fatalf("result = %v, slots %d, writes %d; want Done, released, nothing written", res, len(h.scanSem), len(db.updated))
				}

				return
			}

			if res != workq.Later {
				t.Fatalf("result = %v, want Later", res)
			}

			if done := <-settled; !done || !h.tasks.Shutdown(10*time.Second) {
				t.Fatal("the adopted scan did not finish")
			}

			if got := <-db.updated; got.ScanStatus != "completed" || got.AttemptID != legacyAttemptID(testScanID) {
				t.Fatalf("write = %+v, want the completion under the adopting attempt", got)
			}
		})
	}
}

// changingRemoteDB answers the read with a version the adoption no longer finds.
type changingRemoteDB struct{ *scanRemoteDB }

func (db *changingRemoteDB) GetVulnScanResultByID(ctx context.Context, repoID, id string) (*models.VulnScanResult, error) {
	r, err := db.scanRemoteDB.GetVulnScanResultByID(ctx, repoID, id)
	if r != nil {
		r.UpdatedAt = time.Now().Add(-time.Hour)
	}

	return r, err
}

// blockingScanner holds its scan until release is closed, after telling
// started that the scan began.
type blockingScanner struct {
	started chan struct{}
	release chan struct{}
}

func (blockingScanner) Name() string { return "osv" }

func (s blockingScanner) Scan(context.Context, vuln.Package) ([]models.Vulnerability, error) {
	close(s.started)
	<-s.release

	return []models.Vulnerability{{ID: "GHSA-1", Severity: "HIGH"}}, nil
}

// A worker whose scan a newer attempt took over while it ran stores nothing,
// announces nothing, calls no scan hook and still settles its request: the
// newer attempt's request, under the same key, runs that scan.
func TestHandleScanRequestOfASupersededAttemptPublishesNothing(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: newScanningResult(), fenced: true}
	scanner := blockingScanner{started: make(chan struct{}), release: make(chan struct{})}
	pub := &recordingPublisher{}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{"osv": scanner})
	h.db = db
	h.WithPublisher(pub)
	h.WithScanHook(func(string, string) { t.Error("the scan hook ran for a superseded scan") })

	settled := make(chan bool, 1)

	if res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(done bool) { settled <- done }); res != workq.Later {
		t.Fatalf("result = %v, want Later", res)
	}

	<-scanner.started
	db.takeOver("0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f")
	close(scanner.release)

	if done := <-settled; !done {
		t.Fatal("the superseded scan must settle its request as done")
	}

	if !h.tasks.Shutdown(10 * time.Second) {
		t.Fatal("the scan did not finish")
	}

	select {
	case r := <-db.updated:
		t.Fatalf("a superseded scan stored its result: %+v", r)
	default:
	}

	if events := pub.all(); len(events) != 0 {
		t.Fatalf("a superseded scan published %d events", len(events))
	}

	if len(h.scanSem) != 0 {
		t.Fatal("the scan slot was not released")
	}
}

// One process runs an attempt: a request claimed again while the scan of its
// attempt still runs elsewhere (or whose lock cannot be taken) is retried later
// without scanning, and a scan gives its lock back when it ends.
func TestHandleScanRequestRunsAnAttemptOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		heldBy   bool
		lockErr  error
		wantScan bool
	}{
		{name: "a free attempt runs and gives its lock back", wantScan: true},
		{name: "an attempt running elsewhere is retried", heldBy: true},
		{name: "a lock that cannot be taken is retried", lockErr: errors.New("database unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: newScanningResult(), fenced: true, lockErr: tc.lockErr}
			if tc.heldBy {
				db.locks = map[string]bool{testAttemptID: true}
			}

			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{
				"osv": stubScanner{name: "osv", vulns: []models.Vulnerability{{ID: "GHSA-1", Severity: "HIGH"}}},
			})
			h.db = db

			settled := make(chan bool, 1)
			res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(done bool) { settled <- done })

			if !tc.wantScan {
				if res != workq.Retry || len(h.scanSem) != 0 || len(db.updated) != 0 {
					t.Fatalf(
						"result = %v, slots %d, writes %d; want Retry, released, nothing written",
						res,
						len(h.scanSem),
						len(db.updated),
					)
				}

				return
			}

			if res != workq.Later {
				t.Fatalf("result = %v, want Later", res)
			}

			if done := <-settled; !done || !h.tasks.Shutdown(10*time.Second) {
				t.Fatal("the scan did not finish")
			}

			if got := <-db.updated; got.ScanStatus != "completed" {
				t.Fatalf("write = %+v, want the completion", got)
			}

			if db.held(testAttemptID) {
				t.Fatal("the scan kept the lock of its attempt")
			}
		})
	}
}

// A worker that begins a queued scan restarts its lease: the time the request
// waited for a worker does not count against the scan.
func TestHandleScanRequestRestartsTheLeaseOfTheQueuedAttempt(t *testing.T) {
	queued := time.Now().Add(-time.Hour)
	stored := newScanningResult()
	stored.AttemptStartedAt = &queued

	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB(), stored: stored}
	h := newScanPolicyVulnHandler(t, db.scanPolicyDB, map[string]vuln.ScannerBackend{"osv": stubScanner{name: "osv"}})
	h.db = db

	settled := make(chan bool, 1)
	if res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(done bool) { settled <- done }); res != workq.Later {
		t.Fatalf("result = %v, want Later", res)
	}

	db.mu.Lock()
	renewed, started := db.renewed, *db.stored.AttemptStartedAt
	db.mu.Unlock()

	if renewed != 1 || time.Since(started) > time.Minute {
		t.Fatalf("renewed %d times, lease from %v; want one renewal from now", renewed, started)
	}

	select {
	case done := <-settled:
		if !done {
			t.Fatal("a finished scan must settle as done")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the scan did not settle")
	}
}

// A renewal that fails, or finds the attempt taken over since it was read,
// runs no scan and gives the lock and the slot back.
func TestHandleScanRequestThatCannotRenewItsLeaseRunsNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		db   *scanRemoteDB
		want workq.Result
	}{
		"database error": {&scanRemoteDB{renewErr: errors.New("connection reset")}, workq.Retry},
		"taken over":     {&scanRemoteDB{takeOverOnRenew: "0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f"}, workq.Done},
	} {
		t.Run(name, func(t *testing.T) {
			db := tc.db
			db.scanPolicyDB, db.stored = newScanPolicyDB(), newScanningResult()
			h := newScanPolicyVulnHandler(t, db.scanPolicyDB, nil)
			h.db = db

			res := h.handleScanRequest(context.Background(), scanRequestFor(t), func(bool) { t.Fatal("nothing was started") })
			if res != tc.want {
				t.Fatalf("result = %v, want %v", res, tc.want)
			}

			if len(h.scanSem) != 0 || db.held(testAttemptID) {
				t.Fatal("the scan slot or the attempt lock was kept")
			}
		})
	}
}

// capturedArg matches any string argument and keeps it.
type capturedArg struct{ got *string }

func (m capturedArg) Match(v driver.Value) bool {
	s, ok := v.(string)
	*m.got = s

	return ok
}

// Two attempts of one scan queue two requests: a stale attempt that queues
// after the attempt that took its row over does not replace that request.
func TestForwardedRequestsOfTwoAttemptsDoNotReplaceEachOther(t *testing.T) {
	db := &scanRemoteDB{scanPolicyDB: newScanPolicyDB()}
	h, mock := newForwardingScanHandler(t, db)

	keys := make([]string, 2)
	for i := range keys {
		mock.ExpectExec("INSERT INTO worker_requests").
			WithArgs(VulnScanRequestKind, capturedArg{&keys[i]}, sqlmock.AnyArg()).
			WillReturnResult(sqlmock.NewResult(0, 1))
	}

	pkg := vuln.Package{Name: "left-pad", Version: "1.0.0", Ecosystem: "npm"}

	// B took the row over and queued first; A, stalled, queues after it.
	for _, attempt := range []string{"0c1d2e3f-4a5b-4c6d-8e7f-9a0b1c2d3e4f", testAttemptID} {
		scan := newScanningResult()
		scan.AttemptID = attempt

		if err := h.forwardScan(context.Background(), scan, pkg); err != nil {
			t.Fatal(err)
		}
	}

	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}

	if keys[0] == keys[1] {
		t.Fatalf("both attempts queued under %q: the later write replaces the other request", keys[0])
	}
}

// completionDB answers the repository of a completion, or err.
type completionDB struct {
	VulnStore

	repo *models.Repository
	err  error
}

func (db completionDB) GetRepositoryByID(context.Context, string) (*models.Repository, error) {
	return db.repo, db.err
}

// The completion of a scan the OSV re-match took over raises the scan's events
// and hook from the request; a repository that cannot be read keeps the request.
func TestHandleScanCompletionRaisesTheEventsAndTheHook(t *testing.T) {
	repo := &models.Repository{ID: testRepoID, Name: "libs", Format: "npm", RepoType: "hosted"}

	payload, err := json.Marshal(models.VulnScanResult{
		ID: "scan-1", RepositoryID: testRepoID, ArtifactID: "left-pad@1.0.0", ScanStatus: "completed", VulnCount: 1, HighCount: 1,
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name    string
		db      completionDB
		payload []byte
		want    workq.Result
		raised  bool
	}{
		{"completed", completionDB{repo: repo}, payload, workq.Done, true},
		{"the repository cannot be read", completionDB{err: errors.New("database down")}, payload, workq.Retry, false},
		{"the repository is gone", completionDB{}, payload, workq.Done, false},
		{"malformed", completionDB{repo: repo}, []byte("{"), workq.Done, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			log, ev := newBundlesScansEnv(t, &bundlesScansMockDB{})
			events := &recordingPublisher{}

			var hooked []string

			h := NewVulnHandler(tt.db, log, ev, nil).WithPublisher(events).
				WithScanHook(func(_, artifactID string) { hooked = append(hooked, artifactID) })

			got := h.handleScanCompletion(t.Context(), workq.Request{Kind: database.VulnScanCompletedKind, Payload: tt.payload})
			if got != tt.want {
				t.Errorf("result = %v, want %v", got, tt.want)
			}

			wantHooks, wantEvents := 0, 0
			if tt.raised {
				wantHooks, wantEvents = 1, 2 // scan.completed and vulnerability.found
			}

			if len(hooked) != wantHooks || len(events.all()) != wantEvents {
				t.Errorf("hooked = %v, events = %+v; want %d and %d", hooked, events.all(), wantHooks, wantEvents)
			}
		})
	}
}
