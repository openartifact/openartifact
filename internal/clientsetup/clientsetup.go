// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package clientsetup builds native client URLs and per-client configure /
// publish snippets for a repository. It is the single source of those snippets:
// the per-format builders write templates with {{placeholders}}, Snippets renders
// them for the Go callers (the MCP repository tool), and cmd/genformats writes
// the same templates into web/src/lib/clientsetup.generated.ts, which the web UI
// renders with a trivial TypeScript substituter (see render for the syntax).
// Credentials are always the literal `<USERNAME>` / `<TOKEN>` placeholders.
package clientsetup

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/openartifact/openartifact/internal/registry"
	"github.com/openartifact/openartifact/internal/repotype"
)

// Snippet is the configure/publish commands for one client tool. In a template
// (Templates) the fields carry {{placeholders}}; Snippets returns them rendered.
type Snippet struct {
	Client    string `json:"client"`
	Configure string `json:"configure"`
	Publish   string `json:"publish,omitempty"`
}

// Template placeholders. A builder writes these where the repository's real
// values go; render substitutes them.
const (
	phOrigin   = "{{origin}}"   // server origin without trailing slash
	phHost     = "{{host}}"     // host[:port] of the origin
	phHostname = "{{hostname}}" // host of the origin without the port (what sbt and netrc match credentials on)
	phRegistry = "{{registry}}" // host[:port] and any path prefix of the origin: the leading part of a docker image name
	phRepo     = "{{repo}}"     // raw repository name
	phEsc      = "{{esc}}"      // URL-path-escaped repository name
	phBase     = "{{base}}"     // native repository base URL
	phAuthBase = "{{authBase}}" // phBase with <USERNAME>:<TOKEN>@ after the scheme
	phBasePath = "{{basePath}}" // phBase without its scheme: host[:port], any path prefix of the origin and the repository path
)

// target carries the placeholders every snippet template needs, plus the
// repository type the template is built for.
type target struct {
	origin   string
	host     string
	name     string
	registry string
	repo     string
	esc      string
	base     string
	authBase string
	basePath string
	repoType string // hosted, proxy or group
}

// Repository types a template can differ by. Anything else is hosted.
const (
	typeHosted = repotype.Hosted
	typeProxy  = repotype.Proxy
	typeGroup  = repotype.Group
)

// Conditional blocks {{#http}}...{{/http}} are kept when the named condition
// holds and dropped otherwise. The only condition is "http": the origin uses
// plain http.
var (
	conditionRe = regexp.MustCompile(`(?s)\{\{#(\w+)\}\}(.*?)\{\{/\w+\}\}`)
	// placeholderRe matches the {{name}} placeholders; nothing else in a
	// template looks like one.
	placeholderRe = regexp.MustCompile(`\{\{(\w+)\}\}`)
)

// BaseTemplate returns the native base URL template of a repository for its
// format (no trailing slash): docker serves the registry API at the host root,
// isolated formats live under /repos/<format>/, the rest under /repos/.
func BaseTemplate(format string) string {
	switch {
	case format == "docker":
		return phOrigin
	case repotype.Isolated(format):
		return phOrigin + "/repos/" + format + "/" + phEsc
	default:
		return phOrigin + "/repos/" + phEsc
	}
}

// values are what the placeholders of a template stand for.
type values map[string]string

func valuesFor(format, origin, repo string) values {
	v := values{
		"origin":   origin,
		"host":     hostOf(origin),
		"hostname": hostnameOf(origin),
		"registry": registryOf(origin),
		"repo":     repo,
		"esc":      url.PathEscape(repo),
	}
	v["base"] = render(BaseTemplate(format), v)
	v["authBase"] = authBaseOf(v["base"])
	v["basePath"] = basePathOf(v["base"])

	return v
}

// authBaseOf puts the credential placeholders after the scheme of a URL.
func authBaseOf(base string) string {
	if i := strings.Index(base, "://"); i >= 0 {
		return base[:i+3] + "<USERNAME>:<TOKEN>@" + base[i+3:]
	}

	return base
}

// basePathOf is a URL without its scheme: what npm scopes a credential to
// ("//host/path/:_authToken"). It keeps a path prefix of the origin, which the
// host alone would drop.
func basePathOf(base string) string {
	if _, rest, ok := strings.Cut(base, "://"); ok {
		return rest
	}

	return base
}

// render substitutes a template: conditional blocks first, then each
// {{placeholder}} in one pass, so substituted values are never rescanned. The
// web renderer in web/src/lib/installCommands.ts implements the same two steps.
func render(tmpl string, v values) string {
	plain := strings.HasPrefix(v["origin"], "http://")

	tmpl = conditionRe.ReplaceAllStringFunc(tmpl, func(m string) string {
		sub := conditionRe.FindStringSubmatch(m)
		if sub[1] == "http" && plain {
			return sub[2]
		}

		return ""
	})

	return placeholderRe.ReplaceAllStringFunc(tmpl, func(m string) string {
		return v[m[2:len(m)-2]]
	})
}

