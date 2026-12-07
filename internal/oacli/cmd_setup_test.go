// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

const setupReply = `{"repository":"web","format":"npm","type":"hosted","base_url":"https://oa.example/repos/web",
"auth":{"secret":"an API token","username":"any name"},
"clients":[{"client":"npm","configure":"npm config set registry https://oa.example/repos/web/\nnpm config set //oa.example/repos/web/:_authToken <TOKEN>",
"publish":"npm publish --registry https://oa.example/repos/web/",
"credentials":{"env":["NPM_TOKEN"],"files":[".npmrc"],"note":"Write the variable in .npmrc."}}]}`

func TestSetupPrintsTheClientSetup(t *testing.T) {
	var (
		mu   sync.Mutex
		seen []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(setupReply))
	}))
	t.Cleanup(srv.Close)

	res := runOA(t, srv, "", "setup", "web", "--client", "np m")
	if res.code != 0 {
		t.Fatalf("exit %d: %s", res.code, res.stderr)
	}

	mu.Lock()
	requests := slices.Clone(seen)
	mu.Unlock()

	if len(requests) != 1 || requests[0] != "GET /api/v1/repositories/web/client-setup?client=np+m" {
		t.Fatalf("requests = %v", requests)
	}

	for _, want := range []string{
		"Repository web (npm, hosted)", "Base URL:   https://oa.example/repos/web",
		"== npm ==", "  npm config set registry https://oa.example/repos/web/", "Publish:\n  npm publish",
		"environment: NPM_TOKEN", "files:       .npmrc", "Write the variable in .npmrc.",
	} {
		if !strings.Contains(res.stdout, want) {
			t.Errorf("output lacks %q:\n%s", want, res.stdout)
		}
	}

	res = runOA(t, srv, "", "--format", "json", "setup", "web")
	if res.code != 0 || !strings.Contains(res.stdout, `"base_url": "https://oa.example/repos/web"`) {
		t.Fatalf("json output (exit %d): %s%s", res.code, res.stdout, res.stderr)
	}
}
