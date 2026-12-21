// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/internal/workq"
)

// VulnScanRequestKind is the kind of the worker request that asks for a scan.
const VulnScanRequestKind = "vuln:scan"

// scanForwardTimeout bounds writing one scan request to the database.
const scanForwardTimeout = 5 * time.Second

// vulnScanRequest is the payload of a scan request: the stored result, which is
// in the "scanning" state, the attempt that stored it and the package it is for.
// The attempt fences the worker: once a newer attempt took the result over, the
// request is stale and its scan neither runs nor writes.
type vulnScanRequest struct {
	RepoID    string       `json:"repo_id"`
	ResultID  string       `json:"result_id"`
	AttemptID string       `json:"attempt_id,omitempty"`
	Package   vuln.Package `json:"package"`
}

// ForwardScansTo makes the handler hand its scans to a worker process
// (server.role=web): the scan is stored as "scanning" and a request is written
// to s, for a process running ServeScansFrom to run. A web process has no
// scanner installed and reserves no scan slot.
func (h *VulnHandler) ForwardScansTo(s *workq.Store) *VulnHandler {
	h.fwd = s
	return h
}

// ServeScansFrom makes the handler run the scans the requests claimed by c ask
// for, with the same concurrency bound as the scans of its own API, and raise
// the completion of the scans the OSV re-match took over.
func (h *VulnHandler) ServeScansFrom(c *workq.Consumer) {
	c.Handle(VulnScanRequestKind, func(ctx context.Context, r workq.Request) workq.Result {
		return h.handleScanRequest(ctx, r, func(done bool) { c.Settle(r.Kind, r.Key, done) })
	})
	c.Handle(database.VulnScanCompletedKind, h.handleScanCompletion)
}

// handleScanCompletion raises what the end of a scan does (its events, the scan
// hook) for a scan the OSV re-match completed in its place. The payload holds
// the result as it was stored: a later scan may have changed the row since. The
// request is done only after that, so a worker that stops halfway leaves it to
// another one, which may repeat the events.
func (h *VulnHandler) handleScanCompletion(ctx context.Context, r workq.Request) workq.Result {
	var res models.VulnScanResult
	if err := json.Unmarshal(r.Payload, &res); err != nil {
		h.log.Errorw("vuln scan: dropping a malformed scan completion", "key", r.Key, "error", err)
		return workq.Done
	}

	repo, err := h.db.GetRepositoryByID(ctx, res.RepositoryID)
	if err != nil {
		h.log.Errorw("vuln scan: reading the repository of a completed scan", "repository_id", res.RepositoryID, "error", err)
		return workq.Retry
	}

	if repo == nil { // deleted meanwhile
		return workq.Done
	}

	webhook.AnnounceVulnScan(ctx, h.publisher, repo, &res)

	if h.onScanned != nil {
		h.onScanned(res.RepositoryID, res.ArtifactID)
	}

	return workq.Done
}

