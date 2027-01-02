// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package middleware

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/auth"
)

func TestHasAmbiguousPath(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want bool
	}{
		{"plain repo path", "/repos/myrepo/lodash", false},
		{"npm scoped package keeps its encoded slash", "/repos/npm-repo/@scope%2Fname", false},
		{"docker namespaced name", "/v2/org/team/img/manifests/latest", false},
		{"dot-dot segment", "/repos/public/../private/x", true},
		{"encoded dot-dot segment", "/repos/public/%2e%2e/private/x", true},
		{"encoded slash in repo segment", "/repos/public%2F..%2Fprivate/x", true},
		{"encoded slash hiding in repo name", "/repos/a%2Fb/x", true},
		{"encoded backslash in repo segment", "/repos/a%5Cb/x", true},
		{"encoded slash in isolated namespace repo", "/repos/raw/a%2fb/x", true},
		{"encoded slash anywhere in OCI path", "/v2/a%2Fb/manifests/latest", true},
		{"dot-dot in api path", "/api/v1/../v2/x", true},
		{"mixed-case encoded dot-dot", "/repos/public/%2E%2e/private/x", true},
		{"dot-dot behind an encoded backslash", "/repos/public/a%5C..%5Cb", true},
		{"dot-dot before an encoded slash", "/repos/public/..%2fprivate/x", true},
		{"dot-dot lookalike names are plain", "/repos/public/..foo/bar..", false},
		{"escaped letter in repo name", "/repos/a%62c/x", true},
		{"escaped letter in isolated repo name", "/repos/raw/a%62c/x", true},
		{"escaped letter in OCI repo name", "/v2/a%62c/manifests/latest", true},
		{"escaped letter in a package path", "/repos/abc/p%61th", false},
		{"escaped letter in an OCI image name", "/v2/abc/im%61ge/manifests/latest", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tc.raw, nil)
			if got := hasAmbiguousPath(req.URL); got != tc.want {
				t.Errorf("hasAmbiguousPath(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestClassifyAPIRoute(t *testing.T) {
	tests := []struct {
		method   string
		path     string
		want     routeScope
		describe string
	}{
		{
			http.MethodGet,
			"/api/v1/repositories",
			routeScope{action: "manage", anyAuthenticated: true},
			"list filters per repo itself; anonymous never passes",
		},
		{
			http.MethodGet,
			"/api/v1/packages/recent",
			routeScope{action: "manage", anyAuthenticated: true},
			"recent packages filter per repo itself; anonymous never passes",
		},
		{http.MethodPost, "/api/v1/packages/recent", routeScope{action: "manage"}, "recent packages is read-only"},
		{http.MethodGet, "/api/v1/packages/other", routeScope{action: "manage"}, "unknown packages route stays administrative"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/packages/123",
			routeScope{action: "read", repoName: "app"},
			"package detail needs repo read",
		},
		{http.MethodPost, "/api/v1/repositories", routeScope{action: "manage"}, "creating a repo is administrative"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/federation",
			routeScope{action: "manage"},
			"federation status needs global manage, not a project role",
		},
		{http.MethodPut, "/api/v1/repositories/app/federation", routeScope{action: "manage"}, "federation enable needs global manage"},
		{http.MethodPost, "/api/v1/repositories/app/federation/peers", routeScope{action: "manage"}, "federation peers need global manage"},
		{
			http.MethodDelete,
			"/api/v1/repositories/app/federation/tokens/1",
			routeScope{action: "manage"},
			"federation tokens need global manage",
		},
		{http.MethodGet, "/api/v1/repository/app", routeScope{action: "read", repoName: "app"}, "get repo"},
		{
			http.MethodPatch,
			"/api/v1/repository/app",
			routeScope{action: "manage", delegateRepo: "app"},
			"update repo: global manage or the repo's project maintainers",
		},
		{
			http.MethodDelete,
			"/api/v1/repository/app",
			routeScope{action: "manage", delegateRepo: "app"},
			"delete repo: global manage or the repo's project maintainers",
		},
		{http.MethodGet, "/api/v1/repositories/app/packages", routeScope{action: "read", repoName: "app"}, "package list"},
		{http.MethodGet, "/api/v1/repositories/app/packages/123/download", routeScope{action: "read", repoName: "app"}, "download"},
		{http.MethodGet, "/api/v1/repositories/app/packages/123/contents", routeScope{action: "read", repoName: "app"}, "contents"},
		{http.MethodPost, "/api/v1/repositories/app/packages", routeScope{action: "write", repoName: "app"}, "rpm upload"},
		{http.MethodPost, "/api/v1/repositories/app/debs", routeScope{action: "write", repoName: "app"}, "deb upload"},
		{http.MethodPost, "/api/v1/repositories/app/apks", routeScope{action: "write", repoName: "app"}, "apk upload"},
		{http.MethodGet, "/api/v1/repositories/app/apk-key", routeScope{action: "manage"}, "apk signing key stays administrative"},
		{http.MethodPut, "/api/v1/repositories/app/comps", routeScope{action: "write", repoName: "app"}, "comps upload"},
		{http.MethodPost, "/api/v1/repositories/app/uploads", routeScope{action: "write", repoName: "app"}, "presigned upload init"},
		{
			http.MethodPost,
			"/api/v1/repositories/app/uploads/0b9c1a52-0000-4000-8000-000000000000/complete",
			routeScope{action: "write", repoName: "app"},
			"presigned upload complete",
		},
		{http.MethodDelete, "/api/v1/repositories/app/debs/9", routeScope{action: "delete", repoName: "app"}, "deb delete"},
		{http.MethodDelete, "/api/v1/repositories/app/packages/9", routeScope{action: "delete", repoName: "app"}, "rpm delete"},
		{http.MethodPatch, "/api/v1/repositories/app/packages/9", routeScope{action: "manage"}, "unknown method on data route"},
		{http.MethodPut, "/api/v1/repositories/app/members", routeScope{action: "manage"}, "members stay administrative"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/members",
			routeScope{action: "manage", delegateRepo: "app"},
			"the member list is delegated",
		},
		{http.MethodGet, "/api/v1/repositories/a%2Fb/members", routeScope{action: "manage"}, "escaped name never delegated for members"},
		{http.MethodPost, "/api/v1/repositories/app/webhooks", routeScope{action: "manage"}, "webhooks stay administrative"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/trash",
			routeScope{action: "delete", repoName: "app"},
			"repo trash list needs repo delete",
		},
		{
			http.MethodPost,
			"/api/v1/repositories/app/trash/maven_artifact/0b1c2d3e-0000-4000-8000-000000000001/restore",
			routeScope{action: "delete", repoName: "app"},
			"repo trash restore needs repo delete",
		},
		{
			http.MethodDelete,
			"/api/v1/repositories/app/trash/maven_artifact/0b1c2d3e-0000-4000-8000-000000000001",
			routeScope{action: "manage"},
			"purge is never repo scoped",
		},
		{
			http.MethodDelete,
			"/api/v1/repositories/app/trash",
			routeScope{action: "manage", repoName: "app", delegateRepo: "app"},
			"empty trash needs repo manage or project maintainer",
		},
		{
			http.MethodGet,
			"/api/v1/repositories/app/cleanup-policies",
			routeScope{action: "manage", delegateRepo: "app"},
			"cleanup list is delegated",
		},
		{
			http.MethodPost,
			"/api/v1/repositories/app/cleanup-policies/7/run",
			routeScope{action: "manage", delegateRepo: "app"},
			"cleanup run is delegated",
		},
		{http.MethodPut, "/api/v1/repositories/app/quota", routeScope{action: "manage", delegateRepo: "app"}, "quota write is delegated"},
		{
			http.MethodDelete,
			"/api/v1/repositories/app/quota",
			routeScope{action: "manage", delegateRepo: "app"},
			"quota reset is delegated",
		},
		{http.MethodPost, "/api/v1/repositories/app/quota/reconcile", routeScope{action: "manage"}, "quota reconcile stays administrative"},
		{http.MethodGet, "/api/v1/repositories/app/usage", routeScope{action: "manage", delegateRepo: "app"}, "usage is delegated"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/activity",
			routeScope{action: "read", repoName: "app"},
			"repository activity is open to readers (the handler narrows it)",
		},
		{http.MethodPost, "/api/v1/repositories/app/activity", routeScope{action: "manage"}, "only reads of activity are readable"},
		{http.MethodGet, "/api/v1/repositories/a%2Fb/activity", routeScope{action: "manage"}, "escaped name never delegated for activity"},
		{
			http.MethodGet,
			"/api/v1/tokens",
			routeScope{action: "manage", anyAuthenticated: true},
			"the unified token list filters per caller",
		},
		{http.MethodPost, "/api/v1/tokens", routeScope{action: "manage"}, "no write on the token list"},
		{http.MethodGet, "/api/v1/admin/quotas", routeScope{action: "manage"}, "the instance-wide quota list is administrative"},
		{http.MethodPatch, "/api/v1/repository/a%2Fb", routeScope{action: "manage"}, "escaped name never delegated"},
		{http.MethodPost, "/api/v1/repositories/app/webhooks", routeScope{action: "manage"}, "webhooks stay administrative"},
		{
			http.MethodPost,
			"/api/v1/projects/p/repositories",
			routeScope{action: "manage", project: "p", projectAction: auth.ProjectActionRepoCreate},
			"repo create in project",
		},
		{
			http.MethodPost,
			"/api/v1/projects/p/repositories/app/transfer",
			routeScope{action: "manage", project: "p", projectAction: auth.ProjectActionRepoTransfer},
			"transfer needs owner",
		},
		{http.MethodPost, "/api/v1/projects/p/repositories/app/other", routeScope{action: "manage"}, "unknown project sub-route is manage"},
		{
			http.MethodDelete,
			"/api/v1/repositories/a%2Fb/trash",
			routeScope{action: "manage"},
			"escaped repo name on empty trash falls back to global manage",
		},
		{http.MethodPost, "/api/v1/repositories/app/trash", routeScope{action: "manage"}, "unknown method on trash list"},
		{http.MethodPost, "/api/v1/repositories/app/trash/maven_artifact/restore", routeScope{action: "manage"}, "odd trash shape"},
		{http.MethodGet, "/api/v1/repositories/a%2Fb/trash", routeScope{action: "manage"}, "escaped repo name falls back to manage"},
		{http.MethodGet, "/api/v1/trash", routeScope{action: "manage"}, "global trash is administrative"},
		{http.MethodGet, "/api/v1/vuln/scans", routeScope{action: "manage"}, "the cross-repository scan overview is administrative"},
		{http.MethodGet, "/api/v1/vuln/scans/summary", routeScope{action: "manage"}, "the overview summary is administrative"},
		{
			http.MethodGet,
			"/api/v1/security/findings",
			routeScope{action: "manage", anyAuthenticated: true},
			"findings list: any authenticated caller, the handler scopes to maintained projects",
		},
		{
			http.MethodGet,
			"/api/v1/security/findings/summary",
			routeScope{action: "manage", anyAuthenticated: true},
			"findings summary is scoped by the handler",
		},
		{
			http.MethodGet,
			"/api/v1/security/findings/export",
			routeScope{action: "manage", anyAuthenticated: true},
			"findings export is scoped by the handler",
		},
		{http.MethodGet, "/api/v1/security/findings/other", routeScope{action: "manage"}, "unknown findings sub-route is administrative"},
		{http.MethodGet, "/api/v1/security/findings/summary/x", routeScope{action: "manage"}, "findings routes have no deeper path"},
		{http.MethodPost, "/api/v1/security/findings", routeScope{action: "manage"}, "findings are read-only"},
		{http.MethodGet, "/api/v1/security/health", routeScope{action: "manage"}, "security health is administrative"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/security/summary",
			routeScope{action: "read", repoName: "app"},
			"counts-only repository security summary needs repo read",
		},
		{http.MethodPost, "/api/v1/repositories/app/security/summary", routeScope{action: "manage"}, "the summary is read-only"},
		{
			http.MethodGet, "/api/v1/repositories/app/gate", routeScope{action: "read", repoName: "app"},
			"the digest gate needs repo read",
		},
		{
			http.MethodGet, "/api/v1/repositories/app/vuln/scans/7/gate", routeScope{action: "read", repoName: "app"},
			"the scan gate needs repo read",
		},
		{http.MethodPost, "/api/v1/repositories/app/gate", routeScope{action: "manage"}, "the gate is read-only"},
		{http.MethodGet, "/api/v1/repositories/app/vuln/scans/7/gate/x", routeScope{action: "manage"}, "the gate has no deeper path"},
		{
			http.MethodPost, "/api/v1/repositories/app/vuln/scans/import", routeScope{action: "write", repoName: "app"},
			"importing a scan result needs repo write",
		},
		{http.MethodGet, "/api/v1/repositories/app/vuln/scans/import", routeScope{action: "manage"}, "import is a POST"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/availability",
			routeScope{action: "read", repoName: "app"},
			"the availability explanation needs repo read",
		},
		{
			http.MethodPost,
			"/api/v1/repositories/app/availability",
			routeScope{action: "read", repoName: "app"},
			"the batch availability explanation only reads: it needs read like the GET",
		},
		{http.MethodPut, "/api/v1/repositories/app/availability", routeScope{action: "manage"}, "only the batch POST reads"},
		{http.MethodDelete, "/api/v1/repositories/app/availability", routeScope{action: "manage"}, "only the batch POST reads"},
		{http.MethodPost, "/api/v1/repositories/app/availability/x", routeScope{action: "manage"}, "the batch has no deeper path"},
		{
			http.MethodGet,
			"/api/v1/repositories/app/held-back-versions",
			routeScope{action: "read", repoName: "app"},
			"the held-back version list needs repo read",
		},
		{
			http.MethodPost,
			"/api/v1/repositories/app/held-back-versions",
			routeScope{action: "manage"},
			"the held-back version list is read-only",
		},
		{
			http.MethodGet,
			"/api/v1/repositories/app/proxy-versions",
			routeScope{action: "read", repoName: "app"},
			"the proxy version list needs repo read",
		},
		{
			http.MethodPost,
			"/api/v1/repositories/app/proxy-versions",
			routeScope{action: "manage"},
			"the proxy version list is read-only",
		},
		{
			http.MethodGet, "/api/v1/repositories/app/client-setup", routeScope{action: "read", repoName: "app"},
			"the client setup needs repo read",
		},
		{
			http.MethodPost, "/api/v1/repositories/app/client-setup", routeScope{action: "manage"},
			"the client setup is read-only",
		},
		{
			http.MethodGet, "/api/v1/repositories/a%2Fb/client-setup", routeScope{action: "manage"},
			"an escaped name is never read scoped for the client setup",
		},
		{
			http.MethodGet, "/api/v1/repositories/app/attestations", routeScope{action: "read", repoName: "app"},
			"the attestation list needs repo read",
		},
		{
			http.MethodGet, "/api/v1/repositories/app/attestations/sha256:abc", routeScope{action: "read", repoName: "app"},
			"one attestation needs repo read",
		},
		{http.MethodDelete, "/api/v1/repositories/app/attestations", routeScope{action: "manage"}, "attestations are read-only"},
		{
			http.MethodGet, "/api/v1/repositories/app/images/sha256:abc", routeScope{action: "read", repoName: "app"},
			"the layers of an image need repo read",
		},
		{http.MethodDelete, "/api/v1/repositories/app/images/sha256:abc", routeScope{action: "manage"}, "image layers are read-only"},
		{
			http.MethodPost, "/api/v1/repositories/app/attestations/reverify", routeScope{action: "manage", delegateRepo: "app"},
			"reverification is delegated to the repository's admins",
		},
		{http.MethodPost, "/api/v1/repositories/app/attestations/sha256:abc", routeScope{action: "manage"}, "only reverify is a POST"},
		{
			http.MethodPut, "/api/v1/repositories/app/attestation-trust", routeScope{action: "manage", delegateRepo: "app"},
			"the trust configuration is delegated to the repository's admins",
		},
		{
			http.MethodGet, "/api/v1/repositories/app/attestation-trust", routeScope{action: "manage", delegateRepo: "app"},
			"reading the trust configuration is not a repo read",
		},
		{
			http.MethodGet,
			"/api/v1/repositories/a%2Fb/availability",
			routeScope{action: "manage"},
			"escaped name never read scoped for availability",
		},
		{
			http.MethodGet,
			"/api/v1/repositories/app/curation-rules",
			routeScope{action: "manage", delegateRepo: "app"},
			"curation rule list is delegated",
		},
		{
			http.MethodPost,
			"/api/v1/repositories/app/curation-rules",
			routeScope{action: "manage", delegateRepo: "app"},
			"curation rule create is delegated",
		},
		{
			http.MethodPatch,
			"/api/v1/repositories/app/curation-rules/7",
			routeScope{action: "manage", delegateRepo: "app"},
			"curation rule update is delegated",
		},
		{
			http.MethodDelete,
			"/api/v1/repositories/app/curation-rules/7",
			routeScope{action: "manage", delegateRepo: "app"},
			"curation rule delete is delegated",
		},
		{
			http.MethodGet,
			"/api/v1/repositories/a%2Fb/curation-rules",
			routeScope{action: "manage"},
			"escaped name never delegated for curation rules",
		},
		{http.MethodGet, "/api/v1/repositories/app/curation-rules/7/x", routeScope{action: "manage"}, "curation rules have no deeper path"},
		{
			http.MethodGet,
			"/api/v1/repositories/a%2Fb/security/summary",
			routeScope{action: "manage"},
			"escaped repo name falls back to manage",
		},
		{http.MethodGet, "/api/v1/repositories/app/security/findings", routeScope{action: "manage"}, "no repository findings route"},
		{
			http.MethodPost,
			"/api/v1/trash/repository/0b1c2d3e-0000-4000-8000-000000000001/restore",
			routeScope{action: "manage"},
			"global restore is administrative",
		},
		{
			http.MethodDelete,
			"/api/v1/trash/repository/0b1c2d3e-0000-4000-8000-000000000001",
			routeScope{action: "manage"},
			"global purge is administrative",
		},
		{
			http.MethodGet,
			"/api/v1/repositories/app/artifacts/a1/properties",
			routeScope{action: "read", repoName: "app"},
			"read properties",
		},
		{
			http.MethodPut,
			"/api/v1/repositories/app/artifacts/a1/properties",
			routeScope{action: "write", alsoAction: "annotate", repoName: "app"},
			"replace properties",
		},
		{
			http.MethodPatch,
			"/api/v1/repositories/app/artifacts/a1/properties",
			routeScope{action: "write", alsoAction: "annotate", repoName: "app"},
			"patch properties",
		},
		{
			http.MethodDelete,
			"/api/v1/repositories/app/artifacts/a1/properties/build.name",
			routeScope{action: "write", alsoAction: "annotate", repoName: "app"},
			"removing a property is a write, not a package delete",
		},
		{http.MethodGet, "/api/v1/repositories/app/artifacts/search", routeScope{action: "read", repoName: "app"}, "property search"},
		{http.MethodPost, "/api/v1/repositories/app/artifacts/search", routeScope{action: "manage"}, "unexpected method on search"},
		{http.MethodDelete, "/api/v1/repositories/app/artifacts/a1/properties", routeScope{action: "manage"}, "no delete of the whole map"},
		{
			http.MethodGet,
			"/api/v1/repositories/a%2Fb/artifacts/a1/properties",
			routeScope{action: "manage"},
			"escaped repo name falls back to manage",
		},
		{http.MethodPost, "/api/v1/bundles", routeScope{action: "manage", bundles: true}, "create bundle: handler authorizes"},
		{http.MethodGet, "/api/v1/bundles", routeScope{action: "manage"}, "bundle list stays administrative"},
		{http.MethodGet, "/api/v1/bundles/signing-keys", routeScope{action: "manage", bundles: true}, "signing keys: handler filters"},
		{http.MethodPost, "/api/v1/bundles/signing-keys", routeScope{action: "manage"}, "signing keys is read-only"},
		{http.MethodGet, "/api/v1/bundles/other", routeScope{action: "manage"}, "other two-segment path"},
		{http.MethodGet, "/api/v1/bundles/shop/1", routeScope{action: "manage", bundles: true}, "get bundle"},
		{http.MethodDelete, "/api/v1/bundles/shop/1", routeScope{action: "manage", bundles: true}, "delete bundle"},
		{http.MethodPost, "/api/v1/bundles/shop/1/items", routeScope{action: "manage", bundles: true}, "add items"},
		{http.MethodDelete, "/api/v1/bundles/shop/1/items/abc", routeScope{action: "manage", bundles: true}, "remove item"},
		{http.MethodPost, "/api/v1/bundles/shop/1/seal", routeScope{action: "manage", bundles: true}, "seal"},
		{http.MethodPost, "/api/v1/bundles/shop/1/promote", routeScope{action: "manage", bundles: true}, "promote"},
		{http.MethodPost, "/api/v1/bundles/shop/1/checks", routeScope{action: "manage", bundles: true}, "report a check"},
		{http.MethodGet, "/api/v1/bundles/shop/1/checks", routeScope{action: "manage", bundles: true}, "list checks"},
		{http.MethodPost, "/api/v1/bundles/shop/1/archive", routeScope{action: "manage", bundles: true}, "archive"},
		{http.MethodPut, "/api/v1/bundles/shop/1/bom", routeScope{action: "manage", bundles: true}, "attach BOM"},
		{http.MethodPost, "/api/v1/bundles/shop/1/dependency-track/push", routeScope{action: "manage", bundles: true}, "dtrack push"},
		{http.MethodGet, "/api/v1/bundles/shop/1/manifest.asc", routeScope{action: "manage", bundles: true}, "signature"},
		{http.MethodGet, "/api/v1/bundles/shop/1/promotions", routeScope{action: "manage", bundles: true}, "promotion history"},
		{http.MethodPut, "/api/v1/bundles/shop/1", routeScope{action: "manage"}, "unexpected method"},
		{http.MethodGet, "/api/v1/bundles/shop/1/seal", routeScope{action: "manage"}, "GET on seal"},
		{http.MethodGet, "/api/v1/bundles/shop/1/other", routeScope{action: "manage"}, "unknown sub-route"},
		{http.MethodPost, "/api/v1/repositories/app/copy", routeScope{action: "manage", transfer: true}, "copy: handler authorizes"},
		{http.MethodPost, "/api/v1/repositories/app/move", routeScope{action: "manage", transfer: true}, "move: handler authorizes"},
		{http.MethodGet, "/api/v1/repositories/app/copy", routeScope{action: "manage"}, "GET on copy stays administrative"},
		{http.MethodPut, "/api/v1/repositories/app/move", routeScope{action: "manage"}, "PUT on move stays administrative"},
		{http.MethodPost, "/api/v1/repositories/a%2Fb/copy", routeScope{action: "manage"}, "escaped source name falls back to manage"},
		{http.MethodPost, "/api/v1/repositories/app/copy/extra", routeScope{action: "manage"}, "no sub-routes of copy"},
		{http.MethodGet, "/api/v1/pipelines", routeScope{action: "manage"}, "pipelines stay administrative"},
		{http.MethodPost, "/api/v1/pipelines", routeScope{action: "manage"}, "pipelines stay administrative"},
		{http.MethodGet, "/api/v1/pipelines/p", routeScope{action: "manage"}, "pipelines stay administrative"},
		{http.MethodGet, "/api/v1/admin/users", routeScope{action: "manage"}, "admin api"},
		{http.MethodGet, "/api/v1/admin/declarative", routeScope{action: "manage"}, "declarative markers are administrative"},
		{http.MethodPut, "/api/v1/admin/declarative", routeScope{action: "manage"}, "declarative markers are administrative"},
		{http.MethodDelete, "/api/v1/admin/declarative", routeScope{action: "manage"}, "declarative markers are administrative"},
		{
			http.MethodGet,
			"/api/v1/projects",
			routeScope{action: "manage", projectsRoot: true},
			"list projects: any authenticated caller, handler filters",
		},
		{http.MethodPost, "/api/v1/projects", routeScope{action: "manage", projectsRoot: true}, "create project: admin or self_create"},
		{http.MethodPut, "/api/v1/projects", routeScope{action: "manage"}, "unexpected method on the collection"},
		{
			http.MethodGet,
			"/api/v1/projects/acme",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionRead},
			"get project",
		},
		{
			http.MethodPatch,
			"/api/v1/projects/acme",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionUpdate},
			"update project",
		},
		{http.MethodPut, "/api/v1/projects/acme", routeScope{action: "manage"}, "PUT is not an update verb"},
		{
			http.MethodDelete,
			"/api/v1/projects/acme",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionDelete},
			"delete project",
		},
		{
			http.MethodGet,
			"/api/v1/projects/acme/repositories",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionRead},
			"project repositories",
		},
		{
			http.MethodGet,
			"/api/v1/projects/acme/members",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionRead},
			"list project members",
		},
		{
			http.MethodPost,
			"/api/v1/projects/acme/members",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionMembersManage},
			"add project member",
		},
		{
			http.MethodPatch,
			"/api/v1/projects/acme/members/u1",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionMembersManage},
			"change project member role",
		},
		{http.MethodPut, "/api/v1/projects/acme/members/u1", routeScope{action: "manage"}, "PUT is not a member role verb"},
		{
			http.MethodDelete,
			"/api/v1/projects/acme/members/u1",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionMembersManage},
			"remove project member",
		},
		{http.MethodGet, "/api/v1/projects/acme/members/u1", routeScope{action: "manage"}, "no GET on a single member"},
		{
			http.MethodGet,
			"/api/v1/projects/acme/groups",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionRead},
			"list project groups",
		},
		{
			http.MethodPut,
			"/api/v1/projects/acme/groups/g1",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionMembersManage},
			"attach project group",
		},
		{
			http.MethodDelete,
			"/api/v1/projects/acme/groups/g1",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionMembersManage},
			"detach project group",
		},
		{http.MethodPatch, "/api/v1/projects/acme/groups/g1", routeScope{action: "manage"}, "PATCH is not a group verb"},
		{
			http.MethodGet,
			"/api/v1/projects/acme/repositories/x",
			routeScope{action: "manage"},
			"unknown sub-resource falls to global manage",
		},
		{
			http.MethodGet,
			"/api/v1/projects/acme/tokens",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionTokens},
			"list project tokens",
		},
		{
			http.MethodPost,
			"/api/v1/projects/acme/tokens",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionTokens},
			"create project token",
		},
		{
			http.MethodDelete,
			"/api/v1/projects/acme/tokens/t1",
			routeScope{action: "manage", project: "acme", projectAction: auth.ProjectActionTokens},
			"revoke project token",
		},
		{http.MethodPut, "/api/v1/projects/acme/tokens", routeScope{action: "manage"}, "PUT is not a token verb"},
		{http.MethodGet, "/api/v1/projects/acme/tokens/t1", routeScope{action: "manage"}, "no GET on a single token"},
		{http.MethodGet, "/api/v1/projects/acme/members/a%2Fb", routeScope{action: "manage"}, "escaped segment falls to global manage"},
		{http.MethodGet, "/api/v1/projects/a%2Fb", routeScope{action: "manage"}, "escaped project name falls to global manage"},
		{http.MethodGet, "/api/v1/projects/acme/groups/a/b", routeScope{action: "manage"}, "extra segment falls to global manage"},
		{http.MethodGet, "/api/v1/admin/projects/settings", routeScope{action: "manage"}, "project settings are admin api"},
		{http.MethodGet, "/api/v1/repositories/a%2Fb/packages", routeScope{action: "manage"}, "escaped name falls back to manage"},
	}

	for _, tc := range tests {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)

			if got := classifyRoute(req); got != tc.want {
				t.Errorf("classifyRoute(%s %s) = %+v, want %+v (%s)", tc.method, tc.path, got, tc.want, tc.describe)
			}
		})
	}
}

