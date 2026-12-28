// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package sbom

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReleaseCycloneDXMergesByPURLAndKeepsTheGraph(t *testing.T) {
	g := NewGenerator(nil, newTestLogger(t))
	ctx := context.Background()

	lodash := Component{Name: "lodash", Version: "4.17.21", PURL: "pkg:npm/lodash@4.17.21"}
	vue := Component{Name: "vue", Version: "3.0.0", PURL: "pkg:npm/vue@3.0.0"}

	api, err := g.ImagePart(ctx, "repo", ReleaseArtifact{
		Format: "docker", ArtifactID: "images/api@1", Name: "images/api", Version: "1", SHA256: "aa",
	}, nil, []Component{lodash}, true)
	require.NoError(t, err)

	web, err := g.ImagePart(ctx, "repo", ReleaseArtifact{
		Format: "docker", ArtifactID: "images/web@1", Name: "images/web", Version: "1", SHA256: "bb",
	}, nil, []Component{lodash, vue}, true)
	require.NoError(t, err)

	result, err := g.ReleaseCycloneDX("my-product", "2.4.0", []ReleasePart{api, web})
	require.NoError(t, err)

	var doc struct {
		Metadata struct {
			Component struct {
				BOMRef  string `json:"bom-ref"` //nolint:tagliatelle // CycloneDX names
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"component"`
		} `json:"metadata"`
		Components []struct {
			BOMRef string `json:"bom-ref"` //nolint:tagliatelle // CycloneDX names
			Name   string `json:"name"`
		} `json:"components"`
		Dependencies []struct {
			Ref       string   `json:"ref"`
			DependsOn []string `json:"dependsOn"` //nolint:tagliatelle // CycloneDX names
		} `json:"dependencies"`
	}
	raw, err := json.Marshal(result.Data)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &doc))

	require.Equal(t, "my-product", doc.Metadata.Component.Name)
	require.Equal(t, "2.4.0", doc.Metadata.Component.Version)

	refs := map[string]string{} // name -> bom-ref
	seen := map[string]bool{}

	for _, c := range doc.Components {
		require.False(t, seen[c.BOMRef], "bom-ref %s is not unique", c.BOMRef)
		seen[c.BOMRef], refs[c.Name] = true, c.BOMRef
	}

	require.Len(t, doc.Components, 4) // two images, lodash once, vue

	graph := map[string][]string{}
	for _, d := range doc.Dependencies {
		graph[d.Ref] = d.DependsOn
	}

	assert.ElementsMatch(t, []string{refs["images/api"], refs["images/web"]}, graph[doc.Metadata.Component.BOMRef])
	assert.Equal(t, []string{refs["lodash"]}, graph[refs["images/api"]])
	assert.ElementsMatch(t, []string{refs["lodash"], refs["vue"]}, graph[refs["images/web"]])
}

func TestReleasePartsWithoutASBOMAreRefused(t *testing.T) {
	g := NewGenerator(nil, newTestLogger(t))
	ctx := context.Background()
	a := ReleaseArtifact{Format: "raw", ArtifactID: "a@1", Name: "a", Version: "1", SHA256: "aa"}

	_, err := g.ImagePart(ctx, "repo", a, nil, nil, false)
	require.ErrorIs(t, err, ErrNoSBOM)

	// An image whose SBOM lists no package has an SBOM all the same.
	_, err = g.ImagePart(ctx, "repo", a, nil, nil, true)
	require.NoError(t, err)

	_, err = g.PackagePart(ctx, "repo", a, nil)
	require.ErrorIs(t, err, ErrNoSBOM)

	// An artifact that lists no dependency at all still has an SBOM.
	_, err = g.PackagePart(ctx, "repo", a, map[string]any{"dependencies": []any{}})
	require.NoError(t, err)
}

func TestValidateCycloneDX(t *testing.T) {
	spec, n, err := ValidateCycloneDX([]byte(`{"bomFormat":"CycloneDX","specVersion":"1.4","components":[{"name":"a"}]}`))
	require.NoError(t, err)
	assert.Equal(t, "1.4", spec)
	assert.Equal(t, 1, n)

	for name, doc := range map[string]string{
		"not JSON":          `<bom/>`,
		"trailing data":     `{"bomFormat":"CycloneDX","specVersion":"1.6"}{}`,
		"another format":    `{"spdxVersion":"SPDX-2.3"}`,
		"old spec":          `{"bomFormat":"CycloneDX","specVersion":"1.1"}`,
		"unnamed component": `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[{"version":"1"}]}`,
		"null component":    `{"bomFormat":"CycloneDX","specVersion":"1.6","components":[null]}`,
	} {
		_, _, err := ValidateCycloneDX([]byte(doc))
		assert.ErrorIs(t, err, ErrInvalidBOM, name)
	}
}
