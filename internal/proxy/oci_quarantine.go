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
	"time"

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

	held, err := s.ociHeldByImage(r.Context(), repo, image, []string{digest, req.Ref})
	if err != nil {
		s.log.Errorw("failed to check quarantine of the image holding a digest", "repo", repo.Name, "path", key, "error", err)
		ocipath.WriteError(w, http.StatusInternalServerError, "UNKNOWN", "unable to verify artifact quarantine state")

		return true
	}

	if held != "" {
		refuse(held)
	}

	return held != ""
}

const (
	// maxHeldManifestFetches bounds the missing manifests one request asks the
	// upstream for; fetched ones are cached, so later requests get further.
	maxHeldManifestFetches = 256
	// heldFetchTimeout bounds the time one request waits for those manifests,
	// and each of their downloads.
	heldFetchTimeout = 10 * time.Second
	// maxHeldFailures bounds the failed downloads of them remembered.
	maxHeldFailures = 4096
)

// errHeldUnread is a search that ran out of fetches with manifests unread.
var errHeldUnread = errors.New("too many quarantined manifests are not cached yet")

// ociHeldByImage returns why a quarantined manifest of the repository is, or
// references, one of digests; "" when none does. The proxy records no manifest
// references, so the quarantined manifests themselves are read, fetched from
// the upstream by digest when they are not stored; an index is followed into
// its children. image is the one the request names.
//
// A manifest the upstream does not have or cannot deliver in time is unknown:
// it refuses nothing, so that an unreachable upstream does not block unrelated
// content. Running out of fetches with manifests unread is an error instead, as
// the next requests can read them.
func (s *Service) ociHeldByImage(
	ctx context.Context, repo *models.Repository, image string, digests []string,
) (quarantine.Reason, error) {
	held, err := s.db.QuarantinedManifestDigests(ctx, repo.ID)
	if err != nil {
		return "", fmt.Errorf("list quarantined manifests: %w", err)
	}

	walk := ociWalk{
		repo: repo, digests: digests,
		seen: map[ociVisit]bool{}, fetches: maxHeldManifestFetches, wait: s.heldTimeout,
	}

	// Scan holds first: what both kinds of hold reach reports the scan.
	for _, reason := range []quarantine.Reason{quarantine.ReasonScan, quarantine.ReasonLicense} {
		for _, m := range held {
			if m.Reason != reason {
				continue
			}

			images := []string{image}
			if m.Image != "" && m.Image != image {
				images = []string{m.Image, image}
			}

			found, werr := s.walkHeld(ctx, &walk, "sha256:"+m.Sum, images)
			if werr != nil {
				return "", werr
			}

			if found {
				return reason, nil
			}
		}
	}

	if walk.unread {
		return "", errHeldUnread
	}

	return "", nil
}

// ociWalk is the state of one search through the quarantined manifests.
type ociWalk struct {
	repo    *models.Repository
	digests []string
	seen    map[ociVisit]bool
	fetches int
	// wait is what is left of the time to spend on the upstream.
	wait time.Duration
	// unread says fetches ran out before every manifest was read.
	unread bool
}

// ociVisit is a manifest looked up in the images of one held record: another
// record's image may deliver what this one does not.
type ociVisit struct{ digest, image string }

// walkHeld reports whether the manifest digest, stored in one of images, is or
// references one of the digests searched for.
func (s *Service) walkHeld(ctx context.Context, walk *ociWalk, digest string, images []string) (bool, error) {
	queue := []string{digest}

	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]

		visit := ociVisit{d, images[0]}
		if walk.seen[visit] {
			continue
		}

		walk.seen[visit] = true

		if slices.Contains(walk.digests, d) {
			return true, nil
		}

		refs, err := s.ociReferences(ctx, walk, d, images)
		if err != nil {
			return false, err
		}

		// A manifest named by a sha512 digest is pulled by its sha256 too.
		if refs.sum != "" && slices.Contains(walk.digests, "sha256:"+refs.sum) {
			return true, nil
		}

		for _, ref := range slices.Concat(refs.blobs, refs.children) {
			if slices.Contains(walk.digests, ref) {
				return true, nil
			}
		}

		queue = append(queue, refs.children...)
	}

	return false, nil
}

