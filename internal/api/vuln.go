// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/bgtask"
	"github.com/openartifact/openartifact/internal/config"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/exploit"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/vuln"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/internal/workq"
	"github.com/openartifact/openartifact/pkg/logger"
)

// VulnStore is the part of the database VulnHandler needs.
type VulnStore interface {
	repoAccessStore
	CreateVulnScanResult(ctx context.Context, result *models.VulnScanResult) error
	StartVulnScanAttempt(ctx context.Context, result *models.VulnScanResult, expectedUpdatedAt *time.Time) error
	DeleteVulnScanResult(ctx context.Context, repoID string, id string) error
	DeleteVulnScanResultForAttempt(ctx context.Context, repoID, id, attemptID string) error
	GetComponentByID(ctx context.Context, id string) (*models.Component, error)
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	GetDebPackageByID(ctx context.Context, id string) (*models.DebPackage, error)
	GetDebianDistributionsByRepo(ctx context.Context, repoID string) ([]models.DebianDistribution, error)
	ListDockerTagsByDigest(ctx context.Context, repoID, digest string) ([]*models.DockerTag, error)
	GetProxyCacheProvenance(ctx context.Context, repoID string, id string) (*models.ProxyCacheProvenance, error)
	GetVulnScanResult(ctx context.Context, repoID string, artifactID string) (*models.VulnScanResult, error)
	GetVulnScanResultByScanner(ctx context.Context, repoID, artifactID, scanner string) (*models.VulnScanResult, error)
	GetVulnScanResultByID(ctx context.Context, repoID string, id string) (*models.VulnScanResult, error)
	IsArtifactQuarantined(ctx context.Context, repoID string, keys []string) (bool, error)
	ListLicensePolicies(ctx context.Context, repoID string) ([]*models.LicensePolicy, error)
	ListVulnScanOverview(ctx context.Context, params models.VulnScanListParams) (*models.VulnScanOverviewPage, error)
	ListVulnScanResultsPage(ctx context.Context, params models.VulnScanResultParams) ([]*models.VulnScanResult, int, error)
	SetVulnScanQuarantine(
		ctx context.Context,
		repoID, id string,
		quarantined bool,
		unchangedSince *time.Time,
	) (*models.VulnScanResult, error)
	UpdateVulnScanResult(ctx context.Context, result *models.VulnScanResult) error
	UpdateVulnScanResultForAttempt(ctx context.Context, result *models.VulnScanResult) (bool, error)
	RestoreVulnScanResultForAttempt(ctx context.Context, before *models.VulnScanResult, attemptID string) error
	RequestVulnRescan(ctx context.Context, repoID, artifactID, scanner string) (bool, error)
	PendingVulnRescan(ctx context.Context, resultID string) (bool, error)
	DeferVulnScan(ctx context.Context, repoID, artifactID, scanner, packageName, ecosystem string) error
	ListVulnRescans(ctx context.Context, ecosystem string, abandonedBefore time.Time, limit int) ([]models.VulnRescanTarget, error)
	// LockVulnScanAttempt returns the release of the lock and whether it was
	// acquired: not while another process holds it, nor while the locks held
	// already take their share of the connection pool.
	LockVulnScanAttempt(ctx context.Context, attemptID string) (func(), bool, error)
	// RenewVulnScanAttempt restarts the lease of a running attempt when a worker
	// begins its scan; false when the attempt no longer owns the row.
	RenewVulnScanAttempt(ctx context.Context, repoID, id, attemptID string) (bool, error)
	VulnScanOverviewSummary(ctx context.Context, repoName string) (*models.VulnScanSummary, error)
}

// VulnHandler handles vulnerability scanning endpoints.
type VulnHandler struct {
	repoAccess

	// scanSem bounds the number of concurrently running background scans.
	scanSem chan struct{}

	// importGate bounds the imported scan results decoded at once.
	importGate base.Gate

	// rescanOwed is set while owed image scans wait for a scan slot: the next
	// slot freed (freeScanSlot) wakes the rescan recovery through rescanWake,
	// at most once per rescanWakeGap, instead of leaving them to its next tick.
	rescanOwed    atomic.Bool
	rescanWake    chan struct{}
	rescanWakeGap time.Duration

	// scanners builds the scanner backends and reports their availability.
	scanners *vuln.Registry

	// newBackend builds the scanner backend for a scanner name; tests replace it.
	newBackend func(name string) vuln.ScannerBackend

	// imageScanners scan an image an SBOM ingest starts (WithImageScanners).
	imageScanners []string

	// osvMirror is the mirror configuration reported by the status endpoint.
	osvMirror config.OSVMirrorConfig

	// apkSources resolves the release and source package of a scanned apk.
	apkSources *vuln.ApkSources

	// publisher, when set, announces scan.completed, vulnerability.found and
	// quarantine.changed (scan_events.go).
	publisher webhook.Publisher

	// onScanned, when set, is told about every scan that produced results.
	onScanned func(repoID, artifactID string)

	// tasks runs the background scans; they are cancelled at server shutdown.
	tasks *bgtask.Runner

	// exploit marks findings with the KEV and EPSS signals; never nil.
	exploit *exploit.Enricher

	// images reads the SBOMs ingested for container images; nil when the
	// server has none, which refuses the scan of an image.
	images ImageSBOMs

	// attestations, when set, adds the attestation presence check to the
	// digest gate.
	attestations AttestationLookup

	// bundledFiles and bundledBlobs read the scanned package for the
	// dependencies inside it; nil leaves them out (WithBundled).
	bundledFiles BundledStore
	bundledBlobs storage.BlobStore

	// fwd, when set (server.role=web), receives the scans for a worker process
	// to run (ForwardScansTo).
	fwd *workq.Store
	db  VulnStore
}

