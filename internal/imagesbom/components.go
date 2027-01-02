// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package imagesbom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/sbom"
	"github.com/openartifact/openartifact/internal/storage"
)

// ErrNoSBOM is returned for an image that has no SBOM report.
var ErrNoSBOM = errors.New("imagesbom: the image has no SBOM")

// ReportLister reads the SBOM reports of one artifact.
type ReportLister interface {
	GetSBOMReportsByArtifact(ctx context.Context, repoID, artifactID string) ([]*models.SBOMReport, error)
}

// Reader returns the packages of an image from its stored SBOM reports.
type Reader struct {
	db    ReportLister
	blobs storage.BlobStore
}

// NewReader builds the reader.
func NewReader(db ReportLister, blobs storage.BlobStore) *Reader {
	return &Reader{db: db, blobs: blobs}
}

// HasSBOM reports whether the image (named by its manifest digest) has a stored
// SBOM report.
func (r *Reader) HasSBOM(ctx context.Context, repoID, digest string) (bool, error) {
	reports, err := r.db.GetSBOMReportsByArtifact(ctx, repoID, ArtifactID(digest))
	if err != nil {
		return false, fmt.Errorf("list SBOM reports: %w", err)
	}

	return slices.ContainsFunc(reports, func(rep *models.SBOMReport) bool { return rep.BlobSHA256 != "" }), nil
}

// Components returns the union of the packages every SBOM report of the image
// (named by its manifest digest) lists, without duplicates, in document order.
// It returns ErrNoSBOM when the image has no report, and an error that is
// sbom.ErrUnreadable when a stored document does not decode or its blob is gone:
// reading again fails the same way, unlike after a storage failure.
func (r *Reader) Components(ctx context.Context, repoID, digest string) ([]sbom.Component, error) {
	reports, err := r.db.GetSBOMReportsByArtifact(ctx, repoID, ArtifactID(digest))
	if err != nil {
		return nil, fmt.Errorf("list SBOM reports: %w", err)
	}

	var (
		out  []sbom.Component
		seen = map[string]bool{}
		read int
	)

	for _, rep := range reports {
		if rep.BlobSHA256 == "" {
			continue
		}

		comps, err := r.read(ctx, rep)
		if err != nil {
			return nil, err
		}

		read++

		for _, c := range comps {
			key := c.Key()
			if seen[key] {
				continue
			}

			seen[key] = true

			out = append(out, c)
			if len(out) > MaxComponents {
				return nil, ErrTooLarge
			}
		}
	}

	if read == 0 {
		return nil, ErrNoSBOM
	}

	return out, nil
}

// Layers returns the image layers the SBOM reports of the image found each
// package in, by sbom.Component.Key; a package no report ties to a layer is left
// out. Errors are those of Components, but an image without an SBOM has no error.
func (r *Reader) Layers(ctx context.Context, repoID, digest string) (map[string][]string, error) {
	reports, err := r.db.GetSBOMReportsByArtifact(ctx, repoID, ArtifactID(digest))
	if err != nil {
		return nil, fmt.Errorf("list SBOM reports: %w", err)
	}

	out := map[string][]string{}

	for _, rep := range reports {
		if rep.BlobSHA256 == "" {
			continue
		}

		err := r.open(ctx, rep, func(src io.Reader) error {
			layers, err := sbom.ReadComponentLayers(src, rep.Format)
			for key, ids := range layers {
				out[key] = append(out[key], ids...)
			}

			return err //nolint:wrapcheck // open wraps it
		})
		if err != nil {
			return nil, err
		}
	}

	return out, nil
}

func (r *Reader) read(ctx context.Context, rep *models.SBOMReport) ([]sbom.Component, error) {
	var (
		comps     []sbom.Component
		truncated bool
	)

	err := r.open(ctx, rep, func(src io.Reader) error {
		var err error

		comps, truncated, err = sbom.ReadComponents(src, rep.Format, MaxComponents)

		return err //nolint:wrapcheck // open wraps it
	})
	if err != nil {
		return nil, err
	}

	if truncated {
		return nil, ErrTooLarge
	}

	return comps, nil
}

// open hands the stored document of a report to decode. A document that does not
// decode or is gone from storage is sbom.ErrUnreadable; a failed read is not.
func (r *Reader) open(ctx context.Context, rep *models.SBOMReport, decode func(io.Reader) error) error {
	rc, err := r.blobs.Get(ctx, rep.BlobSHA256)
	if errors.Is(err, storage.ErrBlobNotFound) && !errors.Is(err, storage.ErrGitHubCacheUnavailable) {
		return fmt.Errorf("%w: SBOM blob: %w", sbom.ErrUnreadable, err)
	}

	if err != nil {
		return fmt.Errorf("read SBOM blob: %w", err)
	}

	defer func() { _ = rc.Close() }()

	src := &blobReader{r: rc}

	err = decode(src)
	if err != nil && src.err != nil {
		// The decoder reports a failed read as a malformed document.
		return fmt.Errorf("read SBOM blob: %w", src.err)
	}

	if err != nil {
		return fmt.Errorf("%w: SBOM components: %w", sbom.ErrUnreadable, err)
	}

	return nil
}

// blobReader remembers the error a read of r failed with, io.EOF aside.
type blobReader struct {
	r   io.Reader
	err error
}

func (b *blobReader) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		b.err = err
	}

	return n, err //nolint:wrapcheck // a reader hands its source's errors through
}