// forwardScan writes the request for the scan stored as result, under a key of
// its own attempt: the request of an attempt never replaces the request of
// another (workq.Put refreshes the payload under a key), so a stale attempt
// that queues late cannot overwrite the request of the attempt that took its
// row over. The stale request runs nothing (handleScanRequest checks that its
// attempt still owns the row).
func (h *VulnHandler) forwardScan(ctx context.Context, result *models.VulnScanResult, pkg vuln.Package) error {
	payload, err := json.Marshal(vulnScanRequest{
		RepoID: result.RepositoryID, ResultID: result.ID, AttemptID: result.AttemptID, Package: pkg,
	})
	if err != nil {
		return fmt.Errorf("encode scan request: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), scanForwardTimeout)
	defer cancel()

	//nolint:wrapcheck // workq.Put names the request
	return h.fwd.Put(ctx, VulnScanRequestKind, result.ID+"/"+result.AttemptID, payload)
}

// legacyAttemptNamespace names the attempts that adopt legacy scans.
const legacyAttemptNamespace = "6f1c2a7e-3b4d-4e5f-9a0b-1c2d3e4f5a6b"

// legacyAttemptID is the attempt that adopts the legacy scan of resultID. It
// is derived, not random: the queued request names no attempt and cannot be
// rewritten, so a redelivery of it (the worker stopped after the adoption)
// finds its attempt by deriving it again, and resumes it.
func legacyAttemptID(resultID string) string {
	return uuid.NewSHA1(uuid.MustParse(legacyAttemptNamespace), []byte(resultID)).String()
}

// adoptLegacyScan fences the scan of a request written before scan attempts
// existed (an older web process during an upgrade): neither the request nor the
// stored row names an attempt. The row is taken over by its legacy attempt
// (legacyAttemptID), written only if it is still the version read, so the scan
// runs and completes fenced like any other. A row that names another attempt
// is never adopted: that attempt owns it and its own request runs the scan.
func (h *VulnHandler) adoptLegacyScan(ctx context.Context, result *models.VulnScanResult) error {
	adopted := *result
	adopted.AttemptID = legacyAttemptID(result.ID)

	if err := h.db.StartVulnScanAttempt(ctx, &adopted, &result.UpdatedAt); err != nil {
		return fmt.Errorf("adopt the scan of a request without attempt: %w", err)
	}

	*result = adopted

	return nil
}

// legacyRequestAttempt is the attempt a request that names none runs over the
// running result: the legacy attempt that adopts it (adoptLegacyScan), or that
// adopted it before a redelivery of the request. A result another attempt owns
// gives none, and the request is dropped.
func (h *VulnHandler) legacyRequestAttempt(ctx context.Context, result *models.VulnScanResult) (string, error) {
	switch result.AttemptID {
	case "":
		if err := h.adoptLegacyScan(ctx, result); err != nil {
			return "", err
		}

		return result.AttemptID, nil
	case legacyAttemptID(result.ID):
		// A redelivery: the adoption happened, its scan did not finish.
		return result.AttemptID, nil
	}

	return "", nil
}

// beginAttempt takes the lock of the attempt req names and restarts its lease.
// It returns the release of the lock and Later when the scan may run, or the
// result of the request, the lock already released, when it may not.
func (h *VulnHandler) beginAttempt(ctx context.Context, req vulnScanRequest) (func(), workq.Result) {
	// One process runs an attempt: a request claimed again while its scan still
	// runs elsewhere (the claim lapsed: a database outage, a paused process)
	// waits for a later claim, which finds the scan over, or, when that process
	// stopped, its lock gone and the attempt to resume. A lock refused because
	// the scans running here hold their share of the connection pool is retried
	// the same way, so their results keep a connection to be written with.
	unlock, locked, err := h.db.LockVulnScanAttempt(ctx, req.AttemptID)
	if err != nil || !locked {
		if err != nil {
			h.log.Errorw("vuln scan: locking the attempt of a request", "result_id", req.ResultID, "error", err)
		}

		return nil, workq.Retry
	}

	// The lease began when the request was queued; the scan gets its own from
	// now, so the time the request waited for a worker does not count against
	// it. A request nobody starts keeps the queued lease, which the rescan
	// recovery (an image) or a new start (any scan) takes over once it lapses.
	renewed, err := h.db.RenewVulnScanAttempt(ctx, req.RepoID, req.ResultID, req.AttemptID)
	if err != nil || !renewed {
		unlock()

		if err != nil {
			h.log.Errorw("vuln scan: renewing the lease of a request", "result_id", req.ResultID, "error", err)
			return nil, workq.Retry
		}

		// Taken over or finished since it was read: nothing is left to run.
		return nil, workq.Done
	}

	return unlock, workq.Later
}

// handleScanRequest starts the scan a request asks for. settle reports that the
// scan it started is over.
func (h *VulnHandler) handleScanRequest(ctx context.Context, r workq.Request, settle func(done bool)) workq.Result {
	var req vulnScanRequest
	if err := json.Unmarshal(r.Payload, &req); err != nil {
		h.log.Errorw("vuln scan: dropping a malformed scan request", "key", r.Key, "error", err)
		return workq.Done
	}

	select {
	case h.scanSem <- struct{}{}:
	default:
		return workq.Retry
	}

	result, err := h.db.GetVulnScanResultByID(ctx, req.RepoID, req.ResultID)
	if err == nil && result != nil && result.ScanStatus == "scanning" && req.AttemptID == "" {
		req.AttemptID, err = h.legacyRequestAttempt(ctx, result)
	}

	switch {
	case errors.Is(err, database.ErrVulnScanConflict):
		// The legacy scan changed while it was adopted. A newer attempt is not
		// the only writer (a rescan request or a quarantine moves the version of
		// a row nobody owns): a later delivery reads it again and drops the
		// request only when the scan is over or another attempt owns it.
		h.freeScanSlot()
		return workq.Retry
	case err != nil:
		h.freeScanSlot()

		h.log.Errorw("vuln scan: reading the stored scan of a request", "result_id", req.ResultID, "error", err)

		return workq.Retry
	case result == nil || result.ScanStatus != "scanning" || req.AttemptID == "" || result.AttemptID != req.AttemptID:
		// Deleted meanwhile, already scanned by an earlier claim, or taken over
		// by a newer attempt, whose own request runs that scan.
		h.freeScanSlot()
		return workq.Done
	}

	unlock, res := h.beginAttempt(ctx, req)
	if res != workq.Later {
		h.freeScanSlot()
		return res
	}

	h.tasks.Go(func(ctx context.Context) {
		handedOn := false
		defer func() {
			if !handedOn {
				h.freeScanSlot()
			}
		}()

		followUp, storeErr := h.performScan(ctx, result, req.Package)
		unlock()
		// Settled first: the follow-up scan of a forwarding handler is a new
		// request under the same key. A result that could not be stored keeps
		// the request: its retry finds the row still owned by this attempt and
		// scans again (a package scan has no other recovery).
		settle(storeErr == nil)

		if followUp {
			handedOn = h.startFollowUpScan(ctx, result)
		}
	})

	return workq.Later
}
