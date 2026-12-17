// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package proxy

import (
	"errors"
	"net/http"
	"testing"
)

type recordingTransport struct{ called bool }

func (r *recordingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.called = true
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
}

func TestCredentialsAreNeverSentOverPlainHTTP(t *testing.T) {
	for _, c := range []struct {
		name, url, header, value string
		refused                  bool
	}{
		{"basic auth over http", "http://mirror.example/pkg", "Authorization", "Basic dTpw", true},
		{"bearer token over http", "http://mirror.example/pkg", "Authorization", "Bearer tok", true},
		{"cookie over http", "http://mirror.example/pkg", "Cookie", "s=1", true},
		{"user info over http", "http://u:p@mirror.example/pkg", "", "", true},
		{"credentials over https", "https://mirror.example/pkg", "Authorization", "Basic dTpw", false},
		{"no credentials over http", "http://mirror.example/pkg", "Accept", "*/*", false},
		{"credentials to loopback http", "http://127.0.0.1:8080/pkg", "Authorization", "Basic dTpw", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := &recordingTransport{}

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.url, nil)
			if err != nil {
				t.Fatal(err)
			}

			if c.header != "" {
				req.Header.Set(c.header, c.value)
			}

			resp, err := credentialsNeedTLS{base: base}.RoundTrip(req)
			if resp != nil {
				_ = resp.Body.Close()
			}

			if c.refused != errors.Is(err, errCredentialsOverPlainHTTP) || c.refused == base.called {
				t.Errorf("error %v, sent %v; want refused %v", err, base.called, c.refused)
			}
		})
	}
}

func TestTheUpstreamClientRefusesCredentialsOverPlainHTTP(t *testing.T) {
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://mirror.example/pkg", nil)
	if err != nil {
		t.Fatal(err)
	}

	req.SetBasicAuth("u", "p")

	resp, err := upstreamClient(0, false).Do(req)
	if resp != nil {
		_ = resp.Body.Close()
	}

	if !errors.Is(err, errCredentialsOverPlainHTTP) {
		t.Fatalf("error %v, want the plain-http refusal before any connection", err)
	}
}