// WithExploit sets the enricher that marks findings with the CISA KEV and
// FIRST EPSS signals (the default has no feeds: findings carry their severity
// as priority).
func (h *VulnHandler) WithExploit(e *exploit.Enricher) *VulnHandler {
	h.exploit = e
	return h
}

// WithTasks runs the background scans under the server lifecycle: they are
// cancelled and awaited when the runner shuts down.
func (h *VulnHandler) WithTasks(tasks *bgtask.Runner) *VulnHandler {
	h.tasks = tasks
	return h
}

// WithPublisher enables the scan.completed, vulnerability.found and
// quarantine.changed webhook events.
func (h *VulnHandler) WithPublisher(p webhook.Publisher) *VulnHandler {
	h.publisher = p
	return h
}

// WithScanHook sets a function called after each completed (or partial) scan
// was stored; the Dependency-Track integration uses it to push fresh results.
func (h *VulnHandler) WithScanHook(f func(repoID, artifactID string)) *VulnHandler {
	h.onScanned = f
	return h
}

// WithOSVMirror tells the handler how the local OSV mirror is configured, for
// the status endpoint.
func (h *VulnHandler) WithOSVMirror(cfg config.OSVMirrorConfig) *VulnHandler {
	h.osvMirror = cfg
	return h
}

const (
	// maxConcurrentVulnScans bounds background scan goroutines per handler.
	maxConcurrentVulnScans = 4

	// vulnScanTimeout bounds the scanner backend call.
	vulnScanTimeout = 120 * time.Second

	// imageScanTimeout bounds the scanner calls of the scan of one image.
	imageScanTimeout = 20 * time.Minute

	// vulnPersistTimeout bounds the final DB write, independent of the scan context.
	vulnPersistTimeout = 30 * time.Second
)

// normalizeVulnScanners merges the request's scanner and scanners into a
// sorted, duplicate-free list (default: osv). ok is false when any name is not
// a known scanner.
func normalizeVulnScanners(single string, list []string) ([]string, bool) {
	names := make([]string, 0, len(list)+1)
	if single != "" {
		names = append(names, single)
	}

	names = append(names, list...)

	if len(names) == 0 {
		return []string{"osv"}, true
	}

	return vuln.NormalizeScanners(names)
}

// NewVulnHandler creates a new vulnerability handler. scanners provides the
// scanner backends and their availability; nil means the defaults (trivy and
// grype from PATH, no database refresh).
func NewVulnHandler(db VulnStore, log *logger.Logger, evaluator *auth.Evaluator, scanners *vuln.Registry) *VulnHandler {
	if scanners == nil {
		scanners = vuln.NewRegistry(log, vuln.Options{})
	}

	return &VulnHandler{
		repoAccess: newRepoAccess(db, log, evaluator),
		scanSem:    make(chan struct{}, maxConcurrentVulnScans),
		importGate: base.NewGate(maxConcurrentImportParses),
		rescanWake: make(chan struct{}, 1),
		// An owed scan can fail fast (an SBOM that does not read) and be owed
		// again: the gap keeps freed slots from restarting it in a loop.
		rescanWakeGap: 15 * time.Second,
		scanners:      scanners,
		newBackend:    scanners.Backend,
		imageScanners: []string{"osv"},
		tasks:         bgtask.New(context.Background()),
		exploit:       exploit.NewEnricher(nil, exploit.DefaultEPSSThreshold), db: db,
	}
}

// WithApkSources lets a scan of a stored or cached apk file find its Alpine
// release and source package; without it an apk package is not scanned.
func (h *VulnHandler) WithApkSources(s *vuln.ApkSources) *VulnHandler {
	h.apkSources = s

	return h
}

// RegisterRoutes registers vulnerability scanning routes.
func (h *VulnHandler) RegisterRoutes(authedRouter chi.Router, pathPrefix string) {
	authedRouter.Post(pathPrefix+"/vuln/scan", h.handleScan)
	authedRouter.Post(pathPrefix+"/vuln/scans/import", h.handleImportScan)
	authedRouter.Get(pathPrefix+"/gate", h.handleGateDigest)
	authedRouter.Get(pathPrefix+"/vuln/scanners", h.handleListScanners)
	authedRouter.Get(pathPrefix+"/vuln/scans", h.handleListScans)
	authedRouter.Get(pathPrefix+"/vuln/scans/{id}", h.handleGetScan)
	authedRouter.Get(pathPrefix+"/vuln/scans/{id}/export", h.handleExportScan)
	authedRouter.Get(pathPrefix+"/vuln/scans/{id}/gate", h.handleGateScan)
	authedRouter.Post(pathPrefix+"/vuln/scans/{id}/quarantine", h.handleQuarantine)
	authedRouter.Delete(pathPrefix+"/vuln/scans/{id}", h.handleDeleteScan)
}

