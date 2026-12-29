// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

// Package pomdeps records the dependencies Maven poms declare, the edges behind
// the "dependents" of a package: which stored or cached poms declare a
// dependency on it. A pom is recorded where it enters the registry (an upload to
// a hosted repository, a proxy cache fill) and by the worker that reads the poms
// stored before; the worker then resolves it against the parents and BOMs stored
// on the server. Nothing is ever fetched for it. The package also walks the
// recorded edges up (who pulls this in) and down (what a package pulls in).
package pomdeps

import (
	"context"
	"encoding/json"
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

// ResolveStore is the part of the database Resolve needs.
type ResolveStore interface {
	GetMavenPOMModel(ctx context.Context, name, version, preferred string) (model []byte, repositoryID, fingerprint string, err error)
	SaveResolvedPOM(ctx context.Context, pom models.StalePOM, refs []string, seen map[string]string,
		incomplete bool, deps []models.PackageDependency) error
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

// Record reads the pom from r and records the dependencies it declares for src,
// as far as the pom alone tells them (see pkgdeps.ResolvePOM). More than
// pkgdeps.MaxDeps dependencies are cut, and a cut or unreadable pom is recorded
// as incomplete.
func Record(ctx context.Context, db Store, src *models.PackageDependencySource, r io.Reader) error {
	fr := &failureReader{r: io.LimitReader(r, pkgmaven.MaxPOMBytes)}

	model, parseErr := pkgdeps.ReadPOM(fr)
	if fr.err != nil {
		return fmt.Errorf("read pom: %w", fr.err)
	}

	recorded := *src

	var own pkgdeps.ResolvedPOM

	if parseErr == nil {
		own, parseErr = pkgdeps.ResolvePOM(model, "", nil)
	}

	if parseErr == nil {
		raw, err := json.Marshal(model)
		if err != nil {
			return fmt.Errorf("encode pom model: %w", err)
		}

		recorded.Model, recorded.Refs, recorded.Unresolved = raw, own.Refs, model.HasReferences()
	} else {
		own = pkgdeps.ResolvedPOM{}
	}

	deps, cut := dependencies(own.Deps, own.Deps)
	recorded.Incomplete = parseErr != nil || cut

	if err := db.ReplacePackageDependencies(ctx, &recorded, deps); err != nil {
		return fmt.Errorf("record pom dependencies: %w", err)
	}

	if parseErr != nil {
		return fmt.Errorf("%w: %w", ErrUnreadable, parseErr)
	}

	return nil
}

// Resolve resolves a recorded pom against the parents and BOMs stored on the
// server and replaces its dependencies with the result.
func Resolve(ctx context.Context, db ResolveStore, pom models.StalePOM) error {
	var model pkgdeps.POMModel
	if err := json.Unmarshal(pom.Model, &model); err != nil {
		return fmt.Errorf("decode pom model: %w", err)
	}

	seen := map[string]string{}
	lookup := func(group, artifact, version string) (*pkgdeps.POMModel, string, error) {
		raw, repoID, fingerprint, err := db.GetMavenPOMModel(ctx, group+":"+artifact, version, pom.RepositoryID)
		if err != nil {
			return nil, "", err //nolint:wrapcheck // ResolvePOM wraps it
		}

		seen[group+":"+artifact+":"+version] = fingerprint

		if raw == nil {
			return nil, "", nil
		}

		var found pkgdeps.POMModel
		if err := json.Unmarshal(raw, &found); err != nil {
			return nil, "", fmt.Errorf("decode pom model: %w", err)
		}

		return &found, repoID, nil
	}

	own, ownErr := pkgdeps.ResolvePOM(&model, "", nil)

	res, err := pkgdeps.ResolvePOM(&model, pom.RepositoryID, lookup)

	incomplete := false

	switch {
	case errors.Is(err, pkgdeps.ErrExpansionLimit) || errors.Is(ownErr, pkgdeps.ErrExpansionLimit):
		// Only what the pom alone states is kept.
		res.Deps, incomplete = own.Deps, true
	case err != nil:
		return err //nolint:wrapcheck // already says it resolves a pom
	}

	deps, cut := dependencies(res.Deps, own.Deps)

	if err := db.SaveResolvedPOM(ctx, pom, res.Refs, seen, incomplete || cut || res.Truncated, deps); err != nil {
		return fmt.Errorf("save resolved pom: %w", err)
	}

	return nil
}

// dependencies are the rows of the resolved dependencies of a pom, own being
// what the pom alone gives. cut reports that some were left out.
func dependencies(resolved, own []pkgdeps.POMDependency) ([]models.PackageDependency, bool) {
	alone := make(map[string]pkgdeps.POMDependency, len(own))
	for _, d := range own {
		if _, ok := alone[d.Name]; !ok {
			alone[d.Name] = d
		}

		alone[d.Name+"@"+d.Scope] = d
	}

	n := min(len(resolved), pkgdeps.MaxDeps)
	rows := make([]models.PackageDependency, 0, n)

	for _, d := range resolved[:n] {
		row := models.PackageDependency{
			Name:            d.Name,
			DeclaredVersion: d.Version + d.Range, // one of them is empty
			ResolvedVersion: d.Version,
			Scope:           d.Scope,
			Optional:        d.Optional,
			Via:             d.Via,
		}

		o, ok := alone[d.Name+"@"+d.Scope]
		if !ok {
			o, ok = alone[d.Name]
		}

		if ok {
			row.Own, row.OwnDeclared, row.OwnScope, row.OwnOptional = true, o.Version+o.Range, o.Scope, o.Optional
		}

		rows = append(rows, row)
	}

	return rows, len(resolved) > n
}
