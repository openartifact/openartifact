// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/dtrack"
	"github.com/openartifact/openartifact/internal/imagesbom"
	"github.com/openartifact/openartifact/internal/sbom"
)

// dtImageDB holds an image tagged imgs/app@1.0 and imgs@latest (the default
// image), with its scan and VEX decision under the manifest digest.
type dtImageDB struct {
	sbom.GeneratorStore

	props  map[string]string
	noScan bool
}

func (d *dtImageDB) ListArtifactProperties(context.Context, string, string) (map[string]string, error) {
	return d.props, nil
}

func (d *dtImageDB) GetDockerTag(_ context.Context, _, image, name string) (*models.DockerTag, error) {
	if (image == "app" && name == "1.0") || (image == "" && name == "latest") {
		return &models.DockerTag{Image: image, Name: name, ManifestDigest: imageDigest}, nil
	}

	return nil, nil
}

func (d *dtImageDB) ListDockerTagsByDigest(_ context.Context, _, digest string) ([]*models.DockerTag, error) {
	if digest != imageDigest {
		return nil, nil
	}

	return []*models.DockerTag{
		{Name: "latest"},
		{Image: "app", Name: "1.0"},
		{Image: "app", Name: strings.Replace(imageDigest, ":", "-", 1) + ".sig"},
	}, nil
}

func (d *dtImageDB) GetLicenseScanResult(context.Context, string, string) (*models.LicenseScanResult, error) {
	return nil, nil
}

func (d *dtImageDB) GetFinishedVulnScanResult(_ context.Context, _, id string) (*models.VulnScanResult, error) {
	if id != imageDigest || d.noScan {
		return nil, nil
	}

	return &models.VulnScanResult{ArtifactID: id, ScanStatus: "completed", Vulnerabilities: []models.Vulnerability{{ID: "CVE-2026-1"}}}, nil
}

func (d *dtImageDB) HasVulnQuarantine(context.Context, string, string) (bool, error) {
	return false, nil
}

func (d *dtImageDB) ListVEXStatements(_ context.Context, _, id string) ([]*models.VEXStatement, error) {
	if id != imageDigest {
		return nil, nil
	}

	return []*models.VEXStatement{{ArtifactID: id, VulnID: "CVE-2026-1", Status: "not_affected"}}, nil
}

// digestImages has an SBOM for one digest only.
type digestImages map[string][]sbom.Component

func (m digestImages) HasSBOM(_ context.Context, _, digest string) (bool, error) {
	return m[digest] != nil, nil
}

func (m digestImages) Components(_ context.Context, _, digest string) ([]sbom.Component, error) {
	if m[digest] == nil {
		return nil, imagesbom.ErrNoSBOM
	}

	return m[digest], nil
}

func dtImageSources(db *dtImageDB, images ImageSBOMs) *DTrackSources {
	return NewDTrackSources(db, sbom.NewGenerator(db, nil), images)
}

func TestDependencyTrackImageBOM(t *testing.T) {
	repo := &models.Repository{ID: "r", Name: "imgs", Format: "docker"}
	ingested := digestImages{imageDigest: {{Name: "lodash", Version: "4.17.20", PURL: "pkg:npm/lodash@4.17.20"}}}
	property := map[string]string{"dependencies": `[{"name":"zlib","version":"1.3"}]`}

	tests := []struct {
		name, id string
		images   digestImages
		props    map[string]string
		want     string // a component of the BOM, "" when the push is skipped
	}{
		{"tag of a named image", "imgs/app@1.0", ingested, nil, "pkg:npm/lodash@4.17.20"},
		{"tag of the default image", "imgs@latest", ingested, nil, "pkg:npm/lodash@4.17.20"},
		{"digest", imageDigest, ingested, nil, "pkg:npm/lodash@4.17.20"},
		{"image and digest", "imgs/app@" + imageDigest, ingested, nil, "pkg:npm/lodash@4.17.20"},
		{"no SBOM", "imgs/app@1.0", nil, nil, ""},
		{"unknown tag", "imgs/app@2.0", ingested, nil, ""},
		{"no SBOM but a dependencies property", "imgs/app@1.0", nil, property, "zlib"},
		{"an SBOM that lists only the image", "imgs/app@1.0", digestImages{imageDigest: {{
			Name: "app", PURL: sbom.ArtifactPURL("docker", "imgs/app@1.0"),
		}}}, nil, ""},
		{"an SBOM without packages", "imgs/app@1.0", digestImages{imageDigest: {}}, nil, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := dtImageSources(&dtImageDB{props: tt.props}, tt.images)

			digest, err := src.ImageDigest(context.Background(), repo, tt.id)
			if err != nil {
				t.Fatal(err)
			}

			doc, n, err := src.BOM(context.Background(), repo, tt.id, digest)

			if tt.want == "" {
				if !errors.As(err, new(dtrack.SkipError)) {
					t.Fatalf("BOM = %d components, error %v, want a skip", n, err)
				}

				return
			}

			if err != nil || n != 1 || !strings.Contains(string(doc), tt.want) {
				t.Fatalf("BOM = %s (%d components), error %v, want %s", doc, n, err, tt.want)
			}
		})
	}
}

func TestDependencyTrackImageVEXReadsTheDigest(t *testing.T) {
	repo := &models.Repository{ID: "r", Name: "imgs", Format: "docker"}

	for name, noScan := range map[string]bool{"scanned": false, "decided without a scan": true} {
		t.Run(name, func(t *testing.T) {
			src := dtImageSources(&dtImageDB{noScan: noScan}, nil)

			doc, n, err := src.VEX(context.Background(), repo, "imgs/app@1.0", imageDigest, sbom.VEXOptions{DecidedOnly: true})
			if err != nil || n != 1 || !strings.Contains(string(doc), "CVE-2026-1") {
				t.Fatalf("VEX = %s (%d statements), error %v, want the decision on the digest", doc, n, err)
			}
		})
	}
}

func TestDependencyTrackImageTags(t *testing.T) {
	tests := []struct {
		name, format, id string
		want             []string
	}{
		{"digest", "docker", imageDigest, []string{"imgs@latest", "imgs/app@1.0"}},
		{"digest of one image", "docker", "imgs/app@" + imageDigest, []string{"imgs/app@1.0"}},
		{"untagged digest", "docker", "sha256:" + strings.Repeat("9", 64), nil},
		{"tag", "docker", "imgs/app@1.0", nil},
		{"another format", "raw", imageDigest, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &models.Repository{ID: "r", Name: "imgs", Format: tt.format}

			got, err := dtImageSources(&dtImageDB{}, nil).ImageTags(context.Background(), repo, tt.id)
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("ImageTags = %v, %v, want %v", got, err, tt.want)
			}
		})
	}
}
