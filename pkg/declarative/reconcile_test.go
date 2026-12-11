// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// fakeAPI answers "METHOD path" (query included) from a table and records the
// requests that were made.
type fakeAPI struct {
	routes map[string]func(body any) (any, error)
	calls  []string
	bodies map[string]any
}

func newFakeAPI(routes map[string]func(body any) (any, error)) *fakeAPI {
	return &fakeAPI{routes: routes, bodies: map[string]any{}}
}

func fixed(v any) func(any) (any, error) { return func(any) (any, error) { return v, nil } }

func (f *fakeAPI) Do(_ context.Context, method, path string, body, out any) error {
	key := method + " " + path
	f.calls = append(f.calls, key)

	if body != nil {
		f.bodies[key] = body
	}

	route, ok := f.routes[key]
	if !ok {
		return &APIError{Method: method, Path: path, Status: http.StatusNotFound, Message: "no route"}
	}

	resp, err := route(body)
	if err != nil {
		return err
	}

	if out == nil || resp == nil {
		return nil
	}

	raw, _ := json.Marshal(resp)

	return json.Unmarshal(raw, out)
}

const saListPath = "GET /api/v1/service-accounts?page=1&per_page=200"

func saList(accounts ...map[string]any) map[string]func(any) (any, error) {
	return map[string]func(any) (any, error){
		saListPath: fixed(map[string]any{"data": accounts, "total": len(accounts)}),
	}
}

func parseOne(t *testing.T, kind, name, spec string) *Object {
	t.Helper()

	o, err := ParseObject(DefaultRegistry(), []byte(manifestOf(kind, name, spec)))
	if err != nil {
		t.Fatalf("ParseObject: %v", err)
	}

	return o
}

func TestParseObjectRejectsInvalidDocuments(t *testing.T) {
	t.Parallel()

	reg := DefaultRegistry()

	tests := []struct {
		name string
		doc  string
		want string
	}{
		{"unknown field", manifestOf("ServiceAccount", "ci-bot", "  nope: 1\n"), "nope"},
		{"two documents", manifestOf("ServiceAccount", "ci-bot", "  disabled: true\n") + "---\n" +
			manifestOf("ServiceAccount", "other-bot", "  disabled: true\n"), "exactly one"},
		{"no document", "", "exactly one"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := ParseObject(reg, []byte(tc.doc))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseObject error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func ciBot(t *testing.T) *Object {
	t.Helper()

	return parseOne(t, "ServiceAccount", "ci-bot", "  description: CI pipelines\n")
}

func TestReconcilerObserveAndCreateAbsentObject(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	obj := ciBot(t)
	api := newFakeAPI(saList())
	rec := NewReconciler(DefaultRegistry(), api)

	obs, err := rec.Observe(ctx, obj)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}

	// Every desired field is a pending addition.
	if obs.Exists || obs.UpToDate || obs.Live != nil || len(obs.Changes) != 1 || obs.Changes[0].Path != "description" {
		t.Fatalf("Observe of an absent object = %+v", obs)
	}

	api.routes["POST /api/v1/service-accounts"] = fixed(map[string]any{"id": "sa-1"})

	id, err := rec.Create(ctx, obj)
	if err != nil || id != "sa-1" {
		t.Fatalf("Create = %q, %v; want sa-1", id, err)
	}

	want := map[string]any{"name": "ci-bot", "description": "CI pipelines"}
	if got := api.bodies["POST /api/v1/service-accounts"]; !reflect.DeepEqual(got, want) {
		t.Errorf("create body = %v, want %v", got, want)
	}
}

func TestReconcilerUpdatesOnlyTheDriftedFields(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	obj := ciBot(t)
	api := newFakeAPI(saList(map[string]any{"id": "sa-1", "name": "ci-bot", "description": "old", "disabled": false}))
	api.routes["PATCH /api/v1/service-accounts/sa-1"] = fixed(nil)
	rec := NewReconciler(DefaultRegistry(), api)

	obs, err := rec.Observe(ctx, obj)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}

	if !obs.Exists || obs.UpToDate || obs.Live.ID != "sa-1" {
		t.Fatalf("Observe of a drifted object = %+v", obs)
	}

	id, err := rec.Update(ctx, obs, obj)
	if err != nil || id != "sa-1" {
		t.Fatalf("Update = %q, %v", id, err)
	}

	want := map[string]any{"description": "CI pipelines"}
	if got := api.bodies["PATCH /api/v1/service-accounts/sa-1"]; !reflect.DeepEqual(got, want) {
		t.Errorf("patch body = %v, want %v", got, want)
	}
}

func TestReconcilerUpToDateSendsNothingAndDeletes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	obj := ciBot(t)
	api := newFakeAPI(saList(map[string]any{"id": "sa-1", "name": "ci-bot", "description": "CI pipelines"}))
	rec := NewReconciler(DefaultRegistry(), api)

	obs, err := rec.Observe(ctx, obj)
	if err != nil || !obs.UpToDate || len(obs.Changes) != 0 {
		t.Fatalf("Observe of an up-to-date object = %+v, %v", obs, err)
	}

	if _, err := rec.Update(ctx, obs, obj); err != nil || len(api.calls) != 1 {
		t.Errorf("Update of an up-to-date object: err %v, calls %v; want no write", err, api.calls)
	}

	api.routes["DELETE /api/v1/service-accounts/sa-1"] = fixed(nil)

	if err := rec.Delete(ctx, obs); err != nil || !slices.Contains(api.calls, "DELETE /api/v1/service-accounts/sa-1") {
		t.Errorf("Delete: err %v, calls %v", err, api.calls)
	}

	// Deleting what was never observed is a no-op.
	if err := rec.Delete(ctx, &Observation{}); err != nil {
		t.Errorf("Delete of an absent object: %v", err)
	}
}

