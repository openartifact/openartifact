// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package database

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/openartifact/openartifact/internal/database/dbsqlc"
)

const (
	// DefaultDownloadCountFlushInterval is how often batched download counts are
	// written when the configuration does not say.
	DefaultDownloadCountFlushInterval = 5 * time.Second

	// downloadCountKickAt is the number of distinct files with unwritten counts
	// that wakes the flusher before its interval is up.
	downloadCountKickAt = 10000

	// downloadCountMaxPending bounds the in-memory map: a count for a file that
	// does not fit (the flusher cannot keep up, or the database is down) is dropped.
	downloadCountMaxPending = 100000

	// downloadCountChunk is how many files one UPDATE writes, so a flush after a
	// long outage does not hold one huge set of row locks.
	downloadCountChunk = 5000

	downloadCountFlushTimeout = 30 * time.Second
)

// pendingDownloads is what one file gained since the last flush: the downloads
// and the time of the latest of them.
type pendingDownloads struct {
	n    int64
	last time.Time
}

// RestartDownloadTracking moves the time since which downloads are recorded to
// now. A restore brings back packages but not the downloads made since its
// source was written, so cleanup policies wait a whole window again.
func (p *core) RestartDownloadTracking(ctx context.Context) error {
	if _, err := p.GetDB().ExecContext(ctx, `UPDATE download_tracking SET started_at = now()`); err != nil {
		return fmt.Errorf("restart download tracking: %w", err)
	}

	return nil
}

// downloadKey names what was downloaded: a package file (id is its id, image and
// reference are empty) or the manifest of a docker image (id is the repository,
// reference the tag name or digest pulled).
type downloadKey struct {
	id, image, reference string
}

// compareDownloadKeys orders the package files before the docker references.
func compareDownloadKeys(a, b downloadKey) int {
	switch {
	case a.reference == "" && b.reference != "":
		return -1
	case a.reference != "" && b.reference == "":
		return 1
	}

	return cmp.Or(strings.Compare(a.id, b.id), strings.Compare(a.image, b.image), strings.Compare(a.reference, b.reference))
}

// downloadCounter coalesces the download counts of package files and docker
// manifests in memory and writes them with one batched statement per flush, so a download costs no
// database write of its own (a hot file otherwise serializes every download on
// one row lock). Counts are additive deltas: replicas flush independently and
// the sums add up; last_downloaded_at only moves forward, so it is the latest
// download of any replica. The zero value is ready to use.
//
// The counts are eventually consistent: a download shows in package_files.
// download_count and last_downloaded_at within one flush interval, and a
// process that dies without shutting down loses the counts since its last flush.
type downloadCounter struct {
	mu      sync.Mutex
	pending map[downloadKey]pendingDownloads
	dropped int64
	// interval is read once, by the first download (see core.startDownloadFlusher).
	interval time.Duration

	// flushMu serializes flushes: they take the whole pending map, and an
	// out-of-order failure merge would otherwise race the next flush.
	flushMu sync.Mutex

	kick     chan struct{}
	stop     chan struct{}
	done     chan struct{}
	started  sync.Once
	stopOnce sync.Once
}

// CountFileDownload records one download of a package file. It never blocks on
// the database: the count is written by the next flush (see FlushDownloadCounts).
func (p *core) CountFileDownload(fileID string) {
	p.countDownloadAt(downloadKey{id: fileID}, time.Now())
}

// CountDockerDownload records one pull of the manifest of image in the
// repository, by the tag name or digest the client asked for. Batched like
// CountFileDownload.
func (p *core) CountDockerDownload(repoID, image, reference string) {
	p.countDownloadAt(downloadKey{id: repoID, image: image, reference: reference}, time.Now())
}

// countDownloadAt records a download made at now. Samples can arrive out of
// order, so the entry keeps the later of its timestamp and now.
func (p *core) countDownloadAt(key downloadKey, now time.Time) {
	c := &p.downloads

	c.mu.Lock()

	if c.pending == nil {
		c.pending = make(map[downloadKey]pendingDownloads)
	}

	cur, known := c.pending[key]
	if !known && len(c.pending) >= downloadCountMaxPending {
		c.dropped++
		c.mu.Unlock()

		return
	}

	c.pending[key] = pendingDownloads{n: cur.n + 1, last: laterOf(cur.last, now)}
	kick := !known && len(c.pending) == downloadCountKickAt
	c.mu.Unlock()

	c.started.Do(func() { p.startDownloadFlusher() })

	if kick {
		select {
		case c.kick <- struct{}{}:
		default:
		}
	}
}

func (p *core) startDownloadFlusher() {
	c := &p.downloads

	interval := c.interval
	if interval <= 0 {
		interval = DefaultDownloadCountFlushInterval
	}

	c.kick = make(chan struct{}, 1)
	c.stop = make(chan struct{})
	c.done = make(chan struct{})

	go func() {
		defer close(c.done)

		tick := time.NewTicker(interval)
		defer tick.Stop()

		for {
			select {
			case <-tick.C:
			case <-c.kick:
			case <-c.stop:
				return
			}

			p.flushDownloadCountsQuiet()
		}
	}()
}

