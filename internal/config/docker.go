// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"strings"
)

var (
	// hostNameRe is a lower-case DNS name: dot-separated labels, no port,
	// scheme, path or trailing dot.
	hostNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	// repositoryNameRe is what the repositories API accepts as a name.
	repositoryNameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)

	errDockerHostname    = errors.New("docker.hostnames: not a lower-case host name (no scheme, port or path)")
	errDockerHostRepo    = errors.New("docker.hostnames: not a repository name")
	errDockerHostBaseURL = errors.New("docker.hostnames: the host of BASE_URL cannot be mapped to a repository")
)

// maxHostNameLen is the longest DNS name.
const maxHostNameLen = 253

// DockerConfig configures the docker registry.
type DockerConfig struct {
	// Hostnames maps a host name to a docker repository served at the root of
	// that host: there /v2/<image> means /v2/<repository>/<image>. TLS and DNS
	// for the host are the operator's task. Empty by default.
	Hostnames map[string]string `yaml:"hostnames"`
}

func (c *Config) validateDockerHostnames() error {
	baseHost := ""

	if u, err := url.Parse(c.ClientBaseURL()); err == nil {
		baseHost = strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	}

	for host, repo := range c.Docker.Hostnames {
		if len(host) > maxHostNameLen || !hostNameRe.MatchString(host) {
			return fmt.Errorf("%w: %q", errDockerHostname, host)
		}

		if !repositoryNameRe.MatchString(repo) {
			return fmt.Errorf("%w: %q for %q", errDockerHostRepo, repo, host)
		}

		if host == baseHost {
			return fmt.Errorf("%w: %q", errDockerHostBaseURL, host)
		}
	}

	return nil
}

// overrideDockerHostnames merges the host=repository pairs of the environment
// into the mapping. A host named twice makes Load fail: one of the two would
// be silently lost.
func overrideDockerHostnames(dst *map[string]string, key string) {
	seen := map[string]bool{}

	for pair := range strings.SplitSeq(os.Getenv(key), ",") {
		host, _, _ := strings.Cut(pair, "=")
		if host = strings.TrimSpace(host); host == "" {
			continue
		}

		if seen[host] {
			badEnv(key, "each host name once")
			return
		}

		seen[host] = true
	}

	overrideKeyValues(dst, key)
}