// RepoBaseURL returns the native base URL of a repository for its format (no
// trailing slash). origin must not end in a slash.
func RepoBaseURL(format, origin, repo string) string {
	return render(BaseTemplate(format), values{"origin": origin, "esc": url.PathEscape(repo)})
}

// Templates returns the unrendered snippets of a format for a repository type
// ("hosted", "proxy" or "group"; anything else is hosted). Unknown formats
// return a single bare-URL entry.
func Templates(format, repoType string) []Snippet {
	if repoType != typeProxy && repoType != typeGroup {
		repoType = typeHosted
	}

	c := target{
		origin:   phOrigin,
		host:     phHost,
		name:     phHostname,
		registry: phRegistry,
		repo:     phRepo,
		esc:      phEsc,
		base:     phBase,
		authBase: phAuthBase,
		basePath: phBasePath,
		repoType: repoType,
	}

	if build, ok := builders.Lookup(format); ok {
		return build(c)
	}

	return []Snippet{{Client: "URL", Configure: phBase + "/"}}
}

// Snippets returns the configure/publish snippets for a repository of the
// given format and type ("hosted", "proxy" or "group"; "" is hosted). Unknown
// formats return a single bare-URL entry.
func Snippets(format, origin, repo, repoType string) []Snippet {
	v := valuesFor(format, strings.TrimRight(origin, "/"), repo)

	out := Templates(format, repoType)
	for i, s := range out {
		out[i] = Snippet{Client: s.Client, Configure: render(s.Configure, v), Publish: render(s.Publish, v)}
	}

	return out
}

func hostOf(origin string) string {
	if u, err := url.Parse(origin); err == nil && u.Host != "" {
		return u.Host
	}

	origin = strings.TrimPrefix(origin, "https://")

	return strings.TrimPrefix(origin, "http://")
}

// registryOf is origin without its scheme: host[:port] followed by any path
// prefix. A docker client talks to /v2/ at the host root and sends the prefix
// as the leading part of the image name, which the server strips again.
func registryOf(origin string) string {
	if _, rest, ok := strings.Cut(origin, "://"); ok {
		return strings.TrimRight(rest, "/")
	}

	return strings.TrimRight(origin, "/")
}

// hostnameOf is the host of origin without its port, as java.net.URL.getHost
// reports it (an IPv6 literal keeps its brackets).
func hostnameOf(origin string) string {
	if u, err := url.Parse(origin); err == nil && u.Hostname() != "" {
		h := u.Hostname()
		if strings.Contains(h, ":") {
			h = "[" + h + "]"
		}

		return h
	}

	host := hostOf(origin)
	if i := strings.LastIndex(host, ":"); i >= 0 && !strings.Contains(host[i:], "]") {
		return host[:i]
	}

	return host
}

var builders registry.Registry[Builder] //nolint:gochecknoglobals // the format builder table, filled by Register at startup

// Builder writes the snippet templates of one format for a target. The
// per-format builders (NPMBuilder, DockerBuilder, ...) are registered by the
// format plugin through Register; a format with no builder gets the bare-URL
// fallback of Templates.
type Builder func(target) []Snippet

// Register adds the snippet builder of a format. It panics when the format is
// registered twice.
func Register(format string, b Builder) {
	builders.Register(format, b)
}

// NPMBuilder is the snippet builder of the npm format.
func NPMBuilder(c target) []Snippet {
	// The scope is the registry URL without its scheme, so it also matches when
	// the server is published under a path prefix.
	auth := fmt.Sprintf("//%s/:_authToken <TOKEN>", c.basePath)

	return []Snippet{
		{
			Client:    "npm",
			Configure: fmt.Sprintf("npm config set registry %s/\nnpm config set %s", c.base, auth),
			Publish:   fmt.Sprintf("npm publish --registry %s/", c.base),
		},
		{
			Client:    "pnpm",
			Configure: fmt.Sprintf("pnpm config set registry %s/\npnpm config set %s", c.base, auth),
			Publish:   fmt.Sprintf("pnpm publish --registry %s/", c.base),
		},
		{
			Client:    "yarn",
			Configure: fmt.Sprintf("yarn config set npmRegistryServer %s/\nyarn config set npmAuthToken <TOKEN>", c.base),
			Publish:   "yarn npm publish",
		},
	}
}

// DockerBuilder is the snippet builder of the docker format.
func DockerBuilder(c target) []Snippet {
	return []Snippet{{
		Client: "docker",
		// --password-stdin keeps the token out of the process arguments (docker warns about -p).
		Configure: fmt.Sprintf("echo \"<TOKEN>\" | docker login %s -u <USERNAME> --password-stdin", c.host),
		Publish: fmt.Sprintf("docker tag my-image:latest %[1]s/%[2]s:latest\ndocker push %[1]s/%[2]s:latest",
			c.registry, c.repo),
	}}
}

// PyPIBuilder is the snippet builder of the pypi format.
func PyPIBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client:    "pip",
			Configure: fmt.Sprintf("pip config set global.index-url %s/simple/", c.base),
		},
		{
			Client: "twine",
			Configure: fmt.Sprintf(
				"# ~/.pypirc\n[distutils]\nindex-servers = openartifact\n\n[openartifact]\n"+
					"repository = %s/legacy/\nusername = <USERNAME>\npassword = <TOKEN>",
				c.base,
			),
			Publish: "twine upload --repository openartifact dist/*",
		},
	}
}

