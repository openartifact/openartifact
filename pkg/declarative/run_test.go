// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package declarative

import (
	"context"
	"testing"
)

// Adopting more objects than one marker request may hold records them all.
func TestExecuteRecordsMarkersInServerSizedRequests(t *testing.T) {
	t.Parallel()

	var sizes []int

	api := newFakeAPI(map[string]func(any) (any, error){
		"PUT " + markersPath: func(body any) (any, error) {
			m, _ := body.(map[string]any)
			items, _ := m["items"].([]map[string]string)
			sizes = append(sizes, len(items))

			return nil, nil
		},
	})

	plan := &Plan{}
	for range 2001 {
		plan.Items = append(plan.Items, &Item{Action: ActionUnchanged, Adopt: true, Kind: KindRepository, Key: "k", Live: &Live{ID: "id"}})
	}

	out := Execute(context.Background(), Options{Client: api}, &Prepared{Plan: plan})
	if f := Failed(out); len(f) != 0 {
		t.Fatalf("failed: %v", f[0].Err)
	}

	if len(sizes) != 3 || sizes[0] != 1000 || sizes[1] != 1000 || sizes[2] != 1 {
		t.Errorf("request sizes = %v, want 1000, 1000, 1", sizes)
	}
}
