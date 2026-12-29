// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// digestHoldDB quarantines the manifest with one digest, as a scan of it does.
type digestHoldDB struct {
	*memDB

	digest string
}

func (d *digestHoldDB) IsArtifactQuarantined(_ context.Context, _ string, keys []string) (bool, error) {
	return slices.Contains(keys, d.digest), nil
}

func (d *digestHoldDB) QuarantinedManifestDigests(context.Context, string) ([]string, error) {
	return []string{strings.TrimPrefix(d.digest, "sha256:")}, nil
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