// MavenBuilder is the snippet builder of the maven format.
func MavenBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client: "Maven",
			Configure: fmt.Sprintf(
				"<!-- ~/.m2/settings.xml -->\n<settings>\n  <servers>\n    <server>\n      <id>%s</id>\n"+
					"      <username><USERNAME></username>\n      <password><TOKEN></password>\n"+
					"    </server>\n  </servers>\n</settings>",
				c.repo,
			),
			Publish: fmt.Sprintf("mvn deploy -DaltDeploymentRepository=%s::default::%s", c.repo, c.base),
		},
	}
}

// HelmBuilder is the snippet builder of the helm format.
func HelmBuilder(c target) []Snippet {
	return []Snippet{{
		Client:    "helm",
		Configure: fmt.Sprintf("helm repo add %s %s --username <USERNAME> --password <TOKEN>\nhelm repo update", c.repo, c.base),
		Publish:   fmt.Sprintf("curl -u <USERNAME>:<TOKEN> --data-binary @my-chart-0.1.0.tgz %s/charts", c.base),
	}}
}

// DebBuilder is the snippet builder of the deb format.
func DebBuilder(c target) []Snippet {
	if c.repoType == typeProxy {
		return debProxySnippets(c)
	}

	return []Snippet{
		{
			Client: "apt",
			Configure: fmt.Sprintf(
				debPrivateNote+
					"curl -fsSL %[1]s/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/%[2]s.gpg\n"+
					"echo \"deb [signed-by=/etc/apt/keyrings/%[2]s.gpg] %[1]s stable main\" | "+
					"sudo tee /etc/apt/sources.list.d/%[2]s.list\nsudo apt update",
				c.base,
				c.repo,
			),
			Publish: fmt.Sprintf(
				"curl -u <USERNAME>:<TOKEN> -F file=@my-package_1.0_amd64.deb -F distribution=stable -F component=main %s/api/v1/repositories/%s/debs",
				c.origin,
				c.esc,
			),
		},
	}
}

// debPrivateNote tells how to fetch the key of a private repository: without a
// login curl gets a 401 and gpg reports "no valid OpenPGP data found".
const debPrivateNote = "# private repository: add -u <USERNAME>:<TOKEN> to curl, and for apt put\n" +
	"# \"machine %[1]s/ login <USERNAME> password <TOKEN>\" in /etc/apt/auth.conf.d/%[2]s.conf\n"

// debProxySnippets points apt at a proxy repository. Its indexes keep the
// upstream's signature, so public.key is the upstream's key and the suite and
// components are the upstream's. There is nothing to publish.
func debProxySnippets(c target) []Snippet {
	return []Snippet{{
		Client: "apt",
		Configure: fmt.Sprintf(
			"# the upstream's signatures are kept: public.key holds the upstream's keys, once the repository has its signing key URLs set\n"+
				"# a Debian or Ubuntu mirror needs no key download: use signed-by=/usr/share/keyrings/debian-archive-keyring.gpg\n"+
				"# (or ubuntu-archive-keyring.gpg) below\n"+
				debPrivateNote+
				"curl -fsSL %[1]s/public.key | sudo gpg --dearmor -o /etc/apt/keyrings/%[2]s.gpg\n"+
				"# replace stable and main with the suite and components of the upstream\n"+
				"echo \"deb [signed-by=/etc/apt/keyrings/%[2]s.gpg] %[1]s stable main\" | "+
				"sudo tee /etc/apt/sources.list.d/%[2]s.list\nsudo apt update",
			c.base,
			c.repo,
		),
	}}
}

// RPMBuilder is the snippet builder of the rpm format.
func RPMBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client: "dnf / yum",
			Configure: fmt.Sprintf(
				"# /etc/yum.repos.d/%[1]s.repo\n[%[1]s]\nname=%[1]s\nbaseurl=%[2]s\nenabled=1\nrepo_gpgcheck=1\ngpgkey=%[2]s/public.key",
				c.repo,
				c.base,
			),
			Publish: fmt.Sprintf("curl -u <USERNAME>:<TOKEN> -F file=@my-package-1.0.x86_64.rpm %s/api/v1/repositories/%s/packages",
				c.origin, c.esc),
		},
	}
}

