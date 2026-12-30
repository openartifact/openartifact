// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !noai

package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/netutil"
)

// postedBody returns the decoded JSON body of the one chat request a client of
// cfg sends to a test server that answers with respBody.
func postedBody(t *testing.T, cfg Config, respBody string) (map[string]any, error) {
	t.Helper()

	t.Setenv(netutil.EnvAllowPrivate, "true")

	var raw []byte

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(respBody))
	}))
	t.Cleanup(srv.Close)

	// Every case points at the test server, openai included.
	cfg.BaseURL = srv.URL

	_, _, err := NewClient(cfg).Analyze(context.Background(), "manifest")

	var body map[string]any
	if jerr := json.Unmarshal(raw, &body); jerr != nil {
		t.Fatalf("request body %q: %v", raw, jerr)
	}

	return body, err
}

const okChatResponse = `{"choices":[{"message":{"content":"{\"artifact_summary\":\"s\"}"},"finish_reason":"stop"}]}`

func TestAnalyzeRequestFieldsPerProvider(t *testing.T) {
	for _, tc := range []struct {
		provider        string
		wantMaxTokens   bool
		wantTemperature bool
	}{
		{"openai", false, false},
		{"", false, false},
		{"azure", true, true},
		{"ollama", true, true},
		{"custom", true, true},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			body, err := postedBody(t, Config{Provider: tc.provider, Model: "m", MaxTokens: 4096}, okChatResponse)
			if err != nil {
				t.Fatal(err)
			}

			if tc.wantMaxTokens {
				if got := body["max_tokens"]; got != float64(4096) {
					t.Errorf("max_tokens = %v, want 4096", got)
				}

				if _, ok := body["max_completion_tokens"]; ok {
					t.Error("max_completion_tokens must not be sent")
				}
			} else {
				if got := body["max_completion_tokens"]; got != float64(4096) {
					t.Errorf("max_completion_tokens = %v, want 4096", got)
				}

				if _, ok := body["max_tokens"]; ok {
					t.Error("max_tokens must not be sent")
				}
			}

			temp, hasTemp := body["temperature"]
			if hasTemp != tc.wantTemperature || (hasTemp && temp != 0.1) {
				t.Errorf("temperature = %v (present %v), want present %v at 0.1", temp, hasTemp, tc.wantTemperature)
			}
		})
	}
}

// TestAnalyzeReportsTruncatedReasoning: a reasoning model that spends the whole
// cap on reasoning tokens returns empty content with finish_reason "length".
func TestAnalyzeReportsTruncatedReasoning(t *testing.T) {
	_, err := postedBody(t, Config{Provider: "openai", Model: "m", MaxTokens: 16},
		`{"choices":[{"message":{"content":""},"finish_reason":"length"}]}`)
	if !errors.Is(err, errTruncated) {
		t.Fatalf("err = %v, want errTruncated", err)
	}
}

// A call is always bounded: a non-positive timeout means the default.
func TestNewClientBoundsANonPositiveTimeout(t *testing.T) {
	for _, secs := range []int{0, -1} {
		if got := NewClient(Config{TimeoutSecs: secs}).httpClient.Timeout; got != 30*time.Second {
			t.Errorf("timeout %d = %s, want 30s", secs, got)
		}
	}
}
