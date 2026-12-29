// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package bundlemanifest is the document a release bundle signature covers.
package bundlemanifest

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
)

const schema = "openartifact.release-bundle/v1"

type manifest struct {
	Schema      string `json:"schema"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Items       []item `json:"items"`
	// BOMSHA256 is the digest of the attached CycloneDX document, so that the
	// signature covers it too.
	BOMSHA256 string `json:"bom_sha256,omitempty"`
}

type item struct {
	SHA256       string `json:"sha256"`
	ArtifactPath string `json:"artifact_path"`
	Format       string `json:"format"`
	SizeBytes    int64  `json:"size_bytes"`
	SourceRepoID string `json:"source_repo_id"`
}

func describe(b *models.ReleaseBundle, items []*models.ReleaseBundleItem) manifest {
	m := manifest{
		Schema: schema, Name: b.Name, Version: b.Version, Description: b.Description,
		Items: make([]item, 0, len(items)), BOMSHA256: b.BOMSHA256(),
	}

	for _, i := range items {
		m.Items = append(m.Items, item{
			SHA256: i.SHA256, ArtifactPath: i.ArtifactPath, Format: i.Format, SizeBytes: i.SizeBytes, SourceRepoID: i.SourceRepoID,
		})
	}

	sortItems(m.Items)

	return m
}

func sortItems(items []item) {
	slices.SortFunc(items, func(a, b item) int {
		if c := strings.Compare(a.SHA256, b.SHA256); c != 0 {
			return c
		}

		return strings.Compare(a.ArtifactPath, b.ArtifactPath)
	})
}

// Build renders the deterministic document a bundle signature covers: bundle
// identity plus its items ordered by digest. Identical items always render
// identical bytes, so the signature can be checked against a manifest fetched
// (or rebuilt) later.
func Build(b *models.ReleaseBundle, items []*models.ReleaseBundleItem) ([]byte, error) {
	var buf bytes.Buffer

	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")

	if err := enc.Encode(describe(b, items)); err != nil {
		return nil, err //nolint:wrapcheck // plain marshalling failure
	}

	return buf.Bytes(), nil
}

// Matches reports whether signed describes the bundle and exactly its current
// items. The source repository ids are not compared: a restore gives
// repositories new ids. For the same reason an artifact path that names a
// package row may hold the id the restore derived from the signed one.
func Matches(signed []byte, b *models.ReleaseBundle, items []*models.ReleaseBundleItem) bool {
	var was manifest
	if err := json.Unmarshal(signed, &was); err != nil {
		return false
	}

	now := describe(b, items)
	if was.Schema != now.Schema || was.Name != now.Name || was.Version != now.Version ||
		was.Description != now.Description || was.BOMSHA256 != now.BOMSHA256 || len(was.Items) != len(now.Items) {
		return false
	}

	sortItems(was.Items)

	for i, s := range was.Items {
		c := now.Items[i]
		samePath := c.ArtifactPath == s.ArtifactPath || c.ArtifactPath == database.RestoredRowID(c.SourceRepoID, s.ArtifactPath)

		if c.SHA256 != s.SHA256 || c.Format != s.Format || c.SizeBytes != s.SizeBytes || !samePath {
			return false
		}
	}

	return true
}
