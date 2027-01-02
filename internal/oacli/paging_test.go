// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

// The package listing counts at most 10000 matches exactly: past that, total is
// the cap (or the end of a deeper page) and only has_more says that it goes on.
// A server older than the cap sends the exact total and no has_more.
func TestPackageListingsReadPastTheCountCap(t *testing.T) {
	t.Parallel()

	const rows, countCap = 10_250, 10_000

	for _, capped := range []bool{true, false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			packages := []map[string]any{}

			for i := (page - 1) * limit; i < min(page*limit, rows); i++ {
				packages = append(packages, map[string]any{"id": strconv.Itoa(i), "sha256": "x"})
			}

			body := map[string]any{"total": rows, "packages": packages}
			if capped {
				body["total"] = min(rows, max(countCap, page*limit))
				body["has_more"] = page*limit < rows
			}

			_ = json.NewEncoder(w).Encode(body)
		}))
		t.Cleanup(srv.Close)

		client := &Client{baseURL: srv.URL, httpClient: srv.Client()}

		base, err := url.Parse(srv.URL)
		if err != nil {
			t.Fatal(err)
		}

		readers := map[string]func(ctx context.Context) (int, error){
			"import target": func(ctx context.Context) (int, error) {
				n := 0

				err := (&importTarget{c: client}).eachListed(ctx, "r", "raw", "", func(listedPackage) bool { n++; return true })

				return n, err
			},
			"import source": func(ctx context.Context) (int, error) {
				s := &openartifactSource{http: newSourceHTTP(base, "", "", srv.Client())}
				out, err := s.listPackages(ctx, sourceRepo{Name: "r", Format: "raw"})

				return len(out), err
			},
			"ci": func(ctx context.Context) (int, error) {
				n := 0

				err := newCIAPI(client).packages(ctx, "r", "", func(ciPackage) bool { n++; return true })

				return n, err
			},
			"oa repo packages": func(context.Context) (int, error) {
				return len(fetchAllPages(client, "/api/v1/repositories/r/packages", "packages", "limit", listPageSize)), nil
			},
		}

		for name, read := range readers {
			t.Run(name+", capped="+strconv.FormatBool(capped), func(t *testing.T) {
				t.Parallel()

				got, err := read(t.Context())
				if err != nil || got != rows {
					t.Errorf("read %d packages, %v; want all %d", got, err, rows)
				}
			})
		}
	}
}
