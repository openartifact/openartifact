// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package xbps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/licensepolicy"
	"github.com/openartifact/openartifact/internal/trash"
	"github.com/openartifact/openartifact/internal/urlparams"
	"github.com/openartifact/openartifact/internal/webhook"
	"github.com/openartifact/openartifact/pkg/xbps"
)

// maxPackageBytes bounds one uploaded package file.
const maxPackageBytes = 8 << 30

func (h *HTTPHandler) handlePut(w http.ResponseWriter, r *http.Request) {
	file := urlparams.Decoded(r)["file"]

	kind, name := xbps.ClassifyFile(file)
	if kind != xbps.FilePackage {
		http.Error(w, "only <name>-<version>_<revision>.<arch>.xbps packages can be uploaded; "+
			"the indexes and the signatures are generated", http.StatusBadRequest)
		return
	}

	repo := h.ResolveRepoOrRespond(w, r, urlparams.Vars(r)["name"])
	if repo == nil {
		return
	}

	spool, err := base.SpoolLimited(r.Body, maxPackageBytes)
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

	row, props, msg := h.readPackage(spool, name)
	if msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}

	row.RepositoryID = repo.ID

	if licensepolicy.Enforce(w, r, h.DB, h.Log, repo.ID, licenses(props)...) {
		return
	}

	existing, err := h.DB.GetXbpsPackageByFilename(r.Context(), repo.ID, name)
	if err != nil {
		h.Log.Errorw("failed to check existing xbps package", "filename", name, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if existing != nil {
		http.Error(w, "package file already exists", http.StatusConflict)
		return
	}

	h.commitPackage(w, r, repo, row, spool)
}

// licenses splits the license field of a package, "GPL-2.0-or-later, MIT".
func licenses(props xbps.Dict) []string {
	var out []string

	for l := range strings.SplitSeq(props.Str("license"), ",") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}

	return out
}

// readPackage reads the package and checks it against the file name it is
// uploaded to. msg is the 400 text when the upload must be refused.
func (h *HTTPHandler) readPackage(spool *base.Spool, filename string) (*models.XbpsPackage, xbps.Dict, string) {
	props, err := xbps.ReadProps(spool.Reader())
	if err != nil {
		return nil, nil, "not a valid xbps package: " + err.Error()
	}

	pkg, err := xbps.ParseProps(props)
	if err != nil {
		return nil, nil, "not a valid xbps package: " + err.Error()
	}

	if want := xbps.PackageFileName(pkg.Pkgver, pkg.Arch); want != filename {
		return nil, nil, "file name must be " + want
	}

	raw, err := xbps.ToJSON(props)
	if err != nil {
		return nil, nil, "not a valid xbps package: " + err.Error()
	}

	return &models.XbpsPackage{
		Name:       pkg.Name,
		Version:    pkg.Version,
		Arch:       pkg.Arch,
		Filename:   filename,
		Props:      raw,
		BlobSHA256: spool.SHA256Hex(),
		SizeBytes:  spool.Size(),
	}, props, ""
}

// commitPackage reserves quota, stores the blob and the row, and answers 201.
func (h *HTTPHandler) commitPackage(
	w http.ResponseWriter,
	r *http.Request,
	repo *models.Repository,
	row *models.XbpsPackage,
	spool *base.Spool,
) {
	if !h.ReserveQuotaOrRespond(r.Context(), w, repo.ID, repo.Name, row.SizeBytes) {
		return
	}

	err := h.CommitBlobRow(r.Context(), spool, row.BlobSHA256, row.Filename, &row.BlobKey, &row.CreatedAt,
		func(ctx context.Context) error {
			if err := h.DB.CreateXbpsPackage(ctx, row); err != nil {
				return fmt.Errorf("create xbps package: %w", err)
			}

			return nil
		})
	if err != nil {
		h.ReleaseQuota(r.Context(), repo.ID, repo.Name, row.SizeBytes)

		if errors.Is(err, database.ErrDuplicate) || database.IsUniqueViolation(err) {
			http.Error(w, "package file or version already exists", http.StatusConflict)
			return
		}

		h.Log.Errorw("failed to store xbps package", "filename", row.Filename, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	h.notifyStale(repo.ID)

	h.Emit(r.Context(), repo.ID, webhook.EventArtifactUploaded, webhook.ArtifactPayload(webhook.EventArtifactUploaded, webhook.Artifact{
		Repository: repo.Name,
		Format:     FormatName,
		Name:       row.Name,
		Version:    row.Version,
		Path:       row.Filename,
		SHA256:     row.BlobSHA256,
		Size:       row.SizeBytes,
	}))

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)

	if encErr := json.NewEncoder(w).Encode(map[string]string{
		"id":       row.ID,
		"name":     row.Name,
		"version":  row.Version,
		"arch":     row.Arch,
		"filename": row.Filename,
		"sha256":   row.BlobSHA256,
	}); encErr != nil {
		_ = encErr // response header already written
	}
}

func (h *HTTPHandler) handleDelete(w http.ResponseWriter, r *http.Request) {
	kind, name := xbps.ClassifyFile(urlparams.Decoded(r)["file"])
	if kind != xbps.FilePackage {
		http.NotFound(w, r)
		return
	}

	repo := h.ResolveRepoOrRespond(w, r, urlparams.Vars(r)["name"])
	if repo == nil {
		return
	}

	pkg, ok := h.lookup(w, r, repo.ID, name)
	if !ok {
		return
	}

	if gErr := trash.GuardReleaseByName(r, h.DB, repo.Name, FormatName, pkg.Version); gErr != nil {
		if errors.Is(gErr, trash.ErrImmutableRelease) {
			http.Error(w, "repository has immutable releases", http.StatusConflict)
			return
		}

		h.Log.Errorw("failed to check release immutability", "name", pkg.Name, "error", gErr)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	found, err := h.DeleteRelease(r.Context(), repo, models.TrashKindXbps, pkg.ID, webhook.Artifact{
		Name: pkg.Name, Version: pkg.Version, Path: pkg.Filename, SHA256: pkg.BlobSHA256, Size: pkg.SizeBytes,
	}, func() error {
		return h.DeleteAccounted(r.Context(), repo.ID, pkg.BlobSHA256, pkg.SizeBytes, func(ctx context.Context) error {
			return h.DB.DeleteXbpsPackage(ctx, repo.ID, pkg.ID)
		})
	})
	if err != nil {
		h.Log.Errorw("failed to delete xbps package", "id", pkg.ID, "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)

		return
	}

	if !found {
		http.NotFound(w, r)
		return
	}

	h.notifyStale(repo.ID)
	w.WriteHeader(http.StatusNoContent)
}
