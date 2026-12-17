// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package pomdeps records the direct dependencies a Maven pom declares, the
// edges behind the "dependents" of a package: which stored or cached poms
// declare a dependency on it. It is called where a pom enters the registry (an
// upload to a hosted repository, a proxy cache fill) and by the worker that
// reads the poms stored before.
package pomdeps

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/pkgdeps"
	pkgmaven "github.com/openartifact/openartifact/pkg/maven"
)

// ErrUnreadable means the pom was read to its end but could not be used: it is
// malformed, or its property references expand past the limits. It is recorded
// as an incomplete pom without dependencies, so it is not read again until its
// content changes. A failure of the reader is no ErrUnreadable: nothing is
// recorded, and the pom is read again.
var ErrUnreadable = errors.New("pom cannot be read")

// Store is the part of the database Record needs.
type Store interface {
	ReplacePackageDependencies(ctx context.Context, src *models.PackageDependencySource, deps []models.PackageDependency) error
}

// failureReader remembers the first error of the reader other than its end, to
// tell a pom that could not be read from one that is malformed.
type failureReader struct {
	r   io.Reader
	err error
}

func (f *failureReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	if err != nil && !errors.Is(err, io.EOF) && f.err == nil {
		f.err = err
	}

	return n, err //nolint:wrapcheck // the decoder sees the reader's own error
}

// Record reads the pom from r and records the dependencies it declares for src.
// Only the pom is read: the declared versions are what it states, with the
// properties and project coordinates of the pom itself substituted (see
// pkgdeps.DeclaredDependencies). More than pkgdeps.MaxDeps dependencies are
// cut, and a cut or unreadable pom is recorded as incomplete.
func Record(ctx context.Context, db Store, src *models.PackageDependencySource, r io.Reader) error {
	fr := &failureReader{r: io.LimitReader(r, pkgmaven.MaxPOMBytes)}

	declared, parseErr := pkgdeps.DeclaredDependencies(fr)
	if fr.err != nil {
		return fmt.Errorf("read pom: %w", fr.err)
	}

	recorded := *src
	recorded.Incomplete = parseErr != nil || len(declared) > pkgdeps.MaxDeps

	deps := make([]models.PackageDependency, 0, min(len(declared), pkgdeps.MaxDeps))

	for _, d := range declared[:min(len(declared), pkgdeps.MaxDeps)] {
		deps = append(deps, models.PackageDependency{
			Name:            d.Name,
			DeclaredVersion: d.Version + d.Range, // one of them is empty
			Scope:           d.Scope,
		})
	}

	if err := db.ReplacePackageDependencies(ctx, &recorded, deps); err != nil {
		return fmt.Errorf("record pom dependencies: %w", err)
	}

	if parseErr != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, parseErr)
	}

	return nil
}