// ociReferences is what the manifest digest names: its config and layers, and
// the child manifests of an index. The content of a digest never changes, so it
// is read once while it stays cached. A manifest that is not stored is fetched
// from the upstream; one that is not delivered names nothing for now.
func (s *Service) ociReferences(ctx context.Context, walk *ociWalk, digest string, images []string) (ociRefs, error) {
	if refs, ok := s.manifestRefs.get(digest); ok {
		return refs, nil
	}

	refs, ok, err := s.readReferences(ctx, digest, func() (string, []byte, error) {
		return s.storedManifest(ctx, walk.repo, digest, images)
	})
	if err != nil || ok {
		return refs, err
	}

	sum, err := s.fetchHeldManifest(ctx, walk, digest, images)
	if err != nil || sum == "" {
		return ociRefs{}, err
	}

	refs, _, err = s.readReferences(ctx, digest, func() (string, []byte, error) {
		data, err := s.manifestBlob(ctx, sum)

		return sum, data, err
	})

	return refs, err
}

// readReferences parses the manifest read returns (ok is false when it returns
// no data) and caches what it names. It holds a document slot (see
// Service.packuments) while the manifest is in memory.
func (s *Service) readReferences(
	ctx context.Context, digest string, read func() (string, []byte, error),
) (ociRefs, bool, error) {
	if err := s.packuments.Acquire(ctx); err != nil {
		return ociRefs{}, false, fmt.Errorf("wait to read a quarantined manifest: %w", err)
	}
	defer s.packuments.Release()

	// Another request may have read it while this one waited.
	if refs, ok := s.manifestRefs.get(digest); ok {
		return refs, true, nil
	}

	sum, data, err := read()
	if err != nil || data == nil {
		return ociRefs{}, false, err
	}

	refs := parseOCIRefs(data)
	refs.sum = sum
	s.manifestRefs.put(digest, refs)

	return refs, true, nil
}

// storedManifest reads the manifest digest from the blob store: by its sha256,
// or by the blob of a cache entry naming it. data is nil when it is not stored.
func (s *Service) storedManifest(
	ctx context.Context, repo *models.Repository, digest string, images []string,
) (string, []byte, error) {
	if sum, ok := strings.CutPrefix(digest, "sha256:"); ok {
		data, err := s.manifestBlob(ctx, sum)

		return sum, data, err
	}

	for _, image := range images {
		entry, err := s.db.GetProxyCacheEntry(ctx, repo.ID, image+"/manifests/"+digest)
		if err != nil {
			return "", nil, fmt.Errorf("read cache entry of a quarantined manifest: %w", err)
		}

		if entry == nil || entry.BlobKey == "" {
			continue
		}

		data, err := s.manifestBlob(ctx, entry.BlobKey)
		if err != nil || data != nil {
			return entry.BlobKey, data, err
		}
	}

	return "", nil, nil
}

// manifestBlob reads the stored manifest sum; nil when the store has no blob.
func (s *Service) manifestBlob(ctx context.Context, sum string) ([]byte, error) {
	rc, err := s.blobStore.Get(ctx, sum)
	if errors.Is(err, storage.ErrBlobNotFound) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("open quarantined manifest: %w", err)
	}

	defer func() { base.CloseLog(rc, s.log) }()

	data, err := io.ReadAll(io.LimitReader(rc, maxManifestBody+1))
	if err != nil {
		return nil, fmt.Errorf("read quarantined manifest: %w", err)
	}

	return data, nil
}

// fetchHeldManifest pulls the manifest digest through from the first of images
// whose upstream repository has it, and returns the sha256 it is stored under;
// "" when none delivers it. A cache row of the manifest that lost its blob is
// overwritten, never dropped: a quarantine record may name it by its id.
func (s *Service) fetchHeldManifest(
	ctx context.Context, walk *ociWalk, digest string, images []string,
) (string, error) {
	repo := walk.repo

	for _, image := range images {
		if !ocipath.ValidImage(image) {
			continue
		}

		key := image + "/manifests/" + digest

		// What is remembered costs no fetch: a failure, then a 404.
		if time.Since(s.heldFailures.failedAt(flightKey(repo, key))) < refreshInterval {
			continue
		}

		if _, _, err := s.lookup(ctx, repo, key); errors.Is(err, errNotFound) {
			continue
		} else if err != nil {
			return "", err
		}

		if walk.wait <= 0 {
			break
		}

		if walk.fetches == 0 {
			walk.unread = true
			break
		}

		walk.fetches--

		start := time.Now()
		entry, err := s.refetchManifest(ctx, repo, image, digest, key, walk.wait)
		walk.wait -= time.Since(start)

		switch {
		case errors.Is(err, errNotFound), errors.Is(err, errUpstreamDenied),
			errors.Is(err, errUpstream), errors.Is(err, errUpstreamDown):
			continue
		case err != nil:
			return "", fmt.Errorf("fetch quarantined manifest: %w", err)
		}

		return entry.BlobKey, nil
	}

	return "", nil
}

