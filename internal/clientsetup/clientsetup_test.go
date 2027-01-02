// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package clientsetup

import (
	"regexp"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/middleware"
	"github.com/openartifact/openartifact/internal/repotype"
)

const origin = "https://artifacts.example.com"

func TestRepoBaseURL(t *testing.T) {
	tests := []struct{ format, repo, want string }{
		{"docker", "images", origin},
		{"npm", "web", origin + "/repos/web"},
		{"maven", "libs", origin + "/repos/maven/libs"},
		{"sbt", "libs", origin + "/repos/sbt/libs"},
		{"ivy", "libs", origin + "/repos/ivy/libs"},
		{"swift", "libs", origin + "/repos/swift/libs"},
		{"xbps", "void", origin + "/repos/xbps/void"},
		{"raw", "files", origin + "/repos/raw/files"},
		{"pypi", "my repo", origin + "/repos/my%20repo"},
	}

	for _, tt := range tests {
		if got := RepoBaseURL(tt.format, origin, tt.repo); got != tt.want {
			t.Errorf("RepoBaseURL(%s, %s) = %s, want %s", tt.format, tt.repo, got, tt.want)
		}
	}
}

func allFormats() []string {
	return []string{
		"ansible",
		"apk",
		"cargo",
		"composer",
		"conan",
		"conda",
		"cran",
		"deb",
		"docker",
		"gitlfs", "go",
		"helm",
		"huggingface",
		"ivy",
		"maven",
		"nix",
		"npm", "nuget",
		"p2", "pacman", "pub",
		"pypi",
		"raw",
		"rpm",
		"rubygems",
		"sbt",
		"swift", "terraform", "xbps",
	}
}

func TestSnippetsCoverEveryFormat(t *testing.T) {
	for _, format := range allFormats() {
		t.Run(format, func(t *testing.T) {
			snippets := Snippets(format, origin+"/", "repo1", "hosted")
			if len(snippets) == 0 {
				t.Fatal("no snippets")
			}

			for _, s := range snippets {
				if s.Client == "" || s.Configure == "" {
					t.Errorf("incomplete snippet: %+v", s)
				}

				if strings.Contains(s.Configure+s.Publish, "//artifacts.example.com//") {
					t.Errorf("origin trailing slash leaked into URL: %+v", s)
				}
			}
		})
	}
}

func TestSnippetsUnknownFormat(t *testing.T) {
	got := Snippets("mystery", origin, "r", "hosted")
	if len(got) != 1 || got[0].Client != "URL" || got[0].Configure != origin+"/repos/r/" {
		t.Fatalf("unexpected fallback: %+v", got)
	}
}

func TestSnippetsUsePlaceholdersOnly(t *testing.T) {
	for _, format := range allFormats() {
		for _, s := range Snippets(format, origin, "r", "hosted") {
			if strings.Contains(s.Configure+s.Publish, "<TOKEN>") || !strings.Contains(s.Configure+s.Publish, "TOKEN") {
				continue
			}

			t.Errorf("%s: token is not the <TOKEN> placeholder: %+v", format, s)
		}
	}
}

func TestDockerSnippetUsesRepoNameAsImage(t *testing.T) {
	s := Snippets("docker", "http://localhost:8080", "team/app", "hosted")[0]

	if !strings.Contains(s.Publish, "localhost:8080/team/app:latest") {
		t.Errorf("publish = %q", s.Publish)
	}
}

// sbt only sends credentials when the realm in Credentials(...) equals the
// realm of the server's WWW-Authenticate challenge.
func TestSBTSnippetUsesServerAuthRealm(t *testing.T) {
	want := `Credentials("` + middleware.AuthRealm + `", "`

	snips := Snippets("sbt", "https://artifacts.example.com", "repo1", "hosted")
	if len(snips) != 1 || !strings.Contains(snips[0].Configure, want) {
		t.Errorf("sbt snippet = %+v, want it to contain %s", snips, want)
	}
}