func TestReconcilerReportsAPIFailures(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	obj := parseOne(t, "ServiceAccount", "ci-bot", "  description: x\n")

	boom := func(any) (any, error) {
		return nil, &APIError{Method: "POST", Path: "/api/v1/service-accounts", Status: http.StatusInternalServerError, Message: "boom"}
	}

	api := newFakeAPI(saList())
	api.routes["POST /api/v1/service-accounts"] = boom
	rec := NewReconciler(DefaultRegistry(), api)

	if _, err := rec.Create(ctx, obj); !IsStatus(err, http.StatusInternalServerError) {
		t.Errorf("Create error = %v, want the 500 passed through", err)
	}

	rec = NewReconciler(DefaultRegistry(), newFakeAPI(map[string]func(any) (any, error){saListPath: boom}))
	if _, err := rec.Observe(ctx, obj); err == nil || !strings.Contains(err.Error(), "read ServiceAccount state") {
		t.Errorf("Observe error = %v, want the failed read named", err)
	}

	if _, err := rec.Update(ctx, &Observation{}, obj); !errors.Is(err, errNotObserved) {
		t.Errorf("Update without a live object: %v, want errNotObserved", err)
	}
}

func TestReconcilerRejectsAmbiguousNames(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(saList(
		map[string]any{"id": "a", "name": "ci-bot"}, map[string]any{"id": "b", "name": "ci-bot"},
	))

	_, err := NewReconciler(
		DefaultRegistry(),
		api,
	).Observe(context.Background(), parseOne(t, "ServiceAccount", "ci-bot", "  disabled: false\n"))
	if !errors.Is(err, ErrAmbiguous) {
		t.Errorf("Observe error = %v, want ErrAmbiguous", err)
	}
}

func TestReconcilerValidatesCrossFieldRules(t *testing.T) {
	t.Parallel()

	obj := parseOne(t, "ServiceAccount", "ci-bot", "  description: x\n")
	obj.Name = "x"

	_, err := NewReconciler(DefaultRegistry(), newFakeAPI(saList())).Observe(context.Background(), obj)

	if _, ok := errors.AsType[ValidationErrors](err); !ok {
		t.Fatalf("Observe error = %v, want ValidationErrors", err)
	}
}

func TestReconcilerReadsOnlyTheObservedRepository(t *testing.T) {
	t.Parallel()

	repos := map[string]any{"total": 2, "repositories": []map[string]any{
		{"name": "other", "format": "raw", "repo_type": "hosted"},
		{"name": "libs", "format": "maven", "repo_type": "hosted", "description": "old"},
	}}

	api := newFakeAPI(map[string]func(any) (any, error){
		"GET /api/v1/repositories?limit=100&page=1":      fixed(repos),
		"GET /api/v1/repositories/libs/quota":            fixed(map[string]any{}),
		"GET /api/v1/repositories/libs/cleanup-policies": fixed(map[string]any{"policies": []any{}}),
	})

	obj := parseOne(t, "Repository", "libs", "  format: maven\n  description: new\n")

	obs, err := NewReconciler(DefaultRegistry(), api).Observe(context.Background(), obj)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}

	if !obs.Exists || len(obs.Changes) != 1 || obs.Changes[0].Path != "description" {
		t.Errorf("Observe = %+v, want one description change", obs)
	}

	for _, c := range api.calls {
		if strings.Contains(c, "/other/") {
			t.Errorf("fetched sub-resources of an unrelated repository: %s", c)
		}
	}
}