func (p *core) flushDownloadCountsQuiet() {
	ctx, cancel := context.WithTimeout(context.Background(), downloadCountFlushTimeout)
	defer cancel()

	if err := p.FlushDownloadCounts(ctx); err != nil && p.log != nil {
		p.log.Warnw("download count flush failed; the counts are kept for the next flush", "error", err)
	}
}

// stopDownloadCounter ends the periodic flush and writes what is still pending
// (core.Close calls it while the pool is open). Idempotent.
func (p *core) stopDownloadCounter() {
	c := &p.downloads

	// A download racing the first start must not start the flusher after the stop.
	c.started.Do(func() {})

	c.stopOnce.Do(func() {
		if c.stop != nil {
			close(c.stop)
			<-c.done
		}
	})

	p.flushDownloadCountsQuiet()
}

// FlushDownloadCounts writes the pending download counts, adding them to
// package_files.download_count and moving last_downloaded_at to the latest
// download. On failure the unwritten counts stay pending
// (merged with any recorded meanwhile) for the next flush.
func (p *core) FlushDownloadCounts(ctx context.Context) error {
	c := &p.downloads

	c.flushMu.Lock()
	defer c.flushMu.Unlock()

	c.mu.Lock()
	batch := c.pending
	c.pending = nil
	dropped := c.dropped
	c.dropped = 0
	c.mu.Unlock()

	if dropped > 0 && p.log != nil {
		p.log.Warnw("download counts dropped: too many files with unwritten counts", "dropped", dropped)
	}

	if len(batch) == 0 {
		return nil
	}

	keys := slices.Collect(maps.Keys(batch))

	// Sorted keys keep the row locks of every chunk, and of every replica's
	// flush, in one global order.
	slices.SortFunc(keys, compareDownloadKeys)

	files := len(keys)
	if i := slices.IndexFunc(keys, func(k downloadKey) bool { return k.reference != "" }); i >= 0 {
		files = i
	}

	for start := 0; start < len(keys); {
		end := min(start+downloadCountChunk, len(keys))

		var err error

		if start < files {
			end = min(end, files)
			err = p.writeFileDownloads(ctx, keys[start:end], batch)
		} else {
			err = p.writeDockerDownloads(ctx, keys[start:end], batch)
		}

		// A malformed id would fail every retry of its chunk forever; its counts
		// are worthless, so drop them. Anything else (database down, timeout) is
		// transient.
		var pgErr *pgconn.PgError
		if err != nil && (!errors.As(err, &pgErr) || !strings.HasPrefix(pgErr.Code, "22")) {
			p.restoreDownloadCounts(keys[start:], batch)

			return fmt.Errorf("write download counts: %w", err)
		}

		start = end
	}

	return nil
}

func (p *core) writeFileDownloads(ctx context.Context, keys []downloadKey, batch map[downloadKey]pendingDownloads) error {
	params := dbsqlc.AddFileDownloadsParams{
		Ids: make([]string, len(keys)), Counts: make([]int64, len(keys)), Lasts: make([]time.Time, len(keys)),
	}

	for i, k := range keys {
		params.Ids[i], params.Counts[i], params.Lasts[i] = k.id, batch[k].n, batch[k].last
	}

	return p.q.AddFileDownloads(ctx, params) //nolint:wrapcheck // the caller wraps and inspects it
}

func (p *core) writeDockerDownloads(ctx context.Context, keys []downloadKey, batch map[downloadKey]pendingDownloads) error {
	params := dbsqlc.AddDockerDownloadsParams{
		RepositoryIds: make([]string, len(keys)), Images: make([]string, len(keys)),
		Refs: make([]string, len(keys)), Lasts: make([]time.Time, len(keys)),
	}

	for i, k := range keys {
		params.RepositoryIds[i], params.Images[i], params.Refs[i], params.Lasts[i] = k.id, k.image, k.reference, batch[k].last
	}

	return p.q.AddDockerDownloads(ctx, params) //nolint:wrapcheck // the caller wraps and inspects it
}

// restoreDownloadCounts puts counts that could not be written back into the
// pending map, adding to whatever was recorded since.
func (p *core) restoreDownloadCounts(keys []downloadKey, batch map[downloadKey]pendingDownloads) {
	c := &p.downloads

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.pending == nil {
		c.pending = make(map[downloadKey]pendingDownloads, len(keys))
	}

	for _, key := range keys {
		cur, known := c.pending[key]
		if !known && len(c.pending) >= downloadCountMaxPending {
			c.dropped++
			continue
		}

		failed := batch[key]
		c.pending[key] = pendingDownloads{n: cur.n + failed.n, last: laterOf(cur.last, failed.last)}
	}
}

func laterOf(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}

	return a
}
