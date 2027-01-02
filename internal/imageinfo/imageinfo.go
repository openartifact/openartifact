// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package imageinfo describes a container image from its manifest and config:
// the build steps, the layer each one wrote, and the platform.
package imageinfo

import (
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/openartifact/openartifact/internal/ocimanifest"
)

// ErrNotManifest is returned for a document that is no image manifest or index.
var ErrNotManifest = errors.New("imageinfo: not an image manifest")

// Step is one build step of an image, oldest first. A step that changed only
// the configuration (ENV, USER, ENTRYPOINT, ...) wrote no layer: Digest is empty.
type Step struct {
	Digest    string     `json:"digest"`
	MediaType string     `json:"media_type"`
	Size      int64      `json:"size"`
	CreatedBy string     `json:"created_by"`
	CreatedAt *time.Time `json:"created_at"`

	// diffID is the digest of the uncompressed layer.
	diffID string
}

// Platform is one image of a multi-platform index.
type Platform struct {
	Digest   string `json:"digest"`
	Platform string `json:"platform"`
}

// Image is what the manifest and the config say of an image. An index has
// Platforms and nothing else.
type Image struct {
	Platforms []Platform `json:"platforms"`
	// Platform is "os/arch[/variant]", empty when the config is not available.
	Platform  string     `json:"platform"`
	CreatedAt *time.Time `json:"created_at"`
	// Size is the sum of the compressed layers.
	Size  int64  `json:"size"`
	Steps []Step `json:"steps"`
	// History is false when the build steps are unknown (no config, or one
	// whose history does not match the layers); Steps then lists the layers only.
	History bool `json:"history"`
	// Base is the image this one was built on, nil when the build did not record it.
	Base *Base `json:"base"`

	// ConfigDigest names the config blob Describe needs as its second argument.
	ConfigDigest string `json:"-"`
}

//nolint:tagliatelle // the OCI image-spec wire format is camelCase
type manifestDoc struct {
	Config *struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Layers []struct {
		MediaType string `json:"mediaType"`
		Digest    string `json:"digest"`
		Size      int64  `json:"size"`
	} `json:"layers"`
	Manifests []json.RawMessage `json:"manifests"`
}

type configDoc struct {
	OS           string     `json:"os"`
	Architecture string     `json:"architecture"`
	Variant      string     `json:"variant"`
	Created      *time.Time `json:"created"`
	RootFS       struct {
		DiffIDs []string `json:"diff_ids"`
	} `json:"rootfs"`
	History []struct {
		Created    *time.Time `json:"created"`
		CreatedBy  string     `json:"created_by"`
		EmptyLayer bool       `json:"empty_layer"`
	} `json:"history"`
}

// ParseManifest reads a manifest or an index. The image it returns lists the
// layers; AddConfig adds what the config knows of them.
func ParseManifest(body []byte) (*Image, error) {
	var m manifestDoc
	if err := json.Unmarshal(body, &m); err != nil || (m.Config == nil && len(m.Layers) == 0 && m.Manifests == nil) {
		return nil, ErrNotManifest
	}

	img := &Image{Platforms: []Platform{}, Steps: make([]Step, 0, len(m.Layers))}

	if m.Manifests != nil {
		for _, c := range ocimanifest.PlatformChildren(body) {
			img.Platforms = append(img.Platforms, Platform(c))
		}

		return img, nil
	}

	if m.Config != nil {
		img.ConfigDigest = m.Config.Digest
	}

	for _, l := range m.Layers {
		img.Steps = append(img.Steps, Step{Digest: l.Digest, MediaType: l.MediaType, Size: l.Size})
		img.Size += l.Size
	}

	return img, nil
}

// AddConfig adds the platform, the creation date and the build steps the image
// config records. A config of another kind of artifact changes nothing.
func (i *Image) AddConfig(body []byte) {
	var c configDoc
	if json.Unmarshal(body, &c) != nil {
		return
	}

	if c.OS != "" && c.Architecture != "" {
		i.Platform = c.OS + "/" + c.Architecture
		if c.Variant != "" {
			i.Platform += "/" + c.Variant
		}
	}

	i.CreatedAt = c.Created

	if len(c.RootFS.DiffIDs) == len(i.Steps) {
		for n := range i.Steps {
			i.Steps[n].diffID = c.RootFS.DiffIDs[n]
		}
	}

	written := 0

	for _, h := range c.History {
		if !h.EmptyLayer {
			written++
		}
	}

	// A squashed or rebased image can keep a history that no longer matches.
	if len(c.History) == 0 || written != len(i.Steps) {
		return
	}

	layers := i.Steps
	i.Steps, i.History = make([]Step, 0, len(c.History)), true

	for _, h := range c.History {
		var s Step
		if !h.EmptyLayer {
			s, layers = layers[0], layers[1:]
		}

		s.CreatedBy, s.CreatedAt = h.CreatedBy, h.Created
		i.Steps = append(i.Steps, s)
	}
}

// FirstLayer returns the digest of the oldest layer that ids name, by its own
// digest or by that of its uncompressed content; "" when they name none.
//
// An SBOM lists every layer that holds evidence of a package. For a Debian
// package that includes the package database, which every later install writes
// again, so the oldest layer is the one that brought the package in.
func (i *Image) FirstLayer(ids []string) string {
	for _, s := range i.Steps {
		if s.Digest != "" && (slices.Contains(ids, s.Digest) || s.diffID != "" && slices.Contains(ids, s.diffID)) {
			return s.Digest
		}
	}

	return ""
}