// PacmanBuilder configures /etc/pacman.conf, trusts the repository key and
// publishes a package (and optionally its detached signature) with a token PUT.
// A group is read-only: it has nothing to publish, and its packages keep the
// signatures of the members that hold them.
func PacmanBuilder(c target) []Snippet {
	if c.repoType == "proxy" {
		return pacmanProxySnippets(c)
	}

	key := c.base + "/public.key"
	pkg := "my-package-1.0-1-x86_64.pkg.tar.zst"
	put := func(file string) string {
		return fmt.Sprintf("curl -fsS -H \"Authorization: Bearer $OA_TOKEN\" -T %[1]s %[2]s/os/x86_64/%[1]s", file, c.base)
	}

	configure := fmt.Sprintf("# /etc/pacman.conf\n[%s]\nSigLevel = Required\nServer = %s/os/$arch", c.repo, c.base) +
		"\n\n# private repository: Server = https://<USER>:<TOKEN>@" + c.basePath + "/os/$arch" +
		"\n\n# trust the repository key\ncurl -fsSL " + key + " | sudo pacman-key --add -" +
		"\nsudo pacman-key --lsign-key $(curl -fsSL " + key +
		" | gpg --show-keys --with-colons | awk -F: '/^fpr/{print $10; exit}')"

	if c.repoType == "group" {
		return []Snippet{{
			Client: "pacman",
			Configure: configure + "\n\n# packages keep the signatures of the members that hold them: trust each hosted member's key" +
				" too (it is the group's when they share the active key), for example\n# curl -fsSL " + c.origin + "/repos/<member>/public.key" +
				" | sudo pacman-key --add -",
		}}
	}

	return []Snippet{{
		Client:    "pacman",
		Configure: configure,
		Publish:   put(pkg) + "\n\n# optional detached signature\n" + put(pkg+".sig"),
	}}
}

// nixUpstreamKey is the public key of cache.nixos.org, the default upstream of
// a nix proxy repository. A proxy passes the upstream's signatures through, so
// that is the key clients must trust.
const nixUpstreamKey = "cache.nixos.org-1:6NCHdD59X431o0gWypbMrAURkbJ16ZPMQFGspcDShjY="

// NixBuilder configures a Nix client to substitute from, and `nix copy` to,
// a hosted binary cache. The netrc carries the token of a private repository
// for reads and for uploads; netrc matches the host name without the port. A
// proxy and a group are read-only: a proxy serves the upstream's signatures, a
// group signs what its hosted members serve with its own key and passes proxy
// members' narinfo through untouched.
func NixBuilder(c target) []Snippet {
	key := c.base + "/public.key"
	trusted := "$(curl -fsS " + key + ")"

	switch c.repoType {
	case "proxy":
		trusted = nixUpstreamKey + "  # the upstream's key (cache.nixos.org by default): use the key of your upstream cache"
	case "group":
		trusted = "$(curl -fsS " + key + ")  # the group's key, for narinfo its hosted members serve" +
			"\n#   also trust the upstream's key when the group has proxy members, for example " + nixUpstreamKey
	}

	configure := "# /etc/nix/nix.conf\nextra-substituters = " + c.base +
		"\nextra-trusted-public-keys = " + trusted +
		"\n\n# private repository: a netrc file with the token\n# /etc/nix/netrc\nmachine " + c.name + " login oa password <TOKEN>" +
		"\n# and in /etc/nix/nix.conf\nnetrc-file = /etc/nix/netrc" +
		"\n\n# one-off, without editing nix.conf\nnix build --substituters " + c.base + " --option require-sigs true /nix/store/HASH-NAME"

	snippet := Snippet{Client: "nix", Configure: configure}
	if c.repoType != "proxy" && c.repoType != "group" {
		snippet.Publish = "nix copy --to '" + c.base + "' /nix/store/HASH-NAME"
	}

	return []Snippet{snippet}
}

// pacmanProxySnippets points pacman at a proxy repository, which mirrors an
// Arch mirror root: paths pass through, so the server line carries the
// $repo/os/$arch layout. Signatures are the upstream's (archlinux-keyring), so
// there is no key to import from this server and nothing to publish.
func pacmanProxySnippets(c target) []Snippet {
	return []Snippet{{
		Client: "pacman",
		Configure: "# top of /etc/pacman.d/mirrorlist\nServer = " + c.base + "/$repo/os/$arch" +
			"\n\n# private repository: Server = https://<USER>:<TOKEN>@" + c.basePath + "/$repo/os/$arch" +
			"\n\nsudo pacman -Syu",
	}}
}

