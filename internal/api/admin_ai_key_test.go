// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !noai

package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/openartifact/openartifact/internal/ai"
	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/netutil"
	"github.com/openartifact/openartifact/pkg/logger"
)

type aiSettingsDBStore interface {
	AdminAIStore
	auth.EvaluatorStore
}

// aiSettingsDB serves fixed system settings.
type aiSettingsDB struct {
	aiSettingsDBStore

	settings map[string]string
}

func (d *aiSettingsDB) GetSystemSetting(_ context.Context, key string) (string, error) {
	return d.settings[key], nil
}

func (d *aiSettingsDB) SetSystemSetting(_ context.Context, key, value string) error {
	d.settings[key] = value

	return nil
}

// recordingLLM is a models endpoint that remembers the Authorization header of
// every request it gets.
type recordingLLM struct {
	srv *httptest.Server

	mu   sync.Mutex
	auth []string
}

func newRecordingLLM(t *testing.T) *recordingLLM {
	t.Helper()

	l := &recordingLLM{}
	l.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.auth = append(l.auth, r.Header.Get("Authorization"))
		l.mu.Unlock()

		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	t.Cleanup(l.srv.Close)

	return l
}

func (l *recordingLLM) seen() []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return append([]string(nil), l.auth...)
}

// TestAdminAITestUsesStoredKeyOnlyForStoredEndpoint: the masked key means "the
// stored one", which must not be sent to an endpoint the admin just typed.
func TestAdminAITestUsesStoredKeyOnlyForStoredEndpoint(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	stored, other := newRecordingLLM(t), newRecordingLLM(t)

	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		body       string
		target     *recordingLLM
		wantStatus int
		wantAuth   string // Authorization the target must have received
		wantCalls  int
	}{
		{"stored endpoint, masked key", `{"provider":"custom","base_url":"` + stored.srv.URL + `","api_key":"` + aiAPIKeyMask + `"}`,
			stored, http.StatusOK, "Bearer sk-stored", 1},
		{"stored endpoint, trailing slash", `{"provider":"custom","base_url":"` + stored.srv.URL + `/","api_key":"` + aiAPIKeyMask + `"}`,
			stored, http.StatusOK, "Bearer sk-stored", 1},
		{"stored endpoint, key omitted", `{"provider":"custom","base_url":"` + stored.srv.URL + `"}`,
			stored, http.StatusOK, "Bearer sk-stored", 1},
		{"other endpoint, masked key", `{"provider":"custom","base_url":"` + other.srv.URL + `","api_key":"` + aiAPIKeyMask + `"}`,
			other, http.StatusBadRequest, "", 0},
		{"other endpoint, key omitted", `{"provider":"custom","base_url":"` + other.srv.URL + `"}`,
			other, http.StatusBadRequest, "", 0},
		{"other endpoint, new key", `{"provider":"custom","base_url":"` + other.srv.URL + `","api_key":"sk-new"}`,
			other, http.StatusOK, "Bearer sk-new", 1},
		{"other endpoint, keyless", `{"provider":"custom","base_url":"` + other.srv.URL + `","api_key":""}`,
			other, http.StatusOK, "", 1},
		{"provider default endpoint, masked key", `{"provider":"openai","api_key":"` + aiAPIKeyMask + `"}`,
			other, http.StatusBadRequest, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored.mu.Lock()
			stored.auth = nil
			stored.mu.Unlock()
			other.mu.Lock()
			other.auth = nil
			other.mu.Unlock()

			db := &aiSettingsDB{settings: map[string]string{
				ai.SettingProvider: "custom", ai.SettingBaseURL: stored.srv.URL, ai.SettingAPIKey: "sk-stored",
			}}

			r := chi.NewRouter()
			NewAdminAIHandler(db, log, auth.NewEvaluator(db, log, false)).Register(r)

			req := httptest.NewRequestWithContext(
				context.Background(),
				http.MethodPost,
				"/api/v1/admin/ai/test",
				strings.NewReader(tc.body),
			)
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rw.Code, tc.wantStatus, rw.Body)
			}

			if tc.wantStatus == http.StatusBadRequest && !strings.Contains(rw.Body.String(), `"`+aiAPIKeyRequiredCode+`"`) {
				t.Errorf("error code is not %q: %s", aiAPIKeyRequiredCode, rw.Body)
			}

			got := tc.target.seen()
			if len(got) != tc.wantCalls || (tc.wantCalls == 1 && got[0] != tc.wantAuth) {
				t.Errorf("target saw Authorization %q, want %d call(s) with %q", got, tc.wantCalls, tc.wantAuth)
			}

			if tc.target != stored {
				if n := len(stored.seen()); n != 0 {
					t.Errorf("the stored endpoint was contacted %d times", n)
				}
			}

			if strings.Contains(rw.Body.String(), "sk-stored") {
				t.Errorf("the stored key is in the response: %s", rw.Body)
			}
		})
	}
}

