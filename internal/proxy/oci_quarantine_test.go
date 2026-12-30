// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/blockreason"
	"github.com/openartifact/openartifact/internal/quarantine"
	"github.com/openartifact/openartifact/internal/storage"
)

// countingStore counts the reads of each blob.
type countingStore struct {
	storage.BlobStore

	reads map[string]int
}

func (c *countingStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	c.reads[key]++

	return c.BlobStore.Get(ctx, key)
}

func TestOCI_QuarantinedManifestsAreReadOnceAndReleaseActsAtOnce(t *testing.T) {
	f := newOCIFixture(t)
	layer := f.reg.addBlob("library/alpine", "layer-bytes")
	other := f.reg.addBlob("library/alpine", "other-bytes")
	manifest := f.reg.addManifest("library/alpine", "3.20",
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"digest":"`+layer+`"}]}`)

	const image = "hub/library/alpine/"

	if w := f.do(http.MethodGet, image+"manifests/3.20"); w.Code != http.StatusOK {
		t.Fatalf("pull = %d %s", w.Code, w.Body.String())
	}

	store := &countingStore{BlobStore: f.svc.blobStore, reads: map[string]int{}}
	f.svc.blobStore = store
	db := &digestHoldDB{memDB: f.db, digest: manifest}
	f.svc.db = db

	for range 3 {
		if w := f.do(http.MethodGet, image+"blobs/"+other); w.Code != http.StatusOK {
			t.Fatalf("other blob = %d %s", w.Code, w.Body.String())
		}

		if w := f.do(http.MethodGet, image+"blobs/"+layer); w.Code != http.StatusForbidden {
			t.Fatalf("held layer = %d, want 403", w.Code)
		}
	}

	if got := store.reads[strings.TrimPrefix(manifest, "sha256:")]; got != 1 {
		t.Errorf("quarantined manifest read %d times, want 1", got)
	}

	db.digest = ""

	if w := f.do(http.MethodGet, image+"blobs/"+layer); w.Code != http.StatusOK {
		t.Errorf("released layer = %d, want 200", w.Code)
	}
}

// digestHoldDB quarantines the manifest with one digest, as a scan of it does.
type digestHoldDB struct {
	*memDB

	digest  string
	license bool // held by a license result, not a scan
}

func (d *digestHoldDB) IsArtifactQuarantined(_ context.Context, _ string, keys []string) (bool, error) {
	return slices.Contains(keys, d.digest), nil
}

func (d *digestHoldDB) QuarantinedManifestDigests(context.Context, string) ([]quarantine.HeldManifest, error) {
	if d.digest == "" {
		return nil, nil
	}

	reason := quarantine.ReasonScan
	if d.license {
		reason = quarantine.ReasonLicense
	}

	return []quarantine.HeldManifest{{Sum: strings.TrimPrefix(d.digest, "sha256:"), Reason: reason}}, nil
}

// heldPulls expects GET and HEAD of every path to be refused.
func heldPulls(t *testing.T, f *ociFixture, paths ...string) {
	t.Helper()

	for _, p := range paths {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if w := f.do(method, "hub/library/alpine/"+p); w.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d, want 403", method, p, w.Code)
			}
		}
	}
}

func imageManifest(layer string) string {
	return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"digest":"` + layer + `"}]}`
}

func imageIndex(children ...string) string {
	return `{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":"` +
		strings.Join(children, `"},{"digest":"`) + `"}]}`
}