// refetchManifest downloads the manifest digest of image into the cache under
// key, whatever the row says it holds, and waits up to wait for it. The download
// is shared by the requests that need it and outlives the one that started it;
// its failure is remembered for refreshInterval.
func (s *Service) refetchManifest(
	ctx context.Context, repo *models.Repository, image, digest, key string, wait time.Duration,
) (*models.ProxyCacheEntry, error) {
	up, err := ociTarget(repo, image)
	if err != nil {
		return nil, fmt.Errorf("upstream of a quarantined manifest: %w", err)
	}

	// Not the flight of a client pull, which answers from the row.
	flight := flightKey(repo, key)
	shared := context.WithoutCancel(ctx)
	download := func() (*resolution, error) {
		// A download that failed since this request looked is not repeated.
		if time.Since(s.heldFailures.failedAt(flight)) < refreshInterval {
			return nil, errUpstreamDown
		}

		fctx, cancel := context.WithTimeout(shared, s.heldTimeout)
		defer cancel()

		entry, ferr := s.getOCI(fctx, repo, up, up.base+"/v2/"+up.name+"/manifests/"+digest, key, ociManifestAccept,
			ociSpec{manifest: true, digest: digest, limit: min(maxManifestBody, s.maxBody), keepRow: true})
		if ferr != nil {
			if !errors.Is(ferr, errInternal) {
				s.heldFailures.fail(flight)
				s.log.Warnw("cannot read what a quarantined manifest references", "repo", repo.Name, "path", key, "error", ferr)
			}

			return nil, ferr
		}

		return &resolution{entry: entry}, nil
	}

	type result struct {
		res *resolution
		err error
	}

	done := make(chan result, 1)

	go func() {
		out := result{err: errInternal}

		// No request's recover covers this goroutine.
		defer func() {
			if p := recover(); p != nil {
				s.log.Errorw("panic while fetching a quarantined manifest", "repo", repo.Name, "path", key, "panic", p)
			}

			done <- out
		}()

		out.res, out.err = s.flights.do(shared, flight+"\x00held", download)
	}()

	timer := time.NewTimer(wait)
	defer timer.Stop()

	select {
	case out := <-done:
		if out.err == nil && out.res == nil {
			return nil, errInternal
		}

		if out.err != nil {
			return nil, out.err
		}

		return out.res.entry, nil
	case <-timer.C:
		return nil, errUpstreamDown
	case <-ctx.Done():
		return nil, fmt.Errorf("waiting for a quarantined manifest: %w", ctx.Err())
	}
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

	// Anything else in a digest field names no content, and is not retained.
	add := func(to *[]string, d descriptor) {
		if digestRE().MatchString(d.Digest) {
			*to = append(*to, d.Digest)
		}
	}

	add(&refs.blobs, m.Config)

	for _, d := range m.Layers {
		add(&refs.blobs, d)
	}

	for _, d := range m.Manifests {
		add(&refs.children, d)
	}

	return refs
}

// maxCachedRefDigests bounds the digests a refsCache holds (at most 135 bytes
// each, see digestRE: about 20 MiB).
const maxCachedRefDigests = 1 << 17

// ociRefs are the digests a manifest names, and the sha256 of the manifest.
type ociRefs struct {
	sum             string
	blobs, children []string
}

// cost is what the entry of a manifest counts against the bound: itself and
// every digest it names.
func (r ociRefs) cost() int { return 1 + len(r.blobs) + len(r.children) }

// refsCache is an LRU of manifest references by manifest digest, bounded by the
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
