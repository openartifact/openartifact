// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openartifact/openartifact/pkg/declarative"
)

// A server that redirects must not turn a mutating call into a GET that
// answers 200.
func TestClientsRefuseRedirectedMutations(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/repository/x" {
			http.Redirect(w, r, "/moved", http.StatusMovedPermanently)
		}
	}))
	t.Cleanup(srv.Close)

	resp, err := newClient(srv.URL, "tok").do(http.MethodDelete, "/api/v1/repository/x", nil, "")
	if err == nil {
		_ = resp.Body.Close()

		t.Fatal("CLI delete: redirect reported as success")
	}

	api := declarative.NewClient(srv.URL, "tok", srv.Client())
	if err := api.Do(t.Context(), http.MethodPatch, "/api/v1/repository/x", map[string]any{"public": false}, nil); err == nil {
		t.Fatal("declarative update: redirect reported as success")
	}
}
