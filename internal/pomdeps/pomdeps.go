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

// ErrUnreadable means the pom could not be parsed. It is recorded as a pom
// without dependencies, so it is not read again until its content changes.
var ErrUnreadable = errors.New("pom cannot be read")

// Store is the part of the database Record needs.
type Store interface {
	ReplacePackageDependencies(ctx context.Context, src *models.PackageDependencySource, deps []models.PackageDependency) error
}

// Record reads the pom from r and records the dependencies it declares for src.
// Only the pom is read: the declared versions are what it states, with the
// properties and project coordinates of the pom itself substituted (see
// pkgdeps.DeclaredDependencies).
func Record(ctx context.Context, db Store, src *models.PackageDependencySource, r io.Reader) error {
	declared, parseErr := pkgdeps.DeclaredDependencies(io.LimitReader(r, pkgmaven.MaxPOMBytes))

	deps := make([]models.PackageDependency, 0, min(len(declared), pkgdeps.MaxDeps))

	for _, d := range declared[:min(len(declared), pkgdeps.MaxDeps)] {
		deps = append(deps, models.PackageDependency{
			Name:            d.Name,
			DeclaredVersion: d.Version + d.Range, // one of them is empty
			Scope:           d.Scope,
		})
	}

	if err := db.ReplacePackageDependencies(ctx, src, deps); err != nil {
		return fmt.Errorf("record pom dependencies: %w", err)
	}

	if parseErr != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, parseErr)
	}

	return nil
}
