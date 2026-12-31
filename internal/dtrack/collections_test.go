// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package dtrack

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
)

func TestEnsureVersionCollection(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111111"
	const collection = `{"uuid":"` + id + `","name":"repo/lib","version":null,"collectionLogic":"AGGREGATE_LATEST_VERSION_CHILDREN"}`
	const ordinary = `{"uuid":"` + id + `","name":"repo/lib"}`

	for _, tc := range []struct {
		name               string
		first              int
		firstBody          string
		create             int
		createBody         string
		wantGets, wantPuts int
		wantErr            error
	}{
		{"existing", 200, collection, 0, "", 1, 0, nil},
		{"create", 404, "", 201, collection, 1, 1, nil},
		{"race", 404, "", 409, "", 2, 1, nil},
		{"ordinary collision", 200, ordinary, 0, "", 1, 0, ErrCollectionConflict},
		{"bad identity", 200, `{"uuid":"` + id + `","name":"another"}`, 0, "", 1, 0, ErrProjectIdentity},
		{"bad create", 404, "", 201, ordinary, 1, 1, ErrCollectionConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			allowLoopback(t)

			var gets, puts atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get(apiKeyHeader) != testKey {
					t.Error("wrong API key")
					w.WriteHeader(http.StatusUnauthorized)

					return
				}

				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/project/lookup":
					if r.URL.Query().Get("name") != "repo/lib" || r.URL.Query().Has("version") {
						t.Errorf("lookup query %v", r.URL.Query())
					}

					if gets.Add(1) == 1 {
						w.WriteHeader(tc.first)
						_, _ = w.Write([]byte(tc.firstBody))

						return
					}

					_, _ = w.Write([]byte(collection))
				case r.Method == http.MethodPut && r.URL.Path == "/api/v1/project":
					puts.Add(1)

					var body map[string]string

					want := map[string]string{"name": "repo/lib", "collectionLogic": collectionLatestChildren}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, want) {
						t.Errorf("create body = %v, %v", body, err)
					}

					if r.Header.Get("Content-Type") != "application/json" || tc.create == 0 {
						t.Error("unexpected create request")
						w.WriteHeader(http.StatusInternalServerError)

						return
					}

					w.WriteHeader(tc.create)
					_, _ = w.Write([]byte(tc.createBody))
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer srv.Close()

			cl, err := NewClient(srv.URL, testKey)
			mustNoErr(t, err)

			got, err := cl.EnsureVersionCollection(t.Context(), "repo/lib")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("got error %v, want %v", err, tc.wantErr)
			}

			if tc.wantErr == nil && got.UUID != id {
				t.Errorf("collection UUID = %q", got.UUID)
			}

			if int(gets.Load()) != tc.wantGets || int(puts.Load()) != tc.wantPuts {
				t.Errorf("GET/PUT=%d/%d, want %d/%d", gets.Load(), puts.Load(), tc.wantGets, tc.wantPuts)
			}
		})
	}
}

func TestUploadBOMParentUUID(t *testing.T) {
	dt := newFakeDT(t)
	cl := dt.client(t, testKey)
	const id = "11111111-1111-4111-8111-111111111111"
	bom := []byte(`{"bomFormat":"CycloneDX"}`)

	_, err := cl.UploadProjectBOM(t.Context(), Project{Name: "lib", Version: "1.0", ParentUUID: id}, bom)
	mustNoErr(t, err)

	dt.mu.Lock()
	checkEqual(t, id, dt.bomForm["parentUUID"])
	checkEqual(t, "", dt.bomForm["parentName"])
	checkEqual(t, "", dt.bomForm["parentVersion"])
	dt.mu.Unlock()

	_, err = cl.UploadBOM(t.Context(), "lib", "1.0", bom)
	mustNoErr(t, err)

	dt.mu.Lock()
	_, found := dt.bomForm["parentUUID"]
	dt.mu.Unlock()

	if found {
		t.Fatal("legacy upload includes parentUUID")
	}

	for _, p := range []Project{
		{Name: "lib", ParentUUID: "invalid"},
		{Name: "lib", ParentUUID: id, ParentName: "other"},
	} {
		_, err := cl.UploadProjectBOM(t.Context(), p, bom)
		if !errors.Is(err, ErrProjectIdentity) {
			t.Fatalf("expected identity error, got %v", err)
		}
	}
}