// APKBuilder is the snippet builder of the apk format.
func APKBuilder(c target) []Snippet {
	if c.repoType == "proxy" {
		// The index keeps the upstream's signature, so no key comes from this
		// server: the client verifies it with the keys it already trusts.
		return []Snippet{{
			Client: "apk",
			Configure: fmt.Sprintf(
				"# the mirror's own signatures are kept: Alpine's keys (alpine-keys) are already installed in official images\n"+
					"# private repository: put the credentials in the URL, %[2]s/v3.20/main\n"+
					"echo \"%[1]s/v3.20/main\" >> /etc/apk/repositories\n"+
					"echo \"%[1]s/v3.20/community\" >> /etc/apk/repositories\napk update\napk add PACKAGE",
				c.base, c.authBase,
			),
		}}
	}

	if c.repoType == "group" {
		// Read-only: the merged indexes are signed with the group's own key,
		// not its members'.
		return []Snippet{{
			Client: "apk",
			Configure: fmt.Sprintf(
				"# the group signs its indexes with its own key, not its members'\n"+
					"# private repository: put the credentials in the URL, %[3]s/v3.20/main, "+
					"and send the token as a bearer header when fetching the key\n"+
					"wget --header \"Authorization: Bearer <TOKEN>\" -O /etc/apk/keys/openartifact-%[2]s.rsa.pub %[1]s/public.key\n"+
					"echo \"%[1]s/v3.20/main\" >> /etc/apk/repositories\napk update\napk add PACKAGE",
				c.base, c.repo, c.authBase,
			),
		}}
	}

	return []Snippet{{
		Client: "apk",
		Configure: fmt.Sprintf(
			"# private repository: put the credentials in the URL, %[3]s/v3.20/main, "+
				"and send the token as a bearer header when fetching the key\n"+
				"wget --header \"Authorization: Bearer <TOKEN>\" -O /etc/apk/keys/openartifact-%[2]s.rsa.pub %[1]s/public.key\n"+
				"echo \"%[1]s/v3.20/main\" >> /etc/apk/repositories\napk update\napk add PACKAGE",
			c.base, c.repo, c.authBase,
		),
		Publish: fmt.Sprintf(
			"curl -T my-pkg-1.0-r0.apk -H \"Authorization: Bearer <TOKEN>\" %[1]s/v3.20/main/x86_64/my-pkg-1.0-r0.apk\n\n"+
				"# or through the REST API\n"+
				"curl -H \"Authorization: Bearer <TOKEN>\" -F file=@my-pkg-1.0-r0.apk -F branch=v3.20 -F repo=main "+
				"%[2]s/api/v1/repositories/%[3]s/apks",
			c.base, c.origin, c.esc,
		),
	}}
}

// CargoBuilder is the snippet builder of the cargo format.
func CargoBuilder(c target) []Snippet {
	return []Snippet{{
		Client: "cargo",
		Configure: fmt.Sprintf("# ~/.cargo/config.toml\n[registries.%s]\nindex = \"sparse+%s/index/\"\ntoken = \"Bearer <TOKEN>\"",
			c.repo, c.base),
		Publish: "cargo publish --registry " + c.repo,
	}}
}

// GoBuilder is the snippet builder of the go format.
// Go has no publish command: a hosted repository takes the module zip by PUT,
// the version being the last path element without a .zip suffix. Proxy and
// group repositories are read-only: they carry no publish hint and no
// GONOSUMDB, which suits private modules only.
func GoBuilder(c target) []Snippet {
	if c.repoType == "proxy" || c.repoType == "group" {
		// A read-only repository stands in for the public proxy: no ",direct"
		// fallback that would bypass it, and GOSUMDB keeps verifying what the
		// client receives.
		return []Snippet{{Client: "go", Configure: "go env -w GOPROXY=" + c.base}}
	}

	return []Snippet{{
		Client:    "go",
		Configure: fmt.Sprintf("go env -w GOPROXY=%s,direct\ngo env -w GONOSUMDB=*", c.base),
		Publish: fmt.Sprintf(
			"curl -X PUT -H \"Authorization: Bearer <TOKEN>\" --data-binary @v1.0.0.zip %s/example.com/mymod/@v/v1.0.0", c.base),
	}}
}

// NuGetBuilder is the snippet builder of the nuget format.
func NuGetBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client: "dotnet",
			Configure: fmt.Sprintf(
				"dotnet nuget add source %s/v3/index.json --name %s --username <USERNAME> --password <TOKEN> --store-password-in-clear-text",
				c.base,
				c.repo,
			),
			Publish: fmt.Sprintf("dotnet nuget push my-package.1.0.0.nupkg --source %s --api-key <TOKEN>", c.repo),
		},
	}
}

// RubyGemsBuilder is the snippet builder of the rubygems format.
func RubyGemsBuilder(c target) []Snippet {
	return []Snippet{{
		Client:    "gem",
		Configure: fmt.Sprintf("gem sources --add %s/", c.base),
		Publish:   "GEM_HOST_API_KEY=\"Bearer <TOKEN>\" gem push my-gem-1.0.0.gem --host " + c.base,
	}}
}

// RawBuilder is the snippet builder of the raw format.
func RawBuilder(c target) []Snippet {
	return []Snippet{{
		Client:    "curl",
		Configure: fmt.Sprintf("curl -fO %s/path/to/file.bin", c.base),
		Publish:   fmt.Sprintf("curl -u <USERNAME>:<TOKEN> -T file.bin %s/path/to/file.bin", c.base),
	}}
}

// GitLFSBuilder is the snippet builder of the gitlfs format. Credentials go
// through git's credential helper, never into lfs.url, so a committed
// .lfsconfig carries no secret. The format is hosted only.
func GitLFSBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client: "git-lfs",
			Configure: fmt.Sprintf(
				"# once per machine: a credential helper that remembers the token\ngit config --global credential.helper store"+
					"\ngit credential approve <<EOF\nurl=%[1]s\nusername=<USERNAME>\npassword=<TOKEN>\n\nEOF"+
					"\n\n# in the repository\ngit lfs install\ngit config lfs.url %[1]s"+
					"\n# or commit it for everyone\ngit config -f .lfsconfig lfs.url %[1]s"+
					"\ngit lfs track \"*.bin\"\ngit add .gitattributes",
				c.base,
			),
			Publish: "git add big.bin && git commit -m \"add big.bin\" && git push origin main  # the objects go to lfs.url, the commits to origin",
		},
	}
}

