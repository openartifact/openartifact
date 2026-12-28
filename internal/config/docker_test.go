// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDockerHostnames(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte("docker:\n  hostnames:\n    hub.example.com: hub\n    team.example.com: team\n"),
		0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("OPENARTIFACT_DOCKER_HOSTNAMES", " team.example.com = other , localhost=local.repo")

	cfg, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{"hub.example.com": "hub", "team.example.com": "other", "localhost": "local.repo"}
	if !maps.Equal(cfg.Docker.Hostnames, want) {
		t.Errorf("hostnames = %v, want %v", cfg.Docker.Hostnames, want)
	}

	// BASE_URL unset: localhost is only its default and stays usable.
	if err := cfg.validateDockerHostnames(); err != nil {
		t.Errorf("valid mapping refused: %v", err)
	}
}

func TestDockerHostnamesRefused(t *testing.T) {
	for _, tc := range []struct{ env, want string }{
		{"Hub.example.com=hub", "lower-case host name"},
		{"https://hub.example.com=hub", "lower-case host name"},
		{"hub.example.com:443=hub", "lower-case host name"},
		{"hub.example.com/v2=hub", "lower-case host name"},
		{"hub.example.com.=hub", "lower-case host name"},
		{"hub.example.com=a/b", "not a repository name"},
		{"hub.example.com=", "not a repository name"},
		{"hub.example.com", "OPENARTIFACT_DOCKER_HOSTNAMES"},
		{"hub.example.com=a,hub.example.com=b", "OPENARTIFACT_DOCKER_HOSTNAMES"},
		{"artifacts.example.com=hub", "BASE_URL"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			t.Setenv("BASE_URL", "https://Artifacts.example.com:8443")
			t.Setenv("OPENARTIFACT_DOCKER_HOSTNAMES", tc.env)

			cfg, err := Load("")
			if err == nil {
				err = cfg.validateDockerHostnames()
			}

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}
