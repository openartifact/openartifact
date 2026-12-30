// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package worker

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// blockingGroupStore blocks the generation at its first database call until
// its context ends.
type blockingGroupStore struct {
	GroupMetadataStore

	started chan struct{}
}

func (s *blockingGroupStore) GetRepositoryByID(ctx context.Context, _ string) (*models.Repository, error) {
	s.started <- struct{}{}
	<-ctx.Done()

	return nil, ctx.Err()
}

func newDetachedWorker(t *testing.T, slots int, genTimeout time.Duration) (*GroupMetadataWorker, *blockingGroupStore) {
	t.Helper()

	st := &blockingGroupStore{started: make(chan struct{}, 8)}
	w := NewGroupMetadataWorker(st, nil, nil, nil, nil, testLogger(t)).
		WithRegenLimiter(NewRegenLimiter(slots)).WithGenerationTimeout(genTimeout)
	w.q.setDrainTimeout(50 * time.Millisecond)

	return w, st
}

func waitDetachedSignal(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// A detached generation is part of shutdown: Stop cancels it, waits for it and
// leaves its limiter slot free.
func TestGroupStopWaitsForDetachedGeneration(t *testing.T) {
	w, st := newDetachedWorker(t, 1, time.Hour)

	callerCtx, cancelCaller := context.WithCancel(context.Background())
	res := make(chan error, 1)

	go func() { res <- w.Generate(callerCtx, "g", "dist", nil) }()

	waitDetachedSignal(t, "the generation to start", st.started)
	cancelCaller()

	if err := <-res; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller = %v, want its own cancellation", err)
	}

	w.Stop()

	if !w.q.limiter.acquire(context.Background()) {
		t.Fatal("limiter slot still held after Stop")
	}

	w.q.limiter.release()

	// Another group: a request for "g" could still join the call that is ending.
	if err := w.Generate(context.Background(), "other", "dist", nil); !errors.Is(err, errGroupWorkerStopped) {
		t.Fatalf("Generate after Stop = %v, want errGroupWorkerStopped", err)
	}
}

// A detached generation waiting for a slot is bounded by the generation
// timeout, so a backlog behind the limiter cannot pile up without a deadline.
func TestGroupDetachedGenerationWaitForSlotIsBounded(t *testing.T) {
	w, _ := newDetachedWorker(t, 1, 30*time.Millisecond)

	if !w.q.limiter.acquire(context.Background()) {
		t.Fatal("could not take the only slot")
	}

	defer w.q.limiter.release()

	err := w.Generate(context.Background(), "g", "dist", nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Generate = %v, want the generation deadline while waiting for a slot", err)
	}
}
