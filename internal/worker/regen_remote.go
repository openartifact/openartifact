// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"fmt"
	"time"

	"github.com/openartifact/openartifact/internal/workq"
)

// regenKindPrefix prefixes the format of a metadata regeneration request kind,
// e.g. "regen:npm".
const regenKindPrefix = "regen:"

const (
	// forwardTimeout bounds writing one request to the database.
	forwardTimeout = 5 * time.Second
	// forwardIdleWindow is how long notifyIfIdle on a forwarding queue leaves a
	// key alone after writing a request for it.
	forwardIdleWindow = 10 * time.Second
	// forwardedLimit is how many keys a forwarding queue remembers before it
	// forgets the ones outside the window.
	forwardedLimit = 1024
)

// RegenRemote is a metadata worker that can hand its regenerations to a worker
// process (server.role): a web process calls ForwardTo, so NotifyStale writes a
// request to the database instead of scheduling the regeneration in memory, and
// a process that runs the workers calls ServeFrom, so the requests it claims
// are scheduled on this worker.
type RegenRemote interface {
	ForwardTo(s *workq.Store)
	ServeFrom(c *workq.Consumer)
}

// regenCodec turns the key of a queue into the key and payload of a worker
// request, and back.
type regenCodec[K comparable] struct {
	encode func(K) (key string, payload []byte)
	decode func(workq.Request) (K, error)
}

// stringRegenCodec is the codec of the queues keyed by a repository or package
// id: the id is the key of the request.
func stringRegenCodec() regenCodec[string] {
	return regenCodec[string]{
		encode: func(id string) (string, []byte) { return id, nil },
		decode: func(r workq.Request) (string, error) { return r.Key, nil },
	}
}

func (q *regenQueue[K]) setCodec(c regenCodec[K]) { q.codec = c }

// forwardTo turns the queue into the front of a worker process: Notify writes a
// request to s, and nothing is scheduled here. Configure before the first
// Notify.
func (q *regenQueue[K]) forwardTo(s *workq.Store) {
	q.fwd = s
	q.forwarded = make(map[K]time.Time)
}

// forward writes the request for key. With onlyIfNew it leaves the key alone
// when a request for it was written within forwardIdleWindow or is waiting.
func (q *regenQueue[K]) forward(key K, onlyIfNew bool) {
	q.mu.Lock()

	if q.closing {
		q.mu.Unlock()
		q.log.Warnw("metadata regeneration dropped: worker is shutting down", "format", q.format, "key", fmt.Sprint(key))

		return
	}

	if onlyIfNew {
		now := time.Now()

		if at, ok := q.forwarded[key]; ok && now.Sub(at) < forwardIdleWindow {
			q.mu.Unlock()
			return
		}

		q.rememberForwardedLocked(key, now)
	}

	q.mu.Unlock()

	kind := regenKindPrefix + q.format
	id, payload := q.codec.encode(key)

	ctx, cancel := context.WithTimeout(context.Background(), forwardTimeout)
	defer cancel()

	put := q.fwd.Put
	if onlyIfNew {
		put = q.fwd.PutIfAbsent
	}

	if err := put(ctx, kind, id, payload); err != nil {
		q.log.Errorw("metadata regeneration could not be queued for the worker; the metadata stays stale until the next change",
			"format", q.format, "key", fmt.Sprint(key), "error", err)
	}
}

// regenRetry spaces the runs of a key that keeps failing.
type regenRetry struct {
	failures int       // consecutive failed runs
	until    time.Time // no retry before
	request  time.Time // the request the last retry was for
}

const (
	regenRetryMin = 30 * time.Second
	regenRetryMax = time.Hour
)

// spaceRetryLocked notes the outcome of a run of key for retryDue.
func (q *regenQueue[K]) spaceRetryLocked(key K, failed bool) {
	if !failed || q.settle == nil {
		delete(q.retries, key)
		return
	}

	r := q.retries[key]
	if r == nil {
		r = &regenRetry{}
		q.retries[key] = r
	}

	r.until = time.Now().Add(min(regenRetryMin<<min(r.failures, 10), regenRetryMax))
	r.failures++
}

// retryDue reports whether the request for key made at requested is to be run
// now. A key that failed waits longer after every failure, up to regenRetryMax,
// unless the request is a new one.
func (q *regenQueue[K]) retryDue(key K, requested time.Time) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	r := q.retries[key]
	if r == nil {
		return true
	}

	if !requested.After(r.request) && time.Now().Before(r.until) {
		return false
	}

	r.request = requested

	return true
}

// recordWork is Notify on a process that runs its regenerations itself: the
// request is stored first, claimed by this process, and deleted when the run
// has succeeded. If the process dies, or the run fails, the request is claimed
// again once its lease lapses. A notification for a key that is held already
// refreshes the row, so that a run of another process cannot delete it. Beyond
// the claims a process may hold, the request is left to the poll. If it cannot
// be stored, the regeneration still runs here.
func (q *regenQueue[K]) recordWork(c *workq.Consumer, kind string, key K) {
	id, payload := q.codec.encode(key)

	q.mu.Lock()
	closing := q.closing
	q.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), forwardTimeout)
	defer cancel()

	if closing {
		if err := c.Leave(ctx, kind, id, payload); err != nil {
			q.log.Errorw("metadata regeneration dropped: worker is shutting down", "format", q.format, "key", fmt.Sprint(key), "error", err)
		}

		return
	}

	at, ok, err := c.Record(ctx, kind, id, payload)

	switch {
	case err != nil:
		q.log.Warnw("metadata regeneration could not be recorded; it is lost if this process stops before it has run",
			"format", q.format, "key", fmt.Sprint(key), "error", err)
	case !ok:
		return
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	if ok {
		c.Hold(kind, id, at)
	}

	q.notifyLocked(key)
}

func (q *regenQueue[K]) rememberForwardedLocked(key K, now time.Time) {
	if len(q.forwarded) >= forwardedLimit {
		for k, at := range q.forwarded {
			if now.Sub(at) >= forwardIdleWindow {
				delete(q.forwarded, k)
			}
		}
	}

	q.forwarded[key] = now
}

// serveFrom registers the queue as the handler of its format's requests on c:
// each claimed request is scheduled here, passed to also (what else the worker
// does for a stale key; may be nil), and deleted once the regeneration it
// scheduled finished. The regenerations this process starts itself are recorded as such
// requests too (recordWork). Configure before the first Notify.
func (q *regenQueue[K]) serveFrom(c *workq.Consumer, also func(K)) {
	kind := regenKindPrefix + q.format

	c.Handle(kind, func(_ context.Context, r workq.Request) workq.Result {
		key, err := q.codec.decode(r)
		if err != nil {
			q.log.Errorw("dropping a malformed metadata regeneration request", "format", q.format, "key", r.Key, "error", err)
			return workq.Done
		}

		if !q.retryDue(key, r.RequestedAt) {
			return workq.Retry
		}

		// Not through Notify: the request is stored and claimed already.
		q.mu.Lock()
		q.notifyLocked(key)
		q.mu.Unlock()

		if also != nil {
			also(key)
		}

		return workq.Later
	})

	q.settle = func(key K, done bool) {
		id, _ := q.codec.encode(key)
		c.Settle(kind, id, done)
	}

	q.record = func(key K) { q.recordWork(c, kind, key) }
}