func TestOCI_HoldsReachWhatIsNotStoredOrNamedBySHA512(t *testing.T) {
	const image = "hub/library/alpine/"

	cached := func(t *testing.T, f *ociFixture, path string) {
		t.Helper()

		if w := f.do(http.MethodGet, image+path); w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, w.Code, w.Body.String())
		}
	}

	t.Run("uncached child of a held index", func(t *testing.T) {
		f := newOCIFixture(t)
		layer := f.reg.addBlob("library/alpine", "layer-bytes")
		other := f.reg.addBlob("library/alpine", "other-bytes")
		child := f.reg.addManifest("library/alpine", "child", imageManifest(layer))
		index := f.reg.addManifest("library/alpine", "3.20", imageIndex(child))

		cached(t, f, "manifests/3.20")
		cached(t, f, "blobs/"+layer)

		f.svc.db = &digestHoldDB{memDB: f.db, digest: index}

		heldPulls(t, f, "blobs/"+layer)
		cached(t, f, "blobs/"+other)
	})

	t.Run("held manifest evicted from the cache", func(t *testing.T) {
		f := newOCIFixture(t)
		layer := f.reg.addBlob("library/alpine", "layer-bytes")
		manifest := f.reg.addManifest("library/alpine", "3.20", imageManifest(layer))

		cached(t, f, "blobs/"+layer)

		f.svc.db = &digestHoldDB{memDB: f.db, digest: manifest}

		heldPulls(t, f, "blobs/"+layer)
	})

	t.Run("held manifest the upstream no longer has", func(t *testing.T) {
		f := newOCIFixture(t)
		other := f.reg.addBlob("library/alpine", "other-bytes")
		f.svc.db = &digestHoldDB{memDB: f.db, digest: "sha256:" + strings.Repeat("a", 64)}

		cached(t, f, "blobs/"+other)
	})

	t.Run("child named by sha512", func(t *testing.T) {
		f := newOCIFixture(t)
		layer := f.reg.addBlob("library/alpine", "layer-bytes")
		body := imageManifest(layer)
		sum := sha512.Sum512([]byte(body))
		child := "sha512:" + hex.EncodeToString(sum[:])
		f.reg.addManifest("library/alpine", "child", body)
		f.reg.set(func() { f.reg.manifests["library/alpine:"+child] = body })
		index := f.reg.addManifest("library/alpine", "3.20", imageIndex(child))

		for _, p := range []string{"manifests/3.20", "manifests/child", "manifests/" + child, "blobs/" + layer} {
			cached(t, f, p)
		}

		f.svc.db = &digestHoldDB{memDB: f.db, digest: index}

		heldPulls(t, f, "manifests/child", "manifests/"+child, "blobs/"+layer)
	})
}

// rowHoldDB holds manifests by what a list of records resolves to at the time
// of the check, like records naming an image or a cache entry id.
type rowHoldDB struct {
	*memDB

	held func() []quarantine.HeldManifest
}

func (d *rowHoldDB) QuarantinedManifestDigests(context.Context, string) ([]quarantine.HeldManifest, error) {
	return d.held(), nil
}

// A record whose image cannot deliver its manifest does not keep another record
// of the same manifest from being followed.
func TestOCI_HoldRecordsAreFollowedPastAnUnresolvedOne(t *testing.T) {
	for _, order := range [][]string{{"library/gone", "library/alpine"}, {"library/alpine", "library/gone"}} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			t.Run(method+"/"+order[0]+" first", func(t *testing.T) {
				f := newOCIFixture(t)
				layer := f.reg.addBlob("library/alpine", "layer-bytes")
				f.reg.addBlob("library/other", "layer-bytes")
				manifest := f.reg.addManifest("library/alpine", "3.20", imageManifest(layer))
				sum := strings.TrimPrefix(manifest, "sha256:")

				f.svc.db = &rowHoldDB{memDB: f.db, held: func() []quarantine.HeldManifest {
					return []quarantine.HeldManifest{
						{Sum: sum, Image: order[0], Reason: quarantine.ReasonScan},
						{Sum: sum, Image: order[1], Reason: quarantine.ReasonScan},
					}
				}}

				if w := f.do(method, "hub/library/other/blobs/"+layer); w.Code != http.StatusForbidden {
					t.Errorf("status = %d, want 403", w.Code)
				}
			})
		}
	}
}

