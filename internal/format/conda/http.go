// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package conda

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // required by protocol specification
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/importmeta"
	"github.com/openartifact/openartifact/internal/iocopy"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/presign"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	pkgconda "github.com/openartifact/openartifact/pkg/conda"
	"github.com/openartifact/openartifact/pkg/logger"
)

const maxCondaUploadBytes = 500 << 20

// HTTPStore is the part of the database HTTPHandler needs.
type HTTPStore interface {
	quarantine.Checker
	CountFileDownload(fileID string)
	BlobReferenceCount(ctx context.Context, sha256 string) (int, error)
	CondaRepodataStamp(ctx context.Context, repoID string, platform string) (string, error)
	CreateCondaPackage(ctx context.Context, pkg *models.CondaPackage) error
	DecrementStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) error
	DeleteCondaPackage(ctx context.Context, id string) error
	GetCondaPackageFile(
		ctx context.Context,
		repoID string,
		name string,
		version string,
		buildString string,
		platform string,
		extension string,
	) (*models.CondaPackage, error)
	GetRawArtifact(ctx context.Context, repoID string, path string) (*models.RawArtifact, error)
	GetRepositoryByName(ctx context.Context, name string) (*models.Repository, error)
	ListCondaPackages(ctx context.Context, repoID string, platform string) ([]*models.CondaPackage, error)
	ListLicensePolicies(ctx context.Context, repoID string) ([]*models.LicensePolicy, error)
	ReserveStorageUsage(ctx context.Context, repoID string, sizeBytes int64, artifactCount int) (bool, error)
	UpsertRawArtifact(ctx context.Context, artifact *models.RawArtifact) error
}

type HTTPHandler struct {
	*base.Handler

	DB HTTPStore
}

func NewHTTPHandler(log *logger.Logger, db HTTPStore, blobStore storage.BlobStore, baseURL string) *HTTPHandler {
	return &HTTPHandler{Handler: base.New("conda", log, db, blobStore, baseURL), DB: db}
}

// RegisterRepoRoutes registers Conda-specific routes on the provided sub-router.
// It does NOT wrap in r.Route() — callers are responsible for the path prefix.
func (h *HTTPHandler) RegisterRepoRoutes(r chi.Router) {
	r.Get("/{platform}/repodata.json", h.handleRepodata)
	r.Get("/{platform}/{filename}", h.handleDownload)
	r.Post("/{platform}", h.handleUpload)
	r.Delete("/{platform}/{filename}", h.handleDelete)
}

func (h *HTTPHandler) RegisterRoutes(r chi.Router, prefix string) {
	r.Route(prefix, func(r chi.Router) {
		h.RegisterRepoRoutes(r)
	})
	h.Log.Infow("conda handler registered", "prefix", prefix)
}

// platformOf returns the platform the URL names. One the package_files column
// cannot hold is answered 400 here, instead of failing in the database as a 500.
func platformOf(w http.ResponseWriter, r *http.Request) (string, bool) {
	platform := urlparams.Vars(r)["platform"]
	if !validPlatform(platform) {
		http.Error(w, "invalid platform", http.StatusBadRequest)
		return "", false
	}

	return platform, true
}

// resolveRepo returns the ID of the repository named in the URL. When there is
// none (unknown repository or a lookup failure) it writes the response and
// returns "".
func (h *HTTPHandler) resolveRepo(w http.ResponseWriter, r *http.Request) string {
	return h.ResolveRepoIDOrRespond(w, r, urlparams.Vars(r)["name"])
}

// repodataEntry is the repodata.json record of one package file.
func repodataEntry(pkg *models.CondaPackage, platform string) map[string]any {
	depends := pkg.Depends
	if depends == nil {
		depends = []string{}
	}

	entry := map[string]any{
		"name":         pkg.Name,
		"version":      pkg.Version,
		"build":        pkg.BuildString,
		"build_number": pkg.BuildNumber,
		"depends":      depends,
		"sha256":       pkg.SHA256,
		"size":         pkg.SizeBytes,
		"subdir":       platform,
	}

	if pkg.MD5 != "" {
		entry["md5"] = pkg.MD5
	}

	if pkg.Timestamp != 0 {
		entry["timestamp"] = pkg.Timestamp
	}

	var extra map[string]json.RawMessage
	if json.Unmarshal(pkg.Extra, &extra) == nil {
		for k, v := range extra {
			if _, taken := entry[k]; !taken {
				entry[k] = v
			}
		}
	}

	return entry
}