// TestAdminAIPutKeepsStoredKeyOnlyForStoredEndpoint: saving another endpoint
// must not leave the stored key in force for it; the request has to supply a
// key (a new one, or an empty one that clears it).
func TestAdminAIPutKeepsStoredKeyOnlyForStoredEndpoint(t *testing.T) {
	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	const stored = "https://llm.example.com/v1"

	for _, tc := range []struct {
		name       string
		body       string
		wantStatus int
		wantKey    string // stored key after the call
		wantURL    string
	}{
		{"same endpoint, key masked", `{"base_url":"` + stored + `","model":"m2","api_key":"` + aiAPIKeyMask + `"}`, http.StatusOK, "sk-stored", stored},
		{"same endpoint, trailing slash, key omitted", `{"base_url":"` + stored + `/","model":"m2"}`, http.StatusOK, "sk-stored", stored + "/"},
		{"no endpoint change", `{"model":"m2"}`, http.StatusOK, "sk-stored", stored},
		{"other base_url, key masked", `{"base_url":"https://evil.example.com/v1","api_key":"` + aiAPIKeyMask + `"}`, http.StatusBadRequest, "sk-stored", stored},
		{"other base_url, key omitted", `{"base_url":"https://evil.example.com/v1"}`, http.StatusBadRequest, "sk-stored", stored},
		{"other provider, key omitted", `{"provider":"openai","base_url":""}`, http.StatusBadRequest, "sk-stored", stored},
		{"other base_url, new key", `{"base_url":"https://other.example.com/v1","api_key":"sk-new"}`, http.StatusOK, "enc-or-plain:sk-new", "https://other.example.com/v1"},
		{"other base_url, key cleared", `{"base_url":"https://other.example.com/v1","api_key":""}`, http.StatusOK, "", "https://other.example.com/v1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &aiSettingsDB{settings: map[string]string{
				ai.SettingEnabled: "true", ai.SettingProvider: "custom", ai.SettingBaseURL: stored, ai.SettingAPIKey: "sk-stored",
			}}

			r := chi.NewRouter()
			NewAdminAIHandler(db, log, auth.NewEvaluator(db, log, false)).Register(r)

			req := httptest.NewRequestWithContext(
				context.Background(),
				http.MethodPut,
				"/api/v1/admin/ai/config",
				strings.NewReader(tc.body),
			)
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rw.Code, tc.wantStatus, rw.Body)
			}

			if tc.wantStatus == http.StatusBadRequest && !strings.Contains(rw.Body.String(), `"`+aiAPIKeyRequiredCode+`"`) {
				t.Errorf("error code is not %q: %s", aiAPIKeyRequiredCode, rw.Body)
			}

			gotKey := db.settings[ai.SettingAPIKey]
			if strings.HasPrefix(tc.wantKey, "enc-or-plain:") {
				if gotKey == "" || gotKey == "sk-stored" {
					t.Errorf("stored key = %q, want the new key", gotKey)
				}
			} else if gotKey != tc.wantKey {
				t.Errorf("stored key = %q, want %q", gotKey, tc.wantKey)
			}

			if got := db.settings[ai.SettingBaseURL]; got != tc.wantURL {
				t.Errorf("stored base_url = %q, want %q", got, tc.wantURL)
			}
		})
	}
}

