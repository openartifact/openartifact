// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/auth"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/prometheus/client_golang/prometheus"
)

const (
	mirrorHost = "mirror.test"
	teamHost   = "registry.test"
	groupHost  = "group.test"

	ociManifestType = "application/vnd.oci.image.manifest.v1+json"
)

// hostnameServer is the whole server, started as `serve` starts it, with three
// mapped host names.
type hostnameServer struct {
	t    *testing.T
	a    *app
	addr string

	mu       sync.Mutex
	upstream []string // paths the fake upstream of the proxy was asked for
}

func newHostnameServer(t *testing.T) *hostnameServer {
	t.Helper()

	freshDatabase(t)
	s := &hostnameServer{t: t}

	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}

	s.addr = "127.0.0.1:" + strconv.Itoa(port)

	t.Setenv("SERVER_HOST", "127.0.0.1")
	t.Setenv("SERVER_PORT", strconv.Itoa(port))
	t.Setenv("STORAGE_PATH", t.TempDir())
	t.Setenv("LOG_LEVEL", "error")
	t.Setenv("OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS", "true")
	t.Setenv("OPENARTIFACT_BOOTSTRAP_ADMIN_PASSWORD", strongPassword)
	t.Setenv("OPENARTIFACT_DOCKER_HOSTNAMES", mirrorHost+"=hub,"+teamHost+"=team,"+groupHost+"=all")

	// The server registers its metrics process-wide, once per process.
	registerer := prometheus.DefaultRegisterer
	prometheus.DefaultRegisterer = prometheus.NewRegistry()

	t.Cleanup(func() { prometheus.DefaultRegisterer = registerer })

	a, err := newApp(options{})
	if err != nil {
		t.Fatal(err)
	}

	s.a = a
	t.Cleanup(a.close)

	if err := a.setupTelemetry(); err != nil {
		t.Fatal(err)
	}

	if err := a.openDatabase(); err != nil {
		t.Fatal(err)
	}

	if _, err := a.migrate(); err != nil {
		t.Fatal(err)
	}

	for _, step := range []func() error{a.initCore, a.setupStorage} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}

	a.setupServedStore()
	a.setupWorkers()

	if err := a.setupFeatures(); err != nil {
		t.Fatal(err)
	}

	srv, err := a.buildHTTP()
	if err != nil {
		t.Fatal(err)
	}

	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = a.shutdown(srv, nil) })

	return s
}

// repo creates a docker repository; upstream is set for a proxy.
func (s *hostnameServer) repo(name, repoType string, public bool, upstream string) *models.Repository {
	s.t.Helper()

	org := systemOrg
	r := &models.Repository{
		Name: name, Format: "docker", RepoType: repoType, Public: public, ProjectID: &org,
		UpstreamURL: upstream, CacheTTLSeconds: 60,
	}

	if err := s.a.db.CreateRepository(s.t.Context(), r); err != nil {
		s.t.Fatalf("create repository %s: %v", name, err)
	}

	return r
}

// user creates a user with read and write on the repositories matching filter
// and returns an access token of theirs.
func (s *hostnameServer) user(name, filter string) string {
	s.t.Helper()

	ctx := s.t.Context()

	u, err := s.a.db.CreateUser(ctx, &models.User{Username: name, CreatedAt: time.Now(), UpdatedAt: time.Now()})
	if err != nil {
		s.t.Fatal(err)
	}

	target, err := s.a.db.CreatePermissionTarget(ctx, &models.PermissionTarget{
		Name: name, RepositoryFilter: filter, PathPattern: ".*", Actions: []string{"read", "write"},
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	})
	if err != nil {
		s.t.Fatal(err)
	}

	if err := s.a.db.CreatePermissionAssignment(ctx, &models.PermissionAssignment{
		PermissionTargetID: target.ID, PrincipalType: "user", PrincipalID: u.ID,
	}); err != nil {
		s.t.Fatal(err)
	}

	secret, _, err := auth.CreateToken(ctx, s.a.db, auth.TokenKindAccess, name, u.ID, []string{}, nil)
	if err != nil {
		s.t.Fatal(err)
	}

	return secret
}

// reply is a response with its body read.
type reply struct {
	code   int
	header http.Header
	body   string
}

