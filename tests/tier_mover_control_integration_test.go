// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package integration_test

import (
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/tiering"
)

func TestTierMoverControl(t *testing.T) {
	pg := freshPostgres(t, 10)
	db := pg.GetDB()
	ctx := t.Context()
	a, b := tiering.NewMoverControl(db), tiering.NewMoverControl(db)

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

	st := tiering.PassStats{StartedAt: time.Now(), FinishedAt: time.Now().Add(time.Second), Moved: 2}
	ok, err := a.Complete(ctx, 1, st)
	if err != nil || !ok {
		t.Fatalf("complete first = %v, %v", ok, err)
	}

	receipt, err = b.Request(ctx)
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

	after, err = a.Status(ctx)
	if err != nil || after.RequestedGeneration != 2 || after.CompletedGeneration != 1 ||
		after.LastPass == nil || after.LastPass.Moved != 7 ||
		after.LastManualPass == nil || after.LastManualPass.Moved != 2 {
		t.Fatalf("scheduled pass changed manual state: %+v, %v", after, err)
	}

	if _, err := db.ExecContext(ctx, "DELETE FROM worker_requests WHERE kind = $1 AND key = '2'",
		tiering.MoverRequestKind); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := b.RepairOutstanding(ctx); err != nil {
			t.Fatal(err)
		}
	}

	err = db.QueryRowContext(ctx, "SELECT count(*) FROM worker_requests WHERE kind = $1 AND key = '2'",
		tiering.MoverRequestKind).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("repaired queue count = %d, %v", count, err)
	}

	st.Aborted = true
	ok, err = b.Complete(ctx, 2, st)
	if err != nil || !ok {
		t.Fatalf("complete aborted pass = %v, %v", ok, err)
	}

	after, err = a.Status(ctx)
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