// sbt looks credentials up by host name alone: a host:port entry is never found.
func TestSBTSnippetCredentialsHostHasNoPort(t *testing.T) {
	tests := []struct{ origin, host string }{
		{"https://artifacts.example.com", "artifacts.example.com"},
		{"http://127.0.0.1:18098", "127.0.0.1"},
		{"https://artifacts.example.com:8443/", "artifacts.example.com"},
		{"http://[::1]:8080", "[::1]"},
	}

	for _, tt := range tests {
		want := `, "` + tt.host + `", "<USERNAME>"`

		if got := Snippets("sbt", tt.origin, "repo1", "hosted")[0].Configure; !strings.Contains(got, want) {
			t.Errorf("origin %s: configure = %q, want it to contain %s", tt.origin, got, want)
		}
	}
}

func TestPacmanProxySnippet(t *testing.T) {
	got := Snippets("pacman", "https://oa.example", "mirror", "proxy")
	if len(got) != 1 || got[0].Publish != "" {
		t.Fatalf("want one read-only snippet, got %+v", got)
	}

	for _, want := range []string{
		"# top of /etc/pacman.d/mirrorlist\nServer = https://oa.example/repos/mirror/$repo/os/$arch",
		"/repos/mirror/$repo/os/$arch",
		"sudo pacman -Syu",
	} {
		if !strings.Contains(got[0].Configure, want) {
			t.Errorf("configure missing %q:\n%s", want, got[0].Configure)
		}
	}

	if strings.Contains(got[0].Configure, "pacman-key") {
		t.Error("proxy snippet must not import a key from this server")
	}
}

func TestPacmanGroupSnippet(t *testing.T) {
	got := Snippets("pacman", "https://oa.example", "all", "group")
	if len(got) != 1 || got[0].Publish != "" {
		t.Fatalf("want one read-only snippet, got %+v", got)
	}

	for _, want := range []string{
		"[all]\nSigLevel = Required\nServer = https://oa.example/repos/all/os/$arch",
		"curl -fsSL https://oa.example/repos/all/public.key | sudo pacman-key --add -",
		"https://oa.example/repos/<member>/public.key",
	} {
		if !strings.Contains(got[0].Configure, want) {
			t.Errorf("configure missing %q:\n%s", want, got[0].Configure)
		}
	}
}

func TestNixSnippet(t *testing.T) {
	got := Snippets("nix", "https://oa.example:8443", "cache", "hosted")
	if len(got) != 1 || got[0].Client != "nix" {
		t.Fatalf("want one nix snippet, got %+v", got)
	}

	for _, want := range []string{
		"extra-substituters = https://oa.example:8443/repos/cache\n",
		"extra-trusted-public-keys = $(curl -fsS https://oa.example:8443/repos/cache/public.key)",
		"machine oa.example login oa password <TOKEN>",
		"netrc-file = /etc/nix/netrc",
		"nix build --substituters https://oa.example:8443/repos/cache --option require-sigs true",
	} {
		if !strings.Contains(got[0].Configure, want) {
			t.Errorf("configure missing %q:\n%s", want, got[0].Configure)
		}
	}

	if want := "nix copy --to 'https://oa.example:8443/repos/cache' /nix/store/HASH-NAME"; got[0].Publish != want {
		t.Errorf("publish = %q, want %q", got[0].Publish, want)
	}
}

func TestApkGroupSnippetFetchesTheGroupKeyAndPublishesNothing(t *testing.T) {
	snips := Snippets("apk", origin, "all", "group")
	if len(snips) != 1 {
		t.Fatalf("snippets = %+v", snips)
	}

	s := snips[0]

	for _, want := range []string{
		"wget --header \"Authorization: Bearer <TOKEN>\" -O /etc/apk/keys/openartifact-all.rsa.pub " + origin + "/repos/all/public.key",
		"echo \"" + origin + "/repos/all/v3.20/main\" >> /etc/apk/repositories",
	} {
		if !strings.Contains(s.Configure, want) {
			t.Errorf("configure %q lacks %q", s.Configure, want)
		}
	}

	if s.Publish != "" {
		t.Errorf("a group is read-only, publish = %q", s.Publish)
	}
}