// do sends a request for host ("" is the server's own address). headers are
// name/value pairs.
func (s *hostnameServer) do(host, method, path, body string, headers ...string) reply {
	s.t.Helper()

	req, err := http.NewRequestWithContext(s.t.Context(), method, "http://"+s.addr+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}

	if host != "" {
		req.Host = host
	}

	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}

	defer func() { _ = resp.Body.Close() }()

	out, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}

	return reply{resp.StatusCode, resp.Header, string(out)}
}

func (s *hostnameServer) must(want int, host, method, path, body string, headers ...string) reply {
	s.t.Helper()

	r := s.do(host, method, path, body, headers...)
	if r.code != want {
		s.t.Fatalf("%s %s on %q = %d, want %d; body %s", method, path, host, r.code, want, r.body)
	}

	return r
}

var bearerParam = regexp.MustCompile(`(\w+)="([^"]*)"`)

// login follows the challenge of the ping on host the way docker does and
// returns the Authorization value; basic is the access token, "" for none.
func (s *hostnameServer) login(host, basic string) string {
	s.t.Helper()

	ping := s.must(http.StatusUnauthorized, host, http.MethodGet, "/v2/", "")
	params := map[string]string{}

	for _, m := range bearerParam.FindAllStringSubmatch(ping.header.Get("WWW-Authenticate"), -1) {
		params[m[1]] = m[2]
	}

	if want := "http://" + host + "/v2/token"; params["realm"] != want {
		s.t.Fatalf("realm = %q, want %q", params["realm"], want)
	}

	headers := []string{}
	if basic != "" {
		req := &http.Request{Header: http.Header{}}
		req.SetBasicAuth("user", basic)
		headers = []string{"Authorization", req.Header.Get("Authorization")}
	}

	tok := s.must(http.StatusOK, host, http.MethodGet,
		"/v2/token?service=openartifact&scope=repository:app:pull,push", "", headers...)

	var out struct {
		Token string `json:"token"`
	}

	if err := json.Unmarshal([]byte(tok.body), &out); err != nil {
		s.t.Fatal(err)
	}

	return "Bearer " + out.Token
}

