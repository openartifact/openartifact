// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/tiering"
	"github.com/openartifact/openartifact/internal/worker"
	"github.com/openartifact/openartifact/internal/workq"
	"github.com/openartifact/openartifact/pkg/logger"
)

func TestTierMoverControl(t *testing.T) {
	pg := freshPostgres(t, 10)
	db := pg.GetDB()
	ctx := t.Context()
	a, b := tiering.NewMoverControl(db), tiering.NewMoverControl(db)

	assertTierAdmission(t, ctx, db, a, b)
	assertTierCompletion(t, ctx, a, b)
	assertTierRepair(t, ctx, db, a, b)
}

func assertTierAdmission(t *testing.T, ctx context.Context, db *sql.DB, a, b *tiering.MoverControl) {
	t.Helper()

	type answer struct {
		receipt tiering.MoverReceipt
		err     error
	}

	results := make(chan answer, 2)
	for _, store := range []*tiering.MoverControl{a, b} {
		go func() {
			receipt, err := store.Request(ctx)
			results <- answer{receipt, err}
		}()
	}

	started := 0
	for range 2 {
		got := <-results
		if got.err != nil || got.receipt.Generation != 1 {
			t.Fatalf("request = %+v", got)
		}

		if got.receipt.Started {
			started++
		}
	}

	if started != 1 {
		t.Fatalf("started %d distinct generations", started)
	}

	var count int

	err := db.QueryRowContext(ctx, `
		SELECT count(*) FROM worker_requests WHERE kind = $1 AND key = '1' AND payload IS NULL`,
		tiering.MoverRequestKind).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("queue count = %d, %v", count, err)
	}

	before, err := b.Status(ctx)
	if err != nil || before.RequestedAt == nil || before.CompletedGeneration != 0 {
		t.Fatalf("initial state = %+v, %v", before, err)
	}

	receipt, err := a.Request(ctx)
	if err != nil || receipt.Generation != 1 || receipt.Started {
		t.Fatalf("duplicate = %+v, %v", receipt, err)
	}

	after, err := b.Status(ctx)
	if err != nil || after.RequestedAt == nil || !after.RequestedAt.Equal(*before.RequestedAt) {
		t.Fatalf("duplicate changed request time: %+v, %v", after, err)
	}
}

func assertTierCompletion(t *testing.T, ctx context.Context, a, b *tiering.MoverControl) {
	t.Helper()

	st := tiering.PassStats{StartedAt: time.Now(), FinishedAt: time.Now().Add(time.Second), Moved: 2}
	ok, err := a.Complete(ctx, 1, st)
	if err != nil || !ok {
		t.Fatalf("complete first = %v, %v", ok, err)
	}

	receipt, err := b.Request(ctx)
	if err != nil || receipt.Generation != 2 || !receipt.Started {
		t.Fatalf("second request = %+v, %v", receipt, err)
	}

	ok, err = a.Complete(ctx, 1, st)
	if err != nil || ok {
		t.Fatalf("stale completion = %v, %v", ok, err)
	}

	ok, err = a.Complete(ctx, 3, st)
	if err != nil || ok {
		t.Fatalf("future completion = %v, %v", ok, err)
	}

	scheduled := st
	scheduled.Moved = 7

	if err := b.RecordScheduledPass(ctx, scheduled); err != nil {
		t.Fatal(err)
	}

	after, err := a.Status(ctx)
	if err != nil || after.RequestedGeneration != 2 || after.CompletedGeneration != 1 ||
		after.LastPass == nil || after.LastPass.Moved != 7 ||
		after.LastManualPass == nil || after.LastManualPass.Moved != 2 {
		t.Fatalf("scheduled pass changed manual state: %+v, %v", after, err)
	}
}

