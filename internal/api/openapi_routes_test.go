// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/telemetry"
	"github.com/openartifact/openartifact/pkg/logger"
)

// specOnlyAllowed lists spec operations served outside this package (root
// router, metrics, format handlers) and therefore not registered in the test.
func specOnlyAllowed() map[string]bool {
	return map[string]bool{
		"GET /health":        true,
		"GET /ready":         true,
		"GET /metrics":       true,
		"GET /api/v1/search": true, // registered by internal/search

		"POST /api/v1/repositories/{name}/apks": true, // registered by internal/format/apk
	}
}

// routesIgnored lists API routes intentionally absent from the spec.
func routesIgnored() map[string]bool {
	return map[string]bool{
		"GET /api/v1/openapi.json": true,
		"GET /api/v1/openapi.yaml": true,
	}
}

// TestOpenAPISpecMatchesRoutes fails when a REST route registered by the
// handlers in this package is missing from openapi.json, or when the spec
// documents an /api/v1 operation that no handler serves.
func TestOpenAPISpecMatchesRoutes(t *testing.T) {
	r := chi.NewRouter()
	const repoPrefix = "/api/v1/repositories/{name}"

	NewAuthHandler(nil, nil, nil, nil).RegisterPublic(r)
	NewAuthHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewOIDCHandler(nil, nil, nil, nil, "").RegisterPublic(r)
	NewSAMLHandler(nil, nil, nil, nil, "", nil).RegisterPublic(r)
	sys := NewSystemInfoHandler("", "", "", nil, nil, "")
	sys.RegisterPublic(r)
	sys.RegisterAuthed(r)
	brand := NewBrandingHandler(nil, nil, nil)
	brand.RegisterPublic(r)
	brand.RegisterAuthed(r)
	sso := NewAdminSSOHandler(nil, nil, nil, "", nil)
	sso.RegisterPublic(r)
	sso.RegisterAuthed(r)
	NewOpenAPIHandler("", true).RegisterRoutes(r)
	NewFrontendTelemetryHandler(telemetry.Config{}, nil, nil).RegisterAuthed(r)
	NewAdminUsersHandler(nil, nil, nil).Register(r)
	NewAdminServiceAccountsHandler(nil, nil, nil).Register(r)
	NewAdminOIDCPoliciesHandler(nil, nil, nil).Register(r)
	NewOIDCExchangeHandler(nil, nil, nil).RegisterPublic(r)
	NewAdminGroupsHandler(nil, nil, nil).Register(r)
	NewAdminPermissionsHandler(nil, nil, nil).Register(r)
	NewAdminDeclarativeHandler(nil, nil, nil).Register(r)
	NewAdminDeclarativeRunHandler(nil, nil, nil).Register(r)
	NewAdminTokensHandler(nil, nil, nil).Register(r)
	NewSelfTokensHandler(nil, nil, nil).Register(r)
	NewAdminAuditHandler(nil, nil, nil).Register(r)
	NewAdminStorageHandler(nil, nil, nil).Register(r)
	NewAdminTieringHandler(nil, nil, nil, nil, nil, nil).Register(r)
	NewAdminReplicationHandler(nil, nil, nil).Register(r)
	NewAdminRecoveryHandler(nil, nil, nil).Register(r)
	NewAdminGPGHandler(nil, nil, nil, nil).Register(r)
	registerAIRoutes(r, repoPrefix)
	NewProjectsHandler(nil, nil, nil, nil).RegisterRoutes(r)
	NewRepositoriesHandler(nil, nil, nil).RegisterAuthed(r)
	NewProxyCacheHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewFederationHandler(nil, nil, nil, nil, false, nil).RegisterAuthed(r)
	NewCleanupHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewCurationHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewClientSetupHandler(nil, nil, nil, "").RegisterAuthed(r)
	NewDockerGCHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewTrashHandler(nil, nil, nil).RegisterAuthed(r)
	// A typed nil store: the BOM and Dependency-Track routes need one to register.
	NewBundlesHandler(nil, nil, nil).WithSupplyChain((*database.PostgresDB)(nil), nil, nil).RegisterAuthed(r)
	NewCopyMoveHandler(nil, nil, nil).RegisterAuthed(r)
	NewSBOMHandler(nil, nil, nil, nil, nil).RegisterAuthed(r)
	NewVEXHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewVEXFeedHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewVEXSuggestionHandler(nil, nil, nil).RegisterAuthed(r)
	attestation := NewAttestationHandler(nil, nil, nil)
	attestation.RegisterPublic(r)
	attestation.RegisterAuthed(r)
	NewOCIAttestationsHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewImagesHandler(nil, nil, nil, nil, nil, nil).RegisterAuthed(r)
	NewDependencyTrackHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewAttestationAttachHandler(nil, nil, nil, nil, nil).RegisterAuthed(r)
	NewWebhooksHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewBackupHandler(nil, nil, nil, nil).RegisterAuthed(r)
	NewLicenseHandler(nil, nil, nil, nil, nil).RegisterRoutes(r)
	NewPresignedUploadHandler(nil, nil, nil, nil, 0, 0, nil).Register(r)
	NewSecretsHandler(nil, nil, nil).RegisterRoutes(r, repoPrefix)
	NewVulnHandler(nil, nil, nil, nil).RegisterRoutes(r, repoPrefix)
	NewVulnHandler(nil, nil, nil, nil).RegisterOverviewRoutes(r)
	NewSecurityHandler(nil, nil, nil, nil, nil, nil).RegisterRoutes(r)
	NewQuotasHandler(nil, nil, nil).RegisterRoutes(r, repoPrefix)
	NewQuotasHandler(nil, nil, nil).RegisterAdminRoutes(r)
	NewRepositoryActivityHandler(nil, nil, nil).RegisterAuthed(r)
	NewPropertiesHandler(nil, nil, nil).RegisterRoutes(r, repoPrefix)
	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	NewDebUploadHandler(log, nil, nil, nil).Register(r)
	NewRPMUploadHandler(log, nil, nil, nil).Register(r)
	NewDeltaHandler(log, nil, nil).Register(r)
	NewApkKeyHandler(nil, nil, nil, nil).Register(r)
	NewNixKeyHandler(nil, nil, nil, nil).Register(r)

	routes := map[string]bool{}
	err = chi.Walk(r, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route = strings.TrimSuffix(route, "/")
		if route == "" {
			return nil
		}
		routes[method+" "+route] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	var spec struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(mustOpenAPISpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	documented := map[string]bool{}
	httpMethods := map[string]bool{"get": true, "put": true, "post": true, "patch": true, "delete": true}
	for p, ops := range spec.Paths {
		for m := range ops {
			if httpMethods[m] {
				documented[strings.ToUpper(m)+" "+strings.TrimSuffix(p, "/")] = true
			}
		}
	}

	ignored, specOnly := routesIgnored(), specOnlyAllowed()

	var missing, stale []string
	for k := range routes {
		if strings.Contains(k, " /api/v1/") && !documented[k] && !ignored[k] {
			missing = append(missing, k)
		}
	}
	for k := range documented {
		if !routes[k] && !specOnly[k] {
			stale = append(stale, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	if len(missing) > 0 {
		t.Errorf("routes missing from openapi.json:\n  %s", strings.Join(missing, "\n  "))
	}
	if len(stale) > 0 {
		t.Errorf("openapi.json operations without a route:\n  %s", strings.Join(stale, "\n  "))
	}
}

// handlersOutsideRouteList names the handler constructors cmd/server calls
// that TestOpenAPISpecMatchesRoutes does not call itself, each with where its
// routes are checked instead.
func handlersOutsideRouteList() map[string]string {
	return map[string]string{
		"NewAIHandler":      "registered by registerAIRoutes, which exists in both the ai and noai builds",
		"NewAdminAIHandler": "registered by registerAIRoutes, which exists in both the ai and noai builds",
		// The npm and maven upload handlers serve the native client protocols
		// under /repos, not documented /api/v1 routes.
		"NewMavenUploadHandler": "native client protocol routes, not part of the /api/v1 spec",
		"NewNPMUploadHandler":   "native client protocol routes, not part of the /api/v1 spec",
		// The registry token service is part of the OCI client protocol.
		"NewRegistryTokenHandler": "native client protocol route (/v2/token), not part of the /api/v1 spec",
	}
}

// calledConstructors returns the New*Handler constructors the Go files call. A
// non-empty pkg keeps only pkg.NewXHandler selector calls; an empty one keeps
// only unqualified NewXHandler calls.
func calledConstructors(t *testing.T, pkg string, files []string) map[string]bool {
	t.Helper()

	found := map[string]bool{}
	fset := token.NewFileSet()

	for _, name := range files {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}

		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}

			var fn string

			switch fun := call.Fun.(type) {
			case *ast.Ident:
				if pkg == "" {
					fn = fun.Name
				}
			case *ast.SelectorExpr:
				if x, ok := fun.X.(*ast.Ident); ok && pkg != "" && x.Name == pkg {
					fn = fun.Sel.Name
				}
			}

			if strings.HasPrefix(fn, "New") && strings.HasSuffix(fn, "Handler") {
				found[fn] = true
			}

			return true
		})
	}

	return found
}

// TestOpenAPIRouteListCoversServerWiring keeps TestOpenAPISpecMatchesRoutes
// honest. It registers handlers by hand, so a handler that cmd/server mounts
// but the list lacks would be invisible to the drift check. cmd/server is a
// main package and cannot be imported, so its sources are parsed instead: every
// api.NewXHandler it calls must be called in openapi_routes_test.go too (or be
// listed in handlersOutsideRouteList), and an exception for a handler that is
// no longer mounted is stale.
func TestOpenAPIRouteListCoversServerWiring(t *testing.T) {
	serverFiles, err := filepath.Glob("../../cmd/server/*.go")
	if err != nil || len(serverFiles) == 0 {
		t.Fatalf("cmd/server sources not found (%v)", err)
	}

	serverFiles = slices.DeleteFunc(serverFiles, func(name string) bool { return strings.HasSuffix(name, "_test.go") })

	mounted := calledConstructors(t, "api", serverFiles)
	listed := calledConstructors(t, "", []string{"openapi_routes_test.go"})
	exceptions := handlersOutsideRouteList()

	var problems []string

	for name := range mounted {
		if !listed[name] && exceptions[name] == "" {
			problems = append(problems, name+" is mounted by cmd/server but missing from TestOpenAPISpecMatchesRoutes")
		}
	}

	for name := range listed {
		if !mounted[name] && exceptions[name] == "" {
			problems = append(problems, name+" is registered by TestOpenAPISpecMatchesRoutes but cmd/server never mounts it")
		}
	}

	for name := range exceptions {
		if !mounted[name] {
			problems = append(problems, name+" is in handlersOutsideRouteList but cmd/server no longer mounts it")
		}

		if listed[name] {
			problems = append(problems, name+" is in handlersOutsideRouteList but TestOpenAPISpecMatchesRoutes registers it")
		}
	}

	sort.Strings(problems)

	if len(problems) > 0 {
		t.Errorf("route list and cmd/server wiring disagree:\n  %s", strings.Join(problems, "\n  "))
	}
}
