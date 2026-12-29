// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/format/base"
	"github.com/openartifact/openartifact/internal/ocipath"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/storage"
)

// ociQuarantined refuses the pull (and returns true) of a quarantined manifest
// or blob: one a record names by path, cache entry or the digest the request
// resolved to (a tag included), and the configs, layers and child manifests of
// a quarantined image. A state that cannot be read refuses the pull too.
func (s *Service) ociQuarantined(
	w http.ResponseWriter,
	r *http.Request,
	repo *models.Repository,
	req ocipath.Request,
	key string,
	entry *models.ProxyCacheEntry,
) bool {
	_, image := ocipath.SplitName(req.Name)
	digest := "sha256:" + entry.BlobKey
	refuse := func(reason quarantine.Reason) {
		newQuarantineBlock(reason, image, req.Ref).WriteOCI(w)
	}

	if quarantine.EnforceWith(w, r, s.db, repo.ID, refuse, quarantine.PathKeys(
		key, entry.ID, req.Name+"/"+kindSegment(req.Kind)+"/"+req.Ref, req.Ref, digest, r.URL.Path)...) {
		return true
	}

	held, err := s.ociHeldByImage(r.Context(), repo.ID, digest, req.Ref)
	if err != nil {
		s.log.Errorw("failed to check quarantine of the image holding a digest", "repo", repo.Name, "path", key, "error", err)
		ocipath.WriteError(w, http.StatusInternalServerError, "UNKNOWN", "unable to verify artifact quarantine state")

		return true
	}

	if held {
		refuse(quarantine.ReasonScan)
	}

	return held
}

// ociHeldByImage reports whether a quarantined manifest of the repository is,
// or references, one of digests. The proxy records no manifest references, so
// the quarantined manifests themselves are read; an index is followed into its
// children.
func (s *Service) ociHeldByImage(ctx context.Context, repoID string, digests ...string) (bool, error) {
	queue, err := s.db.QuarantinedManifestDigests(ctx, repoID)
	if err != nil {
		return false, fmt.Errorf("list quarantined manifests: %w", err)
	}

	seen := map[string]bool{}

	for len(queue) > 0 {
		sum := queue[0]
		queue = queue[1:]

		if seen[sum] {
			continue
		}

		seen[sum] = true

		if slices.Contains(digests, "sha256:"+sum) {
			return true, nil
		}

		blobs, children, err := s.ociReferences(ctx, sum)
		if err != nil {
			return false, err
		}

		for _, d := range slices.Concat(blobs, children) {
			if slices.Contains(digests, d) {
				return true, nil
			}
		}

		for _, d := range children {
			if child, ok := strings.CutPrefix(d, "sha256:"); ok {
				queue = append(queue, child)
			}
		}
	}

	return false, nil
}

// ociReferences reads the digests the stored manifest sum names: its config and
// layers, and the child manifests of an index. A blob that is gone or is not a
// manifest names none.
func (s *Service) ociReferences(ctx context.Context, sum string) ([]string, []string, error) {
	rc, err := s.blobStore.Get(ctx, sum)
	if errors.Is(err, storage.ErrBlobNotFound) {
		return nil, nil, nil
	}

	if err != nil {
		return nil, nil, fmt.Errorf("open quarantined manifest: %w", err)
	}

	defer func() { base.CloseLog(rc, s.log) }()

	data, err := io.ReadAll(io.LimitReader(rc, maxManifestBody+1))
	if err != nil {
		return nil, nil, fmt.Errorf("read quarantined manifest: %w", err)
	}

	type descriptor struct {
		Digest string `json:"digest"`
	}

	var m struct {
		Config    descriptor   `json:"config"`
		Layers    []descriptor `json:"layers"`
		Manifests []descriptor `json:"manifests"`
	}

	if int64(len(data)) > maxManifestBody || json.Unmarshal(data, &m) != nil {
		return nil, nil, nil
	}

	var blobs, children []string

	if m.Config.Digest != "" {
		blobs = append(blobs, m.Config.Digest)
	}

	for _, d := range m.Layers {
		blobs = append(blobs, d.Digest)
	}

	for _, d := range m.Manifests {
		children = append(children, d.Digest)
	}

	return blobs, children, nil
}