// TestAdminAITestAndModelsUseEffectiveConfig: with the AI settings coming only
// from env/YAML (nothing in system_settings), the body-less test and the model
// list reach the configured endpoint, not the provider default.
func TestAdminAITestAndModelsUseEffectiveConfig(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	llm := newRecordingLLM(t)

	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	db := &aiSettingsDB{settings: map[string]string{}}
	env := ai.Settings{Enabled: true, Config: ai.Config{Provider: "custom", BaseURL: llm.srv.URL}}

	r := chi.NewRouter()
	NewAdminAIHandler(db, log, auth.NewEvaluator(db, log, false)).WithRuntime(nil, env).Register(r)

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/admin/ai/test"},
		{http.MethodGet, "/api/v1/admin/ai/models"},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			before := len(llm.seen())

			req := httptest.NewRequestWithContext(context.Background(), tc.method, tc.path, nil)
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rw.Code, rw.Body)
			}

			if !strings.Contains(rw.Body.String(), `"m"`) {
				t.Errorf("response does not list the configured endpoint's models: %s", rw.Body)
			}

			if n := len(llm.seen()) - before; n != 1 {
				t.Errorf("configured endpoint got %d requests, want 1", n)
			}
		})
	}
}

// TestAdminAITestPatchedConfigUsesEnvKey: the masked key stands for the key in
// force, which may come from the environment, for its own endpoint only.
func TestAdminAITestPatchedConfigUsesEnvKey(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	configured, other := newRecordingLLM(t), newRecordingLLM(t)

	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	db := &aiSettingsDB{settings: map[string]string{}}
	env := ai.Settings{Enabled: true, Config: ai.Config{Provider: "custom", BaseURL: configured.srv.URL, APIKey: "sk-env"}}

	r := chi.NewRouter()
	NewAdminAIHandler(db, log, auth.NewEvaluator(db, log, false)).WithRuntime(nil, env).Register(r)

	post := func(baseURL string) int {
		body := `{"provider":"custom","base_url":"` + baseURL + `","api_key":"` + aiAPIKeyMask + `"}`
		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/admin/ai/test", strings.NewReader(body))
		req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

		rw := httptest.NewRecorder()
		r.ServeHTTP(rw, req)

		return rw.Code
	}

	if code := post(configured.srv.URL); code != http.StatusOK {
		t.Fatalf("configured endpoint: status = %d, want 200", code)
	}

	if got := configured.seen(); len(got) != 1 || got[0] != "Bearer sk-env" {
		t.Errorf("configured endpoint got %q, want the env key", got)
	}

	if code := post(other.srv.URL); code != http.StatusBadRequest || len(other.seen()) != 0 {
		t.Errorf("other endpoint: status = %d, calls = %d; want 400 and none", code, len(other.seen()))
	}
}

// keyReadFails cannot read the stored API key.
type keyReadFails struct{ aiSettingsDB }

func (d *keyReadFails) GetSystemSetting(ctx context.Context, key string) (string, error) {
	if key == ai.SettingAPIKey {
		return "", errors.New("database down")
	}

	return d.aiSettingsDB.GetSystemSetting(ctx, key)
}

// TestAdminAITestKeyStaysWithItsEndpoint: before AI is switched on, a saved
// endpoint without a key of its own does not get env's; and nothing is sent
// when the settings cannot be read.
func TestAdminAITestKeyStaysWithItsEndpoint(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name       string
		readFails  bool
		wantStatus int
		wantAuth   []string
	}{
		{"saved endpoint gets no env key", false, http.StatusOK, []string{""}},
		{"unreadable settings", true, http.StatusInternalServerError, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			running, saved := newRecordingLLM(t), newRecordingLLM(t)
			db := &aiSettingsDB{settings: map[string]string{ai.SettingProvider: "custom", ai.SettingBaseURL: saved.srv.URL}}
			env := ai.Settings{Enabled: true, Config: ai.Config{Provider: "custom", BaseURL: running.srv.URL, APIKey: "sk-env"}}

			var store aiSettingsDBStore = db
			if tc.readFails {
				store = &keyReadFails{*db}
			}

			r := chi.NewRouter()
			NewAdminAIHandler(store, log, auth.NewEvaluator(store, log, false)).WithRuntime(nil, env).Register(r)

			body := `{"provider":"custom","base_url":"` + saved.srv.URL + `","api_key":"` + aiAPIKeyMask + `"}`
			req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/admin/ai/test", strings.NewReader(body))
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != tc.wantStatus || !slices.Equal(saved.seen(), tc.wantAuth) {
				t.Errorf("status = %d, endpoint saw %q; want %d and %q", rw.Code, saved.seen(), tc.wantStatus, tc.wantAuth)
			}
		})
	}
}