// CondaBuilder is the snippet builder of the conda format.
func CondaBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client:    "conda",
			Configure: "conda config --add channels " + c.base,
			Publish: fmt.Sprintf(
				"curl -u <USERNAME>:<TOKEN> -H \"X-Filename: my-package-1.0-0.conda\" --data-binary @my-package-1.0-0.conda %s/linux-64",
				c.base,
			),
		},
	}
}

// CRANBuilder is the snippet builder of the cran format: R reads the repository
// through options(repos), install.packages and the PACKAGES indexes it serves.
// Proxy and group repositories are read-only, so they carry no publish hint.
func CRANBuilder(c target) []Snippet {
	publish := fmt.Sprintf(
		"R CMD build mypackage\ncurl -u <USERNAME>:<TOKEN> -T mypackage_1.0.0.tar.gz %[1]s/src/contrib/mypackage_1.0.0.tar.gz"+
			"\n\n# a Windows binary package (R CMD INSTALL --build), for R 4.5\n"+
			"curl -u <USERNAME>:<TOKEN> -T mypackage_1.0.0.zip %[1]s/bin/windows/contrib/4.5/mypackage_1.0.0.zip",
		c.base,
	)
	if c.repoType == typeProxy || c.repoType == typeGroup {
		publish = "" // proxy and group repositories are read-only
	}

	return []Snippet{{
		Client: "R",
		Configure: fmt.Sprintf(
			"# ~/.Rprofile (or Rprofile.site)\noptions(repos = c(oa = \"%s\"))"+
				"\n\n# a private repository: credentials in the URL (or a ~/.netrc entry)\noptions(repos = c(oa = \"%s\"))"+
				"\n\n# install\ninstall.packages(\"mypackage\")",
			c.base, c.authBase,
		),
		Publish: publish,
	}}
}

// ConanBuilder is the snippet builder of the conan format.
func ConanBuilder(c target) []Snippet {
	return []Snippet{{
		Client:    "conan",
		Configure: fmt.Sprintf("conan remote add %[1]s %[2]s\nconan remote login %[1]s <USERNAME> -p <TOKEN>", c.repo, c.base),
		Publish:   fmt.Sprintf("conan upload \"my-lib/1.0\" -r %s --confirm", c.repo),
	}}
}

// TerraformBuilder configures both terraform and OpenTofu: the registry
// namespace is the repository name, and the publish API is OpenArtifact's own
// (no upstream protocol exists for uploads).
func TerraformBuilder(c target) []Snippet {
	const note = "# terraform and tofu need HTTPS and a hostname with a dot"

	usage := fmt.Sprintf(
		"\n\n# modules from this repository\nmodule \"x\" {\n  source  = \"%[1]s/%[2]s/NAME/SYSTEM\"\n  version = \"1.0.0\"\n}"+
			"\n\n# provider\nterraform {\n  required_providers {\n    TYPE = {\n      source  = \"%[1]s/%[2]s/TYPE\"\n"+
			"      version = \"1.0.0\"\n    }\n  }\n}",
		c.host, c.repo,
	)
	creds := func(file string) string {
		return fmt.Sprintf("%s\n# %s\ncredentials \"%s\" {\n  token = \"<TOKEN>\"\n}", note, file, c.host)
	}
	api := c.base + "/_api"
	publish := fmt.Sprintf(
		"# module archive (.tar.gz or .zip)\n"+
			"curl -X PUT -H \"Authorization: Bearer <TOKEN>\" --data-binary @module.tar.gz %[1]s/modules/NAME/SYSTEM/1.0.0"+
			"\n\n# provider zip, one per platform\n"+
			"curl -X PUT -H \"Authorization: Bearer <TOKEN>\" --data-binary @provider.zip %[1]s/providers/TYPE/1.0.0/linux/amd64",
		api,
	)

	return []Snippet{
		{Client: "terraform", Configure: creds("~/.terraformrc") + usage, Publish: publish},
		{Client: "OpenTofu", Configure: creds("~/.tofurc") + usage, Publish: publish},
	}
}

// HuggingFaceBuilder configures the huggingface_hub client (hf CLI, Python,
// transformers) through HF_ENDPOINT. The format is proxy and group only, so the
// same read-only snippet serves every repository type and none publishes.
func HuggingFaceBuilder(c target) []Snippet {
	return []Snippet{{
		Client: "huggingface_hub",
		Configure: fmt.Sprintf(
			"# environment\nexport HF_ENDPOINT=%s\nexport HF_TOKEN=<TOKEN>"+
				"\n# large files are fetched completely before the first byte is sent\nexport HF_HUB_DOWNLOAD_TIMEOUT=600"+
				"\n\n# hf CLI\nhf download ORG/MODEL\nhf download ORG/NAME --repo-type dataset"+
				"\n\n# Python\nfrom huggingface_hub import snapshot_download\nsnapshot_download(\"ORG/MODEL\")"+
				"\n\nfrom transformers import AutoModel\nAutoModel.from_pretrained(\"ORG/MODEL\")",
			c.base,
		),
	}}
}