func TestReconcilerRefusesImmutableChange(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(map[string]func(any) (any, error){
		"GET /api/v1/repositories?limit=100&page=1": fixed(map[string]any{"total": 1, "repositories": []map[string]any{
			{"name": "libs", "format": "maven", "repo_type": "hosted"},
		}}),
		"GET /api/v1/repositories/libs/quota":            fixed(map[string]any{}),
		"GET /api/v1/repositories/libs/cleanup-policies": fixed(map[string]any{"policies": []any{}}),
	})

	obs, err := NewReconciler(DefaultRegistry(), api).Observe(context.Background(), parseOne(t, "Repository", "libs", "  format: npm\n"))
	if !errors.Is(err, ErrImmutable) || !strings.Contains(err.Error(), "format") {
		t.Fatalf("Observe error = %v, want ErrImmutable naming format", err)
	}

	if obs == nil || !obs.Exists {
		t.Errorf("Observe must still return the observation with ErrImmutable, got %+v", obs)
	}
}

func TestReconcilerResolvesSecretsFromTheResolver(t *testing.T) {
	t.Parallel()

	obj := parseOne(t, "Repository", "up", "  format: maven\n  repo_type: proxy\n  upstream_url: https://repo.example.com\n"+
		"  upstream_password:\n    secretRef:\n      env: UP_PASSWORD\n")

	api := newFakeAPI(map[string]func(any) (any, error){
		"POST /api/v1/repositories":                 fixed(map[string]any{"id": "r-1"}),
		"PUT /api/v1/repositories/up/quota":         fixed(nil),
		"GET /api/v1/repositories?limit=100&page=1": fixed(map[string]any{"total": 0, "repositories": []any{}}),
	})

	rec := NewReconciler(DefaultRegistry(), api)
	rec.Resolver = SecretResolver{LookupEnv: func(k string) (string, bool) { return "s3cret", k == "UP_PASSWORD" }}

	if id, err := rec.Create(context.Background(), obj); err != nil || id != "r-1" {
		t.Fatalf("Create = %q, %v", id, err)
	}

	body, _ := api.bodies["POST /api/v1/repositories"].(map[string]any)
	if body["upstream_password"] != "s3cret" {
		t.Errorf("create body upstream_password = %v, want the resolved value", body["upstream_password"])
	}

	rec.Resolver = SecretResolver{LookupEnv: func(string) (string, bool) { return "", false }}

	if _, err := rec.Create(context.Background(), obj); !errors.Is(err, ErrSecretUnresolved) {
		t.Errorf("Create without the secret: %v, want ErrSecretUnresolved", err)
	}
}

func TestReconcilerUnknownKind(t *testing.T) {
	t.Parallel()

	_, err := NewReconciler(NewRegistry(), newFakeAPI(nil)).Observe(context.Background(), &Object{Kind: "Nope", Name: "x"})
	if !errors.Is(err, ErrKindNotRegistered) {
		t.Errorf("Observe error = %v, want ErrKindNotRegistered", err)
	}
}

func TestPermissionTargetAndGroupGet(t *testing.T) {
	t.Parallel()

	api := newFakeAPI(map[string]func(any) (any, error){
		"GET /api/v1/permission-targets": fixed(map[string]any{"data": []map[string]any{
			{"id": "t-1", "name": "ci", "repository_filter": "*", "path_pattern": "*", "actions": []string{"read"}},
			{"id": "t-2", "name": "other", "repository_filter": "*", "path_pattern": "*", "actions": []string{"read"}},
		}}),
		"GET /api/v1/permission-targets/t-1/assignments": fixed(map[string]any{"data": []map[string]any{
			{"principal_type": "user", "principal_name": "bob"}, {"principal_type": "group", "principal_name": "devs"},
		}}),
		"GET /api/v1/groups": fixed(
			map[string]any{"data": []map[string]any{{"id": "g-1", "name": "devs"}, {"id": "g-2", "name": "ops"}}},
		),
		"GET /api/v1/groups/g-1/members": fixed(map[string]any{"data": []map[string]any{{"username": "bob"}}}),
	})

	env := NewEnv(api)

	live, found, err := NewPermissionTargetKind().(Getter).Get(context.Background(), env, "ci")
	if err != nil || !found {
		t.Fatalf("Get permission target: found %v, err %v", found, err)
	}

	want := map[string]any{"users": []any{"bob"}, "groups": []any{"devs"}}
	if !reflect.DeepEqual(live.Spec["assignments"], want) {
		t.Errorf("assignments = %v, want %v", live.Spec["assignments"], want)
	}

	if _, found, err := NewPermissionTargetKind().(Getter).Get(context.Background(), env, "missing"); err != nil || found {
		t.Errorf("Get of an absent permission target: found %v, err %v", found, err)
	}

	glive, found, err := NewGroupKind().(Getter).Get(context.Background(), env, "devs")
	if err != nil || !found || !reflect.DeepEqual(glive.Spec["members"], []any{"bob"}) {
		t.Errorf("Get group = %+v, found %v, err %v", glive, found, err)
	}

	for _, c := range api.calls {
		if strings.Contains(c, "t-2") || strings.Contains(c, "g-2") {
			t.Errorf("read sub-resources of an unrelated object: %s", c)
		}
	}
}
