// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package repodispatch

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/middleware"
)

func challengeEnv(t *testing.T, on bool, authz Authorizer) *env {
	t.Helper()

	e := newEnv(t, authz)
	e.db.repos["all"].LoginChallenge = on

	return e
}

func (e *env) doAs(p *auth.Principal, method, path string, header http.Header) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(context.Background(), method, path, nil)
	maps.Copy(req.Header, header)
	req = req.WithContext(middleware.WithPrincipal(req.Context(), p))

	w := httptest.NewRecorder()
	e.router.ServeHTTP(w, req)

	return w
}

// pathScoped lets the caller read only one file of the "private" member: the
// member as a whole is not readable.
type pathScoped struct{}

func (pathScoped) Evaluate(_ context.Context, _ auth.Principal, repo, path, _ string) (bool, error) {
	return repo != "private" || path == "shared.txt", nil
}

func TestGroupLoginChallenge(t *testing.T) {
	anonymous := &auth.Principal{IsAnonymous: true}
	user := &auth.Principal{Username: "u"}
	hidden := denyAuthorizer{"private": true}
	credentials := http.Header{"Authorization": {"Bearer expired"}}

	tests := []struct {
		name      string
		on        bool
		authz     Authorizer
		principal *auth.Principal
		method    string
		path      string
		header    http.Header
		want      int
	}{
		{"setting off keeps 404", false, hidden, anonymous, http.MethodGet, "secret.txt", nil, 404},
		{"private name", true, hidden, anonymous, http.MethodGet, "secret.txt", nil, 401},
		{"unknown name", true, hidden, anonymous, http.MethodGet, "absent.txt", nil, 401},
		{"HEAD", true, hidden, anonymous, http.MethodHead, "secret.txt", nil, 401},
		{"anonymous despite an Authorization header", true, hidden, anonymous, http.MethodGet, "secret.txt", credentials, 401},
		{"path-scoped grant, name outside it", true, pathScoped{}, anonymous, http.MethodGet, "secret.txt", nil, 401},
		{"path-scoped grant, unknown name", true, pathScoped{}, anonymous, http.MethodGet, "absent.txt", nil, 401},
		{"all members readable", true, denyAuthorizer{}, anonymous, http.MethodGet, "absent.txt", nil, 404},
		{"authenticated caller", true, hidden, user, http.MethodGet, "secret.txt", nil, 404},
		{"file of a readable member", true, hidden, anonymous, http.MethodGet, "own.txt", nil, 200},
		{"file of a proxy member", true, hidden, anonymous, http.MethodGet, "mirrored.txt", nil, 200},
		{"write stays refused", true, hidden, anonymous, http.MethodPut, "secret.txt", nil, 405},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := challengeEnv(t, tt.on, tt.authz).doAs(tt.principal, tt.method, "/repos/raw/all/"+tt.path, tt.header)
			if w.Code != tt.want {
				t.Fatalf("status = %d %q, want %d", w.Code, w.Body.String(), tt.want)
			}

			challenges := w.Header().Values("WWW-Authenticate")
			if tt.want != http.StatusUnauthorized {
				if len(challenges) != 0 {
					t.Errorf("challenges = %q, want none", challenges)
				}

				return
			}

			want := []string{`Bearer realm="openartifact"`, `Basic realm="openartifact"`}
			if len(challenges) != 2 || challenges[0] != want[0] || challenges[1] != want[1] {
				t.Errorf("challenges = %q, want %q", challenges, want)
			}

			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q", got)
			}
		})
	}
}

func TestGroupLoginChallengeDoesNotTellNamesApart(t *testing.T) {
	e := challengeEnv(t, true, denyAuthorizer{"private": true})

	private := e.do(http.MethodGet, "/repos/raw/all/secret.txt")
	unknown := e.do(http.MethodGet, "/repos/raw/all/absent.txt")

	if private.Code != unknown.Code || private.Body.String() != unknown.Body.String() {
		t.Errorf("private %d %q, unknown %d %q", private.Code, private.Body, unknown.Code, unknown.Body)
	}

	if got, want := private.Header(), unknown.Header(); !maps.EqualFunc(got, want, func(a, b []string) bool {
		return len(a) == len(b) && (len(a) == 0 || a[0] == b[0])
	}) {
		t.Errorf("headers differ: %v vs %v", got, want)
	}
}

func TestDockerGroupLoginChallenge(t *testing.T) {
	const path = "/v2/images/team/app/manifests/latest"

	tests := []struct {
		name string
		on   bool
		want int
	}{
		{"off", false, http.StatusNotFound},
		{"on", true, http.StatusUnauthorized},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, denyAuthorizer{"private-images": true})
			e.db.repos["images"] = &models.Repository{ID: "7", Name: "images", Format: "docker", RepoType: "group", LoginChallenge: tt.on}
			e.db.repos["private-images"] = &models.Repository{ID: "8", Name: "private-images", Format: "docker", RepoType: "hosted"}
			e.db.links["7"] = []*models.RepositoryGroupMember{{MemberRepoID: "8"}}

			req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{IsAnonymous: true}))
			w := httptest.NewRecorder()
			e.oci.ServeHTTP(w, req)

			if w.Code != tt.want {
				t.Fatalf("status = %d %q, want %d", w.Code, w.Body.String(), tt.want)
			}

			want := ""
			if tt.on {
				want = `Bearer realm="http://example.com/v2/token",service="openartifact",scope="repository:images/team/app:pull"`
			}

			if got := w.Header().Get("WWW-Authenticate"); got != want {
				t.Errorf("challenge = %q, want %q", got, want)
			}
		})
	}
}