func TestDebProxySnippetUsesTheUpstreamKeyAndPublishesNothing(t *testing.T) {
	snips := Snippets("deb", origin, "mirror", "proxy")
	if len(snips) != 1 {
		t.Fatalf("snippets = %+v", snips)
	}

	s := snips[0]

	for _, want := range []string{origin + "/repos/mirror/public.key", "signed-by=/etc/apt/keyrings/mirror.gpg", "debian-archive-keyring.gpg", "\"machine " + origin + "/repos/mirror/ login"} {
		if !strings.Contains(s.Configure, want) {
			t.Errorf("configure %q lacks %q", s.Configure, want)
		}
	}

	if s.Publish != "" {
		t.Errorf("a proxy has nothing to publish: %q", s.Publish)
	}
}

func TestApkProxySnippetHasNoKeyDownloadNorPublish(t *testing.T) {
	snips := Snippets("apk", origin, "mirror", "proxy")
	if len(snips) != 1 {
		t.Fatalf("snippets = %+v", snips)
	}

	s := snips[0]

	for _, want := range []string{origin + "/repos/mirror/v3.20/main", origin + "/repos/mirror/v3.20/community", "alpine-keys"} {
		if !strings.Contains(s.Configure, want) {
			t.Errorf("configure %q lacks %q", s.Configure, want)
		}
	}

	if strings.Contains(s.Configure, "public.key") || strings.Contains(s.Configure, "/etc/apk/keys") || s.Publish != "" {
		t.Errorf("a proxy has no key to fetch and nothing to publish: %+v", s)
	}
}

// Every placeholder a template uses is one render fills: a leftover {{name}}
// would reach the user (Go and web) as literal text.
func TestTemplatesUseKnownPlaceholdersOnly(t *testing.T) {
	known := valuesFor("npm", origin, "r")

	for _, format := range append(allFormats(), "mystery") {
		for _, repoType := range []string{typeHosted, typeProxy, typeGroup} {
			for _, s := range Templates(format, repoType) {
				for _, text := range []string{s.Configure, s.Publish} {
					for _, m := range placeholderRe.FindAllStringSubmatch(conditionRe.ReplaceAllString(text, ""), -1) {
						if _, ok := known[m[1]]; !ok {
							t.Errorf("%s/%s: unknown placeholder %s in %q", format, repoType, m[0], text)
						}
					}
				}
			}
		}
	}
}

func TestRenderSubstitutesOncePerPlaceholder(t *testing.T) {
	// A repository named like a placeholder must not be expanded a second time.
	got := render("{{repo}} at {{base}}", values{"repo": "{{base}}", "base": "B"})
	if want := "{{base}} at B"; got != want {
		t.Errorf("render = %q, want %q", got, want)
	}
}

func TestRenderConditionalHTTPBlock(t *testing.T) {
	const tmpl = "a{{#http}}-insecure{{/http}}"

	if got := render(tmpl, values{"origin": "http://localhost:8080"}); got != "a-insecure" {
		t.Errorf("http origin: %q", got)
	}

	if got := render(tmpl, values{"origin": "https://oa.example"}); got != "a" {
		t.Errorf("https origin: %q", got)
	}
}

func TestComposerSecureHTTPOnlyForPlainHTTP(t *testing.T) {
	if got := Snippets("composer", "http://localhost:8080", "r", "hosted")[0].Configure; !strings.Contains(
		got,
		"composer config secure-http false",
	) {
		t.Errorf("http origin lacks the secure-http line: %s", got)
	}

	if got := Snippets("composer", origin, "r", "hosted")[0].Configure; strings.Contains(got, "secure-http") {
		t.Errorf("https origin carries the secure-http line: %s", got)
	}
}

