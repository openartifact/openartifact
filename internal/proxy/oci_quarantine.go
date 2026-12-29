// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"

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

		refs, err := s.ociReferences(ctx, sum)
		if err != nil {
			return false, err
		}

		for _, d := range slices.Concat(refs.blobs, refs.children) {
			if slices.Contains(digests, d) {
				return true, nil
			}
		}

		for _, d := range refs.children {
			if child, ok := strings.CutPrefix(d, "sha256:"); ok {
				queue = append(queue, child)
			}
		}
	}

	return false, nil
}

// ociReferences is what the stored manifest sum names: its config and layers,
// and the child manifests of an index. The content of a digest never changes, so
// it is read once while it stays cached; a blob that is gone or cannot be read is
// asked for again.
func (s *Service) ociReferences(ctx context.Context, sum string) (ociRefs, error) {
	if refs, ok := s.manifestRefs.get(sum); ok {
		return refs, nil
	}

	rc, err := s.blobStore.Get(ctx, sum)
	if errors.Is(err, storage.ErrBlobNotFound) {
		return ociRefs{}, nil
	}

	if err != nil {
		return ociRefs{}, fmt.Errorf("open quarantined manifest: %w", err)
	}

	defer func() { base.CloseLog(rc, s.log) }()

	data, err := io.ReadAll(io.LimitReader(rc, maxManifestBody+1))
	if err != nil {
		return ociRefs{}, fmt.Errorf("read quarantined manifest: %w", err)
	}

	refs := parseOCIRefs(data)
	s.manifestRefs.put(sum, refs)

	return refs, nil
}

// parseOCIRefs reads the digests a manifest names; content that is not a
// manifest names none.
func parseOCIRefs(data []byte) ociRefs {
	type descriptor struct {
		Digest string `json:"digest"`
	}

	var m struct {
		Config    descriptor   `json:"config"`
		Layers    []descriptor `json:"layers"`
		Manifests []descriptor `json:"manifests"`
	}

	var refs ociRefs

	if int64(len(data)) > maxManifestBody || json.Unmarshal(data, &m) != nil {
		return refs
	}

	if m.Config.Digest != "" {
		refs.blobs = append(refs.blobs, m.Config.Digest)
	}

	for _, d := range m.Layers {
		refs.blobs = append(refs.blobs, d.Digest)
	}

	for _, d := range m.Manifests {
		refs.children = append(refs.children, d.Digest)
	}

	return refs
}

// maxCachedRefDigests bounds the digests a refsCache holds (about 16 MiB).
const maxCachedRefDigests = 1 << 17

// ociRefs are the digests a manifest names.
type ociRefs struct {
	blobs, children []string
}

// cost is what the entry of a manifest counts against the bound: itself and
// every digest it names.
func (r ociRefs) cost() int { return 1 + len(r.blobs) + len(r.children) }

// refsCache is an LRU of manifest references by manifest sha256, bounded by the
// total number of digests. The zero value holds nothing until limit is set.
type refsCache struct {
	mu      sync.Mutex
	limit   int
	used    int
	order   list.List // of *refsEntry, most recently used first
	entries map[string]*list.Element
}

type refsEntry struct {
	sum  string
	refs ociRefs
}

func (c *refsCache) get(sum string) (ociRefs, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	el, ok := c.entries[sum]
	if !ok {
		return ociRefs{}, false
	}

	c.order.MoveToFront(el)

	return el.Value.(*refsEntry).refs, true //nolint:forcetypeassert // only *refsEntry is stored
}

func (c *refsCache) put(sum string, refs ociRefs) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if _, ok := c.entries[sum]; ok || refs.cost() > c.limit {
		return
	}

	if c.entries == nil {
		c.entries = make(map[string]*list.Element)
	}

	c.entries[sum] = c.order.PushFront(&refsEntry{sum: sum, refs: refs})

	for c.used += refs.cost(); c.used > c.limit; {
		old := c.order.Remove(c.order.Back()).(*refsEntry) //nolint:forcetypeassert // only *refsEntry is stored
		delete(c.entries, old.sum)
		c.used -= old.refs.cost()
	}
}
