// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/storage"
	"github.com/openartifact/openartifact/internal/workq"
	"github.com/openartifact/openartifact/pkg/logger"
	"github.com/openartifact/openartifact/pkg/xbps"
)

// XbpsSignerResolver resolves the signer of a repository (*xbpskeys.Service);
// the signer is nil when the server has no secret key to seal one with.
type XbpsSignerResolver interface {
	SignerForRepo(ctx context.Context, repo *models.Repository) (*xbps.Signer, error)
}

// XbpsMetadataStore is the part of the database XbpsMetadataWorker needs.
type XbpsMetadataStore interface {
	generatedMetadataStore
	GetRepositoryByID(ctx context.Context, id string) (*models.Repository, error)
	ListXbpsPackages(ctx context.Context, repoID string) ([]*models.XbpsPackage, error)
}

// XbpsMetadataWorker regenerates the <arch>-repodata indexes of hosted xbps
// repositories: for each architecture the newest version of every package, with
// the public key that signs the packages. Runs are coalesced by the
// regeneration queue.
type XbpsMetadataWorker struct {
	db        XbpsMetadataStore
	blobStore storage.BlobStore
	signers   XbpsSignerResolver
	log       *logger.Logger
	q         *regenQueue[string]
	onStale   func(repoID string)
}

// NewXbpsMetadataWorker creates the worker. signers may be nil: the indexes
// then carry no key.
func NewXbpsMetadataWorker(
	db XbpsMetadataStore,
	blobStore storage.BlobStore,
	signers XbpsSignerResolver,
	log *logger.Logger,
) *XbpsMetadataWorker {
	w := &XbpsMetadataWorker{db: db, blobStore: blobStore, signers: signers, log: log}
	w.q = newRegenQueue("xbps", log, w.regenerate)
	w.q.setCodec(stringRegenCodec())

	return w
}

// ForwardTo makes NotifyStale write a worker request to s instead of scheduling
// the regeneration here (server.role=web); see RegenRemote.
func (w *XbpsMetadataWorker) ForwardTo(s *workq.Store) { w.q.forwardTo(s) }

// ServeFrom makes the worker regenerate what the requests claimed by c ask for.
func (w *XbpsMetadataWorker) ServeFrom(c *workq.Consumer) { w.q.serveFrom(c, w.NotifyStale) }

// WithDebounce sets how long a burst of uploads is coalesced.
func (w *XbpsMetadataWorker) WithDebounce(d time.Duration) *XbpsMetadataWorker {
	w.q.setDebounce(d)
	return w
}

// WithMetrics records regeneration counts and durations in reg.
func (w *XbpsMetadataWorker) WithMetrics(reg *metrics.Registry) *XbpsMetadataWorker {
	w.q.setMetrics(reg)
	return w
}

// WithDrainTimeout sets how long Stop waits for pending regenerations.
func (w *XbpsMetadataWorker) WithDrainTimeout(d time.Duration) *XbpsMetadataWorker {
	w.q.setDrainTimeout(d)
	return w
}

// WithRegenLimiter shares a concurrency limiter with the other metadata workers.
func (w *XbpsMetadataWorker) WithRegenLimiter(l *RegenLimiter) *XbpsMetadataWorker {
	w.q.setLimiter(l)
	return w
}

// NotifyStale schedules a coalesced regeneration of the repository's indexes.
func (w *XbpsMetadataWorker) NotifyStale(repoID string) {
	w.q.Notify(repoID)

	if w.onStale != nil {
		w.onStale(repoID)
	}
}

// Stop drains pending regenerations and waits for running ones (bounded).
func (w *XbpsMetadataWorker) Stop() { w.q.Stop() }