// handleListScanners reports which vulnerability scanners can run on this
// server, so clients can disable the ones that cannot and say why.
func (h *VulnHandler) handleListScanners(w http.ResponseWriter, r *http.Request) {
	if !requireAdmin(w, r, h.evaluator) {
		return
	}

	statuses := h.scanners.Status()
	out := make([]responses.VulnScannerResponse, 0, len(statuses))

	for _, s := range statuses {
		out = append(out, vulnScannerToResponse(s))
	}

	writeJSON(w, http.StatusOK, map[string]any{"scanners": out})
}

func vulnScannerToResponse(s vuln.ScannerStatus) responses.VulnScannerResponse {
	resp := responses.VulnScannerResponse{
		Name:      s.Name,
		Available: s.Available,
		Ready:     s.Ready,
		DBState:   nonEmptyString(s.DBState),
		Code:      nonEmptyString(s.Code),
		Message:   nonEmptyString(s.Message),
		DocsURL:   nonEmptyString(s.DocsURL),

		InstallState: nonEmptyString(s.InstallState),
	}

	if !s.DBUpdatedAt.IsZero() {
		at := s.DBUpdatedAt.UTC().Format(time.RFC3339)
		resp.DBUpdatedAt = &at
	}

	return resp
}

// handleScan initiates a vulnerability scan for a package.
func (h *VulnHandler) handleScan(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	repo, ok := h.adminRepo(w, r, "scan vuln")
	if !ok {
		return
	}

	var body struct {
		ArtifactID     string   `json:"artifact_id"`
		PackageName    string   `json:"package_name"`
		PackageVersion string   `json:"package_version"`
		Ecosystem      string   `json:"ecosystem"`
		Scanner        string   `json:"scanner"`
		Scanners       []string `json:"scanners"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeBadJSON(w, err)
		return
	}

	if msg := validateArtifactID(body.ArtifactID); msg != "" {
		writeError(w, http.StatusBadRequest, "validation_failed", msg)
		return
	}

	// The scan of an image names no package: it covers the packages of its SBOM.
	isImage := strings.EqualFold(body.Ecosystem, vuln.ImageEcosystem)

	if body.Ecosystem == "" || !isImage && (body.PackageName == "" || body.PackageVersion == "") {
		writeError(w, http.StatusBadRequest, "validation_failed", "artifact_id, package_name, package_version, and ecosystem are required")
		return
	}

	if len(body.PackageName) > maxArtifactIDLen || len(body.PackageVersion) > maxNameLen || len(body.Ecosystem) > maxNameLen {
		writeError(w, http.StatusBadRequest, "validation_failed", "package_name, package_version or ecosystem is too long")
		return
	}

	scanners, ok := normalizeVulnScanners(body.Scanner, body.Scanners)
	if !ok {
		writeError(w, http.StatusBadRequest, "validation_failed", "scanner and scanners must be among: osv, trivy, grype")
		return
	}

	if isImage {
		h.handleImageScan(w, r, repo, body.ArtifactID, scanners)
		return
	}

	// Refused before anything is stored: a scan no scanner can run is not a
	// failed scan. When only some scanners support the ecosystem the scan runs
	// and records the others as failed scanners.
	if !slices.ContainsFunc(scanners, func(n string) bool { return vuln.SupportsEcosystem(n, body.Ecosystem) }) {
		writeError(w, http.StatusBadRequest, "validation_failed",
			fmt.Sprintf("ecosystem %q is not supported by the requested scanners: %s", body.Ecosystem, strings.Join(scanners, ", ")))

		return
	}

	// Grype needs the distribution of a deb or rpm; when it is unknown osv
	// scans instead, and the stored scan names the scanners that really run.
	pkg, scanners, err := h.scanPlan(ctx, repo, body.ArtifactID,
		vuln.Package{Name: body.PackageName, Version: body.PackageVersion, Ecosystem: body.Ecosystem}, scanners)
	if err != nil {
		h.log.Errorw("scan vuln: db error resolving the package distribution", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	// Reserve a background-scan slot before creating any state, so a flood of
	// requests cannot spawn unbounded goroutines or leave rows stuck "scanning".
	// A handler that forwards its scans runs none, so it has no slot.
	if !h.reserveScanSlot() {
		w.Header().Set("Retry-After", "10")
		writeError(w, http.StatusTooManyRequests, "too_many_scans", "too many vulnerability scans in progress")

		return
	}

	// Create initial scan result with "scanning" status
	now := time.Now()
	scanResult := &models.VulnScanResult{
		RepositoryID:    repo.ID,
		ArtifactID:      body.ArtifactID,
		PackageName:     body.PackageName,
		PackageVersion:  body.PackageVersion,
		Ecosystem:       body.Ecosystem,
		Scanner:         strings.Join(scanners, ","),
		ScanStatus:      "scanning",
		Vulnerabilities: []models.Vulnerability{},
		FailedScanners:  []string{},
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	undo, err := h.storeScanning(ctx, scanResult, false)
	if err != nil {
		h.releaseScanSlot()

		if errors.Is(err, database.ErrVulnScanConflict) {
			writeError(w, http.StatusConflict, "conflict", "a vulnerability scan is already running or the result changed")
			return
		}

		h.log.Errorw("scan vuln: db error creating scan result", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if !h.startScan(ctx, w, scanResult, pkg, undo) {
		return
	}

	resp, err := h.scanResponse(ctx, scanResult)
	if err != nil {
		h.dbError(w, "scan vuln: exploit signals", err)
		return
	}

	writeJSON(w, http.StatusOK, resp)
}

// reserveScanSlot reserves a background-scan slot; it is false when all are
// taken.
func (h *VulnHandler) reserveScanSlot() bool {
	if h.fwd != nil {
		return true
	}

	select {
	case h.scanSem <- struct{}{}:
		return true
	default:
		return false
	}
}

func (h *VulnHandler) releaseScanSlot() {
	if h.fwd == nil {
		h.freeScanSlot()
	}
}

// freeScanSlot gives back a slot taken from scanSem, and wakes the rescan
// recovery when owed image scans wait for one.
func (h *VulnHandler) freeScanSlot() {
	<-h.scanSem

	if h.rescanOwed.Load() {
		h.wakeRescanRecovery()
	}
}

// oweRescan records that owed image scans wait for a scan slot. A slot freed
// before the flag was set did not see it: one that is free now wakes the
// recovery here, so no free slot leaves the owed scans to the next tick.
func (h *VulnHandler) oweRescan() {
	h.rescanOwed.Store(true)

	if len(h.scanSem) < cap(h.scanSem) {
		h.wakeRescanRecovery()
	}
}

func (h *VulnHandler) wakeRescanRecovery() {
	select {
	case h.rescanWake <- struct{}{}:
	default:
	}
}

// startScan runs the scan of the stored result in the background, or hands it
// to a worker process. It answers the request and returns false when it could
// not.
func (h *VulnHandler) startScan(
	ctx context.Context,
	w http.ResponseWriter,
	scanResult *models.VulnScanResult,
	pkg vuln.Package,
	undo func(context.Context) error,
) bool {
	if err := h.queueScan(ctx, scanResult, pkg, undo); err != nil {
		h.dbError(w, "scan vuln: queueing the scan for the worker", err)
		return false
	}

	return true
}

// storeScanning stores scan in the "scanning" state. A completed result with
// the same package identity keeps its findings visible while the new scan runs.
// The write is conditional on the version read, and undo only affects a row
// still owned by this attempt.
//
// owedOnly is for the scans nobody asked for just now (the rescan recovery, the
// follow-up of a request): they start only over a row that still owes a scan,
// one with a pending request or one abandoned while running. As the write takes
// only the version read, a request met or a scan started meanwhile (each moves
// the version) makes it ErrVulnScanConflict, which those callers skip.
func (h *VulnHandler) storeScanning(
	ctx context.Context, scan *models.VulnScanResult, owedOnly bool,
) (func(context.Context) error, error) {
	prev, err := h.db.GetVulnScanResultByScanner(ctx, scan.RepositoryID, scan.ArtifactID, scan.Scanner)
	if err != nil {
		return nil, fmt.Errorf("read the stored scan: %w", err)
	}

	// A running attempt owns the row until its lease runs out; after that no task
	// can still complete it (its final write failed, or the process exited), and
	// a new attempt takes the row over. The attempt id keeps a late writer of the
	// old attempt from overwriting the new one.
	abandoned := prev != nil && prev.ScanStatus == "scanning" && time.Since(leaseStart(prev)) > scanLease(prev.Ecosystem)
	if prev != nil && prev.ScanStatus == "scanning" && !abandoned {
		return nil, database.ErrVulnScanConflict
	}

	if owedOnly && !owesScan(prev, abandoned) {
		return nil, database.ErrVulnScanConflict
	}

	attemptID := uuid.NewString()
	scan.AttemptID = attemptID

	var expectedUpdatedAt *time.Time
	if prev != nil {
		before := *prev
		if abandoned {
			// Undo must not bring back a "scanning" row nothing will finish.
			before.ScanStatus = "failed"
			before.ScanError = "the previous scan did not finish"
			// Nor drop the scan the abandoned image scan still owes: undone, the
			// row asks the rescan recovery (ListVulnRescans) for it again.
			if strings.EqualFold(prev.Ecosystem, vuln.ImageEcosystem) {
				before.RescanRequested = true
			}
		}

		expectedUpdatedAt = &prev.UpdatedAt
		if prev.Scanner == scan.Scanner &&
			prev.PackageName == scan.PackageName &&
			prev.PackageVersion == scan.PackageVersion &&
			prev.Ecosystem == scan.Ecosystem {
			*scan = *prev
			scan.AttemptID = attemptID
		}
		scan.ScanStatus = "scanning"

		if err := h.db.StartVulnScanAttempt(ctx, scan, expectedUpdatedAt); err != nil {
			return nil, fmt.Errorf("mark the stored scan as scanning: %w", err)
		}

		return func(ctx context.Context) error {
			return h.db.RestoreVulnScanResultForAttempt(ctx, &before, attemptID)
		}, nil
	}

	scan.ScanStatus = "scanning"
	if err := h.db.StartVulnScanAttempt(ctx, scan, nil); err != nil {
		return nil, fmt.Errorf("store the scan: %w", err)
	}

	return func(ctx context.Context) error {
		return h.db.DeleteVulnScanResultForAttempt(ctx, scan.RepositoryID, scan.ID, attemptID)
	}, nil
}

// leaseStart is when the lease of the running attempt of prev began: its start,
// not its last write, which a rescan request moves without the attempt being
// alive. A row from before the start was recorded counts from its last write.
func leaseStart(prev *models.VulnScanResult) time.Time {
	if prev.AttemptStartedAt != nil {
		return *prev.AttemptStartedAt
	}

	return prev.UpdatedAt
}

// owesScan reports whether the stored result prev still owes a scan: it holds
// a request no scan met, or its running scan was abandoned.
func owesScan(prev *models.VulnScanResult, abandoned bool) bool {
	return abandoned || prev != nil && prev.RescanRequested && prev.ScanStatus != "scanning"
}

// queueScan runs the scan of the stored result in the background, or hands it
// to a worker process. The caller holds a scan slot (reserveScanSlot), which
// the scan releases; when queueing fails undo puts back what was stored before
// the scan (storeScanning), and the slot is the caller's to release.
func (h *VulnHandler) queueScan(
	ctx context.Context,
	scanResult *models.VulnScanResult,
	pkg vuln.Package,
	undo func(context.Context) error,
) error {
	if h.fwd != nil {
		if err := h.forwardScan(ctx, scanResult, pkg); err != nil {
			if undoErr := undo(context.WithoutCancel(ctx)); undoErr != nil {
				h.log.Errorw("scan vuln: restoring the scan that could not be queued", "error", undoErr)
			}

			return err
		}

		return nil
	}

	// The goroutine owns its own copy: the handler keeps reading scanResult
	// while the scan mutates its result, which would be a data race.
	job := *scanResult

	h.tasks.Go(func(ctx context.Context) {
		handedOn := false
		defer func() {
			if !handedOn {
				h.releaseScanSlot()
			}
		}()

		// Nothing retries a scan this process started: a result it could not
		// store leaves the row to the lease (scanLease).
		if followUp, _ := h.performScan(ctx, &job, pkg); followUp {
			handedOn = h.startFollowUpScan(ctx, &job)
		}
	})

	return nil
}

// scanOutcome runs the scanners the result names: on the one package of the
// request, or, for the scan of an image, on every package of its SBOM. note is
// extra client-safe text for the stored scan error.
func (h *VulnHandler) scanOutcome(ctx context.Context, scanResult *models.VulnScanResult, pkg vuln.Package) (vuln.Outcome, string) {
	// The scanner field holds one name or several joined by ",".
	names := strings.Split(scanResult.Scanner, ",")

	if strings.EqualFold(scanResult.Ecosystem, vuln.ImageEcosystem) {
		return h.imageOutcome(ctx, scanResult, names)
	}

	backends := make([]vuln.ScannerBackend, 0, len(names))

	for _, name := range names {
		backends = append(backends, h.newBackend(name))
	}

	return vuln.Run(ctx, h.log, backends, pkg), ""
}

// scanTimeout bounds the scanner calls of a scan: an image has many packages.
func scanTimeout(ecosystem string) time.Duration {
	if strings.EqualFold(ecosystem, vuln.ImageEcosystem) {
		return imageScanTimeout
	}

	return vulnScanTimeout
}

// scanLeaseGrace covers the wait for a scan slot or a worker on top of the
// scan and persist timeouts.
const scanLeaseGrace = 10 * time.Minute

// scanLease is how long a "scanning" result belongs to its attempt: past it,
// no task can still complete the scan and a new attempt may take the row over.
func scanLease(ecosystem string) time.Duration {
	return scanTimeout(ecosystem) + vulnPersistTimeout + scanLeaseGrace
}

// joinScanErrors joins the non-empty parts of a stored scan error.
func joinScanErrors(parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), "; ")
}

// performScan performs the actual vulnerability scan of pkg with the scanners
// the result names. It reports whether an SBOM that arrived during the scan
// asked for another one (startFollowUpScan), and the error of a result it could
// not store: the attempt still owns the row, so a retry of the request can
// scan again. A result a newer attempt superseded, or one that names no
// attempt, is dropped without an error.
func (h *VulnHandler) performScan(ctx context.Context, scanResult *models.VulnScanResult, pkg vuln.Package) (bool, error) {
	// ctx is the server lifecycle context: the scan ends with the server, and
	// the result below is still stored as failed.
	ctx, cancel := context.WithTimeout(ctx, scanTimeout(scanResult.Ecosystem))
	defer cancel()

	// The copy read before the start may carry the request that start met; only
	// a scan that could not run asks for another one (imageOutcome).
	scanResult.RescanRequested = false

	// A scanner that cannot run is a failed scan, never "no vulnerabilities".
	// Run logs the failure details; only the sanitized text is stored.
	outcome, note := h.scanOutcome(ctx, scanResult, pkg)
	scanResult.Bundled = h.bundledOutcome(ctx, scanResult)

	scanError := joinScanErrors(outcome.PublicError(), note)
	failedScanners := outcome.FailedScanners()

	// A rescan that finds what the stored result holds only moves the scan
	// date: the findings stay as they are. Anything else replaces them.
	if sameScanResult(scanResult, scanError, failedScanners, outcome.Vulnerabilities) {
		h.log.Debugw("vuln scan: result unchanged, only the scan date is updated",
			"repository_id", scanResult.RepositoryID, "artifact_id", scanResult.ArtifactID)
	} else {
		scanResult.ScanError = scanError
		scanResult.FailedScanners = failedScanners
		scanResult.Vulnerabilities = outcome.Vulnerabilities
		scanResult.VulnCount = len(outcome.Vulnerabilities)
		scanResult.KEVCount = 0
		scanResult.MaxEPSS = nil

		scanResult.CriticalCount, scanResult.HighCount, scanResult.MediumCount, scanResult.LowCount = vuln.CountSeverities(
			outcome.Vulnerabilities,
		)
	}

	scanResult.ScanStatus = outcome.Status

	now := time.Now()
	scanResult.ScannedAt = &now
	scanResult.UpdatedAt = now

	// Persist with a fresh context: the scan context may already have expired
	// (scanner timeout) or been cancelled (shutdown), which would otherwise
	// leave the row stuck "scanning".
	persistCtx, persistCancel := context.WithTimeout(context.Background(), vulnPersistTimeout)
	defer persistCancel()

	// The aggregates are as of this scan; a failed read leaves zeros, which the
	// next feed import corrects.
	if aggs, err := h.exploit.Aggregates(persistCtx, scanResult.Vulnerabilities); err != nil {
		h.log.Errorw("vuln scan: reading exploit signals", "error", err)
	} else if len(aggs) == 1 {
		scanResult.KEVCount, scanResult.MaxEPSS = aggs[0].KEVCount, aggs[0].MaxEPSS
	}

	// Only the attempt that owns the row completes it: a scan a newer attempt
	// took over (or one that names no attempt) stores nothing, and announces,
	// hooks and hands on nothing either.
	if scanResult.AttemptID == "" {
		h.log.Errorw("vuln scan: dropping the result of a scan that names no attempt",
			"repository_id", scanResult.RepositoryID, "artifact_id", scanResult.ArtifactID)

		return false, nil
	}

	updated, err := h.db.UpdateVulnScanResultForAttempt(persistCtx, scanResult)
	if err != nil {
		h.log.Errorw("vuln scan: db error updating scan result", "error", err)
		return false, fmt.Errorf("store the scan result: %w", err)
	}

	if !updated {
		h.log.Infow("vuln scan: a newer attempt took the result over; this scan's result is dropped",
			"repository_id", scanResult.RepositoryID, "artifact_id", scanResult.ArtifactID)

		return false, nil
	}

	// Announced before onScanned on purpose: the events report the stored scan. With
	// a full audit buffer this can hold back the onScanned work (Dependency-Track
	// push, attestation) by up to announceTimeout plus the DB round trips, about 12s.
	h.announceScan(persistCtx, scanResult)

	if h.onScanned != nil && (scanResult.ScanStatus == "completed" || scanResult.ScanStatus == "partial") {
		h.onScanned(scanResult.RepositoryID, scanResult.ArtifactID)
	}

	// A scan that could not run stored its request again: the rescan recovery
	// retries it after its interval, not a follow-up at once, which would spin
	// while the cause lasts.
	if scanResult.RescanRequested {
		return false, nil
	}

	return h.claimRescan(persistCtx, scanResult), nil
}

// claimRescan reports a request for another scan of the image that was just
// scanned. Only image scans take requests (ScanImage). The request stays stored
// until the follow-up scan starts, which clears it.
func (h *VulnHandler) claimRescan(ctx context.Context, scanResult *models.VulnScanResult) bool {
	if !strings.EqualFold(scanResult.Ecosystem, vuln.ImageEcosystem) {
		return false
	}

	claimed, err := h.db.PendingVulnRescan(ctx, scanResult.ID)
	if err != nil {
		h.log.Errorw("vuln scan: reading the rescan request of an image", "result_id", scanResult.ID, "error", err)
		return false
	}

	return claimed
}

// sameScanResult reports whether a scan that ended with scanError,
// failedScanners and vulns found what the stored result already holds. A result
// that never finished a scan (no scan date) holds nothing to compare with. The
// order of the findings does not matter.
func sameScanResult(stored *models.VulnScanResult, scanError string, failedScanners []string, vulns []models.Vulnerability) bool {
	if stored.ScannedAt == nil || stored.ScanError != scanError || len(stored.Vulnerabilities) != len(vulns) {
		return false
	}

	if !slices.Equal(sortedCopy(stored.FailedScanners), sortedCopy(failedScanners)) {
		return false
	}

	a, err := vulnKeys(stored.Vulnerabilities)
	if err != nil {
		return false
	}

	b, err := vulnKeys(vulns)
	if err != nil {
		return false
	}

	return slices.Equal(a, b)
}

// vulnKeys returns the findings as sorted JSON documents, for an order-free
// comparison of every field.
func vulnKeys(vulns []models.Vulnerability) ([]string, error) {
	keys := make([]string, len(vulns))

	for i, v := range vulns {
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}

		keys[i] = string(b)
	}

	slices.Sort(keys)

	return keys, nil
}

func sortedCopy(s []string) []string {
	out := slices.Clone(s)
	slices.Sort(out)

	return out
}

// maxScanArtifactFilter bounds the artifact_id values of one scan list request.
const maxScanArtifactFilter = 100

// scanArtifactFilter reads the artifact_id values that narrow a list of scans or
// SBOMs. It answers the request and returns false when they are not valid.
func scanArtifactFilter(w http.ResponseWriter, r *http.Request) ([]string, bool) {
	ids := r.URL.Query()["artifact_id"]
	if len(ids) > maxScanArtifactFilter {
		msg := fmt.Sprintf("at most %d artifact_id values are allowed", maxScanArtifactFilter)
		writeError(w, http.StatusBadRequest, "validation_failed", msg)

		return nil, false
	}

	for _, id := range ids {
		if msg := validateArtifactID(id); msg != "" {
			writeError(w, http.StatusBadRequest, "validation_failed", msg)
			return nil, false
		}
	}

	return ids, true
}

// maxScanPage is the highest page of a scan list: every page is served as asked,
// and the offset of this one still fits an int.
const maxScanPage = math.MaxInt / 100

// handleListScans lists a page of the vulnerability scan results of a
// repository, or of the artifacts named by ?artifact_id (repeatable). The
// findings of a scan can be megabytes, so they are only included on request.
func (h *VulnHandler) handleListScans(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.securityRepo(w, r, "list vuln scans")
	if !ok {
		return
	}

	q := r.URL.Query()

	artifactIDs, ok := scanArtifactFilter(w, r)
	if !ok {
		return
	}

	page := queryIntParam(r, "page", 1, 1, maxScanPage)
	perPage := queryIntParam(r, "per_page", 50, 1, 100)
	params := models.VulnScanResultParams{
		RepositoryID:   repo.ID,
		ArtifactIDs:    artifactIDs,
		VulnerableOnly: q.Get("vulnerable") == "true",
		WithFindings:   q.Get("include_vulnerabilities") == "true",
		Limit:          perPage,
		Offset:         (page - 1) * perPage,
	}

	results, total, err := h.db.ListVulnScanResultsPage(r.Context(), params)
	if err != nil {
		h.dbError(w, "list vuln scans: db error", err)
		return
	}

	out, err := h.listedScans(r.Context(), results, params.WithFindings)
	if err != nil {
		h.dbError(w, "list vuln scans: exploit signals", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"scans":    out,
		"page":     page,
		"per_page": perPage,
		"total":    total,
		"has_more": page*perPage < total,
	})
}

// listedScans converts the scans of a list, with their annotated findings or
// without any.
func (h *VulnHandler) listedScans(
	ctx context.Context, results []*models.VulnScanResult, withFindings bool,
) ([]responses.VulnScanResultResponse, error) {
	if withFindings {
		return h.scanResponses(ctx, results)
	}

	return mapList(results, func(res *models.VulnScanResult) responses.VulnScanResultResponse {
		out := vulnScanResultToMap(res, nil, h.exploit.Threshold())
		out.Vulnerabilities = nil

		return out
	}), nil
}

// handleGetScan gets a specific vulnerability scan result.
func (h *VulnHandler) handleGetScan(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.securityRepo(w, r, "get vuln scan")
	if !ok {
		return
	}

	result, ok := fetchInRepo(w, r, h.repoAccess, repo, "get vuln scan: db error", "vuln scan", h.db.GetVulnScanResultByID)
	if !ok {
		return
	}

	resp, err := h.scanResponse(r.Context(), result)
	if err != nil {
		h.dbError(w, "get vuln scan: exploit signals", err)
		return
	}

	if resp.Bundled, err = h.bundledResponse(r.Context(), result.Bundled); err != nil {
		h.dbError(w, "get vuln scan: exploit signals", err)
		return
	}

	// Who populated a proxy cache (user, token, address) is for administrators;
	// a security reader gets the scan without it.
	admin, err := principalIsAdmin(r.Context(), currentPrincipal(r), h.evaluator)
	if err != nil {
		h.dbError(w, "get vuln scan: auth evaluation", err)
		return
	}

	if admin && repo.RepoType == repotype.Proxy {
		prov, err := h.db.GetProxyCacheProvenance(r.Context(), repo.ID, result.ArtifactID)
		if err != nil {
			h.dbError(w, "get vuln scan: cache origin", err)
			return
		}

		resp.CacheOrigin = cacheOriginResponse(prov)
	}

	writeJSON(w, http.StatusOK, resp)
}

// handleQuarantine updates the quarantine status of a vulnerable artifact.
func (h *VulnHandler) handleQuarantine(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]
	ctx := r.Context()

	repo, ok := h.adminRepo(w, r, "quarantine vuln artifact")
	if !ok {
		return
	}

	decision, ok := decodeQuarantineBody(w, r)
	if !ok {
		return
	}

	quarantined := decision.quarantined

	if !requireUUID(w, id, "vuln scan") {
		return
	}

	before, err := h.db.GetVulnScanResultByID(ctx, repo.ID, id)
	if err != nil {
		h.log.Errorw("quarantine vuln artifact: db error fetching result", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	if before == nil {
		writeError(w, http.StatusNotFound, "not_found", "vuln scan not found")
		return
	}

	// Quarantine exactly the addressed scan result; the artifact-wide helper
	// would fail (multiple rows) when several scanners scanned the artifact.
	updated, err := h.db.SetVulnScanQuarantine(ctx, repo.ID, id, quarantined, decision.unchangedSince)
	if err != nil {
		writeQuarantineError(w, h.log, err, database.ErrVulnScanNotFound, "vuln")
		return
	}

	// Releasing what was not quarantined changes nothing and leaves no event.
	if quarantined || before.Quarantined {
		auditQuarantine(r, repo, quarantined, "vulnerability", updated.ArtifactID, updated.PackageName, updated.PackageVersion)
	}

	if quarantined != before.Quarantined {
		emitQuarantineChanged(r, h.publisher, repo, reviewQuarantine(
			quarantined, webhook.ScanKindVulnerability, updated.ArtifactID, updated.PackageName, updated.PackageVersion))
	}

	// The decision is committed: a failed read of the exploit signals must not
	// answer it as failed, or the client, which takes back only the decisions it
	// was answered (if_updated_at), could not undo it. The findings then carry
	// the priority of their severity alone.
	resp, err := h.scanResponse(ctx, updated)
	if err != nil {
		h.log.Errorw("quarantine vuln artifact: exploit signals; answering without them", "error", err)

		threshold := h.exploit.Threshold()
		resp = vulnScanResultToMap(updated, unannotatedFindings(updated.Vulnerabilities, threshold), threshold)
	}

	writeJSON(w, http.StatusOK, resp)
}

// unannotatedFindings are vulns without exploit signals: each with the priority
// of its severity.
func unannotatedFindings(vulns []models.Vulnerability, threshold float64) []exploit.Vulnerability {
	out := make([]exploit.Vulnerability, len(vulns))
	for i, v := range vulns {
		out[i] = exploit.Vulnerability{Vulnerability: v}
		out[i].Priority = exploit.PriorityOf(v.Severity, v.CVSS, false, nil, threshold)
	}

	return out
}

// handleDeleteScan deletes a vulnerability scan result.
func (h *VulnHandler) handleDeleteScan(w http.ResponseWriter, r *http.Request) {
	id := urlparams.Vars(r)["id"]
	ctx := r.Context()

	repo, ok := h.adminRepo(w, r, "delete vuln scan")
	if !ok {
		return
	}

	if !requireUUID(w, id, "vuln scan") {
		return
	}

	if err := h.db.DeleteVulnScanResult(ctx, repo.ID, id); err != nil {
		if errors.Is(err, database.ErrVulnScanNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "vuln scan not found")
			return
		}

		h.log.Errorw("delete vuln scan: db error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "database error")

		return
	}

	writeNoContent(w)
}

// vulnScanResultToMap converts a stored scan result to its response, with the
// annotated findings (nil: none) and the priority derived at threshold.
func vulnScanResultToMap(
	result *models.VulnScanResult,
	findings []exploit.Vulnerability,
	threshold float64,
) responses.VulnScanResultResponse {
	var scanError *string
	if result.ScanError != "" {
		scanError = &result.ScanError
	}

	failedScanners := result.FailedScanners
	if failedScanners == nil {
		failedScanners = []string{}
	}

	if findings == nil {
		findings = []exploit.Vulnerability{}
	}

	return responses.VulnScanResultResponse{
		ID:              result.ID,
		RepositoryID:    result.RepositoryID,
		ArtifactID:      result.ArtifactID,
		PackageName:     result.PackageName,
		PackageVersion:  result.PackageVersion,
		Ecosystem:       result.Ecosystem,
		Scanner:         result.Scanner,
		ScanStatus:      result.ScanStatus,
		Vulnerabilities: findings,
		VulnCount:       result.VulnCount,
		CriticalCount:   result.CriticalCount,
		HighCount:       result.HighCount,
		MediumCount:     result.MediumCount,
		LowCount:        result.LowCount,
		Quarantined:     result.Quarantined,
		CreatedAt:       formatTime(result.CreatedAt),
		UpdatedAt:       formatTime(result.UpdatedAt),
		ScannedAt:       formatTimePtr(result.ScannedAt),
		ScanError:       scanError,
		FailedScanners:  failedScanners,
		KEVCount:        result.KEVCount,
		MaxEPSS:         result.MaxEPSS,
		MetadataOnly:    result.MetadataOnly,
		Priority: string(vulnRowPriority(
			result.KEVCount, result.MaxEPSS, result.CriticalCount, result.HighCount, result.MediumCount, result.LowCount, threshold)),
	}
}
