// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package webhook

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openartifact/openartifact/internal/database/models"
)

// fairnessDB is a store of two webhooks, "slow" and "healthy", that numbers the
// deliveries it records.
type fairnessDB struct {
	DispatcherStore

	hooks []*models.Webhook

	mu  sync.Mutex
	seq int
}

func (db *fairnessDB) ListWebhooksForEvent(context.Context, string, string) ([]*models.Webhook, error) {
	return db.hooks, nil
}

func (db *fairnessDB) GetWebhook(_ context.Context, id string) (*models.Webhook, error) {
	for _, wh := range db.hooks {
		if wh.ID == id {
			return wh, nil
		}
	}

	return nil, nil
}

func (db *fairnessDB) CreateWebhookDelivery(_ context.Context, d *models.WebhookDelivery) error {
	db.mu.Lock()
	defer db.mu.Unlock()

	db.seq++
	d.ID = strconv.Itoa(db.seq)

	return nil
}

func (*fairnessDB) UpdateWebhookDelivery(context.Context, *models.WebhookDelivery) error { return nil }

// An endpoint that never answers must not take the workers from the others: a
// burst reaches the healthy receiver while the slow one holds its share.
func TestSlowWebhookDoesNotDelayTheOthers(t *testing.T) {
	t.Setenv("OPENARTIFACT_ALLOW_PRIVATE_UPSTREAMS", "true")

	const events = 100

	var slowNow, slowPeak atomic.Int32

	done := make(chan struct{})
	healthy := make(chan struct{}, events)

	slowSrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		if n := slowNow.Add(1); n > slowPeak.Load() {
			slowPeak.Store(n)
		}

		<-done
	}))
	t.Cleanup(slowSrv.Close)

	healthySrv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { healthy <- struct{}{} }))
	t.Cleanup(healthySrv.Close)

	db := &fairnessDB{hooks: []*models.Webhook{
		{ID: "slow", URL: slowSrv.URL, Enabled: true, ContentType: "application/json", MaxRetries: 1, TimeoutSeconds: 30},
		{ID: "healthy", URL: healthySrv.URL, Enabled: true, ContentType: "application/json", MaxRetries: 1, TimeoutSeconds: 30},
	}}

	d := NewDispatcher(db, newTestLogger(t))
	d.Start()
	t.Cleanup(func() {
		close(done)
		d.Stop()
	})

	for range events {
		d.Dispatch(t.Context(), "", EventArtifactUploaded, map[string]any{"a": 1})
	}

	deadline := time.After(10 * time.Second)

	for i := range events {
		select {
		case <-healthy:
		case <-deadline:
			t.Fatalf("the healthy webhook got %d of %d deliveries", i, events)
		}
	}

	if got := slowPeak.Load(); got > workersPerWebhook {
		t.Errorf("the slow webhook held %d workers, want at most %d", got, workersPerWebhook)
	}
}

// Deliveries over the share of their webhook wait and are all sent, in order.
func TestDeliveriesOverTheShareAreAllSent(t *testing.T) {
	d := NewDispatcher(nil, newTestLogger(t))

	const n = 7
	for i := range n {
		if !d.enqueue(&models.WebhookDelivery{ID: strconv.Itoa(i), WebhookID: "w"}) {
			t.Fatalf("delivery %d refused", i)
		}
	}

	if got := len(d.queue); got != workersPerWebhook {
		t.Fatalf("%d deliveries handed to the workers, want %d", got, workersPerWebhook)
	}

	for i := range n {
		del := <-d.queue
		if del.ID != strconv.Itoa(i) {
			t.Errorf("delivery %s sent at position %d", del.ID, i)
		}

		d.finish(del)
	}

	if len(d.queue) != 0 || len(d.shares) != 0 {
		t.Errorf("left behind: %d queued, %d shares", len(d.queue), len(d.shares))
	}

	if !d.enqueue(&models.WebhookDelivery{ID: "0", WebhookID: "w"}) {
		t.Error("a finished delivery cannot be queued again")
	}
}

// A full backlog of one webhook refuses its next delivery, which stays pending
// for the retry loop, and leaves room for the others.
func TestFullBacklogOfOneWebhookLeavesRoomForOthers(t *testing.T) {
	d := NewDispatcher(nil, newTestLogger(t))

	for i := range workersPerWebhook + maxBacklogPerWebhook {
		if !d.enqueue(&models.WebhookDelivery{ID: strconv.Itoa(i), WebhookID: "slow"}) {
			t.Fatalf("delivery %d refused", i)
		}
	}

	over := &models.WebhookDelivery{ID: "over", WebhookID: "slow"}
	if d.enqueue(over) {
		t.Error("a delivery over the backlog limit was queued")
	}

	if _, inflight := d.inflight.Load(over.ID); inflight {
		t.Error("the refused delivery is still marked in flight, so the retry loop would skip it")
	}

	if !d.enqueue(&models.WebhookDelivery{ID: "h", WebhookID: "healthy"}) {
		t.Error("the other webhook's delivery was refused")
	}
}
