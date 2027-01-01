// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package clientsetup

// Credential says where a client keeps the credential of a repository: the
// environment variables it (or the config that references them) reads and the
// files it stores it in. It never carries a secret, only the places for one.
type Credential struct {
	// Env names the environment variables to set. A variable the client reads
	// itself is named as such; OA_TOKEN is a convention the snippet or note
	// references, since the client has no variable of its own.
	Env []string `json:"env,omitempty"`
	// Files are the client's config or credential files, project-level first.
	Files []string `json:"files,omitempty"`
	// Note is the one-line way to wire the two together.
	Note string `json:"note"`
}

// token is the environment variable of the conventions below: the clients with
// no variable of their own read the token from it through their config file.
const token = "OA_TOKEN"

// credentials are the credential hints per format and client, keyed like the
// Client of a Snippet. A client that sends no credential (it reads public
// repositories only) has no entry.
var credentials = map[string]map[string]Credential{ //nolint:gochecknoglobals // read-only table
	"npm": {
		"npm": {
			Env:   []string{"NPM_TOKEN"},
			Files: []string{".npmrc", "~/.npmrc"},
			Note:  "Write //HOST/PATH/:_authToken=${NPM_TOKEN} in .npmrc: npm substitutes the variable, so the token stays out of the file.",
		},
		"pnpm": {
			Env:   []string{"NPM_TOKEN"},
			Files: []string{".npmrc", "~/.npmrc"},
			Note:  "pnpm reads .npmrc: write //HOST/PATH/:_authToken=${NPM_TOKEN} and export NPM_TOKEN.",
		},
		"yarn": {
			Env:   []string{"YARN_NPM_AUTH_TOKEN"},
			Files: []string{".yarnrc.yml", "~/.yarnrc.yml"},
			Note:  "Yarn Berry reads npmAuthToken from YARN_NPM_AUTH_TOKEN, so the token needs no file.",
		},
	},
	"docker": {
		"docker": {
			Env:   []string{token},
			Files: []string{"~/.docker/config.json"},
			Note:  "Pipe the token to docker login --password-stdin; docker keeps it in config.json or its credential helper.",
		},
	},
	"pypi": {
		"pip": {
			Env:   []string{"PIP_INDEX_URL"},
			Files: []string{"pip.conf", "~/.config/pip/pip.conf", "~/.netrc"},
			Note:  "A private repository needs the credential in the index URL (user-info part of the URL), or in ~/.netrc.",
		},
		"twine": {
			Env:   []string{"TWINE_USERNAME", "TWINE_PASSWORD", "TWINE_REPOSITORY_URL"},
			Files: []string{"~/.pypirc"},
			Note:  "Set TWINE_PASSWORD to the token (TWINE_USERNAME to any name), or fill ~/.pypirc.",
		},
	},
	"maven": {
		"Maven": {
			Env:   []string{token},
			Files: []string{"~/.m2/settings.xml"},
			Note:  "A <server> whose id matches the repository id; its <password> may be ${env.OA_TOKEN}.",
		},
	},
	"helm": {
		"helm": {
			Env:   []string{token},
			Files: []string{"~/.config/helm/repositories.yaml"},
			Note:  "helm repo add --username oa --password \"$OA_TOKEN\" stores the credential in repositories.yaml.",
		},
	},
	"deb": {
		"apt": {
			Env:   []string{token},
			Files: []string{"/etc/apt/auth.conf.d/openartifact.conf"},
			Note:  "A private repository: a machine HOST login oa password TOKEN line in auth.conf.d (chmod 600), for HTTPS only.",
		},
	},
	"rpm": {
		"dnf / yum": {
			Env:   []string{token},
			Files: []string{"/etc/yum.repos.d/<repo>.repo"},
			Note:  "A private repository: username=oa and password=TOKEN in the .repo file (chmod 600).",
		},
	},
	"pacman": {
		"pacman": {
			Env:   []string{token},
			Files: []string{"/etc/pacman.conf", "/etc/pacman.d/mirrorlist"},
			Note: "A private repository: the credential goes in the user-info part of the Server URL; " +
				"publishing uses a Bearer header from $OA_TOKEN.",
		},
	},
	"nix": {
		"nix": {
			Env:   []string{token},
			Files: []string{"/etc/nix/netrc", "/etc/nix/nix.conf"},
			Note:  "A private repository: a netrc entry (machine HOST login oa password TOKEN) named by netrc-file in nix.conf.",
		},
	},
	"apk": {
		"apk": {
			Env:   []string{token},
			Files: []string{"/etc/apk/repositories"},
			Note:  "A private repository: the credential goes in the repository URL; publishing uses a Bearer header.",
		},
	},
	"xbps": {
		"xbps": {
			Env:   []string{token},
			Files: []string{"/etc/xbps.d/*.conf"},
			Note:  "A private repository: the credential goes in the repository URL; publishing uses a Bearer header.",
		},
	},
	"cargo": {
		"cargo": {
			Env:   []string{"CARGO_REGISTRIES_<NAME>_TOKEN"},
			Files: []string{"~/.cargo/credentials.toml", "~/.cargo/config.toml"},
			Note: "Set CARGO_REGISTRIES_<NAME>_TOKEN (the registry name upper-cased, - as _) to \"Bearer TOKEN\"," +
				" or cargo login --registry NAME.",
		},
	},
	"go": {
		"go": {
			Env:   []string{"GOPROXY"},
			Files: []string{"~/.netrc"},
			Note:  "A private repository: a ~/.netrc entry (machine HOST login oa password TOKEN), which the go command sends.",
		},
	},
	"nuget": {
		"dotnet": {
			Env:   []string{token},
			Files: []string{"NuGet.Config", "~/.nuget/NuGet/NuGet.Config"},
			Note: "dotnet nuget add source takes --username and --password; the password is encrypted on Windows only, " +
				"elsewhere pass --store-password-in-clear-text.",
		},
	},
	"rubygems": {
		"gem": {
			Env:   []string{"GEM_HOST_API_KEY"},
			Files: []string{"~/.gem/credentials", "~/.gemrc"},
			Note:  "Publishing reads the key from GEM_HOST_API_KEY (Bearer TOKEN); a private source takes https://oa:TOKEN@HOST/ as its URL.",
		},
	},
	"raw": {
		"curl": {
			Env:   []string{token},
			Files: []string{"~/.netrc"},
			Note:  "curl -u oa:\"$OA_TOKEN\", or a ~/.netrc entry used with curl -n.",
		},
	},
	"gitlfs": {
		"git-lfs": {
			Env:   []string{token},
			Files: []string{"~/.git-credentials"},
			Note:  "A git credential helper keeps the token: git credential approve stores it in ~/.git-credentials with the store helper.",
		},
	},
	"conda": {
		"conda": {
			Env:   []string{token},
			Files: []string{"~/.condarc", "~/.netrc"},
			Note:  "A private channel takes the credential in the channel URL (https://oa:TOKEN@HOST/...) or in ~/.netrc.",
		},
	},
	"cran": {
		"R": {
			Env:   []string{token},
			Files: []string{"~/.Rprofile", "~/.netrc"},
			Note:  "A private repository: the credential goes in the repository URL, or in a ~/.netrc entry.",
		},
	},
	"conan": {
		"conan": {
			Env:   []string{"CONAN_LOGIN_USERNAME", "CONAN_PASSWORD"},
			Files: []string{"~/.conan2/"},
			Note:  "conan remote login stores the token; in CI set CONAN_LOGIN_USERNAME_<REMOTE> and CONAN_PASSWORD_<REMOTE> instead.",
		},
	},
	"terraform": {
		"terraform": {
			Env:   []string{"TF_TOKEN_<host>"},
			Files: []string{"~/.terraformrc"},
			Note:  "A credentials block for the host in ~/.terraformrc, or the variable TF_TOKEN_<host> (dots as underscores).",
		},
		"OpenTofu": {
			Env:   []string{"TF_TOKEN_<host>"},
			Files: []string{"~/.tofurc"},
			Note:  "A credentials block for the host in ~/.tofurc, or the variable TF_TOKEN_<host> (dots as underscores).",
		},
	},
	"huggingface": {
		"huggingface_hub": {
			Env:   []string{"HF_TOKEN", "HF_ENDPOINT"},
			Files: []string{"~/.cache/huggingface/token"},
			Note:  "HF_TOKEN carries the token and HF_ENDPOINT the repository URL; hf auth login stores the token in the file.",
		},
	},
	"p2": {
		"Tycho (Maven)": {
			Env:   []string{token},
			Files: []string{"~/.m2/settings.xml"},
			Note:  "A <server> whose id matches the p2 repository id; its <password> may be ${env.OA_TOKEN}.",
		},
		"Eclipse IDE / p2 director": {
			Files: []string{"~/.eclipse/org.eclipse.equinox.security/secure_storage"},
			Note:  "The IDE asks for the credential on first use and keeps it in Eclipse's secure storage.",
		},
	},
	"cocoapods": {
		"CocoaPods": {
			Env:   []string{token},
			Files: []string{"~/.netrc"},
			Note:  "A private repository: a ~/.netrc entry (machine HOST login oa password TOKEN, chmod 600).",
		},
	},
	"homebrew": {
		"Homebrew": {
			Env:  []string{"HOMEBREW_DOCKER_REGISTRY_TOKEN"},
			Note: "HOMEBREW_DOCKER_REGISTRY_TOKEN carries the token for the bottles; brew sends no credentials for the package index.",
		},
	},
	"ansible": {
		"ansible-galaxy": {
			Env:   []string{"ANSIBLE_GALAXY_SERVER_<ID>_TOKEN"},
			Files: []string{"ansible.cfg", "~/.ansible.cfg"},
			Note:  "Set ANSIBLE_GALAXY_SERVER_<ID>_TOKEN (ID upper-cased) to the token instead of writing token= in ansible.cfg.",
		},
	},
	"pub": {
		"dart": {
			Env:   []string{token},
			Files: []string{"~/.config/dart/pub-tokens.json"},
			Note: "dart pub token add URL --env-var OA_TOKEN reads the token from the variable; " +
				"otherwise it prompts and stores it in pub-tokens.json.",
		},
	},
	"composer": {
		"composer": {
			Env:   []string{"COMPOSER_AUTH"},
			Files: []string{"auth.json", "~/.composer/auth.json"},
			Note:  "COMPOSER_AUTH holds the same JSON as auth.json: {\"http-basic\":{\"HOST\":{\"username\":\"token\",\"password\":\"TOKEN\"}}}.",
		},
	},
	"sbt": {
		"sbt": {
			Env:   []string{token},
			Files: []string{"~/.sbt/1.0/credentials.sbt", "~/.sbt/.credentials"},
			Note:  "Credentials(\"openartifact\", HOST, \"oa\", sys.env(\"OA_TOKEN\")) in build.sbt keeps the token out of the file.",
		},
	},
	"swift": {
		"swift": {
			Env:   []string{token},
			Files: []string{"~/.swiftpm/configuration/registries.json", "~/.netrc"},
			Note:  "swift package-registry login stores the token in the keychain (macOS) or ~/.netrc; HTTPS only.",
		},
	},
	"ivy": {
		"Ivy": {
			Env:   []string{token},
			Files: []string{"~/.ivy2/.credentials"},
			Note:  "A <credentials host=\"HOST\" realm=\"...\" username=\"oa\" passwd=\"${env.OA_TOKEN}\"/> line in ivysettings.xml.",
		},
	},
}

// Credentials returns where the client of a snippet (its Client) keeps the
// credential of a repository of the given format, false when the client has no
// hint (it needs no credential, or the format is unknown).
func Credentials(format, client string) (Credential, bool) {
	c, ok := credentials[format][client]
	return c, ok
}