// repodataMaxAge is how long shared caches may reuse a public repository's
// repodata.json before revalidating.
const repodataMaxAge = 60

func (h *HTTPHandler) handleRepodata(w http.ResponseWriter, r *http.Request) {
	repoName := urlparams.Vars(r)["name"]

	platform, ok := platformOf(w, r)
	if !ok {
		return
	}

	repo, err := h.ResolveRepo(r.Context(), repoName)
	if err != nil {
		h.Log.Errorw("failed to resolve repo", "name", repoName, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if repo == nil {
		http.NotFound(w, r)
		return
	}

	// The validator is a stamp of the platform's package set, so a repodata
	// poll that has not changed is answered without listing 10k packages and
	// re-encoding 4 MB of JSON.
	stamp, err := h.DB.CondaRepodataStamp(r.Context(), repo.ID, platform)
	if err != nil {
		h.Log.Errorw("failed to stamp conda repodata", "repo", repoName, "platform", platform, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	sum := sha256.Sum256([]byte(repo.ID + "\x00" + platform + "\x00" + stamp))

	etag := `"` + hex.EncodeToString(sum[:16]) + `"`

	h.ServeRendered(w, r, repo.Public, etag, etag, repodataMaxAge, func(ctx context.Context) (*base.Rendered, error) {
		return h.renderRepodata(ctx, repo.ID, platform)
	}, "failed to render conda repodata", "repo", repoName, "platform", platform)
}

// renderRepodata lists the live packages of one platform and encodes
// repodata.json.
func (h *HTTPHandler) renderRepodata(ctx context.Context, repoID, platform string) (*base.Rendered, error) {
	packages, err := h.DB.ListCondaPackages(ctx, repoID, platform)
	if err != nil {
		return nil, fmt.Errorf("list conda packages: %w", err)
	}

	// .tar.bz2 files go under "packages", .conda files under "packages.conda".
	tarBz2 := make(map[string]any)
	conda := make(map[string]any)

	for _, pkg := range packages {
		if pkg.Extension == models.CondaExtConda {
			conda[pkg.Filename()] = repodataEntry(pkg, platform)
		} else {
			tarBz2[pkg.Filename()] = repodataEntry(pkg, platform)
		}
	}

	var buf bytes.Buffer

	err = json.NewEncoder(&buf).Encode(map[string]any{
		"info": map[string]any{
			"subdir": platform,
		},
		"packages":       tarBz2,
		"packages.conda": conda,
	})
	if err != nil {
		return nil, fmt.Errorf("encode repodata: %w", err)
	}

	return &base.Rendered{Body: buf.Bytes(), ContentType: "application/json"}, nil
}

func (h *HTTPHandler) handleDownload(w http.ResponseWriter, r *http.Request) {
	platform, ok := platformOf(w, r)
	if !ok {
		return
	}

	filename := urlparams.Decoded(r)["filename"]

	file, ok := pkgconda.ParseFilename(filename)
	if !ok {
		http.NotFound(w, r)
		return
	}

	repoID := h.resolveRepo(w, r)
	if repoID == "" {
		return
	}

	pkg, err := h.DB.GetCondaPackageFile(r.Context(), repoID, file.Name, file.Version, file.Build, platform, file.Ext)
	if err != nil {
		h.Log.Errorw("failed to get conda package", "name", file.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if pkg == nil {
		http.NotFound(w, r)
		return
	}

	if h.DenyIfQuarantined(w, r, repoID, quarantine.PathKeys(pkg.ID, filename, platform+"/"+filename, r.URL.Path)...) {
		return
	}

	// A GET counts once the redirect is issued or the blob is opened, as in the other formats.
	countDownload := func() {
		if r.Method == http.MethodGet {
			h.DB.CountFileDownload(pkg.ID)
		}
	}

	if h.TryPresign(
		w,
		r,
		presign.Blob{SHA256: pkg.SHA256, Size: pkg.SizeBytes, Filename: filename, ContentType: "application/octet-stream"},
	) {
		countDownload()
		return
	}

	// Download blob
	blob, err := h.BlobStore.Get(r.Context(), pkg.SHA256)
	if err != nil {
		h.Log.Errorw("failed to get blob", "key", pkg.SHA256, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}
	defer func() { _ = blob.Close() }()

	countDownload()

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(pkg.SizeBytes, 10))
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.WriteHeader(http.StatusOK)
	if _, err := iocopy.Copy(w, blob); err != nil {
		h.Log.Errorw("failed to write file response", "filename", filename, "error", err)
	}
}

// uploadFilename returns the file name an upload request names (query
// parameter or X-Filename header), or "".
func uploadFilename(r *http.Request) string {
	if filename := r.URL.Query().Get("filename"); filename != "" {
		return filename
	}

	return r.Header.Get("X-Filename")
}

func (h *HTTPHandler) handleUpload(w http.ResponseWriter, r *http.Request) {
	repoName := urlparams.Vars(r)["name"]

	platform, ok := platformOf(w, r)
	if !ok {
		return
	}

	repoID := h.resolveRepo(w, r)
	if repoID == "" {
		return
	}

	filename := uploadFilename(r)
	if filename == "" {
		http.Error(w, "filename required", http.StatusBadRequest)
		return
	}

	file, ok := pkgconda.ParseFilename(filename)
	if !ok {
		http.Error(w, "invalid filename format", http.StatusBadRequest)
		return
	}

	// Read and hash the file
	md5Sum := md5.New() //nolint:gosec // required by protocol specification

	spool, err := base.SpoolLimited(r.Body, maxCondaUploadBytes, md5Sum)
	if err != nil {
		if errors.Is(err, base.ErrContentTooLarge) {
			http.Error(w, "upload too large", http.StatusRequestEntityTooLarge)

			return
		}
		h.Log.Errorw("failed to read upload", "error", err)
		http.Error(w, "failed to read upload", http.StatusBadRequest)

		return
	}
	defer func() { _ = r.Body.Close() }()
	defer spool.Close()

	idx := readPackageIndex(file.Ext, spool, spool.Size())
	if licensepolicy.Enforce(w, r, h.DB, h.Log, repoID, idx.License) {
		return
	}

	existing, err := h.DB.GetCondaPackageFile(r.Context(), repoID, file.Name, file.Version, file.Build, platform, file.Ext)
	if err != nil {
		h.Log.Errorw("failed to check existing conda package", "name", file.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if existing != nil {
		http.Error(w, "package file already exists", http.StatusConflict)
		return
	}

	pkg := newPackage(repoID, platform, file, idx, spool, hex.EncodeToString(md5Sum.Sum(nil)))

	// Reserve quota before anything is persisted; every failure path below
	// returns the reservation.
	if !h.ReserveQuotaOrRespond(r.Context(), w, repoID, repoName, pkg.SizeBytes) {
		return
	}

	if err := h.storePackage(r.Context(), pkg, filename, spool); err != nil {
		h.ReleaseQuota(r.Context(), repoID, repoName, pkg.SizeBytes)

		if errors.Is(err, database.ErrDuplicate) || database.IsUniqueViolation(err) {
			http.Error(w, "package file already exists", http.StatusConflict)
			return
		}

		h.Log.Errorw("failed to store conda package", "name", file.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	h.Emit(r.Context(), repoID, webhook.EventArtifactUploaded, webhook.ArtifactPayload(webhook.EventArtifactUploaded, webhook.Artifact{
		Repository: repoName,
		Format:     "conda",
		Name:       file.Name,
		Version:    file.Version,
		Path:       platform + "/" + filename,
		SHA256:     pkg.SHA256,
		Size:       pkg.SizeBytes,
	}))

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	if encErr := json.NewEncoder(w).Encode(map[string]any{
		"id":      pkg.ID,
		"name":    pkg.Name,
		"version": pkg.Version,
		"sha256":  pkg.SHA256,
	}); encErr != nil {
		_ = encErr // response header already written
	}
}

// newPackage builds the database record for an uploaded package file.
func newPackage(repoID, platform string, file pkgconda.File, idx packageIndex, body *base.Spool, md5Hex string) *models.CondaPackage {
	return &models.CondaPackage{
		RepositoryID: repoID,
		Name:         file.Name,
		Version:      file.Version,
		BuildString:  file.Build,
		Platform:     platform,
		Extension:    file.Ext,
		BuildNumber:  idx.BuildNumber,
		Timestamp:    idx.Timestamp,
		Depends:      idx.Depends,
		Extra:        idx.Extra,
		SizeBytes:    body.Size(),
		SHA256:       body.SHA256Hex(),
		MD5:          md5Hex,
	}
}

// storePackage stores the blob first, then re-checks its existence and inserts
// the referencing row under the per-blob lock (DB work only) so a concurrent
// unpublish cannot delete the blob in between. When the row is not created (a
// concurrent upload of the same file won) the blob is dropped again unless
// something else references it.
func (h *HTTPHandler) storePackage(ctx context.Context, pkg *models.CondaPackage, filename string, body *base.Spool) error {
	blob := storage.SeekerBlob(pkg.SHA256, body.Reader(), map[string]string{
		"sha256":   pkg.SHA256,
		"filename": filename,
		"platform": pkg.Platform,
	})

	err := storage.CommitBlob(ctx, h.DB, h.BlobStore, blob, func(ctx context.Context, blobKey string) error {
		pkg.BlobKey = blobKey

		pkg.CreatedAt = importmeta.CreatedAt(ctx)

		if err := h.DB.CreateCondaPackage(ctx, pkg); err != nil {
			return fmt.Errorf("create conda package: %w", err)
		}

		return nil
	})
	if err == nil {
		return nil
	}

	if cleanErr := storage.SafeDeleteBlob(ctx, h.DB, h.BlobStore, pkg.SHA256); cleanErr != nil {
		h.Log.Warnw("failed to clean up conda blob", "sha256", pkg.SHA256, "error", cleanErr)
	}

	return err
}

func (h *HTTPHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	repoName := urlparams.Vars(r)["name"]

	platform, ok := platformOf(w, r)
	if !ok {
		return
	}

	filename := urlparams.Decoded(r)["filename"]

	file, ok := pkgconda.ParseFilename(filename)
	if !ok {
		http.NotFound(w, r)
		return
	}

	repoID := h.resolveRepo(w, r)
	if repoID == "" {
		return
	}

	pkg, err := h.DB.GetCondaPackageFile(r.Context(), repoID, file.Name, file.Version, file.Build, platform, file.Ext)
	if err != nil {
		h.Log.Errorw("failed to get conda package", "name", file.Name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if pkg == nil {
		http.NotFound(w, r)
		return
	}

	if gErr := trash.GuardReleaseByName(r, h.DB, repoName, "conda", pkg.Version); gErr != nil {
		if errors.Is(gErr, trash.ErrImmutableRelease) {
			http.Error(w, "repository has immutable releases", http.StatusConflict)
			return
		}

		h.Log.Errorw("failed to check release immutability", "name", file.Name, "error", gErr)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	// Resolve the size to release before the blob can go away.
	size := pkg.SizeBytes
	if size <= 0 {
		if n, sizeErr := h.BlobStore.GetSize(r.Context(), pkg.BlobKey); sizeErr == nil {
			size = n
		}
	}

	err = trash.Delete(r.Context(), h.DB, trash.Request{
		RepoID:   repoID,
		Kind:     models.TrashKindConda,
		IDs:      []string{pkg.ID},
		Resource: platform + "/" + filename,
	}, func() error {
		if delErr := h.DB.DeleteCondaPackage(r.Context(), pkg.ID); delErr != nil {
			return fmt.Errorf("delete conda package: %w", delErr)
		}

		h.ReleaseQuota(r.Context(), repoID, repoName, size)

		// The blob is content-addressed and may be shared; remove it only once
		// no row references it any more.
		if delErr := storage.SafeDeleteBlob(r.Context(), h.DB, h.BlobStore, pkg.SHA256); delErr != nil {
			h.Log.Warnw("failed to clean up blob after conda delete", "sha256", pkg.SHA256, "error", delErr)
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, database.ErrTrashNotFound) {
			http.NotFound(w, r)
			return
		}

		h.Log.Errorw("failed to delete conda package", "id", pkg.ID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	h.Emit(r.Context(), repoID, webhook.EventArtifactDeleted, webhook.ArtifactPayload(webhook.EventArtifactDeleted, webhook.Artifact{
		Repository: repoName,
		Format:     "conda",
		Name:       pkg.Name,
		Version:    pkg.Version,
		Path:       platform + "/" + filename,
		SHA256:     pkg.SHA256,
		Size:       pkg.SizeBytes,
	}))

	w.WriteHeader(http.StatusNoContent)
}