// P2Builder configures Eclipse p2 clients (Tycho builds, the Eclipse IDE, the
// p2 director) with the repository as an update site. The format is proxy only,
// so no snippet publishes. Tycho matches the settings.xml server entry by the
// repository id; the update site URL ends in a slash.
func P2Builder(c target) []Snippet {
	return []Snippet{
		{
			Client: "Tycho (Maven)",
			Configure: fmt.Sprintf(
				"<!-- pom.xml -->\n<repositories>\n  <repository>\n    <id>%[1]s</id>\n    <layout>p2</layout>\n"+
					"    <url>%[2]s/</url>\n  </repository>\n</repositories>"+
					"\n\n<!-- ~/.m2/settings.xml -->\n<settings>\n  <servers>\n    <server>\n      <id>%[1]s</id>\n"+
					"      <username><USERNAME></username>\n      <password><TOKEN></password>\n"+
					"    </server>\n  </servers>\n</settings>",
				c.repo, c.base,
			),
		},
		{
			Client: "Eclipse IDE / p2 director",
			Configure: fmt.Sprintf(
				"# Help > Install New Software > Add... > Location\n%[1]s/"+
					"\n\n# command line\neclipse -nosplash -application org.eclipse.equinox.p2.director \\\n"+
					"  -repository %[1]s/ -installIU org.example.feature.feature.group",
				c.base,
			),
		},
	}
}

// CocoaPodsBuilder configures CocoaPods against the repository root, which is a
// CDN spec repository. The format is proxy-only, so the read-only snippet
// carries no publish hint. CocoaPods sends credentials from ~/.netrc (matched on
// the host name without the port), both for the CDN and for the archives.
func CocoaPodsBuilder(c target) []Snippet {
	return []Snippet{{
		Client: "CocoaPods",
		Configure: fmt.Sprintf(
			"# Podfile\nsource '%[1]s'\n\n# or register it once for every project\npod repo add-cdn openartifact %[1]s"+
				"\n\n# private repository: ~/.netrc (chmod 600)\nmachine %[2]s login oa password <TOKEN>"+
				"\n\n# install\npod install",
			c.base, c.name,
		),
	}}
}

// AnsibleBuilder configures ansible-galaxy against the Galaxy v3 API rooted at
// the repository's /api/ path. Galaxy sends the API token as `Token <token>`.
// Proxy and group repositories are read-only, so they carry no publish hint.
func AnsibleBuilder(c target) []Snippet {
	api := c.base + "/api/"

	publish := "ansible-galaxy collection publish NAMESPACE-NAME-VERSION.tar.gz --server openartifact"
	if c.repoType == "proxy" || c.repoType == "group" {
		publish = "" // proxy and group repositories are read-only
	}

	return []Snippet{{
		Client: "ansible-galaxy",
		Configure: fmt.Sprintf(
			"# ansible.cfg\n[galaxy]\nserver_list = openartifact\n\n[galaxy_server.openartifact]\nurl = %s\ntoken = <TOKEN>"+
				"\n\n# install\nansible-galaxy collection install NAMESPACE.NAME --server openartifact"+
				"\n\n# requirements.yml\ncollections:\n  - name: NAMESPACE.NAME\n    version: 1.0.0\n    source: %s",
			api, api,
		),
		Publish: publish,
	}}
}

// PubBuilder configures the Dart and Flutter pub client against the repository
// root, which is the hosted URL: pub serves /api/packages/... below it. The
// client stores bearer tokens per hosted URL and only sends them over https (or
// to localhost). Proxy and group repositories are read-only, so they carry no
// publish hint.
func PubBuilder(c target) []Snippet {
	publish := "dart pub publish --server " + c.base
	if c.repoType == "proxy" || c.repoType == "group" {
		publish = "" // proxy and group repositories are read-only
	}

	return []Snippet{{
		Client: "dart",
		Configure: fmt.Sprintf(
			"# token: paste <TOKEN> when prompted\ndart pub token add %[1]s"+
				"\n\n# resolve against this repository for every package\nexport PUB_HOSTED_URL=%[1]s"+
				"\n\n# or per dependency, in pubspec.yaml\ndependencies:\n  NAME:\n    hosted: %[1]s\n    version: ^1.0.0"+
				"\n\n# install\ndart pub get",
			c.base,
		),
		Publish: publish,
	}}
}