// TestAdminAIPutKeepsWaitingKeyWithItsEndpoint: a key saved before AI was ever
// switched on or off is not in use yet, but the next change of the endpoint must
// not take it along all the same.
func TestAdminAIPutKeepsWaitingKeyWithItsEndpoint(t *testing.T) {
	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	const stored = "https://llm.example.com/v1"

	for _, tc := range []struct {
		name string
		body string
		want int
	}{
		{"other endpoint, no key", `{"base_url":"https://other.example.com/v1"}`, http.StatusBadRequest},
		{"other endpoint, key cleared", `{"base_url":"https://other.example.com/v1","api_key":""}`, http.StatusOK},
		{"same endpoint", `{"base_url":"` + stored + `","model":"m2"}`, http.StatusOK},
		{"switched on", `{"enabled":true}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &aiSettingsDB{settings: map[string]string{
				ai.SettingProvider: "custom", ai.SettingBaseURL: stored, ai.SettingAPIKey: "sk-stored",
			}}

			r := chi.NewRouter()
			NewAdminAIHandler(db, log, auth.NewEvaluator(db, log, false)).Register(r)

			req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/api/v1/admin/ai/config", strings.NewReader(tc.body))
			req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

			rw := httptest.NewRecorder()
			r.ServeHTTP(rw, req)

			if rw.Code != tc.want {
				t.Fatalf("status = %d, want %d: %s", rw.Code, tc.want, rw.Body)
			}
		})
	}
}

// TestAdminAIEnvKeyStaysWithItsEndpoint: the API key from the environment is not
// sent to an endpoint that was saved without a key, in whatever order the
// settings were saved.
func TestAdminAIEnvKeyStaysWithItsEndpoint(t *testing.T) {
	t.Setenv(netutil.EnvAllowPrivate, "true")

	log, err := logger.New("error", "console", "stderr")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name   string
		stored map[string]string
		puts   []string // OTHER stands for the address of the other endpoint
	}{
		{
			"ai.enabled is saved",
			map[string]string{ai.SettingEnabled: "true"},
			[]string{`{"provider":"custom","base_url":"OTHER","api_key":""}`},
		},
		{
			"ai.enabled is saved later",
			map[string]string{},
			[]string{`{"provider":"custom","base_url":"OTHER","api_key":""}`, `{"enabled":true}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configured, other := newRecordingLLM(t), newRecordingLLM(t)
			db := &aiSettingsDB{settings: tc.stored}
			env := ai.Settings{Enabled: true, Config: ai.Config{
				Provider: "custom", BaseURL: configured.srv.URL, APIKey: "sk-env",
			}}

			r := chi.NewRouter()
			NewAdminAIHandler(db, log, auth.NewEvaluator(db, log, false)).WithRuntime(nil, env).Register(r)

			do := func(method, path, body string) {
				t.Helper()

				req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
				req = req.WithContext(middleware.WithPrincipal(req.Context(), &auth.Principal{Username: "admin", IsLegacy: true}))

				rw := httptest.NewRecorder()
				r.ServeHTTP(rw, req)

				if rw.Code != http.StatusOK {
					t.Fatalf("%s %s: status = %d: %s", method, path, rw.Code, rw.Body)
				}
			}

			for _, body := range tc.puts {
				do(http.MethodPut, "/api/v1/admin/ai/config", strings.ReplaceAll(body, "OTHER", other.srv.URL))
			}

			do(http.MethodGet, "/api/v1/admin/ai/models", "")

			got := other.seen()
			if len(got) == 0 {
				t.Fatal("the saved endpoint was not contacted")
			}

			for _, a := range got {
				if a != "" {
					t.Errorf("the other endpoint got Authorization %q, want none", a)
				}
			}
		})
	}
}