func digestOf(data string) string {
	sum := sha256.Sum256([]byte(data))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// push uploads a one-layer image as name:tag on host, checking that every
// Location is in the client's terms.
func (s *hostnameServer) push(host, authz, name, tag, layer string) {
	s.t.Helper()

	blob := func(data string) {
		start := s.must(http.StatusAccepted, host, http.MethodPost, "/v2/"+name+"/blobs/uploads/", "", "Authorization", authz)

		loc := start.header.Get("Location")
		if !strings.HasPrefix(loc, "/v2/"+name+"/blobs/uploads/") {
			s.t.Fatalf("upload Location = %q, want one below /v2/%s/", loc, name)
		}

		chunk := s.must(http.StatusAccepted, host, http.MethodPatch, loc, data,
			"Authorization", authz, "Content-Type", "application/octet-stream")
		if got := chunk.header.Get("Location"); got != loc {
			s.t.Fatalf("chunk Location = %q, want %q", got, loc)
		}

		done := s.must(http.StatusCreated, host, http.MethodPut, loc+"?digest="+digestOf(data), "", "Authorization", authz)
		if want := "/v2/" + name + "/blobs/" + digestOf(data); done.header.Get("Location") != want {
			s.t.Fatalf("blob Location = %q, want %q", done.header.Get("Location"), want)
		}
	}

	const config = "{}"

	blob(config)
	blob(layer)

	manifest := `{"schemaVersion":2,"mediaType":"` + ociManifestType + `",` +
		`"config":{"mediaType":"application/vnd.oci.image.config.v1+json","size":2,"digest":"` + digestOf(config) + `"},` +
		`"layers":[{"mediaType":"application/vnd.oci.image.layer.v1.tar","size":` + strconv.Itoa(len(layer)) +
		`,"digest":"` + digestOf(layer) + `"}]}`

	put := s.must(http.StatusCreated, host, http.MethodPut, "/v2/"+name+"/manifests/"+tag, manifest,
		"Authorization", authz, "Content-Type", ociManifestType)
	if want := "/v2/" + name + "/manifests/" + digestOf(manifest); put.header.Get("Location") != want {
		s.t.Fatalf("manifest Location = %q, want %q", put.header.Get("Location"), want)
	}
}

// fakeUpstream is a registry without authentication that has
// library/alpine:latest and two pages of tags.
func (s *hostnameServer) fakeUpstream(manifest string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.upstream = append(s.upstream, r.URL.RequestURI())
		s.mu.Unlock()

		switch r.URL.Path {
		case "/v2/library/alpine/manifests/latest", "/v2/library/alpine/manifests/" + digestOf(manifest):
			w.Header().Set("Content-Type", ociManifestType)
			w.Header().Set("Docker-Content-Digest", digestOf(manifest))
			_, _ = io.WriteString(w, manifest)
		case "/v2/library/alpine/tags/list":
			w.Header().Set("Link", `</v2/library/alpine/tags/list?last=3.20&n=1>; rel="next"`)
			_, _ = io.WriteString(w, `{"name":"library/alpine","tags":["3.20"]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	s.t.Cleanup(srv.Close)

	return srv
}

func TestDockerHostnames(t *testing.T) {
	s := newHostnameServer(t)

	manifest := `{"schemaVersion":2,"mediaType":"` + ociManifestType + `","config":{"mediaType":` +
		`"application/vnd.oci.image.config.v1+json","size":2,"digest":"` + digestOf("{}") + `"},"layers":[]}`

	s.repo("hub", "proxy", true, s.fakeUpstream(manifest).URL)
	team := s.repo("team", "hosted", false, "")
	s.repo("other", "hosted", false, "")
	group := s.repo("all", "group", true, "")

	if err := s.a.db.AddGroupMember(t.Context(), group.ID, team.ID, 0); err != nil {
		t.Fatal(err)
	}

	dev := s.user("dev", "^(team|all)$")
	outsider := s.user("outsider", "^other$")

	// An anonymous docker daemon pulls "alpine", which it names
	// library/alpine, through the mirror, with the query containerd adds.
	mirror := s.login(mirrorHost, "")
	if got := s.must(http.StatusOK, mirrorHost, http.MethodGet, "/v2/library/alpine/manifests/latest?ns=docker.io", "",
		"Authorization", mirror); got.body != manifest {
		t.Errorf("manifest on the mirror = %s, want the upstream's", got.body)
	}

	tags := s.must(http.StatusOK, mirrorHost, http.MethodGet, "/v2/library/alpine/tags/list?n=1", "", "Authorization", mirror)
	if !strings.Contains(tags.body, `"name":"library/alpine"`) ||
		tags.header.Get("Link") != `</v2/library/alpine/tags/list?last=3.20&n=1>; rel="next"` {
		t.Errorf("proxy tag list = %s, Link %q; want names without the repository", tags.body, tags.header.Get("Link"))
	}

	s.mu.Lock()
	for _, p := range s.upstream {
		if !strings.HasPrefix(p, "/v2/library/alpine/") {
			t.Errorf("upstream was asked for %q", p)
		}
	}
	s.mu.Unlock()

	// A push without credentials is challenged in the client's terms.
	denied := s.must(http.StatusUnauthorized, teamHost, http.MethodPost, "/v2/app/blobs/uploads/", "")
	if c := denied.header.Get("WWW-Authenticate"); !strings.Contains(c, `realm="http://registry.test/v2/token"`) ||
		!strings.Contains(c, `scope="repository:app:pull,push"`) {
		t.Errorf("challenge = %q", c)
	}

	// Login, push and pull on the host of a hosted repository, with a port and
	// capitals in Host.
	authz := s.login(teamHost, dev)
	s.push(teamHost, authz, "app", "v1", "first layer")
	s.push(teamHost, authz, "app", "v2", "first layer")
	s.push(teamHost, authz, "other/img", "v1", "nested layer")
	s.must(http.StatusOK, "Registry.TEST:443", http.MethodGet, "/v2/app/manifests/v1", "", "Authorization", authz)

	page := s.must(http.StatusOK, teamHost, http.MethodGet, "/v2/app/tags/list?n=1", "", "Authorization", authz)
	if !strings.Contains(page.body, `"name":"app"`) ||
		page.header.Get("Link") != `</v2/app/tags/list?last=v1&n=1>; rel="next"` {
		t.Errorf("tag list = %s, Link %q", page.body, page.header.Get("Link"))
	}

	// The path form on the server's own name serves the same images.
	s.must(http.StatusOK, "", http.MethodGet, "/v2/team/app/manifests/v1", "", "Authorization", authzBasic(dev))
	s.must(http.StatusOK, "", http.MethodGet, "/v2/team/other/img/manifests/v1", "", "Authorization", authzBasic(dev))

	pathTags := s.must(http.StatusOK, "", http.MethodGet, "/v2/team/app/tags/list?n=1", "", "Authorization", authzBasic(dev))
	if !strings.Contains(pathTags.body, `"name":"team/app"`) || !strings.Contains(pathTags.header.Get("Link"), "/v2/team/app/") {
		t.Errorf("path form tag list = %s, Link %q", pathTags.body, pathTags.header.Get("Link"))
	}

	// The catalog of a mapped host lists its repository only, paginated in
	// its own names.
	s.push("", authzBasic(outsider), "other/secret", "v1", "other layer")

	cat := s.must(http.StatusOK, teamHost, http.MethodGet, "/v2/_catalog?n=1", "", "Authorization", authz)
	if cat.body != "{\"repositories\":[\"app\"]}\n" || cat.header.Get("Link") != `</v2/_catalog?last=app&n=1>; rel="next"` {
		t.Errorf("catalog page 1 = %q, Link %q", cat.body, cat.header.Get("Link"))
	}

	cat = s.must(http.StatusOK, teamHost, http.MethodGet, "/v2/_catalog?last=app", "", "Authorization", authz)
	if cat.body != "{\"repositories\":[\"other/img\"]}\n" || cat.header.Get("Link") != "" {
		t.Errorf("catalog page 2 = %q, Link %q", cat.body, cat.header.Get("Link"))
	}

	// A group on its own host names things the same way.
	gtags := s.must(http.StatusOK, groupHost, http.MethodGet, "/v2/app/tags/list?n=1", "", "Authorization", authzBasic(dev))
	if !strings.Contains(gtags.body, `"name":"app"`) || gtags.header.Get("Link") != `</v2/app/tags/list?last=v1&n=1>; rel="next"` {
		t.Errorf("group tag list = %s, Link %q", gtags.body, gtags.header.Get("Link"))
	}

	// Permissions are those of the mapped repository: naming another one
	// does not leave it, and rights on another one give nothing here.
	s.must(http.StatusNotFound, teamHost, http.MethodGet, "/v2/other/secret/manifests/v1", "", "Authorization", authz)
	s.must(http.StatusForbidden, teamHost, http.MethodGet, "/v2/other/secret/manifests/v1", "",
		"Authorization", authzBasic(outsider))
	s.must(http.StatusForbidden, teamHost, http.MethodGet, "/v2/app/manifests/v1", "",
		"Authorization", s.login(teamHost, outsider))
	s.must(http.StatusForbidden, teamHost, http.MethodPost, "/v2/app/blobs/uploads/", "",
		"Authorization", authzBasic(outsider))

	s.must(http.StatusBadRequest, teamHost, http.MethodGet, "/v2/../other/secret/manifests/v1", "",
		"Authorization", authzBasic(dev))

	// A mount source is relative to the mapped repository too.
	both := s.user("both", "^(team|other)$")
	layer := digestOf("other layer")

	escape := s.must(http.StatusAccepted, teamHost, http.MethodPost,
		"/v2/app2/blobs/uploads/?mount="+layer+"&from=other/secret", "", "Authorization", authzBasic(both))
	if !strings.HasPrefix(escape.header.Get("Location"), "/v2/app2/blobs/uploads/") {
		t.Errorf("declined mount Location = %q", escape.header.Get("Location"))
	}

	s.must(http.StatusNotFound, teamHost, http.MethodHead, "/v2/app2/blobs/"+layer, "", "Authorization", authzBasic(both))

	mounted := s.must(http.StatusCreated, teamHost, http.MethodPost,
		"/v2/app2/blobs/uploads/?mount="+digestOf("first layer")+"&from=app", "", "Authorization", authz)
	if want := "/v2/app2/blobs/" + digestOf("first layer"); mounted.header.Get("Location") != want {
		t.Errorf("mount Location = %q, want %q", mounted.header.Get("Location"), want)
	}

	// X-Forwarded-Host from a peer that is no trusted proxy changes nothing.
	// As a path, "app" names a repository nobody may read.
	s.must(http.StatusForbidden, "", http.MethodGet, "/v2/app/manifests/v1", "",
		"Authorization", authzBasic(dev), "X-Forwarded-Host", teamHost)
}

func authzBasic(token string) string {
	req := &http.Request{Header: http.Header{}}
	req.SetBasicAuth("user", token)

	return req.Header.Get("Authorization")
}