func assertTierRepair(t *testing.T, ctx context.Context, db *sql.DB, a, b *tiering.MoverControl) {
	t.Helper()

	if _, err := db.ExecContext(ctx, "DELETE FROM worker_requests WHERE kind = $1 AND key = '2'",
		tiering.MoverRequestKind); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := b.RepairOutstanding(ctx); err != nil {
			t.Fatal(err)
		}
	}

	var count int
	err := db.QueryRowContext(ctx, "SELECT count(*) FROM worker_requests WHERE kind = $1 AND key = '2'",
		tiering.MoverRequestKind).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("repaired queue count = %d, %v", count, err)
	}

	st := tiering.PassStats{StartedAt: time.Now(), FinishedAt: time.Now().Add(time.Second), Moved: 2, Aborted: true}
	ok, err := b.Complete(ctx, 2, st)
	if err != nil || !ok {
		t.Fatalf("complete aborted pass = %v, %v", ok, err)
	}

	after, err := a.Status(ctx)
	if err != nil || after.CompletedGeneration != 2 || after.LastManualPass == nil || !after.LastManualPass.Aborted {
		t.Fatalf("aborted result = %+v, %v", after, err)
	}
}

func TestTierMoverControlQueueRollback(t *testing.T) {
	db := freshPostgres(t, 10).GetDB()
	ctx := t.Context()
	store := tiering.NewMoverControl(db)

	_, err := db.ExecContext(ctx, `
		ALTER TABLE worker_requests ADD CONSTRAINT reject_tier_request CHECK (kind <> 'tiering:run')`)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := store.Request(ctx); err == nil {
		t.Fatal("expected queue insertion failure")
	}

	st, err := store.Status(ctx)
	if err != nil || st.RequestedGeneration != 0 || st.RequestedAt != nil {
		t.Fatalf("partial request persisted: %+v, %v", st, err)
	}

	_, err = db.ExecContext(ctx, "ALTER TABLE worker_requests DROP CONSTRAINT reject_tier_request")
	if err != nil {
		t.Fatal(err)
	}

	got, err := store.Request(ctx)
	if err != nil || got.Generation != 1 || !got.Started {
		t.Fatalf("request after rollback = %+v, %v", got, err)
	}
}

// A web process never starts its worker loop. The other replica consumes its
// durable request even with scheduled passes disabled.
func TestTierMoverSplitWorker(t *testing.T) {
	db := freshPostgres(t, 10).GetDB()
	ctx := t.Context()
	log, err := logger.New("error", "json", "stderr")
	if err != nil {
		t.Fatal(err)
	}
	webPass, workerPass := &tierSplitPass{}, &tierSplitPass{}
	web := worker.NewTierMoverWorker(webPass, db, log, 0, true)
	background := worker.NewTierMoverWorker(workerPass, db, log, 0, true)
	consumer := workq.NewConsumer(workq.NewStore(db), log).WithPollInterval(20 * time.Millisecond)
	background.ServeFrom(consumer)
	// Request before any worker exists; the DB must retain its admission.
	started, err := web.Request(ctx)
	if err != nil || !started {
		t.Fatalf("web request = %v, %v", started, err)
	}
	started, err = web.Request(ctx)
	if err != nil || started {
		t.Fatalf("duplicate = %v, %v", started, err)
	}
	status, err := web.SharedStatus(ctx)
	if err != nil || !status.Running || status.LastPass != nil {
		t.Fatalf("queued status = %+v, %v", status, err)
	}
	background.Start()
	consumer.Start(ctx)
	t.Cleanup(func() { consumer.Stop(); background.Stop(); consumer.Release(context.Background()); web.Stop() })
	deadline := time.Now().Add(10 * time.Second)
	for {
		status, err = web.SharedStatus(ctx)
		if err == nil && !status.Running && status.LastPass != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pass not completed: %+v, %v", status, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if status.LastPass.Moved != 1 || webPass.calls.Load() != 0 || workerPass.calls.Load() != 1 {
		t.Fatalf("pass=%+v web=%d worker=%d", status.LastPass, webPass.calls.Load(), workerPass.calls.Load())
	}
}

type tierSplitPass struct{ calls atomic.Int32 }

func (p *tierSplitPass) RunPass(context.Context) (tiering.PassStats, error) {
	p.calls.Add(1)
	return tiering.PassStats{StartedAt: time.Now(), FinishedAt: time.Now(), Moved: 1}, nil
}
