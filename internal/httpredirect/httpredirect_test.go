// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package httpredirect

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
			http.Redirect(w, r, target+"/done?sig=secret", status)

			return
		}

		body, _ := io.ReadAll(r.Body)
		*got = append(*got, r.Method+" "+string(body)+" "+r.Header.Get("Authorization"))
	}))
	t.Cleanup(srv.Close)

	return srv
}

// advice is what a refusal says after the address it names.
func advice(status int, cross bool) string {
	switch {
	case cross:
		return "; the request has to be sent to that address directly"
	case status >= 307:
		return "/done, and the request body cannot be sent a second time"
	default:
		return "/done; check the path of the configured URL"
	}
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

					want += advice(status, cross)

					if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "sig=") {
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

// A reason that stops a redirected GET is reported without the Location, whose
// query may be signed.
func TestDoGetErrorsHideTheLocation(t *testing.T) {
	t.Parallel()

	plain := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(plain.Close)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target := plain.URL + "/x?sig=secret"
		if r.URL.Path == "/loop" {
			target = "/loop?sig=secret"
		}

		http.Redirect(w, r, target, http.StatusFound)
	}))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		name, path string
		want       error
	}{
		{"downgrade", "/downgrade", errDowngrade},
		{"too many redirects", "/loop", errLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}

			resp, err := Do(srv.Client(), req)
			if err == nil {
				_ = resp.Body.Close()
			}

			if !errors.Is(err, tc.want) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("err = %v, want %v without the Location", err, tc.want)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A transport may answer without a Location and without naming the request.
func TestDoRefusesBareRedirect(t *testing.T) {
	t.Parallel()

	c := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{}, Body: http.NoBody}, nil
	})}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, "https://a.example/x", nil)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := Do(c, req)
	if err == nil {
		_ = resp.Body.Close()

		t.Fatal("redirect reported as success")
	}
}

// Only the statuses net/http follows are refused: the server may have performed
// a request it answers with another 3xx.
func TestDoPassesOtherStatuses(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotModified)
	}))
	t.Cleanup(srv.Close)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("data"))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := Do(srv.Client(), req)
	if err != nil {
		t.Fatal(err)
	}

	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("status = %d, want 304", resp.StatusCode)
	}
}

func TestSameHostDefaultPort(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, a, b string
		want       bool
	}{
		{"explicit https port", "https://a.example/x", "https://A.example:443/y", true},
		{"explicit http port", "http://a.example:80", "http://a.example", true},
		{"other port", "https://a.example", "https://a.example:8443", false},
		{"other host", "https://a.example", "https://b.example", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, _ := url.Parse(tc.a)
			b, _ := url.Parse(tc.b)

			if got := sameHost(a, b); got != tc.want {
				t.Errorf("sameHost(%s, %s) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

// A relative Location is named in full although the response names no request.
func TestDoResolvesRelativeLocation(t *testing.T) {
	t.Parallel()

	c := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusTemporaryRedirect,
			Header:     http.Header{"Location": {"/new?sig=secret"}},
			Body:       http.NoBody,
		}, nil
	})}

	// A body that cannot be replayed: net/http hands the redirect back.
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://a.example/x", io.MultiReader(strings.NewReader("x")))
	if err != nil {
		t.Fatal(err)
	}

	resp, err := Do(c, req)
	if err == nil {
		_ = resp.Body.Close()

		t.Fatal("redirect reported as success")
	}

	if msg := err.Error(); !strings.Contains(msg, "https://a.example/new") || strings.Contains(msg, "secret") {
		t.Fatalf("err = %v, want the full target without its query", err)
	}
}
