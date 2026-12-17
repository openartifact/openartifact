// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/openartifact/openartifact/internal/api/responses"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
)

// memberListDB adds the repository list to the repoOps fixture and counts the
// member lookups.
type memberListDB struct {
	*repoOpsDB

	nameLookups int
}

func (d *memberListDB) ListRepositories(_ context.Context, page, _ int, _ string) ([]*models.Repository, error) {
	if page > 1 {
		return nil, nil
	}

	out := make([]*models.Repository, 0, len(d.repos))
	for _, r := range d.repos {
		out = append(out, r)
	}

	return out, nil
}

func (*memberListDB) RepoCatalogStats(context.Context, []string) (map[string]models.RepoStats, error) {
	return map[string]models.RepoStats{}, nil
}

func (d *memberListDB) ListGroupMemberNames(ctx context.Context, ids []string) (map[string][]string, error) {
	d.nameLookups++

	return d.repoOpsDB.ListGroupMemberNames(ctx, ids)
}

func (d *memberListDB) router(t *testing.T) http.Handler {
	t.Helper()

	log := newFixTestLogger(t)
	router := chi.NewRouter()
	NewRepositoriesHandler(d, log, auth.NewEvaluator(d, log, false)).RegisterAuthed(router)

	return router
}

func TestRepositoryGetReturnsGroupMembersInPriorityOrder(t *testing.T) {
	db := newRepoOpsDB()
	db.members["id-grp"] = []string{"id-proxy", "id-hosted", "id-gone", "id-sys"}

	code, body := projectJSON(t, db.router(t), uAdmin1, http.MethodGet, "/api/v1/repository/grp", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}

	got, _ := body["member_repos"].([]any)
	if want := []any{"proxy", "hosted", "sys-maven"}; !reflect.DeepEqual(got, want) {
		t.Errorf("member_repos = %v, want %v", got, want)
	}

	_, body = projectJSON(t, db.router(t), uAdmin1, http.MethodGet, "/api/v1/repository/hosted", "")
	if _, ok := body["member_repos"]; ok {
		t.Errorf("hosted answers member_repos %v, want none (not a group)", body["member_repos"])
	}

	// An empty group is a known, empty list for a caller who may manage it.
	_, body = projectJSON(t, db.router(t), uAdmin1, http.MethodGet, "/api/v1/repository/grp2", "")
	if got, ok := body["member_repos"].([]any); !ok || len(got) != 0 {
		t.Errorf("empty group member_repos = %v, want []", body["member_repos"])
	}
}

// member_repos is shown only to the callers the members route admits: a global
// admin and the delegated admin of the group's project. Others read the group
// but get the field omitted (unknown), on the single read, the write and the list.
func TestRepositoryMemberReposOnlyForMembershipManagers(t *testing.T) {
	tests := []struct {
		name      string
		principal *auth.Principal
		want      bool
	}{
		{"global admin", testPrincipal(uAdmin1), true},
		{"project maintainer (delegated admin)", testPrincipal(uMaint1), true},
		{"project developer", testPrincipal(uDev1), false},
		{"project viewer", testPrincipal(uView1), false},
		{"anonymous", &auth.Principal{IsAnonymous: true}, false},
		{"no principal", nil, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := &memberListDB{repoOpsDB: newRepoOpsDB()}
			db.members["id-grp"] = []string{"id-hosted"}
			db.repos["grp"].Public = true

			code, body := projectJSONAs(t, db.router(t), tt.principal, http.MethodGet, "/api/v1/repository/grp", "")
			if code != http.StatusOK {
				t.Fatalf("get: status = %d, body = %v", code, body)
			}

			if _, ok := body["member_repos"]; ok != tt.want {
				t.Errorf("get: member_repos present = %v, want %v", ok, tt.want)
			}

			code, body = projectJSONAs(t, db.router(t), tt.principal, http.MethodGet, "/api/v1/repositories", "")
			if code != http.StatusOK {
				t.Fatalf("list: status = %d, body = %v", code, body)
			}

			items, _ := body["repositories"].([]any)
			for _, it := range items {
				repo, _ := it.(map[string]any)
				if repo["name"] != "grp" {
					continue
				}

				if _, ok := repo["member_repos"]; ok != tt.want {
					t.Errorf("list: member_repos present = %v, want %v", ok, tt.want)
				}
			}

			if !tt.want && db.nameLookups != 0 {
				t.Errorf("%d member lookups for a caller who may not see them", db.nameLookups)
			}
		})
	}
}

