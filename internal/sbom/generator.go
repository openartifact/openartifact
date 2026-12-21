// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package sbom generates software bills of materials (CycloneDX 1.4-1.6, SPDX
// 2.3 JSON and tag-value) and VEX documents (OpenVEX 0.2.0, CycloneDX VEX)
// for artifacts from their stored properties, license and vulnerability scans
// and the admin VEX decisions.
package sbom

import (
	"errors"
	"strings"
	"time"

	"context"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/pkg/logger"
)

// ErrUnsupportedSpec is returned for a document format or spec version the generator cannot emit.
var ErrUnsupportedSpec = errors.New("unsupported SBOM spec version")

// GeneratorStore is the part of the database Generator needs.
type GeneratorStore interface {
	GetConanPackage(ctx context.Context, repoID string, key models.ConanFileKey) (*models.ConanPackage, error)
	GetLicenseScanResult(ctx context.Context, repoID string, artifactID string) (*models.LicenseScanResult, error)
	GetRepoComponentBlob(ctx context.Context, repoID string, id string) (*models.ComponentBlob, error)
	GetFinishedVulnScanResult(ctx context.Context, repoID string, artifactID string) (*models.VulnScanResult, error)
	HasVulnQuarantine(ctx context.Context, repoID string, artifactID string) (bool, error)
	ListVEXStatements(ctx context.Context, repoID string, artifactID string) ([]*models.VEXStatement, error)
	ListVulnScanResults(ctx context.Context, repoID string, vulnerableOnly bool) ([]*models.VulnScanResult, error)
}

// Generator builds SBOM and VEX documents.
type Generator struct {
	db          GeneratorStore
	blobs       storage.BlobStore
	log         *logger.Logger
	toolVersion string
	baseURL     string
	now         func() time.Time
}

// SBOMResult is a generated document. Body holds the exact bytes to store and
// serve; Data (JSON formats) and Text (tag-value) are the same content in the
// form the API returns.
type SBOMResult struct {
	Format      string
	SpecVersion string
	ContentType string
	Data        map[string]any
	Text        string
	Body        []byte
	Components  int
}

// NewGenerator creates a Generator; db may be nil (only the artifact's
// properties are then used, no scans, hashes or VEX decisions).
func NewGenerator(db GeneratorStore, log *logger.Logger) *Generator {
	return &Generator{db: db, log: log, toolVersion: "dev", now: time.Now}
}

// WithBlobStore lets the generator read the stored package file of an artifact
// to list its dependencies (see package pkgdeps). Without it components come
// from the artifact's properties only.
func (g *Generator) WithBlobStore(b storage.BlobStore) *Generator {
	g.blobs = b
	return g
}

// WithToolVersion sets the OpenArtifact version recorded as the generating tool.
func (g *Generator) WithToolVersion(v string) *Generator {
	if v = strings.TrimSpace(spdxSafe(v)); v != "" {
		g.toolVersion = v
	}

	return g
}

// WithBaseURL sets the instance public URL used to mint document identifiers
// (SPDX documentNamespace, OpenVEX @id). Empty keeps the urn: fallback.
func (g *Generator) WithBaseURL(u string) *Generator {
	g.baseURL = strings.TrimRight(strings.TrimSpace(u), "/")

	return g
}

// docID returns a unique document identifier for kind ("spdxdocs", "vex"):
// <baseURL>/<kind>/<suffix>, or urn:openartifact:<kind>:<suffix> without a base URL.
func (g *Generator) docID(kind, suffix string) string {
	if g.baseURL == "" {
		return "urn:openartifact:" + kind + ":" + suffix
	}

	return g.baseURL + "/" + kind + "/" + suffix
}

// splitArtifactID splits "name@version" on the LAST '@' after position 0 so
// scoped names such as "@babel/core@7.0.0" keep their scope. An id with no
// version ("name", "name@") is version "unknown", the name without the "@".
func splitArtifactID(artifactID string) (string, string) {
	if i := strings.LastIndex(artifactID, "@"); i > 0 {
		if i == len(artifactID)-1 {
			return artifactID[:i], "unknown"
		}

		return artifactID[:i], artifactID[i+1:]
	}

	return artifactID, "unknown"
}

// spdxSafe removes line breaks and control characters so untrusted values
// cannot inject additional tag lines into SPDX tag-value output.
func spdxSafe(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' {
			return -1
		}

		return r
	}, s)
}