func TestIsSelfServiceRequest(t *testing.T) {
	uid := "user-1"
	session := &auth.Principal{UserID: &uid, Username: "u", Credential: auth.CredentialSession}
	bearer := &auth.Principal{UserID: &uid, Username: "u", Credential: auth.CredentialBearerToken, TokenKind: auth.TokenKindAccess}
	legacy := &auth.Principal{Username: "system/legacy-api-key", IsLegacy: true, Credential: auth.CredentialLegacy}
	anon := &auth.Principal{IsAnonymous: true, Credential: auth.CredentialNone}
	service := &auth.Principal{
		UserID:           &uid,
		Username:         "svc",
		Credential:       auth.CredentialBearerToken,
		TokenKind:        auth.TokenKindDeploy,
		ServiceProjectID: "p1",
	}

	tests := []struct {
		name   string
		p      *auth.Principal
		method string
		path   string
		want   bool
	}{
		{"session reads own profile", session, http.MethodGet, "/api/v1/auth/me", true},
		{"token reads own identity", bearer, http.MethodGet, "/api/v1/auth/me", true},
		{"anonymous cannot", anon, http.MethodGet, "/api/v1/auth/me", false},
		{"session changes own password", session, http.MethodPost, "/api/v1/auth/change-password", true},
		{"token must not change password", bearer, http.MethodPost, "/api/v1/auth/change-password", false},
		{"legacy key must not change password", legacy, http.MethodPost, "/api/v1/auth/change-password", false},
		{"session logs out", session, http.MethodPost, "/api/v1/auth/logout", true},
		{"session lists own tokens", session, http.MethodGet, "/api/v1/auth/tokens", true},
		{"session creates own token", session, http.MethodPost, "/api/v1/auth/tokens", true},
		{"token must not mint tokens", bearer, http.MethodPost, "/api/v1/auth/tokens", false},
		{"token must not list tokens", bearer, http.MethodGet, "/api/v1/auth/tokens", false},
		{"session revokes own token", session, http.MethodDelete, "/api/v1/auth/tokens/abc", true},
		{"token revokes itself", bearer, http.MethodDelete, "/api/v1/auth/tokens/self", true},
		{"token must not revoke another token", bearer, http.MethodDelete, "/api/v1/auth/tokens/abc", false},
		{"token must not revoke through the users route", bearer, http.MethodDelete, "/api/v1/users/user-1/tokens/t1", false},
		{"self revoke is DELETE only", bearer, http.MethodPost, "/api/v1/auth/tokens/self", false},
		{"self revoke has no sub path", bearer, http.MethodDelete, "/api/v1/auth/tokens/self/x", false},
		{"legacy key has no token to revoke", legacy, http.MethodDelete, "/api/v1/auth/tokens/self", false},
		{"anonymous has no token to revoke", anon, http.MethodDelete, "/api/v1/auth/tokens/self", false},
		{"project service account stays refused", service, http.MethodDelete, "/api/v1/auth/tokens/self", false},
		{"session patch own user", session, http.MethodPatch, "/api/v1/users/user-1", true},
		{"session patch other user", session, http.MethodPatch, "/api/v1/users/user-2", false},
		{"session delete own user is not self-service", session, http.MethodDelete, "/api/v1/users/user-1", false},
		{"session creates token for self", session, http.MethodPost, "/api/v1/users/user-1/tokens", true},
		{"session creates token for other user", session, http.MethodPost, "/api/v1/users/user-2/tokens", false},
		{"session revokes own user token", session, http.MethodDelete, "/api/v1/users/user-1/tokens/t1", true},
		{"session revokes other user token", session, http.MethodDelete, "/api/v1/users/user-2/tokens/t1", false},
		{"token must not mint via users route", bearer, http.MethodPost, "/api/v1/users/user-1/tokens", false},
		{"token must not patch user", bearer, http.MethodPatch, "/api/v1/users/user-1", false},
		{"listing users is never self-service", session, http.MethodGet, "/api/v1/users", false},
		{"session reads frontend telemetry settings", session, http.MethodGet, "/api/v1/telemetry/frontend", true},
		{"token reads frontend telemetry settings", bearer, http.MethodGet, "/api/v1/telemetry/frontend", true},
		{"anonymous cannot read telemetry settings", anon, http.MethodGet, "/api/v1/telemetry/frontend", false},
		{"session relays telemetry", session, http.MethodPost, "/api/v1/telemetry/traces", true},
		{"token must not relay telemetry", bearer, http.MethodPost, "/api/v1/telemetry/traces", false},
		{"legacy key must not relay telemetry", legacy, http.MethodPost, "/api/v1/telemetry/logs", false},
		{"anonymous must not relay telemetry", anon, http.MethodPost, "/api/v1/telemetry/logs", false},
		{"relay is one segment", session, http.MethodPost, "/api/v1/telemetry/logs/x", false},
		{"relay is POST only", session, http.MethodDelete, "/api/v1/telemetry/logs", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, nil)
			if got := isSelfServiceRequest(req, tc.p); got != tc.want {
				t.Errorf("isSelfServiceRequest(%s %s) = %v, want %v", tc.method, tc.path, got, tc.want)
			}
		})
	}
}

