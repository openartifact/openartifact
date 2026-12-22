// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"strings"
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

// computeLatestVersion picks the "latest" dist-tag target. Non-deprecated
// stable releases win over non-deprecated prereleases, which win over
// deprecated versions; within a tier the highest semver precedence wins. A
// prerelease therefore never becomes latest while a stable release exists.
func computeLatestVersion(versions []models.NPMVersionState) string {
	var (
		best     string
		bestRank = -1
	)

	for _, v := range versions {
		rank := 0
		if !v.Deprecated {
			rank = 2
		}

		if !isPrerelease(v.Version) {
			rank++
		}

		if rank > bestRank || (rank == bestRank && compareSemver(v.Version, best) > 0) {
			best, bestRank = v.Version, rank
		}
	}

	return best
}

func isPrerelease(v string) bool {
	v, _, _ = strings.Cut(v, "+")
	_, pre, _ := strings.Cut(v, "-")

	return pre != ""
}

// compareSemver implements semver 2.0.0 precedence (build metadata ignored).
func compareSemver(a, b string) int {
	aNums, aPre := semverParts(a)
	bNums, bPre := semverParts(b)

	for i := range 3 {
		if c := compareNumeric(aNums[i], bNums[i]); c != 0 {
			return c
		}
	}

	switch {
	case aPre == "" && bPre == "":
		return 0
	case aPre == "":
		return 1
	case bPre == "":
		return -1
	}

	ai, bi := strings.Split(aPre, "."), strings.Split(bPre, ".")
	for i := 0; i < len(ai) && i < len(bi); i++ {
		if c := npm.ComparePrerelease(ai[i], bi[i]); c != 0 {
			return c
		}
	}

	return cmp.Compare(len(ai), len(bi))
}

// semverParts splits v into its major, minor and patch parts and the
// prerelease. Each part is kept as a canonical decimal string (no leading
// zeros, "0" when empty or not a number) so arbitrarily large components
// compare exactly instead of saturating a fixed-width integer.
func semverParts(v string) ([3]string, string) {
	v, _, _ = strings.Cut(strings.TrimPrefix(strings.TrimSpace(v), "v"), "+")
	v, pre, _ := strings.Cut(v, "-")
	parts := strings.SplitN(v, ".", 3)

	nums := [3]string{"0", "0", "0"}

	for i := 0; i < 3 && i < len(parts); i++ {
		nums[i] = canonicalDecimal(parts[i])
	}

	return nums, pre
}

// canonicalDecimal returns s without leading zeros, or "0" when s is empty or
// contains a non-digit.
func canonicalDecimal(s string) string {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return "0"
		}
	}

	if s = strings.TrimLeft(s, "0"); s == "" {
		return "0"
	}

	return s
}

// compareNumeric orders two canonical decimal strings by value: the longer
// one is larger, equal lengths compare lexically.
func compareNumeric(a, b string) int {
	if c := cmp.Compare(len(a), len(b)); c != 0 {
		return c
	}

	return strings.Compare(a, b)
}