// A hosted repository teaches publishing in its empty state: every format has a
// publish command that carries the repository's own URL or name, and no
// credential other than the <TOKEN> placeholder. Proxy and group repositories
// are read-only and carry none.
func TestEveryFormatHasHostedPublishSnippet(t *testing.T) {
	for _, format := range allFormats() {
		if !repotype.HostedSupported(format) {
			continue
		}

		published := false

		for _, s := range Snippets(format, origin, "my-repo", "hosted") {
			if s.Publish == "" {
				continue
			}

			published = true

			// A client may publish to what its configure snippet registered (yarn npm publish).
			both := s.Configure + "\n" + s.Publish
			if !strings.Contains(both, "my-repo") && !strings.Contains(both, "artifacts.example.com") {
				t.Errorf("%s/%s does not name the repository: %q", format, s.Client, both)
			}

			if strings.Contains(strings.ToLower(s.Publish), "password") {
				t.Errorf("%s/%s publish asks for a password: %q", format, s.Client, s.Publish)
			}
		}

		if !published {
			t.Errorf("%s has no hosted publish snippet", format)
		}
	}
}

func TestGoPublishUploadsModuleZipByPut(t *testing.T) {
	hosted := Snippets("go", origin, "mods", "hosted")[0].Publish
	want := "curl -X PUT -H \"Authorization: Bearer <TOKEN>\" --data-binary @v1.0.0.zip " + origin + "/repos/mods/example.com/mymod/@v/v1.0.0"

	if hosted != want {
		t.Errorf("hosted go publish = %q, want %q", hosted, want)
	}

	for _, typ := range []string{"proxy", "group"} {
		if p := Snippets("go", origin, "mods", typ)[0].Publish; p != "" {
			t.Errorf("%s go repository is read-only but publishes %q", typ, p)
		}
	}
}

func TestGoSnippetPerRepoType(t *testing.T) {
	hosted := Snippets("go", "https://oa.example", "mods", "hosted")
	if len(hosted) != 1 || !strings.Contains(hosted[0].Configure, "GOPROXY=https://oa.example/repos/mods,direct") ||
		!strings.Contains(hosted[0].Configure, "GONOSUMDB=*") || hosted[0].Publish == "" {
		t.Fatalf("hosted go snippet: %+v", hosted)
	}

	for _, repoType := range []string{"proxy", "group"} {
		got := Snippets("go", "https://oa.example", "mods", repoType)
		if len(got) != 1 || got[0].Configure != "go env -w GOPROXY=https://oa.example/repos/mods" || got[0].Publish != "" {
			t.Fatalf("%s go snippet: %+v", repoType, got)
		}
	}
}

// TestNPMCredentialScopeFollowsTheRegistryURL: npm and pnpm send a token only to
// URLs under the scope it is stored for, so the scope must be the registry URL
// without its scheme, also when the server is published under a path prefix.
func TestNPMCredentialScopeFollowsTheRegistryURL(t *testing.T) {
	for _, tc := range []struct{ origin, registry, scope string }{
		{"https://registry.example", "https://registry.example/repos/team/", "//registry.example/repos/team/:_authToken <TOKEN>"},
		{
			"https://registry.example/artifacts", "https://registry.example/artifacts/repos/team/",
			"//registry.example/artifacts/repos/team/:_authToken <TOKEN>",
		},
		{"http://oa.local:8080/a/b", "http://oa.local:8080/a/b/repos/team/", "//oa.local:8080/a/b/repos/team/:_authToken <TOKEN>"},
	} {
		for _, s := range Snippets("npm", tc.origin, "team", "hosted") {
			if s.Client == "yarn" {
				continue
			}

			want := s.Client + " config set registry " + tc.registry + "\n" + s.Client + " config set " + tc.scope
			if s.Configure != want {
				t.Errorf("%s at %s:\n got %q\nwant %q", s.Client, tc.origin, s.Configure, want)
			}
		}
	}
}

