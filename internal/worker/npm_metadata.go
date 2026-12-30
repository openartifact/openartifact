// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/internal/metrics"
	"github.com/openartifact/openartifact/internal/workq"
	"github.com/openartifact/openartifact/pkg/logger"
	"github.com/openartifact/openartifact/pkg/npm"
)

// NPMMetadataStore is the part of the database NPMMetadataWorker needs.
type NPMMetadataStore interface {
	GetNPMVersionStates(ctx context.Context, packageID string) ([]models.NPMVersionState, error)
	UpdateNPMPackageLatestVersion(ctx context.Context, packageID string, latestVersion string) error
}

type NPMMetadataWorker struct {
	db    NPMMetadataStore
	log   *logger.Logger
	sqlDB *sql.DB
	q     *regenQueue[string]
}

func NewNPMMetadataWorker(db NPMMetadataStore, log *logger.Logger, sqlDB *sql.DB, reg *metrics.Registry) *NPMMetadataWorker {
	w := &NPMMetadataWorker{db: db, log: log, sqlDB: sqlDB}
	w.q = newRegenQueue("npm", log, w.regenerate)
	w.q.setCodec(stringRegenCodec())
	w.q.setMetrics(reg)

	return w
}

// ForwardTo makes NotifyStale write a worker request to s instead of scheduling
// the regeneration here (server.role=web); see RegenRemote.
func (w *NPMMetadataWorker) ForwardTo(s *workq.Store) { w.q.forwardTo(s) }

// ServeFrom makes the worker regenerate what the requests claimed by c ask for.
func (w *NPMMetadataWorker) ServeFrom(c *workq.Consumer) { w.q.serveFrom(c, w.q.Notify) }

func (w *NPMMetadataWorker) WithDebounce(d time.Duration) *NPMMetadataWorker {
	w.q.setDebounce(d)
	return w
}

// WithDrainTimeout sets how long Stop waits for pending regenerations (default
// 10s); `openartifact rebuild` raises it to wait for a whole rebuilt catalogue.
func (w *NPMMetadataWorker) WithDrainTimeout(d time.Duration) *NPMMetadataWorker {
	w.q.setDrainTimeout(d)
	return w
}

// WithRegenLimiter shares a concurrency limiter with the other metadata workers.
func (w *NPMMetadataWorker) WithRegenLimiter(l *RegenLimiter) *NPMMetadataWorker {
	w.q.setLimiter(l)
	return w
}

// NotifyStale schedules a coalesced regeneration of the package's denormalized
// metadata.
func (w *NPMMetadataWorker) NotifyStale(packageID string) {
	w.q.Notify(packageID)
}

// Stop drains pending regenerations and waits for running ones (bounded).
func (w *NPMMetadataWorker) Stop() {
	w.q.Stop()
}

// RegenError reports the regenerations that failed or that Stop abandoned.
func (w *NPMMetadataWorker) RegenError() error { return w.q.failure() }

func (w *NPMMetadataWorker) regenerate(ctx context.Context, packageID string) error {
	if w.sqlDB != nil {
		release, err := lockForRegeneration(ctx, w.sqlDB, "npm:"+packageID)
		if err != nil {
			return fmt.Errorf("npm worker: %w", err)
		}
		defer release()
	}

	// Only live versions are returned: trashed versions never count towards
	// latest, and a restored one counts again on the next run (the trash API
	// notifies after a restore). Their manifests stay in the database; only the
	// version number and the deprecation flag are read.
	versions, err := w.db.GetNPMVersionStates(ctx, packageID)
	if err != nil {
		return fmt.Errorf("npm worker: getting versions of %s: %w", packageID, err)
	}

	// With no live version left (everything unpublished or trashed) latest is
	// cleared rather than left pointing at a hidden version.
	latest := computeLatestVersion(versions)

	if err := w.db.UpdateNPMPackageLatestVersion(ctx, packageID, latest); err != nil {
		return fmt.Errorf("npm worker: updating latest version of %s: %w", packageID, err)
	}

	w.log.Infow("npm packument denormalization updated", "package_id", packageID, "latest_version", latest)

	return nil
}

// computeLatestVersion picks the "latest" version of a package (npm.Latest).
func computeLatestVersion(versions []models.NPMVersionState) string {
	return npm.Latest(func(yield func(string, bool) bool) {
		for _, v := range versions {
			if !yield(v.Version, v.Deprecated) {
				return
			}
		}
	})
}
