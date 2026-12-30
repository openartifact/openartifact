// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package worker

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/workq"
)

var errRecordTest = errors.New("database hiccup")

// recordingProcess is a queue that serves requests and records its own work, as
// in a process with server.role=all.
type recordingProcess struct {
	q *regenQueue[string]
	c *workq.Consumer
}

func newRecordingProcess(
	t *testing.T, f *cleanupSeed, run func(ctx context.Context, key string) error,
) *recordingProcess {
	t.Helper()

	p := &recordingProcess{
		q: newTestQueue(t, run),
		c: workq.NewConsumer(workq.NewStore(f.pg.GetDB()), testLogger(t)).WithPollInterval(20 * time.Millisecond),
	}
	p.q.setCodec(stringRegenCodec())
	p.q.serveFrom(p.c, nil)

	p.c.Start(context.Background())
	t.Cleanup(p.c.Stop)

	return p
}

func (f *cleanupSeed) regenRequests() int {
	f.t.Helper()

	var n int
	if err := f.pg.GetDB().QueryRowContext(f.t.Context(),
		`SELECT count(*) FROM worker_requests WHERE kind = 'regen:test'`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}

	return n
}

// lapseClaims lets the lease of every claim end.
func (f *cleanupSeed) lapseClaims() {
	f.t.Helper()

	f.exec(`UPDATE worker_requests SET claimed_until = now() - interval '1 second' WHERE claimed_until IS NOT NULL`)
}

func TestRecordedRegenerationIsRemovedOnceItSucceeded(t *testing.T) {
	f := newCleanupSeed(t)

	var runs atomic.Int32

	running, finish := make(chan struct{}), make(chan struct{})
	p := newRecordingProcess(t, f, func(context.Context, string) error {
		if runs.Add(1) == 1 {
			close(running)
			<-finish
		}

		return nil
	})

	p.q.Notify("repo")
	<-running

	if n := f.regenRequests(); n != 1 {
		t.Errorf("%d requests stored while the regeneration runs, want 1", n)
	}

	p.q.Notify("repo") // changed while it runs: one more run, one request
	close(finish)

	pollUntil(t, "the request to be removed", func() bool { return p.q.idle() && f.regenRequests() == 0 })

	if n := runs.Load(); n != 2 {
		t.Errorf("%d runs, want 2", n)
	}
}

func TestRecordedRegenerationIsRetriedAfterAFailure(t *testing.T) {
	f := newCleanupSeed(t)

	var runs atomic.Int32

	p := newRecordingProcess(t, f, func(context.Context, string) error {
		if runs.Add(1) == 1 {
			return errRecordTest
		}

		return nil
	})

	p.q.Notify("repo")
	pollUntil(t, "the first run", func() bool { return runs.Load() == 1 && p.q.idle() })

	if n := f.regenRequests(); n != 1 {
		t.Fatalf("%d requests after a failed run, want 1", n)
	}

	f.lapseClaims()
	pollUntil(t, "the retry", func() bool { return runs.Load() == 2 && f.regenRequests() == 0 })
}

// The regeneration of a process that was killed is done by the next one, and so
// is the one asked for while a process shuts down.
func TestRecordedRegenerationSurvivesTheProcess(t *testing.T) {
	f := newCleanupSeed(t)

	stuck := make(chan struct{})
	first := newRecordingProcess(t, f, func(ctx context.Context, _ string) error {
		close(stuck)
		<-ctx.Done()

		return ctx.Err()
	})
	first.q.drainTimeout = 50 * time.Millisecond

	first.q.Notify("killed")
	<-stuck
	first.c.Stop()
	first.q.Stop()
	first.q.Notify("late")

	if n := f.regenRequests(); n != 2 {
		t.Fatalf("%d requests left behind, want 2", n)
	}

	f.lapseClaims()

	var runs atomic.Int32

	newRecordingProcess(t, f, func(context.Context, string) error {
		runs.Add(1)
		return nil
	})
	pollUntil(t, "the next process to do both", func() bool { return runs.Load() == 2 && f.regenRequests() == 0 })
}

// Two processes serve the same key: the request a process recorded for work it
// already had outlives the run another process finishes.
func TestRecordedRegenerationOfAHeldKeyOutlivesAnotherProcess(t *testing.T) {
	f := newCleanupSeed(t)

	running, fail := make(chan struct{}), make(chan struct{})

	var runs atomic.Int32

	holder := newRecordingProcess(t, f, func(context.Context, string) error {
		if runs.Add(1) == 1 {
			close(running)
			<-fail
		}

		return errRecordTest
	})
	other := workq.NewConsumer(workq.NewStore(f.pg.GetDB()), testLogger(t))

	holder.q.Notify("repo")
	<-running

	at, ok, err := other.Record(t.Context(), "regen:test", "repo", nil)
	if err != nil || !ok {
		t.Fatalf("record = %v, %v", ok, err)
	}

	other.Hold("regen:test", "repo", at)
	holder.q.Notify("repo")
	other.Settle("regen:test", "repo", true)
	other.Flush(t.Context())

	if n := f.regenRequests(); n != 1 {
		t.Errorf("%d requests after the other process finished, want 1", n)
	}

	close(fail)
}
