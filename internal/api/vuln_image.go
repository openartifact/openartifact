// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/vuln"
)

// imageDigestRe is a manifest digest, the id of the scan of an image.
var imageDigestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// errScanSlots is returned when all background-scan slots are taken.
var errScanSlots = errors.New("too many vulnerability scans in progress")

// ImageSBOMs reads the SBOMs ingested for container images.
type ImageSBOMs interface {
	// HasSBOM reports whether the image has a stored SBOM.
	HasSBOM(ctx context.Context, repoID, digest string) (bool, error)
	// Components lists the packages of the image's SBOMs.
	Components(ctx context.Context, repoID, digest string) ([]sbom.Component, error)
}

// AttestationSummary counts the attestations an image has.
type AttestationSummary struct {
	// Total is the number of attestations and signatures indexed for the image.
	Total int
	// Verified is how many of them verified against a trusted identity.
	Verified int
	// Failed is how many were checked and did not verify.
	Failed int
}

// AttestationLookup answers the attestation presence check of the digest gate.
type AttestationLookup interface {
	AttestationSummary(ctx context.Context, repoID, subjectDigest string) (AttestationSummary, error)
}

// WithImages sets the reader of the SBOMs of container images, which enables
// the vulnerability scan and the license evaluation of an image.
func (h *VulnHandler) WithImages(images ImageSBOMs) *VulnHandler {
	h.images = images
	return h
}

// WithImageScanners sets the scanners of the image scans an SBOM ingest starts
// (ScanImage), normalized (vuln.NormalizeScanners). The default is osv.
func (h *VulnHandler) WithImageScanners(scanners []string) *VulnHandler {
	h.imageScanners = scanners
	return h
}

// WithAttestations adds the attestation check to the digest gate.
func (h *VulnHandler) WithAttestations(a AttestationLookup) *VulnHandler {
	h.attestations = a
	return h
}

// ScanImage starts the vulnerability scan of an image from its stored SBOM, as
// a scan started by an SBOM ingest. The scan ends like any other: stored, then
// announced to the scan hook.
//
// A scan of the image that is already running may have read its components
// before this SBOM was committed: it is asked to be followed by another scan
// (startFollowUpScan) instead of being refused. A scan that cannot be started
// now (every scan slot taken, a failed start) is recorded as owed and started
// by the rescan recovery (RecoverRescans); only when even that record fails is
// the error returned.
func (h *VulnHandler) ScanImage(ctx context.Context, repoID, digest string) error {
	scanners := h.imageScanners

	err := h.scanImageNow(ctx, repoID, digest, scanners)
	if err == nil {
		return nil
	}

	// The record outlives a cancelled ingest, but not a database that hangs.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), vulnPersistTimeout)
	defer cancel()

	deferErr := h.db.DeferVulnScan(recordCtx, repoID, digest, strings.Join(scanners, ","), digest, vuln.ImageEcosystem)
	if deferErr != nil {
		return errors.Join(err, fmt.Errorf("record the scan for later: %w", deferErr))
	}

	h.oweRescan()
	h.log.Infow("vuln scan: image scan could not start now; recorded for the rescan recovery",
		"repository_id", repoID, "digest", digest, "reason", err)

	return nil
}

// scanImageNow is ScanImage without the record of a scan it could not start.
func (h *VulnHandler) scanImageNow(ctx context.Context, repoID, digest string, scanners []string) error {
	for range maxScanImageAttempts {
		_, err := h.startImageScan(ctx, repoID, digest, scanners, false)
		if !errors.Is(err, database.ErrVulnScanConflict) {
			return err
		}

		requested, err := h.db.RequestVulnRescan(ctx, repoID, digest, strings.Join(scanners, ","))
		if err != nil {
			return fmt.Errorf("request a rescan: %w", err)
		}

		if requested {
			return nil
		}
		// The running scan ended meanwhile: start the next one now.
	}

	return fmt.Errorf("start scan: %w", database.ErrVulnScanConflict)
}

// maxScanImageAttempts bounds the starts ScanImage tries while scans of the
// image keep ending between its start and its rescan request.
const maxScanImageAttempts = 3