// Reading a held manifest again after its blob was lost keeps the cache row the
// record names.
func TestOCI_HoldByCacheEntrySurvivesALostBlob(t *testing.T) {
	const image = "hub/library/alpine/"

	for name, upstreamHasIt := range map[string]bool{"upstream has it": true, "upstream lost it meanwhile": false} {
		t.Run(name, func(t *testing.T) {
			f := newOCIFixture(t)
			layer := f.reg.addBlob("library/alpine", "layer-bytes")
			body := imageManifest(layer)
			manifest := f.reg.addManifest("library/alpine", "3.20", body)
			sum := strings.TrimPrefix(manifest, "sha256:")
			key := "library/alpine/manifests/" + manifest

			for _, p := range []string{"manifests/" + manifest, "blobs/" + layer} {
				if w := f.do(http.MethodGet, image+p); w.Code != http.StatusOK {
					t.Fatalf("GET %s = %d %s", p, w.Code, w.Body.String())
				}
			}

			id := f.db.entry(f.repo.ID, key).ID + "-held"
			f.db.entries[f.repo.ID+"|"+key].ID = id
			f.svc.db = &rowHoldDB{memDB: f.db, held: func() []quarantine.HeldManifest {
				for _, e := range f.db.entries {
					if e.ID == id && e.BlobKey != "" {
						return []quarantine.HeldManifest{{Sum: e.BlobKey, Image: "library/alpine", Reason: quarantine.ReasonScan}}
					}
				}

				return nil
			}}

			if err := f.svc.blobStore.Delete(context.Background(), sum); err != nil {
				t.Fatal(err)
			}

			if !upstreamHasIt {
				f.reg.set(func() { delete(f.reg.manifests, "library/alpine:"+manifest) })
				f.do(http.MethodGet, image+"blobs/"+layer)
				f.reg.set(func() { f.reg.manifests["library/alpine:"+manifest] = body })
				// The cooldown of the failed download has passed.
				f.svc.heldFailures = refreshMemo{}
			}

			for i := range 2 {
				if w := f.do(http.MethodGet, image+"blobs/"+layer); w.Code != http.StatusForbidden {
					t.Errorf("request %d = %d, want 403", i+1, w.Code)
				}
			}
		})
	}
}

func TestOCI_UncachedHeldManifestsBeyondTheFetchLimit(t *testing.T) {
	const image = "hub/library/alpine/"

	t.Run("refused until the rest are read", func(t *testing.T) {
		f := newOCIFixture(t)
		layer := f.reg.addBlob("library/alpine", "layer-bytes")
		other := f.reg.addBlob("library/alpine", "other-bytes")
		children := make([]string, 0, maxHeldManifestFetches+1)

		for i := range maxHeldManifestFetches {
			children = append(children, f.reg.addManifest("library/alpine", strconv.Itoa(i),
				imageManifest("sha256:"+fmt.Sprintf("%064x", i))))
		}

		children = append(children, f.reg.addManifest("library/alpine", "last", imageManifest(layer)))
		index := f.reg.addManifest("library/alpine", "3.20", imageIndex(children...))
		f.svc.db = &digestHoldDB{memDB: f.db, digest: index}

		// The index and 255 children are read, then the rest.
		for i, want := range []int{http.StatusInternalServerError, http.StatusForbidden} {
			if w := f.do(http.MethodGet, image+"blobs/"+layer); w.Code != want {
				t.Errorf("request %d = %d, want %d", i+1, w.Code, want)
			}
		}

		if w := f.do(http.MethodGet, image+"blobs/"+other); w.Code != http.StatusOK {
			t.Errorf("unrelated blob once all are read = %d, want 200", w.Code)
		}
	})

	t.Run("remembered 404s cost nothing", func(t *testing.T) {
		f := newOCIFixture(t)
		other := f.reg.addBlob("library/alpine", "other-bytes")
		children := make([]string, 0, maxHeldManifestFetches+50)

		for i := range cap(children) {
			children = append(children, "sha256:"+fmt.Sprintf("%064x", i))
		}

		index := f.reg.addManifest("library/alpine", "3.20", imageIndex(children...))
		f.svc.db = &digestHoldDB{memDB: f.db, digest: index}

		f.do(http.MethodGet, image+"blobs/"+other)

		if w := f.do(http.MethodGet, image+"blobs/"+other); w.Code != http.StatusOK {
			t.Errorf("unrelated blob = %d %s, want 200", w.Code, w.Body.String())
		}
	})
}

