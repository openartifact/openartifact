// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imageinfo

import (
	"errors"
	"testing"
)

const (
	manifest = `{"config":{"digest":"sha256:cfg"},"layers":[
		{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:base","size":100},
		{"mediaType":"application/vnd.oci.image.layer.v1.tar+gzip","digest":"sha256:run","size":20}]}`
	config = `{"os":"linux","architecture":"arm","variant":"v7","created":"2026-12-18T00:00:00Z",
		"rootfs":{"diff_ids":["sha256:dbase","sha256:drun"]},
		"history":[{"created_by":"debian.sh","created":"2026-12-01T00:00:00Z"},{"created_by":"ENV A=b","empty_layer":true},{"created_by":"RUN x"}]}`
)

func parse(t *testing.T, body string) *Image {
	t.Helper()

	img, err := ParseManifest([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	return img
}

func TestImageSteps(t *testing.T) {
	img := parse(t, manifest)
	if img.ConfigDigest != "sha256:cfg" || img.Size != 120 || len(img.Steps) != 2 || img.History {
		t.Fatalf("manifest alone = %+v", img)
	}

	img.AddConfig([]byte(config))

	if img.Platform != "linux/arm/v7" || img.CreatedAt == nil || !img.History || len(img.Steps) != 3 {
		t.Fatalf("with config = %+v", img)
	}

	for n, want := range []struct {
		digest, by string
		size       int64
	}{{"sha256:base", "debian.sh", 100}, {"", "ENV A=b", 0}, {"sha256:run", "RUN x", 20}} {
		if s := img.Steps[n]; s.Digest != want.digest || s.CreatedBy != want.by || s.Size != want.size {
			t.Errorf("step %d = %+v, want %+v", n, s, want)
		}
	}
}

func TestConfigThatDoesNotMatchTheLayers(t *testing.T) {
	for name, cfg := range map[string]string{
		"squashed":         `{"os":"linux","architecture":"amd64","history":[{"created_by":"a"},{"created_by":"b"},{"created_by":"c"}]}`,
		"without history":  `{"os":"linux","architecture":"amd64"}`,
		"another artifact": `{"name":"chart","version":"1.0.0"}`,
		"not JSON":         `nope`,
	} {
		t.Run(name, func(t *testing.T) {
			img := parse(t, manifest)
			img.AddConfig([]byte(cfg))

			if img.History || len(img.Steps) != 2 || img.Steps[1].Digest != "sha256:run" {
				t.Errorf("image = %+v, want the layers of the manifest only", img)
			}
		})
	}
}

func TestIndexListsPlatforms(t *testing.T) {
	img := parse(t, `{"manifests":[
		{"digest":"sha256:a","platform":{"os":"linux","architecture":"arm64"}},
		{"digest":"sha256:b","platform":{"os":"unknown","architecture":"unknown"},"annotations":{"vnd.docker.reference.type":"attestation-manifest"}}]}`)
	if len(img.Platforms) != 1 || img.Platforms[0] != (Platform{Digest: "sha256:a", Platform: "linux/arm64"}) || len(img.Steps) != 0 {
		t.Errorf("index = %+v", img)
	}

	if empty := parse(t, `{"manifests":[]}`); len(empty.Platforms) != 0 {
		t.Errorf("empty index = %+v", empty)
	}
}

func TestParseManifestRefusesOtherDocuments(t *testing.T) {
	for name, body := range map[string]string{
		"empty":           ``,
		"not JSON":        `nope`,
		"an array":        `[]`,
		"an empty object": `{}`,
		"an image config": `{"os":"linux"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseManifest([]byte(body)); !errors.Is(err, ErrNotManifest) {
				t.Errorf("ParseManifest(%q) = %v, want ErrNotManifest", body, err)
			}
		})
	}
}

func TestFirstLayer(t *testing.T) {
	img := parse(t, manifest)
	img.AddConfig([]byte(config))

	for _, tt := range []struct {
		name string
		ids  []string
		want string
	}{
		{"the oldest of several", []string{"sha256:run", "sha256:base"}, "sha256:base"},
		{"by uncompressed digest", []string{"sha256:drun"}, "sha256:run"},
		{"a layer of another image", []string{"sha256:other"}, ""},
		{"none recorded", nil, ""},
		{"an empty id is not the step without a layer", []string{""}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := img.FirstLayer(tt.ids); got != tt.want {
				t.Errorf("FirstLayer(%v) = %q, want %q", tt.ids, got, tt.want)
			}
		})
	}
}