// startFollowUpScan starts the scan requested while done ran (ScanImage), in
// the scan slot of the caller. It reports whether the new scan took that slot
// over; a scan handed to a worker process takes none.
//
// The request stays stored until the new scan starts: a failed start (database
// or queue error) is retried a few times, and when it still fails the request
// is kept for a later attempt rather than cleared.
func (h *VulnHandler) startFollowUpScan(ctx context.Context, done *models.VulnScanResult) bool {
	delay := followUpRetryDelay

	for attempt := 1; ; attempt++ {
		_, err := h.startImageScanInSlot(ctx, done.RepositoryID, done.ArtifactID, strings.Split(done.Scanner, ","), true)

		switch {
		case err == nil:
			return h.fwd == nil
		case errors.Is(err, database.ErrVulnScanConflict):
			// Another scan started after the SBOM arrived, and reads it, or met
			// the request already.
			return false
		}

		h.log.Errorw("vuln scan: starting the scan a newer SBOM asked for",
			"repository_id", done.RepositoryID, "digest", done.ArtifactID, "attempt", attempt, "error", err)

		if attempt == maxFollowUpAttempts {
			return false
		}

		select {
		case <-ctx.Done():
			return false
		case <-time.After(delay):
		}

		delay *= 2
	}
}

const (
	// maxFollowUpAttempts bounds the starts of a requested follow-up scan.
	maxFollowUpAttempts = 3

	// followUpRetryDelay is the wait before the second start, doubled after.
	followUpRetryDelay = time.Second
)

// RecoverRescans starts the image scans a stopped follow-up left behind: those
// that ended with a rescan request no scan met (its start failed, or the
// process stopped first) and those abandoned while running (their process
// stopped). It stops when no scan slot is free, and the next slot freed starts
// another round (RunRescanRecovery); a scan another process started meanwhile
// is skipped.
func (h *VulnHandler) RecoverRescans(ctx context.Context) {
	abandonedBefore := time.Now().Add(-scanLease(vuln.ImageEcosystem))
	h.rescanOwed.Store(false)

	targets, err := h.db.ListVulnRescans(ctx, vuln.ImageEcosystem, abandonedBefore, rescanRecoveryBatch)
	if err != nil {
		h.log.Errorw("vuln scan: listing the image scans to start again", "error", err)
		return
	}

	// A full batch may leave more behind: the next freed slot asks again. Only
	// set here, never cleared: a scan recorded since the flag was cleared above
	// may be missing from the listing, and its own flag must stay.
	if len(targets) == rescanRecoveryBatch {
		h.rescanOwed.Store(true)
	}

	for _, t := range targets {
		_, err := h.startImageScan(ctx, t.RepositoryID, t.ArtifactID, strings.Split(t.Scanner, ","), true)

		switch {
		// A conflict: the scan was started elsewhere or no longer owed since
		// the listing.
		case err == nil, errors.Is(err, database.ErrVulnScanConflict):
		case errors.Is(err, errScanSlots):
			h.oweRescan()
			return
		default:
			h.log.Errorw("vuln scan: starting an image scan again",
				"repository_id", t.RepositoryID, "digest", t.ArtifactID, "error", err)
		}
	}
}

// RunRescanRecovery runs RecoverRescans now, then every interval and when a
// scan slot is freed while owed scans wait for one (at most once per
// rescanWakeGap), under the server lifecycle.
func (h *VulnHandler) RunRescanRecovery(interval time.Duration) {
	h.tasks.Go(func(ctx context.Context) {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			last := time.Now()
			h.RecoverRescans(ctx)

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-h.rescanWake:
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Until(last.Add(h.rescanWakeGap))):
				}
			}
		}
	})
}

// rescanRecoveryBatch bounds the image scans one recovery round starts.
const rescanRecoveryBatch = 50

// startImageScan stores a "scanning" result for the image and runs the scan.
// owedOnly starts it only over a result that still owes a scan (storeScanning).
func (h *VulnHandler) startImageScan(
	ctx context.Context, repoID, digest string, scanners []string, owedOnly bool,
) (*models.VulnScanResult, error) {
	if !h.reserveScanSlot() {
		return nil, errScanSlots
	}

	scan, err := h.startImageScanInSlot(ctx, repoID, digest, scanners, owedOnly)
	if err != nil {
		h.releaseScanSlot()
	}

	return scan, err
}

