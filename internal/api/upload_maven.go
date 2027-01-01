// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"crypto/sha1" //nolint:gosec // required by Maven protocol
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/bgtask"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/importmeta"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/licensemeta"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/pathseg"
	"github.com/openartifact/openartifact/internal/pomdeps"
	"github.com/openartifact/openartifact/internal/quota"
	"github.com/openartifact/openartifact/internal/repotype"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/internal/worker"
	"github.com/openartifact/openartifact/pkg/logger"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

const MaxMavenUploadBytes int64 = 1 << 30 // 1 GiB

// MavenUploadStore is the part of the database MavenUploadHandler needs.
type MavenUploadStore interface {
	inheritedPOMLicensesStore
	quarantineSiblingsStore
	recordPOMLicensesStore
	reevaluateWaitingPOMsStore
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	CreateMavenArtifact(ctx context.Context, a *models.MavenArtifact) error
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	DeleteMavenArtifact(ctx context.Context, id string) error
	GetDebBlobInfo(ctx context.Context, blobID string) (string, int64, error)
	GetOrCreateStorageQuota(ctx context.Context, repoID string) (*models.StorageQuota, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	ReserveStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) (bool, error)
	UpsertBlob(ctx context.Context, sha256 string, blobKey string, sizeBytes int64) (string, error)
}

type MavenUploadHandler struct {
	log         *logger.Logger
	db          MavenUploadStore
	blobStore   storage.BlobStore
	reg         *metrics.Registry
	mavenWorker *worker.MavenMetadataWorker
	publisher   webhook.Publisher
	// dependencies records the dependencies an uploaded pom declares; nil
	// records none.
	dependencies pomdeps.Store
	// rescans re-evaluates, in the background, the poms waiting for a parent
	// after a pom that may be one was stored.
	rescans *pomRescans
}

// WithTasks runs the re-evaluation of the poms waiting for a parent under the
// server lifecycle: it is cancelled at shutdown, which waits for it, bounded.
func (h *MavenUploadHandler) WithTasks(tasks *bgtask.Runner) *MavenUploadHandler {
	h.rescans.tasks = tasks

	return h
}

// SetDependencyRecorder wires the store that records the dependencies of every
// uploaded pom (the dependents of a package, see internal/pomdeps).
func (h *MavenUploadHandler) SetDependencyRecorder(s pomdeps.Store) {
	h.dependencies = s
}

// SetPublisher wires the webhook publisher for artifact.* events.
func (h *MavenUploadHandler) SetPublisher(p webhook.Publisher) {
	h.publisher = p
}

func NewMavenUploadHandler(
	log *logger.Logger,
	db MavenUploadStore,
	blobStore storage.BlobStore,
	reg *metrics.Registry,
) *MavenUploadHandler {
	h := &MavenUploadHandler{log: log, db: db, blobStore: blobStore, reg: reg}
	h.rescans = newPOMRescans(bgtask.New(context.Background()), pomRescanInterval, h.reevaluateWaiting)

	return h
}

// SetMavenWorker wires the debounced maven-metadata.xml regeneration worker.
// Call NotifyStale(repoID, groupID, artifactID) after each successful upload.
func (h *MavenUploadHandler) SetMavenWorker(w *worker.MavenMetadataWorker) {
	h.mavenWorker = w
}

// Register mounts PUT/DELETE using a true chi wildcard ("/*"), not a
// regexp param: chi's {name:regexp} params never span "/" (the tail
// delimiter defaults to '/', so the regexp is only ever tested against a
// single path segment), so {path:.*} can never match a multi-segment GAV
// path and silently 404s every real upload/delete.
func (h *MavenUploadHandler) Register(router chi.Router) {
	router.Put("/repos/maven/{name}/*", h.handlePut)
	router.Delete("/repos/maven/{name}/*", h.handleDelete)
}

// errMavenNotHosted is returned for writes to proxy and group repositories,
// which are read-only views.
var errMavenNotHosted = errors.New("maven repository is not hosted")

