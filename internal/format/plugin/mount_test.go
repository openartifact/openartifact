// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/webhook"
)

type failedHostedRead struct{}

func (failedHostedRead) SetPublisher(webhook.Publisher) {}

func (failedHostedRead) RegisterRepoRoutes(r chi.Router) {
	r.Get("/metadata", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"metadata"`)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("Last-Modified", "Thu, 01 Jan 2026 00:00:00 GMT")
		http.Error(w, "synthetic blob error", http.StatusInternalServerError)
	})
}

func TestReadRoutersDoNotCacheHostedErrors(t *testing.T) {
	r := ReadRouters(map[string]Hosted{"rpm": failedHostedRead{}})["rpm"]
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metadata", nil))

	if w.Code != http.StatusInternalServerError || w.Header().Get("Cache-Control") != "no-store" ||
		w.Header().Get("ETag") != "" || w.Header().Get("Last-Modified") != "" {
		t.Fatalf("hosted error = %d %v", w.Code, w.Header())
	}
}
