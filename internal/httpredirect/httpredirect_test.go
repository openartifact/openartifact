// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package httpredirect

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// redirector answers /start with status and a Location of target, and records
// what reaches any other path.
func redirector(t *testing.T, status int, target string, got *[]string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, target+"/done", status)

			return
		}

		body, _ := io.ReadAll(r.Body)
		*got = append(*got, r.Method+" "+string(body)+" "+r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)

	return srv
}

func TestDoMutatingRequests(t *testing.T) {
	t.Parallel()

	requests := []struct {
		name, method string
		body         func() io.Reader
		replayed     string // body a 307/308 delivers; "-" when it cannot be replayed
	}{
		{"delete", http.MethodDelete, func() io.Reader { return nil }, ""},
		{"post", http.MethodPost, func() io.Reader { return strings.NewReader("data") }, "data"},
		// A reader net/http cannot rewind, as for a file upload.
		{"put upload", http.MethodPut, func() io.Reader { return io.MultiReader(strings.NewReader("data")) }, "-"},
	}

	for _, status := range []int{301, 302, 303, 307, 308} {
		for _, rq := range requests {
			for _, cross := range []bool{false, true} {
				name := strconv.Itoa(status) + " " + rq.name + " cross=" + strconv.FormatBool(cross)

				t.Run(name, func(t *testing.T) {
					t.Parallel()

					var got []string

					target := ""
					if cross {
						target = redirector(t, status, "", &got).URL
					}

					srv := redirector(t, status, target, &got)

					req, err := http.NewRequestWithContext(t.Context(), rq.method, srv.URL+"/start", rq.body())
					if err != nil {
						t.Fatal(err)
					}

					req.Header.Set("Authorization", "Bearer t")

					resp, err := Do(srv.Client(), req)
					if err == nil {
						_ = resp.Body.Close()
					}

					if status >= 307 && !cross && rq.replayed != "-" {
						want := rq.method + " " + rq.replayed + " Bearer t"
						if err != nil || len(got) != 1 || got[0] != want {
							t.Fatalf("err = %v, got = %q, want %q", err, got, want)
						}

						return
					}

					want := target
					if !cross {
						want = srv.URL
					}

					if err == nil || !strings.Contains(err.Error(), "("+want+")") {
						t.Fatalf("err = %v, want refusal naming %s", err, want)
					}

					if len(got) != 0 {
						t.Fatalf("redirect was followed: %q", got)
					}
				})
			}
		}
	}
}

func TestDoCrossHostGet(t *testing.T) {
	t.Parallel()

	for _, status := range []int{301, 302, 303, 307, 308} {
		var got []string

		store := redirector(t, status, "", &got)
		srv := redirector(t, status, store.URL, &got)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/start", nil)
		if err != nil {
			t.Fatal(err)
		}

		req.Header.Set("Authorization", "Bearer t")

		resp, err := Do(srv.Client(), req)
		if err != nil {
			t.Fatalf("%d: %v", status, err)
		}

		_ = resp.Body.Close()

		if len(got) != 1 || got[0] != "GET  " {
			t.Fatalf("%d: got = %q, want one GET without credentials", status, got)
		}
	}
}

func TestCheckDowngrade(t *testing.T) {
	t.Parallel()

	mk := func(method, u string) *http.Request {
		r, _ := http.NewRequestWithContext(t.Context(), method, u, nil)
		r.Response = &http.Response{StatusCode: http.StatusTemporaryRedirect}

		return r
	}

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		err := check(mk(method, "http://a.example/y"), []*http.Request{mk(method, "https://a.example/x")})
		if err == nil || method == http.MethodGet && !errors.Is(err, errDowngrade) {
			t.Fatalf("%s downgrade err = %v", method, err)
		}
	}
}