// ComposerBuilder configures Composer against the repository root, which
// serves packages.json. Composer matches http-basic credentials by host name
// plus the port when the URL names one, and refuses plain http unless
// secure-http is disabled.
// Proxy and group repositories are read-only, so they carry no publish hint.
func ComposerBuilder(c target) []Snippet {
	publish := "curl -T vendor-name-1.0.0.zip -H \"Authorization: Bearer <TOKEN>\" " + c.base + "/packages/upload/vendor/name/1.0.0"
	if c.repoType == "proxy" || c.repoType == "group" {
		publish = "" // proxy and group repositories are read-only
	}

	// secure-http only needs turning off for a plain-http origin.
	configure := fmt.Sprintf(
		"# composer.json\n{\n  \"repositories\": [{\"type\": \"composer\", \"url\": \"%[1]s\"}]\n}"+
			"\n\n# or from the command line\ncomposer config repositories.openartifact composer %[1]s",
		c.base,
	)
	configure += "{{#http}}\ncomposer config secure-http false{{/http}}"

	configure += fmt.Sprintf(
		"\n\n# auth (or auth.json: {\"http-basic\": {\"%[1]s\": {\"username\": \"token\", \"password\": \"<TOKEN>\"}}})"+
			"\ncomposer config http-basic.%[1]s token <TOKEN>\n\n# install\ncomposer require vendor/name",
		c.host,
	)

	return []Snippet{{Client: "composer", Configure: configure, Publish: publish}}
}

// SBTBuilder is the snippet builder of the sbt format.
func SBTBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client: "sbt",
			Configure: fmt.Sprintf(
				// sbt refuses a plain-http repository unless the resolver allows it.
				"// build.sbt\nresolvers += {{#http}}({{/http}}\"%[1]s\" at \"%[2]s\"{{#http}}).withAllowInsecureProtocol(true){{/http}}\n"+
					"credentials += Credentials(\"openartifact\", \"%[3]s\", \"<USERNAME>\", \"<TOKEN>\")",
				c.repo,
				c.base,
				c.name,
			),
			Publish: fmt.Sprintf(
				"ThisBuild / publishTo := Some({{#http}}({{/http}}\"%s\" at \"%s\"{{#http}}).withAllowInsecureProtocol(true){{/http}})\n"+
					"// then: sbt publish", c.repo, c.base),
		},
	}
}

// SwiftBuilder configures SwiftPM against the registry URL of the repository.
// `login` takes the login URL (the registry URL plus /login). SwiftPM sends no
// credentials over plain http and `login` refuses such a URL, so a plain-http
// origin gets --allow-insecure-http (enough for a public repository) and a
// note that a private one needs https. Proxy and group repositories are
// read-only: no publish hint.
func SwiftBuilder(c target) []Snippet {
	publish := "swift package-registry publish SCOPE.NAME 1.0.0 --url " + c.base + "{{#http}} --allow-insecure-http{{/http}}"
	if c.repoType == "proxy" || c.repoType == "group" {
		publish = "" // proxy and group repositories are read-only
	}

	configure := "swift package-registry set " + c.base + "{{#http}} --allow-insecure-http{{/http}}" +
		"\nswift package-registry login " + c.base + "/login --token <TOKEN>" +
		"{{#http}}\n# SwiftPM sends no credentials over plain http: a private repository needs HTTPS{{/http}}" +
		"\n\n# Package.swift\n.package(id: \"SCOPE.NAME\", from: \"1.0.0\")" +
		"\n\n# resolve\nswift package resolve"

	return []Snippet{{Client: "swift", Configure: configure, Publish: publish}}
}

// XbpsBuilder is the snippet builder of the xbps format.
func XbpsBuilder(c target) []Snippet {
	file := fmt.Sprintf("/etc/xbps.d/10-openartifact-%s.conf", c.repo)
	conf := fmt.Sprintf("echo \"repository=%s\" > %s\n", c.base, file) +
		"# private repository: put the credentials in the URL, in a file only root can read\n" +
		fmt.Sprintf("# install -m 600 /dev/null %[1]s && echo \"repository=%[2]s\" > %[1]s\n", file, c.authBase)
	trust := "xbps-install -S    # asks once to trust the repository key; in a script: yes | xbps-install -S\nxbps-install PACKAGE"

	if c.repoType == "proxy" {
		// The index keeps the upstream's signature, so no key comes from this
		// server: the client verifies it with the keys it already trusts.
		trust = "# the mirror's own signatures are kept: Void's keys are already installed in official images\n" +
			"xbps-install -S\nxbps-install PACKAGE"
	}

	publish := fmt.Sprintf(
		"curl -H \"Authorization: Bearer <TOKEN>\" -T NAME-1.0_1.x86_64.xbps %s/NAME-1.0_1.x86_64.xbps", c.base)
	if c.repoType == "proxy" {
		publish = "" // proxy repositories are read-only
	}

	return []Snippet{{Client: "xbps", Configure: conf + trust, Publish: publish}}
}

// IvyBuilder is the snippet builder of the ivy format.
func IvyBuilder(c target) []Snippet {
	return []Snippet{
		{
			Client:    "Ivy",
			Configure: fmt.Sprintf("<ibiblio name=\"%s\" m2compatible=\"true\" root=\"%s\"/>", c.repo, c.base),
			Publish: fmt.Sprintf(
				"<ivy:publish resolver=\"%s\" pubrevision=\"1.0\" overwrite=\"true\">\n"+
					"  <artifacts pattern=\"dist/[artifact]-[revision].[ext]\"/>\n</ivy:publish>",
				c.repo,
			),
		},
	}
}