func TestAuthorizationSecrets(t *testing.T) {
	basic := func(user, pass string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}

	tests := []struct {
		name       string
		header     string
		wantBearer string
		wantBasic  string
	}{
		{"none", "", "", ""},
		{"bearer", "Bearer oa_pat_abc", "oa_pat_abc", ""},
		{"token scheme of ansible-galaxy", "Token oa_pat_abc", "oa_pat_abc", ""},
		{"basic password is the token", basic("ci", "oa_dep_xyz"), "", "oa_dep_xyz"},
		{"basic with empty user", basic("", "oa_pat_abc"), "", "oa_pat_abc"},
		{"basic with malformed payload", "Basic !!!notbase64", "", ""},
		{"unknown scheme", "Digest abc", "", ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/x/y", nil)
			if tc.header != "" {
				req.Header.Set("Authorization", tc.header)
			}

			bearer, basicSecret := authorizationSecrets(req)
			if bearer != tc.wantBearer || basicSecret != tc.wantBasic {
				t.Errorf("authorizationSecrets = (%q, %q), want (%q, %q)", bearer, basicSecret, tc.wantBearer, tc.wantBasic)
			}
		})
	}
}

func TestExtractLegacyKey(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/repos/x/y", nil)
	req.Header.Set("X-Api-Key", "hdr")

	if got := extractLegacyKey(req, "bearer", "basic"); got != "hdr" {
		t.Errorf("X-Api-Key must win, got %q", got)
	}

	req.Header.Del("X-Api-Key")

	if got := extractLegacyKey(req, "bearer", "basic"); got != "bearer" {
		t.Errorf("bearer must win over basic, got %q", got)
	}

	if got := extractLegacyKey(req, "", "basic"); got != "basic" {
		t.Errorf("basic password fallback, got %q", got)
	}
}

