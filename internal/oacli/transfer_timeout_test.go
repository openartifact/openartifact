// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// The server answers an upload only once the file is in its storage: the
// response-header timeout must not cut that wait, and still bounds the rest.
func TestUploadsWaitForTheServerToStoreTheFile(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)

		select { // storing the file, until the client goes away
		case <-time.After(600 * time.Millisecond):
		case <-r.Context().Done():
		}

		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(srv.Close)

	client := &http.Client{Transport: &uploadTransport{plain: newTransport(100 * time.Millisecond), upload: newTransport(0)}}
	file := make([]byte, uploadBodySize)

	for _, tc := range []struct {
		name string
		body io.Reader
		cut  bool
	}{
		{"file", bytes.NewReader(file), false},
		{"file of unknown length", io.MultiReader(bytes.NewReader(file)), false},
		{"small document", bytes.NewReader([]byte("{}")), true},
		{"no body", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, srv.URL, tc.body)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := client.Do(req)
			if err == nil {
				_ = resp.Body.Close()
			}

			if (err != nil) != tc.cut {
				t.Errorf("error = %v, want the wait cut = %v", err, tc.cut)
			}
		})
	}
}

func TestDefaultClientOnlyBoundsTheWaitOfSmallRequests(t *testing.T) {
	t.Parallel()

	tr, ok := newHTTPClient().Transport.(*uploadTransport)
	if !ok {
		t.Fatalf("transport = %T, want *uploadTransport", newHTTPClient().Transport)
	}

	for name, tc := range map[string]struct {
		rt   http.RoundTripper
		want time.Duration
	}{"plain": {tr.plain, 60 * time.Second}, "upload": {tr.upload, 0}} {
		if h, ok := tc.rt.(*http.Transport); !ok || h.ResponseHeaderTimeout != tc.want {
			t.Errorf("%s transport = %+v, want a response-header timeout of %v", name, tc.rt, tc.want)
		}
	}
}