// TestDockerLoginReadsTheTokenFromStdin: the token is never a docker argument.
func TestDockerLoginReadsTheTokenFromStdin(t *testing.T) {
	got := Snippets("docker", "https://oa.example:8443", "images", "hosted")[0].Configure
	if want := `echo "<TOKEN>" | docker login oa.example:8443 -u <USERNAME> --password-stdin`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// TestSnippetsKeepThePathPrefixAndPort renders every snippet of every format
// and repository type for an origin with a path prefix and a port: no URL may
// reach /repos/ or /v2 without the prefix. Docker and the registry-style host
// forms (terraform, composer, sbt, nix) are host-only by protocol and must
// carry host:port instead.
func TestSnippetsKeepThePathPrefixAndPort(t *testing.T) {
	const (
		prefixed = "https://registry.example:8443/artifacts"
		hostPort = "registry.example:8443"
	)

	urlRe := regexp.MustCompile(`https?://[^\s"'<>)]+`)

	for _, format := range allFormats() {
		for _, repoType := range []string{typeHosted, typeProxy, typeGroup} {
			t.Run(format+"/"+repoType, func(t *testing.T) {
				snippets := Snippets(format, prefixed, "repo1", repoType)
				if len(snippets) == 0 {
					t.Fatal("no snippets")
				}

				for _, s := range snippets {
					text := s.Configure + "\n" + s.Publish

					for _, u := range urlRe.FindAllString(text, -1) {
						if !strings.Contains(u, hostPort) {
							t.Errorf("%s: URL %q drops the host:port", s.Client, u)

							continue
						}

						if format != "docker" && !strings.Contains(u, hostPort+"/artifacts/") {
							t.Errorf("%s: URL %q drops the path prefix", s.Client, u)
						}
					}

					for _, marker := range []string{"/repos/", "/v2"} {
						for i := range len(text) {
							if !strings.HasPrefix(text[i:], marker) {
								continue
							}

							if !strings.HasSuffix(text[:i], "/artifacts") {
								t.Errorf("%s: %q at offset %d is not preceded by /artifacts:\n%s", s.Client, marker, i, text)
							}
						}
					}
				}

				if format == "docker" {
					if got := snippets[0].Configure; !strings.Contains(got, "docker login "+hostPort+" ") {
						t.Errorf("docker login does not name host:port: %s", got)
					}

					// The registry API is at the host root; the prefix leads the image name.
					if got := snippets[0].Publish; !strings.Contains(got, "docker push "+hostPort+"/artifacts/repo1:latest") {
						t.Errorf("docker image name drops the path prefix: %s", got)
					}
				}
			})
		}
	}
}

// TestEveryClientNamesWhereItsCredentialGoes: a snippet that carries a
// credential placeholder must have a credential hint, and a hint must name a
// client the format still has (a renamed client would otherwise lose its hint).
func TestEveryClientNamesWhereItsCredentialGoes(t *testing.T) {
	t.Parallel()

	for _, format := range builders.Names() {
		clients := map[string]bool{}

		for _, repoType := range []string{repotype.Hosted, repotype.Proxy, repotype.Group} {
			for _, s := range Templates(format, repoType) {
				clients[s.Client] = true

				text := s.Configure + s.Publish
				if _, ok := Credentials(
					format,
					s.Client,
				); !ok &&
					(strings.Contains(text, "<TOKEN>") || strings.Contains(text, "$OA_TOKEN")) {
					t.Errorf("%s/%s (%s) carries a credential but has no hint", format, s.Client, repoType)
				}
			}
		}

		for client, c := range credentials[format] {
			if !clients[client] {
				t.Errorf("%s: hint for %q, which is no client of the format", format, client)
			}

			if c.Note == "" || len(c.Env)+len(c.Files) == 0 {
				t.Errorf("%s/%s: a hint names no place (%+v)", format, client, c)
			}
		}
	}

	for format := range credentials {
		if _, ok := builders.Lookup(format); !ok {
			t.Errorf("hints for %q, which has no builder", format)
		}
	}
}

// sbt refuses a plain-http repository unless the resolver allows it.
func TestSBTSnippetPlainHTTP(t *testing.T) {
	const opt = "withAllowInsecureProtocol(true)"

	s := Snippets("sbt", "http://artifacts.example.com", "repo1", "hosted")[0]
	if !strings.Contains(s.Configure, opt) || !strings.Contains(s.Publish, opt) {
		t.Errorf("http snippet lacks %s: %+v", opt, s)
	}

	s = Snippets("sbt", "https://artifacts.example.com", "repo1", "hosted")[0]
	if strings.Contains(s.Configure+s.Publish, opt) {
		t.Errorf("https snippet allows plain http: %+v", s)
	}
}