func TestOCI_HeldManifestOfAHangingUpstream(t *testing.T) {
	f := newOCIFixture(t)
	other := f.reg.addBlob("library/alpine", "other-bytes")
	path := "hub/library/alpine/blobs/" + other

	if w := f.do(http.MethodGet, path); w.Code != http.StatusOK {
		t.Fatalf("first pull = %d", w.Code)
	}

	f.svc.db = &digestHoldDB{memDB: f.db, digest: "sha256:" + strings.Repeat("a", 64)}
	f.svc.heldTimeout = 50 * time.Millisecond
	f.reg.set(func() { f.reg.hang = true })

	requests := func() int {
		var n int

		f.reg.set(func() { n = len(f.reg.requests) })

		return n
	}
	before := requests()

	for i := range 2 {
		start := time.Now()

		if w := f.do(http.MethodGet, path); w.Code != http.StatusOK {
			t.Fatalf("request %d = %d %s, want 200", i+1, w.Code, w.Body.String())
		}

		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("request %d took %s", i+1, took)
		}
	}

	if got := requests() - before; got != 1 {
		t.Errorf("upstream requests = %d, want 1", got)
	}
}

func TestOCI_InheritedHoldReportsItsReason(t *testing.T) {
	for name, tc := range map[string]struct {
		license bool
		want    blockreason.Policy
	}{
		"scan":    {want: blockreason.Quarantine},
		"license": {license: true, want: blockreason.License},
	} {
		t.Run(name, func(t *testing.T) {
			f := newOCIFixture(t)
			layer := f.reg.addBlob("library/alpine", "layer-bytes")
			manifest := f.reg.addManifest("library/alpine", "3.20", imageManifest(layer))
			f.svc.db = &digestHoldDB{memDB: f.db, digest: manifest, license: tc.license}

			w := f.do(http.MethodGet, "hub/library/alpine/blobs/"+layer)
			if got := w.Header().Get(blockreason.Header); w.Code != http.StatusForbidden || got != string(tc.want) {
				t.Errorf("layer = %d %q, want 403 %q", w.Code, got, tc.want)
			}
		})
	}
}

func TestParseOCIRefsKeepsOnlyDigests(t *testing.T) {
	sum := "sha256:" + strings.Repeat("a", 64)
	long := "sha256:" + strings.Repeat("a", 1<<20)

	refs := parseOCIRefs([]byte(`{"config":{"digest":"` + long + `"},"layers":[{"digest":"` + long + `"},{"digest":"` + sum +
		`"}],"manifests":[{"digest":"` + long + `"},{}]}`))
	if !slices.Equal(refs.blobs, []string{sum}) || len(refs.children) != 0 {
		t.Errorf("retained %d blobs and %d children, want the one digest", len(refs.blobs), len(refs.children))
	}
}

func TestOCI_QuarantinedDigestIsRefusedHoweverItIsPulled(t *testing.T) {
	f := newOCIFixture(t)
	layer := f.reg.addBlob("library/alpine", "layer-bytes")
	child := f.reg.addManifest("library/alpine", "child",
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json","layers":[{"digest":"`+layer+`"}]}`)
	index := f.reg.addManifest("library/alpine", "3.20",
		`{"schemaVersion":2,"mediaType":"application/vnd.oci.image.index.v1+json","manifests":[{"digest":"`+child+`"}]}`)
	other := f.reg.addBlob("library/alpine", "other-bytes")

	const image = "hub/library/alpine/"

	pulls := []string{"manifests/3.20", "manifests/" + child, "blobs/" + layer}
	for _, p := range pulls {
		if w := f.do(http.MethodGet, image+p); w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", p, w.Code, w.Body.String())
		}
	}

	f.svc.db = &digestHoldDB{memDB: f.db, digest: index}

	for _, p := range pulls {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if w := f.do(method, image+p); w.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d, want 403", method, p, w.Code)
			}
		}
	}

	if w := f.do(http.MethodGet, image+"blobs/"+other); w.Code != http.StatusOK {
		t.Errorf("blob outside the image = %d, want 200", w.Code)
	}
}
