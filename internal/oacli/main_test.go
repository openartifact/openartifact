// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package oacli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

// A server that ignores "page" answers every request with the whole list. The
// CLI must print each row once and stop asking.
func TestListStopsAgainstServerThatIgnoresPage(t *testing.T) {
	scans := make([]map[string]any, 150)
	for i := range scans {
		scans[i] = map[string]any{"id": strconv.Itoa(i)}
	}

	for _, tc := range []struct {
		name     string
		reply    map[string]any
		requests int32
	}{
		{"no total", map[string]any{"scans": scans}, 1},
		{"total it never reaches", map[string]any{"scans": scans, "total": 1000}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				// Fail instead of letting a looping client run until the test times out.
				if requests.Add(1) > 5 {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}

				_ = json.NewEncoder(w).Encode(tc.reply)
			}))
			defer srv.Close()

			res := runOA(t, srv, "", "vuln", "list", "r", "--format", "json")
			if res.code != 0 {
				t.Fatalf("exit %d: %s", res.code, res.stderr)
			}

			var got []map[string]any
			if err := json.Unmarshal([]byte(res.stdout), &got); err != nil {
				t.Fatal(err)
			}

			ids := map[any]bool{}
			for _, row := range got {
				ids[row["id"]] = true
			}

			if len(got) != 150 || len(ids) != 150 {
				t.Errorf("got %d rows, %d distinct, want 150 of each", len(got), len(ids))
			}

			if n := requests.Load(); n != tc.requests {
				t.Errorf("sent %d requests, want %d", n, tc.requests)
			}
		})
	}
}

func TestCellKeepsControlCharactersOffTheTerminal(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		value any
	}{
		{"string", "a\x1b]52;c;eA==\x07b\n"},
		{"list", []any{"a\x1bb"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := cell(tc.value); got != printable(got) {
				t.Errorf("cell(%q) = %q", tc.value, got)
			}
		})
	}
}