// startImageScanInSlot is startImageScan for a caller that holds a scan slot,
// which the scan releases once it was queued; on an error the slot stays the
// caller's.
func (h *VulnHandler) startImageScanInSlot(
	ctx context.Context, repoID, digest string, scanners []string, owedOnly bool,
) (*models.VulnScanResult, error) {
	now := time.Now()
	scan := &models.VulnScanResult{
		RepositoryID:    repoID,
		ArtifactID:      digest,
		PackageName:     digest,
		Ecosystem:       vuln.ImageEcosystem,
		Scanner:         strings.Join(scanners, ","),
		ScanStatus:      "scanning",
		Vulnerabilities: []models.Vulnerability{},
		FailedScanners:  []string{},
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	undo, err := h.storeScanning(ctx, scan, owedOnly)
	if err != nil {
		return nil, fmt.Errorf("store scan: %w", err)
	}

	if err := h.queueScan(ctx, scan, vuln.Package{Name: digest, Ecosystem: vuln.ImageEcosystem}, undo); err != nil {
		return nil, fmt.Errorf("queue scan: %w", err)
	}

	return scan, nil
}

// handleImageScan serves POST .../vuln/scan for the docker ecosystem: the scan
// of the packages of an image's SBOM. artifact_id is the manifest digest.
func (h *VulnHandler) handleImageScan(w http.ResponseWriter, r *http.Request, repo *models.Repository, digest string, scanners []string) {
	switch {
	case repo.Format != "docker":
		writeError(w, http.StatusBadRequest, "validation_failed", "the docker ecosystem needs a docker repository")
		return
	case !imageDigestRe.MatchString(digest):
		writeError(w, http.StatusBadRequest, "validation_failed", "artifact_id must be the manifest digest (sha256:<hex>) of the image")
		return
	}

	ctx := r.Context()

	has := false

	if h.images != nil {
		var err error
		if has, err = h.images.HasSBOM(ctx, repo.ID, digest); err != nil {
			h.dbError(w, "scan image: reading the SBOM", err)
			return
		}
	}

	if !has {
		writeError(w, http.StatusUnprocessableEntity, "no_sbom",
			"the image has no SBOM; attach one with cosign (attach sbom or attest) or push it as an OCI referrer")

		return
	}

	scan, err := h.startImageScan(ctx, repo.ID, digest, scanners, false)
	if errors.Is(err, errScanSlots) {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "too_many_scans", err.Error())

		return
	}

	if errors.Is(err, database.ErrVulnScanConflict) {
		writeError(w, http.StatusConflict, "conflict", "a vulnerability scan is already running or the result changed")
		return
	}

	if err != nil {
		h.dbError(w, "scan image: starting the scan", err)
		return
	}

	resp, err := h.scanResponse(ctx, scan)
	if err != nil {
		h.dbError(w, "scan image: exploit signals", err)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// imageOutcome scans every package of the image's SBOM. note is the client-safe
// text for the stored scan error: the components that were not scanned, or why
// the scan could not run.
func (h *VulnHandler) imageOutcome(ctx context.Context, scan *models.VulnScanResult, scanners []string) (vuln.Outcome, string) {
	failed := vuln.Outcome{Status: vuln.StatusFailed, Vulnerabilities: []models.Vulnerability{}}

	if h.images == nil {
		return failed, "image SBOMs are not available on this server"
	}

	comps, err := h.images.Components(ctx, scan.RepositoryID, scan.ArtifactID)
	if errors.Is(err, imagesbom.ErrTooLarge) {
		// Reading again finds the same packages: the failure is final, not owed.
		// A new SBOM of the image starts a new scan (ScanImage).
		return failed, fmt.Sprintf("the SBOMs of the image list more than %d packages, more than a scan reads; "+
			"attach a smaller SBOM and the image is scanned again", imagesbom.MaxComponents)
	}

	if errors.Is(err, imagesbom.ErrNoSBOM) {
		// The SBOM was removed after the scan was accepted: final for the same
		// reason, or the recovery would retry it until a new SBOM arrives.
		return failed, "the image has no SBOM; attach one and the image is scanned again"
	}

	if errors.Is(err, sbom.ErrUnreadable) {
		// Stored documents do not change: a retry would fail the same way.
		h.log.Errorw("image scan: the stored SBOM is unusable",
			"repository_id", scan.RepositoryID, "digest", scan.ArtifactID, "error", err)

		return failed, "an SBOM of the image is damaged or missing from storage; replace it and scan the image again"
	}

	if err != nil {
		h.log.Errorw("image scan: reading the SBOM", "repository_id", scan.RepositoryID, "digest", scan.ArtifactID, "error", err)
		// Any other failed read (database, storage outage, shutdown) says nothing of
		// the image: the scan stays owed and the rescan recovery retries it.
		scan.RescanRequested = true

		return failed, "the SBOM of the image could not be read"
	}

	purls := make([]string, len(comps))
	for i, c := range comps {
		purls[i] = c.PURL
	}

	out := vuln.RunComponents(ctx, h.log, h.newBackend, scanners, purls)
	note := joinScanErrors(out.ReplacedNote(), out.SkippedNote())

	// A shutdown (the lifecycle context cancelled, not the scan timeout) that cut
	// the scanners short says nothing of the image either: the scan stays owed.
	// A scanner that failed or timed out on its own keeps the result final.
	if out.Status != vuln.StatusCompleted && errors.Is(ctx.Err(), context.Canceled) {
		scan.RescanRequested = true
	}

	if out.Scanned == 0 {
		out.Status, out.Vulnerabilities = vuln.StatusFailed, []models.Vulnerability{}
		note = joinScanErrors("the SBOM names no package a scanner covers", note)
	}

	return out.Outcome, note
}

// readableRepo authorises a repository-scoped read of {name} (anonymous callers
// of a public repository included) and loads the repository: 403 without the
// read permission, 404 for an unknown repository.
func (h *VulnHandler) readableRepo(w http.ResponseWriter, r *http.Request, op string) (*models.Repository, bool) {
	p := currentPrincipal(r)
	if p == nil {
		writeError(w, http.StatusForbidden, "forbidden", "access denied")
		return nil, false
	}

	allowed, err := h.evaluator.Evaluate(r.Context(), *p, urlparams.Vars(r)["name"], "", "read")
	if err != nil {
		h.log.Errorw(op+": auth evaluation failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "auth evaluation failed")

		return nil, false
	}

	if !allowed {
		writeError(w, http.StatusForbidden, "forbidden", "access denied")
		return nil, false
	}

	return h.loadRepo(w, r, op)
}

// handleGateDigest serves GET /repositories/{name}/gate?digest=sha256:...: it
// aggregates, for one image, the vulnerability gate of its latest scan, the
// license policies over its SBOM, the quarantine flag and the attestations. The
// image passes only when every check passes; a missing scan is a failure.
func (h *VulnHandler) handleGateDigest(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.readableRepo(w, r, "gate image")
	if !ok {
		return
	}

	digest := r.URL.Query().Get("digest")
	if !imageDigestRe.MatchString(digest) {
		writeError(w, http.StatusBadRequest, "validation_failed", "digest must be a manifest digest (sha256:<hex>)")
		return
	}

	if repo.Format != "docker" {
		writeError(w, http.StatusBadRequest, "validation_failed", "the digest gate needs a docker repository")
		return
	}

	criteria, ok := gateCriteria(w, r, true)
	if !ok {
		return
	}

	ctx := r.Context()
	resp := responses.GateResponse{Digest: digest, ScanStatus: "none", Checks: []responses.GateCheck{}}

	steps := []func(context.Context, *models.Repository, string, exploit.Criteria, *responses.GateResponse) error{
		h.gateVulnerabilities, h.gateLicenses, h.gateQuarantine, h.gateAttestations,
	}

	for _, step := range steps {
		if err := step(ctx, repo, digest, criteria, &resp); err != nil {
			h.dbError(w, "gate image", err)
			return
		}
	}

	resp.Pass = true

	for _, c := range resp.Checks {
		if !c.Pass {
			resp.Pass, resp.Reason = false, c.Name+": "+c.Detail

			break
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

func (h *VulnHandler) gateVulnerabilities(
	ctx context.Context, repo *models.Repository, digest string, criteria exploit.Criteria, resp *responses.GateResponse,
) error {
	scan, err := h.db.GetVulnScanResult(ctx, repo.ID, digest)
	if err != nil {
		return fmt.Errorf("latest scan: %w", err)
	}

	if scan == nil {
		resp.Checks = append(resp.Checks, responses.GateCheck{Name: gateCheckVuln, Detail: "the image has not been scanned"})
		return nil
	}

	verdict, err := h.scanVerdict(ctx, criteria, scan)
	if err != nil {
		return err
	}

	resp.Scan, resp.ScanStatus = scan.ID, scan.ScanStatus
	resp.Checks = append(resp.Checks, verdict.Checks...)

	return nil
}

func (h *VulnHandler) gateLicenses(
	ctx context.Context, repo *models.Repository, digest string, _ exploit.Criteria, resp *responses.GateResponse,
) error {
	check := responses.GateCheck{Name: "license"}

	blocking, err := licensepolicy.HasBlocking(ctx, h.db, repo.ID)
	if err != nil {
		return fmt.Errorf("license policies: %w", err)
	}

	if !blocking {
		check.Pass, check.Detail = true, "no blocking license policy applies"
		resp.Checks = append(resp.Checks, check)

		return nil
	}

	has := false

	if h.images != nil {
		if has, err = h.images.HasSBOM(ctx, repo.ID, digest); err != nil {
			return fmt.Errorf("SBOM: %w", err)
		}
	}

	if !has {
		check.Detail = "a blocking license policy applies and the image has no SBOM to evaluate"
		resp.Checks = append(resp.Checks, check)

		return nil
	}

	comps, err := h.images.Components(ctx, repo.ID, digest)
	if err != nil {
		return fmt.Errorf("SBOM components: %w", err)
	}

	packages := make([]licensepolicy.Package, len(comps))

	for i, c := range comps {
		packages[i] = licensepolicy.Package{Name: c.Name, Licenses: c.Licenses}
		if c.Version != "" {
			packages[i].Name += "@" + c.Version
		}
	}

	blocked, err := licensepolicy.BlockedPackages(ctx, h.db, h.log, repo.ID, packages)
	if err != nil {
		return fmt.Errorf("license evaluation: %w", err)
	}

	if len(blocked) > 0 {
		check.Detail = blockedPackagesDetail(blocked)
	} else {
		check.Pass, check.Detail = true, fmt.Sprintf("%d package(s) evaluated, no blocking violation", len(comps))
	}

	resp.Checks = append(resp.Checks, check)

	return nil
}

// maxGatePackages bounds the packages a failed license check names.
const maxGatePackages = 5

func blockedPackagesDetail(blocked []licensepolicy.BlockedPackage) string {
	named := make([]string, 0, maxGatePackages)

	for _, b := range blocked[:min(len(blocked), maxGatePackages)] {
		named = append(named, b.Package+" ("+b.Violation+")")
	}

	detail := fmt.Sprintf("%d package(s) violate a blocking license policy: %s", len(blocked), strings.Join(named, ", "))
	if more := len(blocked) - len(named); more > 0 {
		detail += fmt.Sprintf(" and %d more", more)
	}

	return detail
}

func (h *VulnHandler) gateQuarantine(
	ctx context.Context, repo *models.Repository, digest string, _ exploit.Criteria, resp *responses.GateResponse,
) error {
	quarantined, err := h.db.IsArtifactQuarantined(ctx, repo.ID, []string{digest})
	if err != nil {
		return fmt.Errorf("quarantine: %w", err)
	}

	check := responses.GateCheck{Name: "quarantine", Pass: !quarantined, Detail: "the image is not quarantined"}
	if quarantined {
		check.Detail = "the image is quarantined"
	}

	resp.Checks = append(resp.Checks, check)

	return nil
}

func (h *VulnHandler) gateAttestations(
	ctx context.Context, repo *models.Repository, digest string, _ exploit.Criteria, resp *responses.GateResponse,
) error {
	if h.attestations == nil {
		return nil
	}

	sum, err := h.attestations.AttestationSummary(ctx, repo.ID, digest)
	if err != nil {
		return fmt.Errorf("attestations: %w", err)
	}

	check := responses.GateCheck{Name: "attestations"}

	switch {
	case sum.Total == 0:
		check.Detail = "the image has no signature or attestation"
	case sum.Failed > 0:
		check.Detail = fmt.Sprintf("%d of %d signature(s) and attestation(s) failed verification", sum.Failed, sum.Total)
	default:
		check.Pass = true
		check.Detail = fmt.Sprintf("%d signature(s) and attestation(s), %d verified", sum.Total, sum.Verified)
	}

	resp.Checks = append(resp.Checks, check)

	return nil
}
