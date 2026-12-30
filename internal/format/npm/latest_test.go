// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package npm

import (
	"context"
	"maps"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
)

func npmVersions(numbers ...string) []*models.NPMVersion {
	out := make([]*models.NPMVersion, 0, len(numbers))
	for _, n := range numbers {
		out = append(out, &models.NPMVersion{ID: n, Version: n, ManifestJSON: []byte(`{"version":"` + n + `"}`)})
	}

	return out
}

func TestWithLatest(t *testing.T) {
	deprecated := npmVersions("1.0.0", "1.1.0")
	deprecated[1].ManifestJSON = []byte(`{"version":"1.1.0","deprecated":"broken"}`)

	emptyMessage := npmVersions("1.0.0", "1.1.0")
	emptyMessage[1].ManifestJSON = []byte(`{"version":"1.1.0","deprecated":""}`)

	for name, tc := range map[string]struct {
		tags     map[string]string
		versions []*models.NPMVersion
		want     map[string]string
	}{
		"stored tag wins": {
			map[string]string{"latest": "1.0.0"}, npmVersions("1.0.0", "2.0.0"),
			map[string]string{"latest": "1.0.0"},
		},
		"highest release": {
			map[string]string{"beta": "3.0.0-b"}, npmVersions("1.0.0", "10.0.0", "9.0.0", "3.0.0-b"),
			map[string]string{"beta": "3.0.0-b", "latest": "10.0.0"},
		},
		"only prereleases":  {nil, npmVersions("1.0.0-a", "1.0.0-b"), map[string]string{"latest": "1.0.0-b"}},
		"deprecated last":   {nil, deprecated, map[string]string{"latest": "1.0.0"}},
		"empty deprecation": {nil, emptyMessage, map[string]string{"latest": "1.1.0"}},
		"no versions":       {nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			before := maps.Clone(tc.tags)

			if got := WithLatest(tc.tags, tc.versions); !maps.Equal(got, tc.want) {
				t.Errorf("tags = %v, want %v", got, tc.want)
			}

			if !maps.Equal(tc.tags, before) {
				t.Errorf("the stored tags were changed to %v", tc.tags)
			}
		})
	}
}

// untaggedDB holds a package whose latest tag points at no live version.
type untaggedDB struct{ versions []*models.NPMVersion }

func (untaggedDB) GetNPMDistTags(context.Context, string) (map[string]string, error) {
	return map[string]string{}, nil
}

func (d untaggedDB) GetNPMVersionsByPackage(context.Context, string) ([]*models.NPMVersion, error) {
	return d.versions, nil
}

func (untaggedDB) GetNPMVersion(context.Context, string, string) (*models.NPMVersion, error) {
	return nil, nil //nolint:nilnil // the store's "no such version"
}

func TestVersionResolver_LatestWithoutAStoredTag(t *testing.T) {
	got, err := NewVersionResolver(untaggedDB{npmVersions("1.0.0", "1.2.0")}).Resolve(t.Context(), "p", "latest")
	if err != nil || got != "1.2.0" {
		t.Errorf("latest = %q, %v, want 1.2.0", got, err)
	}

	if _, err := NewVersionResolver(untaggedDB{}).Resolve(t.Context(), "p", "latest"); err == nil {
		t.Error("a package without versions has a latest version")
	}
}
