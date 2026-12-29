// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package vuln

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	pkgapk "github.com/M0Rf30/pkgformat/apk"

	"github.com/openartifact/openartifact/internal/database/models"
)

// ApkStore is what ApkSources reads from the database.
type ApkStore interface {
	ListApkArtifacts(ctx context.Context, ids []string) ([]models.ApkArtifact, error)
	GetProxyCacheEntry(ctx context.Context, repoID, cacheKey string) (*models.ProxyCacheEntry, error)
}

// BlobReader reads a stored blob.
type BlobReader interface {
	Get(ctx context.Context, key string) (io.ReadCloser, error)
}

// ApkSource is a listed apk artifact with the package a scan looks up.
type ApkSource struct {
	RepositoryID string
	// ListName is the name the package listing shows: "branch/repo/name" of a
	// hosted package, the cache key of a proxied file.
	ListName string
	// Package has no Distro when the release, or for a proxied file the source
	// package, is not known: it is then not scanned.
	Package Package
}

// ApkSources resolves the apk files of hosted and proxy repositories: the
// Alpine release is the branch of their path ("v3.20/main/x86_64"), the source
// package comes from the package metadata, for a proxied file from the cached
// APKINDEX of its directory.
type ApkSources struct {
	store ApkStore
	blobs BlobReader
}

// NewApkSources creates an ApkSources.
func NewApkSources(store ApkStore, blobs BlobReader) *ApkSources {
	return &ApkSources{store: store, blobs: blobs}
}

// ApkIndexes caches the source packages of the APKINDEX files read, by
// repository and directory, so resolving many files reads each index once.
type ApkIndexes map[string]map[string]string

const apkIndexName = "APKINDEX.tar.gz"

// Resolve returns the apk artifacts among ids, by id. indexes may be nil.
func (s *ApkSources) Resolve(ctx context.Context, ids []string, indexes ApkIndexes) (map[string]ApkSource, error) {
	rows, err := s.store.ListApkArtifacts(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list apk artifacts: %w", err)
	}

	if indexes == nil {
		indexes = ApkIndexes{}
	}

	out := make(map[string]ApkSource, len(rows))

	for _, row := range rows {
		src, ok := ApkSource{
			RepositoryID: row.RepositoryID, ListName: row.ListName,
			Package: Package{
				Name: row.Name, Version: row.Version, Ecosystem: ecosystemAPK,
				Distro: AlpineDistro(row.Branch), Source: row.Origin,
			},
		}, true

		if row.CacheKey != "" {
			if src, ok, err = s.proxied(ctx, row, indexes); err != nil {
				return nil, err
			}
		}

		if ok {
			out[row.ID] = src
		}
	}

	return out, nil
}

// proxied resolves a cached file of a proxy; ok is false for a file that is no
// package of a "<branch>/<repo>/<arch>" directory.
func (s *ApkSources) proxied(ctx context.Context, row models.ApkArtifact, indexes ApkIndexes) (ApkSource, bool, error) {
	branch, _, _ := strings.Cut(row.CacheKey, "/")
	dir, file := path.Split(row.CacheKey)
	name, version, ok := pkgapk.ParseFileName(file)

	if !ok || strings.Count(row.CacheKey, "/") != 3 {
		return ApkSource{}, false, nil
	}

	src := ApkSource{
		RepositoryID: row.RepositoryID, ListName: row.CacheKey,
		Package: Package{Name: name, Version: version, Ecosystem: ecosystemAPK},
	}

	distro := AlpineDistro(branch)
	if distro == "" {
		return src, true, nil
	}

	origins, err := s.origins(ctx, row.RepositoryID, dir+apkIndexName, indexes)
	if err != nil {
		return ApkSource{}, false, err
	}

	// A file the cached index no longer lists has no known source package:
	// matching it by its own name would miss the advisories of a subpackage.
	if origin, listed := origins[file]; listed {
		src.Package.Distro, src.Package.Source = distro, origin
	}

	return src, true, nil
}

// origins returns the source package of every file of the cached index at key.
func (s *ApkSources) origins(ctx context.Context, repoID, key string, indexes ApkIndexes) (map[string]string, error) {
	id := repoID + "/" + key
	if origins, ok := indexes[id]; ok {
		return origins, nil
	}

	entry, err := s.store.GetProxyCacheEntry(ctx, repoID, key)
	if err != nil {
		return nil, fmt.Errorf("look up cached apk index: %w", err)
	}

	origins := map[string]string{}

	if entry != nil && entry.StatusCode == http.StatusOK && entry.BlobKey != "" {
		rc, err := s.blobs.Get(ctx, entry.BlobKey)
		if err != nil {
			return nil, fmt.Errorf("open cached apk index: %w", err)
		}
		defer func() { _ = rc.Close() }()

		pkgs, err := pkgapk.ParseIndex(rc)
		if err != nil {
			return nil, fmt.Errorf("read cached apk index %s: %w", key, err)
		}

		for i := range pkgs {
			origins[pkgs[i].FileName()] = pkgs[i].Origin
		}
	}

	indexes[id] = origins

	return origins, nil
}