// A failing member lookup degrades to an absent member_repos (unknown) on the
// single read, the write that already took effect and the list page.
func TestRepositoryMemberLookupFailureOmitsMembers(t *testing.T) {
	db := &memberListDB{repoOpsDB: newRepoOpsDB()}
	db.members["id-grp"] = []string{"id-hosted"}
	db.listMembersErr = errors.New("connection reset")

	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/v1/repository/grp", ""},
		{http.MethodPatch, "/api/v1/repository/grp", `{"description":"x"}`},
	} {
		code, body := projectJSON(t, db.router(t), uAdmin1, tc.method, tc.target, tc.body)
		if code != http.StatusOK {
			t.Fatalf("%s: status = %d, body = %v", tc.method, code, body)
		}

		if _, ok := body["member_repos"]; ok {
			t.Errorf("%s: member_repos = %v, want it absent", tc.method, body["member_repos"])
		}
	}

	code, body := projectJSON(t, db.router(t), uAdmin1, http.MethodGet, "/api/v1/repositories", "")
	if code != http.StatusOK {
		t.Fatalf("list: status = %d, body = %v", code, body)
	}

	items, _ := body["repositories"].([]any)
	if len(items) == 0 {
		t.Fatal("list answered no repositories")
	}

	for _, it := range items {
		repo, _ := it.(map[string]any)
		if _, ok := repo["member_repos"]; ok {
			t.Errorf("list: %v has member_repos %v, want it absent", repo["name"], repo["member_repos"])
		}
	}
}

func TestRepositoryUpdateAnswersGroupMembers(t *testing.T) {
	db := newRepoOpsDB()
	db.members["id-grp"] = []string{"id-hosted", "id-proxy"}

	code, body := projectJSON(t, db.router(t), uAdmin1, http.MethodPatch, "/api/v1/repository/grp", `{"description":"x"}`)
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}

	if got, _ := body["member_repos"].([]any); !reflect.DeepEqual(got, []any{"hosted", "proxy"}) {
		t.Errorf("member_repos = %v, want [hosted proxy]", body["member_repos"])
	}
}

func TestRepositoryListReturnsGroupMembersWithOneLookup(t *testing.T) {
	db := &memberListDB{repoOpsDB: newRepoOpsDB()}
	db.members["id-grp"] = []string{"id-sys", "id-hosted"}
	db.members["id-grp2"] = []string{"id-proxy"}

	code, body := projectJSON(t, db.router(t), uAdmin1, http.MethodGet, "/api/v1/repositories", "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, body = %v", code, body)
	}

	if db.nameLookups != 1 {
		t.Errorf("%d member lookups for two groups, want 1", db.nameLookups)
	}

	members := map[string]any{}
	items, _ := body["repositories"].([]any)

	for _, it := range items {
		repo, _ := it.(map[string]any)
		members[repo["name"].(string)] = repo["member_repos"]
	}

	if want := []any{"sys-maven", "hosted"}; !reflect.DeepEqual(members["grp"], want) {
		t.Errorf("grp member_repos = %v, want %v", members["grp"], want)
	}

	if want := []any{"proxy"}; !reflect.DeepEqual(members["grp2"], want) {
		t.Errorf("grp2 member_repos = %v, want %v", members["grp2"], want)
	}

	if members["hosted"] != nil {
		t.Errorf("hosted member_repos = %v, want none", members["hosted"])
	}
}

// TestRepositoryResponseCoversSpecProperties fails when the Repository schema
// of openapi.json and RepositoryResponse drift apart: the generated web types
// follow the spec, so a property the server omits reads as an empty value in
// the UI (a group's members, which a settings save then drops).
func TestRepositoryResponseCoversSpecProperties(t *testing.T) {
	t.Parallel()

	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]json.RawMessage `json:"properties"`
			} `json:"schemas"`
		} `json:"components"`
	}

	if err := json.Unmarshal(mustOpenAPISpec(t), &spec); err != nil {
		t.Fatal(err)
	}

	documented := spec.Components.Schemas["Repository"].Properties
	if len(documented) == 0 {
		t.Fatal("openapi.json has no Repository schema properties")
	}

	served := map[string]bool{}

	rt := reflect.TypeFor[responses.RepositoryResponse]()
	for f := range rt.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			served[name] = true
		}
	}

	// blocked is a request field of PATCH /repository/{name} that the schema also
	// lists; the server does not return it.
	specOnly := []string{"blocked"}

	for name := range documented {
		if !served[name] && !slices.Contains(specOnly, name) {
			t.Errorf("Repository.%s is in openapi.json but RepositoryResponse has no such field", name)
		}
	}

	for name := range served {
		if _, ok := documented[name]; !ok {
			t.Errorf("RepositoryResponse field %s is not in the openapi.json Repository schema", name)
		}
	}
}
