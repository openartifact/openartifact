// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"net/http"
	"reflect"
	"testing"
)

func TestLicensePolicyKind(t *testing.T) {
	t.Parallel()

	env, fake := newIdentEnv(t, map[string]identRoute{
		"GET /api/v1/admin/license/policies": identJSON(http.StatusOK, map[string]any{"policies": []map[string]any{
			{
				"id": "lp1", "name": "copyleft", "description": "d", "action": "block", "enabled": true,
				"allowed_licenses": nil, "denied_licenses": []string{"GPL-3.0-only", "AGPL-3.0-only"},
			},
		}}),
		"POST /api/v1/admin/license/policies":       identJSON(http.StatusCreated, map[string]any{"id": "lp2"}),
		"PUT /api/v1/admin/license/policies/lp1":    identJSON(http.StatusOK, map[string]any{}),
		"DELETE /api/v1/admin/license/policies/lp1": identJSON(http.StatusNoContent, nil),
	})
	kind := NewLicensePolicyKind()
	ctx := context.Background()

	lives, err := kind.List(ctx, env)
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	want := &Live{Kind: KindLicensePolicy, Key: "copyleft", ID: "lp1", Spec: map[string]any{
		"description": "d", "action": "block", "enabled": true,
		"allowed_licenses": []any{}, "denied_licenses": []any{"AGPL-3.0-only", "GPL-3.0-only"},
	}}
	if len(lives) != 1 || !reflect.DeepEqual(lives[0], want) {
		t.Fatalf("List = %+v, want %+v", lives, want)
	}

	obj := &Object{Kind: KindLicensePolicy, Name: "new", Spec: map[string]any{"action": "warn", "denied_licenses": []any{"MIT"}}}
	if id, err := kind.Create(ctx, env, obj); err != nil || id != "lp2" {
		t.Fatalf("Create = %q, %v", id, err)
	}

	changes := []Change{{Path: "action", Old: "block", New: "warn"}}
	if _, err := kind.Update(ctx, env, lives[0], obj, changes); err != nil {
		t.Fatalf("Update: %v", err)
	}

	if err := kind.Delete(ctx, env, lives[0]); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	identAssertCalls(t, fake.writes(), []identCall{
		{Method: http.MethodPost, URI: "/api/v1/admin/license/policies", Body: map[string]any{
			"name": "new", "action": "warn", "denied_licenses": []any{"MIT"},
		}},
		{Method: http.MethodPut, URI: "/api/v1/admin/license/policies/lp1", Body: map[string]any{"action": "warn"}},
		{Method: http.MethodDelete, URI: "/api/v1/admin/license/policies/lp1"},
	})
}