func (w *XbpsMetadataWorker) regenerate(ctx context.Context, repoID string) error {
	if sqlDB := w.db.GetDB(); sqlDB != nil {
		release, err := lockForRegeneration(ctx, sqlDB, "xbps:"+repoID)
		if err != nil {
			return fmt.Errorf("xbps worker: repository %s: %w", repoID, err)
		}

		defer release()
	}

	repo, err := w.db.GetRepositoryByID(ctx, repoID)
	if err != nil {
		return fmt.Errorf("xbps worker: loading repository %s: %w", repoID, err)
	}

	if repo == nil || repo.Format != "xbps" {
		return nil
	}

	pkgs, err := w.db.ListXbpsPackages(ctx, repoID)
	if err != nil {
		return fmt.Errorf("xbps worker: listing packages: %w", err)
	}

	// A resolution failure aborts the run: replacing an index that carries the
	// key by one without it would make every client refuse the repository.
	var meta xbps.Dict

	if w.signers != nil {
		signer, err := w.signers.SignerForRepo(ctx, repo)
		if err != nil {
			return fmt.Errorf("xbps worker: resolving signing key: %w", err)
		}

		if signer != nil {
			meta = xbps.Meta(signer.Public())
		}
	}

	blobs, err := renderXbpsRepodata(pkgs, meta)
	if err != nil {
		return err
	}

	err = publishGenerated(ctx, w.db, w.blobStore, w.log, "xbps worker", "xbps", repoID,
		`SELECT path, blob_sha256 FROM repository_metadata WHERE repository_id = $1 AND path LIKE '%-repodata'`, blobs)
	if err != nil {
		return err
	}

	w.log.Infow("xbps metadata regeneration complete", "repo_id", repoID, "documents", len(blobs))

	return nil
}

// renderXbpsRepodata renders the <arch>-repodata of every architecture that has
// a package built for it (a noarch package is listed in each of them), keyed by
// repository_metadata path. meta is index-meta.plist; empty for an unsigned
// repository.
func renderXbpsRepodata(pkgs []*models.XbpsPackage, meta xbps.Dict) (map[string][]byte, error) {
	arches := make(map[string]struct{})

	for _, p := range pkgs {
		if p.Arch != xbps.ArchNoarch {
			arches[p.Arch] = struct{}{}
		}
	}

	blobs := make(map[string][]byte, len(arches))

	for arch := range arches {
		index, err := xbpsIndex(pkgs, arch)
		if err != nil {
			return nil, err
		}

		data, err := xbps.BuildRepodata(index, meta)
		if err != nil {
			return nil, fmt.Errorf("xbps worker: building repodata of %s: %w", arch, err)
		}

		blobs[xbps.RepodataName(arch)] = data
	}

	return blobs, nil
}

// xbpsIndex returns the index.plist entries of one architecture: the newest
// version of every package name built for it or for noarch, as xbps-rindex
// keeps one entry per name. At the same version the architecture-specific
// package wins.
func xbpsIndex(pkgs []*models.XbpsPackage, arch string) (map[string]xbps.Dict, error) {
	newest := make(map[string]*models.XbpsPackage)

	for _, p := range pkgs {
		if p.Arch != arch && p.Arch != xbps.ArchNoarch {
			continue
		}

		cur, ok := newest[p.Name]
		if !ok {
			newest[p.Name] = p
			continue
		}

		cmp := xbps.CompareVersions(p.Version, cur.Version)
		if cmp > 0 || (cmp == 0 && cur.Arch == xbps.ArchNoarch && p.Arch != xbps.ArchNoarch) {
			newest[p.Name] = p
		}
	}

	names := make([]string, 0, len(newest))
	for name := range newest {
		names = append(names, name)
	}

	sort.Strings(names)

	index := make(map[string]xbps.Dict, len(names))

	for _, name := range names {
		p := newest[name]

		props, err := xbps.FromJSON(p.Props)
		if err != nil {
			return nil, fmt.Errorf("xbps worker: properties of %s: %w", p.Filename, err)
		}

		index[name] = xbps.IndexEntry(props, p.BlobSHA256, p.SizeBytes)
	}

	return index, nil
}