func TestCORSMiddleware(t *testing.T) {
	handler := func(origins ...string) http.Handler {
		return CORSMiddleware(origins)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
	}

	do := func(h http.Handler, origin string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/auth/me", nil)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}

		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)

		return rr
	}

	t.Run("explicit origin gets credentials", func(t *testing.T) {
		rr := do(handler("https://ui.example.com"), "https://ui.example.com")
		if rr.Header().Get("Access-Control-Allow-Origin") != "https://ui.example.com" ||
			rr.Header().Get("Access-Control-Allow-Credentials") != "true" {
			t.Errorf("explicit origin must be echoed with credentials, got %v", rr.Header())
		}

		if !strings.Contains(rr.Header().Get("Access-Control-Allow-Headers"), "X-Csrf-Token") {
			t.Errorf("X-Csrf-Token must be an allowed header, got %q", rr.Header().Get("Access-Control-Allow-Headers"))
		}
	})

	t.Run("unlisted origin gets nothing", func(t *testing.T) {
		rr := do(handler("https://ui.example.com"), "https://evil.example")
		if rr.Header().Get("Access-Control-Allow-Origin") != "" || rr.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("unlisted origin must get no CORS headers, got %v", rr.Header())
		}
	})

	t.Run("wildcard never reflects an origin with credentials", func(t *testing.T) {
		rr := do(handler("*"), "https://evil.example")
		if got := rr.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("wildcard must answer a literal *, got %q", got)
		}

		if got := rr.Header().Get("Access-Control-Allow-Credentials"); got != "" {
			t.Errorf("wildcard must not allow credentials, got %q", got)
		}
	})

	t.Run("wildcard plus explicit origin keeps credentials for the explicit one", func(t *testing.T) {
		rr := do(handler("*", "https://ui.example.com"), "https://ui.example.com")
		if rr.Header().Get("Access-Control-Allow-Origin") != "https://ui.example.com" ||
			rr.Header().Get("Access-Control-Allow-Credentials") != "true" {
			t.Errorf("explicit origin must still be echoed with credentials, got %v", rr.Header())
		}
	})
}