func (h *MavenUploadHandler) resolveRepoID(ctx context.Context, name string) (string, error) {
	repo, err := h.db.GetRepositoryByName(ctx, name)
	if err != nil {
		return "", err
	}

	if repo == nil || repo.Format != "maven" {
		return "", nil
	}

	if repo.RepoType != "" && repo.RepoType != repotype.Hosted {
		return "", errMavenNotHosted
	}

	return repo.ID, nil
}

// storedPath returns the path the file of the request is stored under: the
// decoded path of the URL, or the path as sent when the file exists only there
// (see the download handler in internal/format/maven).
func (h *MavenUploadHandler) storedPath(r *http.Request, repoID string) (string, error) {
	artPath, sent := urlparams.Decoded(r)["*"], urlparams.Vars(r)["*"]
	if artPath == sent {
		return artPath, nil
	}

	for _, p := range []string{artPath, sent} {
		art, err := h.db.GetMavenArtifactByPath(r.Context(), repoID, p)
		if err != nil {
			return artPath, fmt.Errorf("get maven artifact: %w", err)
		}

		if art != nil {
			return p, nil
		}
	}

	return artPath, nil
}

//nolint:gocyclo,cyclop // protocol handler: branching mirrors spec state machine
func (h *MavenUploadHandler) handlePut(w http.ResponseWriter, r *http.Request) {
	repoName := urlparams.Vars(r)["name"]

	// A publish to a group with a deploy target is authorized against the
	// target (middleware.WithGroupDeploy) and stored in it. This route is
	// registered beside the dispatcher, so it resolves the target itself.
	if target := middleware.GroupDeployFromContext(r.Context(), repoName); target != "" {
		repoName = target
	}

	uploadResult := "success"

	if h.reg != nil {
		defer func() { h.reg.CountUpload(metrics.FormatMaven, uploadResult) }()
	}

	repoID, err := h.resolveRepoID(r.Context(), repoName)
	if err != nil {
		if errors.Is(err, errMavenNotHosted) {
			uploadResult = "error"

			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "proxy and group repositories are read-only", http.StatusMethodNotAllowed)

			return
		}

		uploadResult = "error"

		h.log.Errorw("failed to resolve repo", "name", repoName, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if repoID == "" {
		uploadResult = "error"

		http.NotFound(w, r)

		return
	}

	artPath, err := h.storedPath(r, repoID)
	if err != nil {
		uploadResult = "error"

		h.log.Errorw("failed to look up artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	filename := filepath.Base(artPath)

	if !pathseg.Path(artPath) {
		uploadResult = "error"

		http.Error(w, "invalid maven repository path", http.StatusBadRequest)

		return
	}

	checksumSuffixes := []string{".md5", ".sha1", ".sha256", ".sha512"}
	for _, suffix := range checksumSuffixes {
		if strings.HasSuffix(filename, suffix) {
			_, _ = iocopy.Copy(io.Discard, http.MaxBytesReader(w, r.Body, MaxMavenUploadBytes))
			w.WriteHeader(http.StatusOK)

			return
		}
	}

	// maven-metadata.xml (and its checksums) is generated server-side from
	// the stored artifacts; a client-supplied copy is acknowledged and dropped.
	if filename == "maven-metadata.xml" {
		_, _ = iocopy.Copy(io.Discard, http.MaxBytesReader(w, r.Body, MaxMavenUploadBytes))
		w.WriteHeader(http.StatusOK)

		return
	}

	groupPath, artifactIDCoord, version, _, parseErr := pkgmaven.ParseRepositoryPath(artPath)
	if parseErr != nil || groupPath == "" || version == "" {
		uploadResult = "error"

		http.Error(w, "invalid maven repository path", http.StatusBadRequest)

		return
	}

	groupID := strings.ReplaceAll(groupPath, "/", ".")
	isSnapshot := pkgmaven.IsSnapshot(version)

	parts, ok := parseMavenFilename(filename, artifactIDCoord, version, isSnapshot)
	if !ok {
		uploadResult = "error"

		http.Error(w, "filename does not match artifactId-version in path", http.StatusBadRequest)

		return
	}

	if err := quota.Precheck(r.Context(), h.db, repoID, r.ContentLength); err != nil {
		uploadResult = "error"

		if errors.Is(err, quota.ErrExceeded) {
			quota.WriteExceeded(w)

			return
		}

		h.log.Errorw("failed to precheck quota", "repository", repoName, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	limit := MaxMavenUploadBytes
	if parts.ext == "pom" {
		limit = pkgmaven.MaxPOMBytes
	}

	// One pass over the body: spooled with its SHA-256 and the SHA-1 Maven
	// clients fetch. MD5 and SHA-512 are not computed here; the download side
	// derives them from the blob on request.
	hSHA1 := sha1.New() //nolint:gosec // required by Maven protocol

	spool, err := base.SpoolLimited(http.MaxBytesReader(w, r.Body, limit+1), limit, hSHA1)
	if err != nil {
		uploadResult = "error"

		if _, ok := errors.AsType[*http.MaxBytesError](err); ok || errors.Is(err, base.ErrContentTooLarge) {
			http.Error(w, "payload too large", http.StatusRequestEntityTooLarge)
			return
		}

		h.log.Errorw("failed to read request body", "path", artPath, "error", err)
		http.Error(w, "failed to read body", http.StatusBadRequest)

		return
	}

	defer spool.Close()

	size := spool.Size()
	sha256Hex := spool.SHA256Hex()
	sha1Hex := hex.EncodeToString(hSHA1.Sum(nil))

	existing, err := h.db.GetMavenArtifactByPath(r.Context(), repoID, artPath)
	if err != nil {
		uploadResult = "error"

		h.log.Errorw("failed to check existing artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if existing != nil && existing.SHA256 == sha256Hex {
		// Identical content already stored (idempotent re-publish).
		w.WriteHeader(http.StatusOK)

		return
	}

	if existing != nil && !isSnapshot {
		uploadResult = "error"

		writeMavenConflict(w, "release artifact already exists with different content")

		return
	}

	var pomInfo pomLicenseInfo

	if parts.ext == "pom" && parts.classifier == "" {
		var rejected bool

		repo := &models.Repository{ID: repoID, Name: repoName, Format: "maven", RepoType: repotype.Hosted}
		art := &models.MavenArtifact{
			GroupID: groupID, ArtifactCoord: artifactIDCoord, Version: version,
			SnapshotTimestamp: parts.timestamp, SnapshotBuildNumber: parts.build, RepoPath: artPath,
		}

		if rejected, pomInfo = h.enforcePomLicenses(w, r, spool.Reader(), repo, art); rejected {
			uploadResult = "error"
			return
		}
	}

	// Reserve quota before persisting; released on every failure path below.
	if err := quota.Enforce(r.Context(), h.db, repoID, size); err != nil {
		uploadResult = "error"

		if errors.Is(err, quota.ErrExceeded) {
			quota.WriteExceeded(w)

			return
		}

		h.log.Errorw("failed to reserve quota", "repository", repoName, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	committed := false

	defer func() {
		if committed {
			return
		}

		if relErr := quota.Release(context.WithoutCancel(r.Context()), h.db, repoID, size); relErr != nil {
			h.log.Warnw("failed to release quota", "repository", repoName, "error", relErr)
		}
	}()

	// An administrator importing from another manager may preserve the origin
	// timestamp (see importmeta); everyone else is stamped "now".
	createdAt := importmeta.CreatedAt(r.Context())
	if createdAt.IsZero() {
		createdAt = time.Now()
	}

	art := models.MavenArtifact{
		RepositoryID:        repoID,
		GroupID:             groupID,
		ArtifactCoord:       artifactIDCoord,
		Version:             version,
		Classifier:          parts.classifier,
		Extension:           parts.ext,
		SnapshotTimestamp:   parts.timestamp,
		SnapshotBuildNumber: parts.build,
		IsSnapshot:          isSnapshot,
		KeepExisting:        !isSnapshot,
		RepoPath:            artPath,
		SHA256:              sha256Hex,
		SHA1:                sha1Hex,
		CreatedAt:           createdAt,
		UpdatedAt:           time.Now(),
	}

	var (
		stage     string
		insertErr error
	)

	// The bytes are stored first; existence is re-checked under the blob lock,
	// which covers only the DB work below.
	blob := storage.SeekerBlob(sha256Hex, spool.Reader(), map[string]string{
		"sha256":    sha256Hex,
		"format":    "maven",
		"repo_name": repoName,
	})

	lockErr := storage.CommitBlob(r.Context(), h.db, h.blobStore, blob, func(ctx context.Context, blobKey string) error {
		// package_files.blob_id references blobs(id); register the blob row.
		blobID, upsertErr := h.db.UpsertBlob(ctx, sha256Hex, blobKey, size)
		if upsertErr != nil {
			stage = "upsert blob"

			return upsertErr
		}

		art.BlobID = blobID

		insertErr = h.db.CreateMavenArtifact(ctx, &art)
		if insertErr != nil {
			stage = "create artifact"

			return insertErr
		}

		return nil
	})
	if lockErr != nil {
		uploadResult = "error"

		// The blob is content-addressed and may be referenced by other
		// artifacts; SafeDeleteBlob only removes it once nothing references it.
		if delErr := storage.SafeDeleteBlob(context.WithoutCancel(r.Context()), h.db, h.blobStore, sha256Hex); delErr != nil {
			h.log.Warnw("failed to clean up blob after error", "sha256", sha256Hex, "error", delErr)
		}

		if insertErr != nil && isUniqueViolation(insertErr) {
			uploadResult = h.answerMavenRace(w, r, repoID, artPath, sha256Hex)

			return
		}

		if storeErr, isStore := errors.AsType[*storage.StoreError](lockErr); isStore {
			stage = "store blob"
			if storeErr.Op == "check" {
				stage = "check blob"
			}
		}

		h.log.Errorw("maven upload failed", "stage", stage, "path", artPath, "error", lockErr)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	committed = true

	if replaced := art.Replaced; replaced != nil {
		// Snapshot overwrite: the content the write really replaced no longer
		// counts (a concurrent overwrite may have changed it since the read
		// above), and its blob may now be unreferenced.
		if relErr := quota.Release(r.Context(), h.db, repoID, replaced.SizeBytes); relErr != nil {
			h.log.Warnw("failed to release quota for replaced artifact", "repository", repoName, "error", relErr)
		}

		if delErr := storage.SafeDeleteBlob(r.Context(), h.db, h.blobStore, replaced.SHA256); delErr != nil {
			h.log.Warnw("failed to clean up replaced blob", "sha256", replaced.SHA256, "error", delErr)
		}
	}

	if h.mavenWorker != nil {
		h.mavenWorker.NotifyStale(repoID, groupID, artifactIDCoord)
	}

	h.afterPOMStored(r.Context(), repoID, art.ID, pomInfo)

	if parts.ext == "pom" && parts.classifier == "" {
		h.recordPOMDependencies(r.Context(), &models.PackageDependencySource{
			RepositoryID: repoID, FileID: art.ID, DependentName: groupID + ":" + artifactIDCoord,
			DependentVersion: version, SHA256: sha256Hex,
		}, spool.Reader())
	}

	webhook.Emit(r.Context(), h.publisher, repoID, webhook.EventArtifactUploaded,
		webhook.ArtifactPayload(webhook.EventArtifactUploaded, webhook.Artifact{
			Repository: repoName,
			Format:     "maven",
			Name:       groupID + ":" + artifactIDCoord,
			Version:    version,
			Path:       artPath,
			SHA256:     sha256Hex,
			Size:       size,
		}))

	statusCode := http.StatusCreated
	if existing != nil {
		statusCode = http.StatusOK
	}

	// The package id is what the properties API addresses artifacts by.
	w.Header().Set("X-Oa-Artifact-Id", art.ID)
	w.WriteHeader(statusCode)
}

// pomDependenciesTimeout bounds recording the dependencies of one uploaded pom.
const pomDependenciesTimeout = 10 * time.Second

// recordPOMDependencies records the dependencies the stored pom declares, for
// the dependents of the packages it names. A failure is logged; the upload has
// succeeded and the backfill reads the pom again.
func (h *MavenUploadHandler) recordPOMDependencies(ctx context.Context, src *models.PackageDependencySource, pom io.Reader) {
	if h.dependencies == nil {
		return
	}

	// The upload is committed: recording is not cancelled with the request, but
	// it must not hold the response on a busy database either.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), pomDependenciesTimeout)
	defer cancel()

	err := pomdeps.Record(ctx, h.dependencies, src, pom)

	switch {
	case err == nil:
	case errors.Is(err, pomdeps.ErrUnreadable):
		h.log.Debugw("maven upload: pom dependencies not recorded", "package", src.DependentName, "error", err)
	default:
		h.log.Warnw("maven upload: recording pom dependencies failed", "artifact_id", src.FileID, "error", err)
	}
}

// parseUploadedPOM parses the spooled pom from its start; nil when it cannot be
// read or parsed.
func parseUploadedPOM(pomFile io.Reader) *pkgmaven.POM {
	pom, err := pkgmaven.ParsePOM(pomFile)
	if err != nil {
		return nil
	}

	return pom
}

// pomLicenseInfo is what the license check learned about an uploaded pom, for
// the work that follows the store.
type pomLicenseInfo struct {
	// inherits is set when the pom declares no license and has a <parent>: its
	// licenses (inherited, possibly none yet) are recorded as its scan result.
	inherits  bool
	inherited []string
	// mayBeParent is set for a pom-packaged pom, which other poms may inherit
	// their licenses from.
	mayBeParent bool
}

// enforcePomLicenses applies the license policy to the licenses declared in
// the uploaded .pom, or inherited from its <parent> chain when it declares none
// (parents are looked up in this repository only; an absent parent leaves the
// licenses unresolved, see afterPOMStored). The jar is stored before the pom,
// so its siblings are already in the repository. It returns true when it wrote
// the rejection. On a rejection the sibling files already stored for the same
// group, artifact and version (of a timestamped snapshot: for the same build)
// are quarantined best-effort, so the blocked version cannot be downloaded
// through them. A pom that cannot be read declares nothing the policy can
// check: without a blocking policy it is admitted, with one it is refused with
// 422 LICENSE_METADATA_UNREADABLE.
func (h *MavenUploadHandler) enforcePomLicenses(
	w http.ResponseWriter,
	r *http.Request,
	pomFile io.Reader,
	repo *models.Repository,
	art *models.MavenArtifact,
) (bool, pomLicenseInfo) {
	repoID := repo.ID

	pom := parseUploadedPOM(pomFile)
	if pom == nil {
		return licensepolicy.RefuseUnderivable(w, r, h.db, h.log, repoID), pomLicenseInfo{}
	}

	info := pomLicenseInfo{mayBeParent: strings.EqualFold(strings.TrimSpace(pom.Packaging), "pom")}
	licenses := licensemeta.ParsePOM(pom)

	if parent := licensemeta.POMParent(pom); parent != nil {
		inherited, _, err := inheritedPOMLicenses(r.Context(), h.db, h.blobStore, repoID, parent)
		if err != nil {
			h.log.Warnw("maven upload: parent pom licenses could not be resolved", "path", art.RepoPath, "error", err)

			if licensepolicy.RefuseUnderivable(w, r, h.db, h.log, repoID) {
				return true, info
			}
		}

		info.inherits, info.inherited, licenses = true, inherited, inherited
	}

	if !licensepolicy.Enforce(w, r, h.db, h.log, repoID, licenses...) {
		return false, info
	}

	quarantineSiblings(context.WithoutCancel(r.Context()), h.db, h.log, h.publisher, repo, art, licenses, actorOf(r))

	return true, info
}

// afterPOMStored does what follows a pom being stored: a pom that inherits its
// licenses gets its scan result recorded (empty while the parent is not
// stored), and a pom that may be a parent schedules the re-evaluation of the
// poms still waiting for one (in the background, coalesced per repository, see
// pomRescans). Failures are logged; the upload has succeeded.
func (h *MavenUploadHandler) afterPOMStored(ctx context.Context, repoID, artifactID string, info pomLicenseInfo) {
	if info.inherits {
		err := recordPOMLicenses(context.WithoutCancel(ctx), h.db, h.log, repoID, artifactID, info.inherited)
		if err != nil {
			h.log.Warnw("maven upload: recording inherited licenses failed", "artifact_id", artifactID, "error", err)
		}
	}

	if info.mayBeParent {
		h.rescans.schedule(repoID)
	}
}

// reevaluateWaiting is the scheduled re-evaluation of the poms of repoID that
// wait for a parent.
func (h *MavenUploadHandler) reevaluateWaiting(ctx context.Context, repoID string) {
	n, err := reevaluateWaitingPOMs(ctx, h.db, h.blobStore, h.log, h.publisher, repoID)
	if err != nil {
		h.log.Warnw("maven upload: re-evaluating poms waiting for a parent failed", "repository_id", repoID, "error", err)

		return
	}

	if n > 0 {
		h.log.Infow("maven upload: poms re-evaluated after their parent was stored", "repository_id", repoID, "count", n)
	}
}

// errMavenImmutableRelease is the client-facing 409 text for a delete of a
// release artifact of an immutable repository (trash.ErrImmutableRelease).
const errMavenImmutableRelease = "released versions are immutable in this repository; an admin may override with force"

// answerMavenRace answers an upload that lost the insert of artPath to a
// concurrent one: a success when that one stored the same content, else a
// conflict. It returns the upload metric result.
func (h *MavenUploadHandler) answerMavenRace(w http.ResponseWriter, r *http.Request, repoID, artPath, sha256Hex string) string {
	winner, err := h.db.GetMavenArtifactByPath(r.Context(), repoID, artPath)
	if err != nil {
		h.log.Errorw("failed to check existing artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return "error"
	}

	if winner != nil && winner.SHA256 == sha256Hex {
		w.WriteHeader(http.StatusOK)

		return "success"
	}

	writeMavenConflict(w, "release artifact already exists with different content")

	return "error"
}

func writeMavenConflict(w http.ResponseWriter, msg string) {
	body, err := json.Marshal(map[string]string{"error": msg})
	if err != nil {
		http.Error(w, msg, http.StatusConflict)

		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusConflict)
	_, _ = w.Write(body)
}

// blobSize returns the stored size of the blob (row id + content digest of a
// stored artifact), or 0 when it cannot be determined.
func (h *MavenUploadHandler) blobSize(ctx context.Context, blobID, sha256Hex string) int64 {
	if blobID != "" {
		if _, n, err := h.db.GetDebBlobInfo(ctx, blobID); err == nil && n > 0 {
			return n
		}
	}

	// The blob's key is its digest, except for the aliases a lookup knows. The
	// size is asked either way: a blob can be readable without the primary
	// store holding it.
	key := sha256Hex
	if id, ok, err := h.blobStore.ExistsBySHA256(ctx, sha256Hex); err == nil && ok {
		key = id
	}

	if n, err := h.blobStore.GetSize(ctx, key); err == nil {
		return n
	}

	h.log.Warnw("failed to determine blob size", "sha256", sha256Hex)

	return 0
}

func (h *MavenUploadHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	vars := urlparams.Vars(r)
	repoName := vars["name"]

	repoID, err := h.resolveRepoID(r.Context(), repoName)
	if err != nil {
		if errors.Is(err, errMavenNotHosted) {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "proxy and group repositories are read-only", http.StatusMethodNotAllowed)

			return
		}

		h.log.Errorw("failed to resolve repo", "name", repoName, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if repoID == "" {
		http.NotFound(w, r)
		return
	}

	artPath, err := h.storedPath(r, repoID)
	if err != nil {
		h.log.Errorw("failed to look up artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if strings.HasSuffix(artPath, "/") {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	version, parseErr := parseRepositoryPathVersion(artPath)
	if parseErr != nil || version == "" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	art, err := h.db.GetMavenArtifactByPath(r.Context(), repoID, artPath)
	if err != nil {
		h.log.Errorw("failed to look up artifact", "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if art == nil {
		http.NotFound(w, r)
		return
	}

	if err := trash.GuardReleaseByName(r, h.db, repoName, "maven", art.Version); err != nil {
		if errors.Is(err, trash.ErrImmutableRelease) {
			writeMavenConflict(w, errMavenImmutableRelease)
			return
		}

		h.log.Errorw("failed to check release immutability", "repo", repoName, "path", artPath, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	size := h.blobSize(r.Context(), art.BlobID, art.SHA256)

	err = trash.Delete(r.Context(), h.db, trash.Request{
		RepoID: repoID, Kind: models.TrashKindMaven, IDs: []string{art.ID}, Resource: artPath,
	}, func() error {
		if delErr := h.db.DeleteMavenArtifact(r.Context(), art.ID); delErr != nil {
			return delErr
		}

		if relErr := quota.Release(r.Context(), h.db, repoID, size); relErr != nil {
			h.log.Warnw("failed to release quota", "repository", repoName, "error", relErr)
		}

		if blobErr := storage.SafeDeleteBlob(r.Context(), h.db, h.blobStore, art.SHA256); blobErr != nil {
			h.log.Warnw("failed to clean up blob after delete", "sha256", art.SHA256, "error", blobErr)
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, database.ErrTrashNotFound) {
			http.NotFound(w, r)
			return
		}

		h.log.Errorw("failed to delete artifact", "id", art.ID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if h.mavenWorker != nil {
		h.mavenWorker.NotifyStale(repoID, art.GroupID, art.ArtifactCoord)
	}

	webhook.Emit(r.Context(), h.publisher, repoID, webhook.EventArtifactDeleted,
		webhook.ArtifactPayload(webhook.EventArtifactDeleted, webhook.Artifact{
			Repository: repoName,
			Format:     "maven",
			Name:       art.GroupID + ":" + art.ArtifactCoord,
			Version:    art.Version,
			Path:       artPath,
			SHA256:     art.SHA256,
			Size:       size,
		}))

	w.WriteHeader(http.StatusNoContent)
}

// parseRepositoryPathVersion extracts only the version from a Maven repository path.
func parseRepositoryPathVersion(path string) (string, error) {
	groupPath, artifactID, version, filename, err := pkgmaven.ParseRepositoryPath(path)
	_ = groupPath
	_ = artifactID
	_ = filename

	return version, err
}

// mavenFileParts is the result of splitting a Maven filename.
type mavenFileParts struct {
	classifier string
	ext        string
	timestamp  string // timestamped snapshots only
	build      int    // timestamped snapshots only
}

// parseMavenFilename splits filename into classifier, extension and (for
// timestamped snapshots) timestamp/build number, given the path's artifactId
// and version. Extensions may contain dots (tar.gz, jar.asc).
func parseMavenFilename(filename, artifactID, version string, isSnapshot bool) (mavenFileParts, bool) {
	var parts mavenFileParts

	prefix := artifactID + "-" + version

	if isSnapshot {
		if t, bn, _, err := pkgmaven.ParseSnapshotTimestamp(filename); err == nil {
			base := strings.TrimSuffix(version, "-SNAPSHOT")
			prefix = artifactID + "-" + base + "-" + t + "-" + strconv.Itoa(bn)
			parts.timestamp, parts.build = t, bn
		}
	}

	rest, found := strings.CutPrefix(filename, prefix)
	if !found {
		return mavenFileParts{}, false
	}

	if after, ok := strings.CutPrefix(rest, "-"); ok {
		cls, e, hasExt := strings.Cut(after, ".")
		if !hasExt || e == "" || cls == "" {
			return mavenFileParts{}, false
		}

		parts.classifier, parts.ext = cls, e

		return parts, true
	}

	if after, ok := strings.CutPrefix(rest, "."); ok && after != "" {
		parts.ext = after

		return parts, true
	}

	return mavenFileParts{}, false
}
