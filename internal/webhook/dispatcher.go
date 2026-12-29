// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

// Event types.
const (
	EventArtifactUploaded = "artifact.uploaded"
	EventArtifactDeleted  = "artifact.deleted"
	EventRepoCreated      = "repository.created"
	EventRepoDeleted      = "repository.deleted"
	// EventArtifactRestored and EventRepoRestored fire when an item leaves the
	// trash; EventArtifactPurged and EventRepoPurged when it is removed for
	// good (by an admin or the retention purge). The deleted events fire for
	// every delete, soft or hard.
	EventArtifactRestored = "artifact.restored"
	EventArtifactPurged   = "artifact.purged"
	EventRepoRestored     = "repository.restored"
	EventRepoPurged       = "repository.purged"
	// EventBundlePromoted fires once a release bundle has been copied into the
	// target repository of a pipeline stage. It is delivered to the webhooks of
	// the target repository and the global ones.
	EventBundlePromoted = "bundle.promoted"
	// EventVulnerabilityNew fires when the OSV mirror's re-match finds a
	// stored package version affected by an advisory it was not known to be
	// affected by. It is delivered to the webhooks of the repository holding
	// the version and the global ones.
	EventVulnerabilityNew = "vulnerability.new"
	// EventScanCompleted fires when a vulnerability, license or secret scan of
	// an artifact reaches a final status. It is delivered to the webhooks of
	// the scanned repository and the global ones.
	EventScanCompleted = "scan.completed"
	// EventVulnerabilityFound fires when a vulnerability scan that completed
	// (or completed partially) found at least one advisory. Unlike
	// vulnerability.new, which reports advisories a re-match newly attributes
	// to a stored version, it reports the findings of one scan.
	EventVulnerabilityFound = "vulnerability.found"
	// EventQuarantineChanged fires when an artifact is quarantined or released
	// from quarantine, by a person or by a blocking license policy.
	EventQuarantineChanged = "quarantine.changed"
	// EventBundleCheckUpdated fires when an external check is reported against
	// a release bundle. It is delivered to the webhooks of the bundle's first
	// source repository and the global ones.
	EventBundleCheckUpdated = "bundle.check_updated"
)

const (
	// headerDelivery carries the delivery ID, identical on every retry of one
	// delivery, so a receiver can drop a duplicate.
	headerDelivery = "X-Oa-Delivery"
	// headerEvent carries the event name of the delivery.
	headerEvent = "X-Oa-Event"
	// headerTimestamp carries the Unix time (seconds) of this attempt. It is
	// fresh on every retry and covered by headerSignatureV2.
	headerTimestamp = "X-Oa-Timestamp"
	// headerSignatureV2 carries sha256=<hex> of "<timestamp>.<delivery id>.<body>",
	// so a captured delivery cannot be replayed outside the receiver's window.
	headerSignatureV2 = "X-Oa-Signature-V2"
)

const (
	maxWebhookResponseBodySize     = 64 * 1024
	webhookResponseTruncatedMarker = "\n[response body truncated]"
)

// DispatcherStore is the part of the database Dispatcher needs.
type DispatcherStore interface {
	ClaimPendingWebhookDeliveries(ctx context.Context, limit int, lease time.Duration) ([]*models.WebhookDelivery, error)
	CreateWebhookDelivery(ctx context.Context, delivery *models.WebhookDelivery) error
	GetWebhook(ctx context.Context, id string) (*models.Webhook, error)
	ListWebhooksForEvent(ctx context.Context, repoID string, eventType string) ([]*models.Webhook, error)
	UpdateWebhookDelivery(ctx context.Context, delivery *models.WebhookDelivery) error
}

type Dispatcher struct {
	db     DispatcherStore
	log    *logger.Logger
	client *http.Client
	// insecureClient skips TLS verification for webhooks with ssl_verify=false.
	insecureClient *http.Client
	// source is the CloudEvents source of cloudevents-format deliveries.
	source string
	// deferred makes Dispatch only record the deliveries, for a worker process
	// to deliver (server.role=web).
	deferred bool
	// poll is how often the retry loop claims due deliveries.
	poll time.Duration
	// queue holds the deliveries the workers may send now: no more than
	// workersPerWebhook of one webhook. The rest wait in its share.
	queue    chan *models.WebhookDelivery
	sharesMu sync.Mutex
	shares   map[string]*webhookShare // webhook ID -> its share; absent when idle
	stopCh   chan struct{}
	doneCh   chan struct{}
	inflight sync.Map // delivery ID -> struct{}; prevents duplicate concurrent deliveries
	wg       sync.WaitGroup
	stopOnce sync.Once
	started  atomic.Bool
	ctx      context.Context //nolint:containedctx // lifecycle context for in-flight deliveries; cancelled by Stop
	cancel   context.CancelFunc
	// writeTimeout bounds each delivery status write.
	writeTimeout time.Duration
}

// webhookShare is what one webhook has in this process.
type webhookShare struct {
	// active counts its deliveries in the queue or with a worker.
	active int
	// waiting holds the deliveries over workersPerWebhook, oldest first.
	waiting []*models.WebhookDelivery
}

const (
	deliveryWorkers = 8
	// workersPerWebhook bounds the workers one webhook can use at a time, so an
	// endpoint that does not answer leaves the others to the other webhooks.
	workersPerWebhook = 2
	// maxBacklogPerWebhook bounds the deliveries of one webhook that wait in
	// memory; further ones stay pending in the database for the retry loop.
	maxBacklogPerWebhook = 1000

	// claimLease is how long a claimed delivery stays invisible to other
	// pollers. It must exceed the longest delivery attempt (MaxTimeoutSeconds)
	// so a slow endpoint is not redelivered by another instance; a crashed
	// instance's claims become due again once it expires.
	claimLease = 2 * time.Minute
	// leaseMargin is the slack a worker wants on top of the attempt timeout
	// before it starts an attempt, so the lease cannot lapse under clock skew
	// or a slow status write while the request is still in flight.
	leaseMargin = 5 * time.Second
	// defaultAttemptTimeout is the per-attempt limit of a webhook that sets none.
	defaultAttemptTimeout = 30 * time.Second
	// claimBatch bounds the deliveries claimed per retry-loop tick.
	claimBatch = 100
	// defaultWriteTimeout is the limit of one delivery status write; it fits
	// Stop's grace period.
	defaultWriteTimeout = 10 * time.Second
	// DefaultPollInterval is how often the retry loop claims due deliveries.
	DefaultPollInterval = 30 * time.Second
)

func NewDispatcher(db DispatcherStore, log *logger.Logger) *Dispatcher {
	ctx, cancel := context.WithCancel(context.Background())
	return &Dispatcher{
		db:             db,
		log:            log,
		client:         newWebhookClient(30 * time.Second),
		insecureClient: newInsecureClient(30 * time.Second),
		poll:           DefaultPollInterval,
		queue:          make(chan *models.WebhookDelivery, 1000),
		shares:         make(map[string]*webhookShare),
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
		ctx:            ctx,
		cancel:         cancel,
		writeTimeout:   defaultWriteTimeout,
	}
}

// SetBaseURL sets the server's external base URL, used as the CloudEvents
// source of cloudevents-format deliveries. Call it before Start.
func (d *Dispatcher) SetBaseURL(baseURL string) {
	d.source = strings.TrimRight(baseURL, "/")
}

// DeferDeliveries makes Dispatch and DispatchTo only record the deliveries: they
// are inserted pending and due, and a process that runs the dispatcher claims
// and delivers them (server.role=web). Call it before the first Dispatch.
func (d *Dispatcher) DeferDeliveries() { d.deferred = true }

// WithPollInterval sets how often the retry loop claims due deliveries; it is
// how soon a delivery recorded by another process is delivered. Call it before
// Start.
func (d *Dispatcher) WithPollInterval(interval time.Duration) { d.poll = interval }

// record inserts a pending delivery of the event for the webhook and hands it
// to this process's queue, unless deliveries are deferred to a worker process.
func (d *Dispatcher) record(ctx context.Context, webhookID, eventType string, payload map[string]any) error {
	delivery := newPendingDelivery(webhookID, eventType, payload)
	if !d.deferred {
		leaseDelivery(delivery)
	}

	if err := d.db.CreateWebhookDelivery(ctx, delivery); err != nil {
		return fmt.Errorf("create webhook delivery: %w", err)
	}

	if d.deferred {
		return nil
	}

	if !d.enqueue(delivery) {
		d.log.Warnw("webhook delivery queue full; delivery left pending for retry loop", "webhook_id", webhookID)
	}

	return nil
}

// enqueue claims the delivery (so the retry loop and Dispatch never process the
// same row twice) and queues it, or lets it wait while its webhook uses its
// share of the workers. Returns false if already claimed or the queue is full.
func (d *Dispatcher) enqueue(delivery *models.WebhookDelivery) bool {
	if _, loaded := d.inflight.LoadOrStore(delivery.ID, struct{}{}); loaded {
		return false
	}

	d.sharesMu.Lock()
	defer d.sharesMu.Unlock()

	share := d.shares[delivery.WebhookID]
	if share == nil {
		share = &webhookShare{}
	}

	switch {
	case share.active < workersPerWebhook:
		if !d.hand(share, delivery) {
			return false
		}
	case len(share.waiting) < maxBacklogPerWebhook:
		share.waiting = append(share.waiting, delivery)
	default:
		d.inflight.Delete(delivery.ID)
		return false
	}

	d.shares[delivery.WebhookID] = share

	return true
}

// hand gives a delivery to the workers. When their queue is full it returns
// false and gives up the claim. The caller holds sharesMu.
func (d *Dispatcher) hand(share *webhookShare, delivery *models.WebhookDelivery) bool {
	select {
	case d.queue <- delivery:
		share.active++
		return true
	default:
		d.inflight.Delete(delivery.ID)
		return false
	}
}

// finish releases a delivery a worker is done with and hands over the next one
// of its webhook.
func (d *Dispatcher) finish(delivery *models.WebhookDelivery) {
	d.inflight.Delete(delivery.ID)

	d.sharesMu.Lock()
	defer d.sharesMu.Unlock()

	share := d.shares[delivery.WebhookID]
	if share == nil {
		return
	}

	share.active--

	for share.active < workersPerWebhook && len(share.waiting) > 0 {
		next := share.waiting[0]
		share.waiting[0] = nil
		share.waiting = share.waiting[1:]

		if !d.hand(share, next) {
			d.log.Warnw("webhook delivery queue full; delivery left pending for retry loop", "webhook_id", next.WebhookID)
		}
	}

	if share.active == 0 {
		delete(d.shares, delivery.WebhookID)
	}
}

// newPendingDelivery builds a pending delivery that is due at once.
func newPendingDelivery(webhookID, eventType string, payload map[string]any) *models.WebhookDelivery {
	return &models.WebhookDelivery{
		WebhookID: webhookID,
		EventType: eventType,
		Payload:   payload,
		Status:    "pending",
	}
}

// leaseDelivery makes the delivery insert already leased (next_retry_at = now +
// claimLease), so pollers on other instances skip it while this instance
// delivers it from its in-memory queue.
func leaseDelivery(delivery *models.WebhookDelivery) {
	lease := time.Now().Add(claimLease)
	delivery.NextRetryAt = &lease
}

// Dispatch queues a webhook event for all matching webhooks.
// repoID can be empty for global events.
func (d *Dispatcher) Dispatch(ctx context.Context, repoID, eventType string, payload map[string]any) {
	webhooks, err := d.db.ListWebhooksForEvent(ctx, repoID, eventType)
	if err != nil {
		d.log.Errorw("failed to list webhooks for event", "event", eventType, "error", err)
		return
	}

	for _, wh := range webhooks {
		if err := d.record(ctx, wh.ID, eventType, payload); err != nil {
			d.log.Errorw("failed to record webhook delivery", "webhook_id", wh.ID, "error", err)
		}
	}
}

// Start begins processing the delivery queue and retry loop.
func (d *Dispatcher) Start() {
	d.started.Store(true)
	for range deliveryWorkers {
		d.wg.Add(1)
		go d.worker()
	}

	d.wg.Add(1)
	go d.retryLoop()

	go func() {
		d.wg.Wait()
		close(d.doneCh)
	}()
}

func (d *Dispatcher) worker() {
	defer d.wg.Done()
	for {
		select {
		case delivery := <-d.queue:
			d.process(delivery)
		case <-d.stopCh:
			return
		}
	}
}

func (d *Dispatcher) process(delivery *models.WebhookDelivery) {
	defer d.finish(delivery)
	defer func() {
		if r := recover(); r != nil {
			d.log.Errorw("panic delivering webhook", "panic", r)
		}
	}()

	wh, err := d.db.GetWebhook(d.ctx, delivery.WebhookID)
	if err != nil {
		d.log.Errorw("failed to get webhook", "webhook_id", delivery.WebhookID, "error", err)
		return
	}
	if wh == nil {
		d.log.Warnw("webhook not found", "webhook_id", delivery.WebhookID)
		return
	}
	// A disabled webhook must not keep receiving queued deliveries or retries
	// (the admin may have disabled it because the endpoint is compromised).
	// webhook.test is sent directly to one webhook and is exempt.
	if !wh.Enabled && delivery.EventType != EventWebhookTest {
		delivery.Status = "failed"
		delivery.NextRetryAt = nil

		d.saveDelivery(wh.ID, delivery)

		d.log.Infow("webhook disabled; delivery dropped", "webhook_id", wh.ID, "delivery_id", delivery.ID)

		return
	}

	// A delivery can wait in the queue longer than its lease (a full batch of
	// slow endpoints, or a slow webhook at its share of the workers): another instance may have claimed it
	// meanwhile, or will during the attempt. Leave it pending for the retry
	// loop rather than send it twice.
	if !leaseCoversAttempt(delivery, wh, time.Now()) {
		d.log.Infow("webhook delivery lease too short for an attempt; left for the retry loop",
			"webhook_id", wh.ID, "delivery_id", delivery.ID)

		return
	}

	d.deliver(wh, delivery)
}

// attemptTimeout is the per-attempt limit of the webhook.
func attemptTimeout(wh *models.Webhook) time.Duration {
	if timeout := time.Duration(wh.TimeoutSeconds) * time.Second; timeout > 0 {
		return timeout
	}

	return defaultAttemptTimeout
}

// leaseCoversAttempt reports whether the delivery's claim lease (NextRetryAt)
// outlives an attempt started at now: only then no other instance can claim the
// row while this one sends it. A delivery without a lease is always sendable.
func leaseCoversAttempt(delivery *models.WebhookDelivery, wh *models.Webhook, now time.Time) bool {
	if delivery.NextRetryAt == nil {
		return true
	}

	return delivery.NextRetryAt.Sub(now) > attemptTimeout(wh)+leaseMargin
}

func (d *Dispatcher) retryLoop() {
	defer d.wg.Done()

	ticker := time.NewTicker(d.poll)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			d.pollPending()
		case <-d.stopCh:
			return
		}
	}
}

// pollPending claims the due deliveries (new retries, plus any whose lease
// expired because the instance that held them died) and queues them.
func (d *Dispatcher) pollPending() {
	defer func() {
		if r := recover(); r != nil {
			d.log.Errorw("panic in webhook retry loop", "panic", r)
		}
	}()

	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	deliveries, err := d.db.ClaimPendingWebhookDeliveries(ctx, claimBatch, claimLease)
	if err != nil {
		d.log.Errorw("failed to claim pending webhook deliveries", "error", err)
		return
	}

	for _, delivery := range deliveries {
		d.enqueue(delivery)
	}
}

// Stop gracefully shuts down the dispatcher. Safe to call more than once and
// without a prior Start. In-flight deliveries are cancelled after a grace period.
func (d *Dispatcher) Stop() {
	d.stopOnce.Do(func() { close(d.stopCh) })
	if !d.started.Load() {
		d.cancel()
		return
	}

	select {
	case <-d.doneCh:
	case <-time.After(10 * time.Second):
		d.cancel()
		select {
		case <-d.doneCh:
		case <-time.After(5 * time.Second):
		}
	}
	d.cancel()
}

// deliver attempts to deliver a webhook.
func (d *Dispatcher) deliver(wh *models.Webhook, delivery *models.WebhookDelivery) {
	payloadJSON, contentType, err := renderBody(wh, delivery, d.source)
	if err != nil {
		d.log.Errorw("failed to marshal payload", "webhook_id", wh.ID, "error", err)
		delivery.AttemptCount = wh.MaxRetries // permanent: payload can never marshal
		d.markFailed(delivery, wh)

		return
	}

	ctx, cancel := context.WithTimeout(d.ctx, attemptTimeout(wh))
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wh.URL, bytes.NewReader(payloadJSON))
	if err != nil {
		d.log.Errorw("failed to create request", "webhook_id", wh.ID, "error", err)
		delivery.AttemptCount++
		d.markFailed(delivery, wh)

		return
	}

	req.Header.Set("Content-Type", contentType)
	req.Header.Set("User-Agent", "OpenArtifact-Webhook/1.0")
	// Identify the delivery and event for receivers: delivery is at least once,
	// so the ID is how a receiver drops a repeat. The legacy signature covers
	// the body only; the V2 signature below also covers the delivery ID.
	req.Header.Set(headerDelivery, delivery.ID)
	req.Header.Set(headerEvent, delivery.EventType)

	// Add HMAC signature if secret is provided
	if wh.SecretEnc != "" {
		secret, derr := crypto.Decrypt(wh.SecretEnc)
		if derr != nil {
			d.log.Errorw("failed to decrypt webhook secret", "webhook_id", wh.ID, "error", derr)
			delivery.AttemptCount++
			d.markFailed(delivery, wh)

			return
		}
		key := []byte(secret)
		req.Header.Set("X-Hub-Signature-256", "sha256="+computeHMAC(key, payloadJSON))

		// V2 signs "<timestamp>.<delivery id>.<body>".
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		dot := []byte{'.'}
		req.Header.Set(headerTimestamp, ts)
		req.Header.Set(headerSignatureV2, "sha256="+computeHMAC(key, []byte(ts), dot, []byte(delivery.ID), dot, payloadJSON))
	}

	// Make the request
	resp, err := d.clientFor(wh).Do(req)
	if err != nil {
		d.log.Errorw("failed to send webhook", "webhook_id", wh.ID, "error", err)
		delivery.AttemptCount++
		d.markFailed(delivery, wh)

		return
	}
	defer func() { _ = resp.Body.Close() }()

	// Read response body.
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxWebhookResponseBodySize+1))
	if err != nil {
		d.log.Errorw("failed to read response body", "webhook_id", wh.ID, "error", err)
	}

	delivery.ResponseStatus = resp.StatusCode
	delivery.ResponseBody = responseBodyText(respBody)
	delivery.AttemptCount++

	// Check if successful
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		delivery.Status = "success"
		now := time.Now()

		delivery.DeliveredAt = &now
		delivery.NextRetryAt = nil
		d.saveDelivery(wh.ID, delivery)

		d.log.Infow("webhook delivered successfully", "webhook_id", wh.ID, "status", resp.StatusCode)

		return
	}

	// Failed - check if we should retry
	d.markFailed(delivery, wh)
}

// markFailed marks a delivery as failed and schedules retry if applicable.
// Callers MUST have incremented delivery.AttemptCount for the attempt.
func (d *Dispatcher) markFailed(delivery *models.WebhookDelivery, wh *models.Webhook) {
	if delivery.AttemptCount < wh.MaxRetries {
		// Exponential backoff: 2^(attempt-1) * 30s, capped at 1h.
		exp := max(delivery.AttemptCount-1, 0)
		backoffSeconds := math.Min(math.Pow(2, float64(exp))*30, 3600)
		nextRetry := time.Now().Add(time.Duration(backoffSeconds) * time.Second)
		delivery.NextRetryAt = &nextRetry
		delivery.Status = "pending"
	} else {
		// Max retries exceeded
		delivery.NextRetryAt = nil
		delivery.Status = "failed"
	}

	d.saveDelivery(wh.ID, delivery)

	if delivery.Status == "failed" {
		d.log.Warnw("webhook delivery failed permanently", "webhook_id", wh.ID, "attempts", delivery.AttemptCount)
	} else {
		d.log.Infow("webhook delivery scheduled for retry", "webhook_id", wh.ID, "attempts", delivery.AttemptCount)
	}
}

// saveDelivery persists the outcome of an attempt. It is detached from the
// dispatcher's cancellation, so the result of an attempt that finished (or was
// cut short) during shutdown is still recorded rather than left to a duplicate
// redelivery, but bounded by writeTimeout so a stuck database cannot hold a
// worker, and with it Stop, forever.
func (d *Dispatcher) saveDelivery(webhookID string, delivery *models.WebhookDelivery) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(d.ctx), d.writeTimeout)
	defer cancel()

	if err := d.db.UpdateWebhookDelivery(ctx, delivery); err != nil {
		d.log.Errorw("failed to update webhook delivery", "webhook_id", webhookID, "error", err)
	}
}

// computeHMAC computes the hex HMAC-SHA256 of the concatenation of parts.
func computeHMAC(secret []byte, parts ...[]byte) string {
	h := hmac.New(sha256.New, secret)
	for _, p := range parts {
		h.Write(p)
	}

	return hex.EncodeToString(h.Sum(nil))
}

// responseBodyText turns a receiver's reply into text the delivery row can
// store: invalid UTF-8 is replaced and NUL dropped (Postgres text rejects
// both, which would lose the whole delivery result), and a body over the cap
// is cut on a rune boundary and marked as truncated.
func responseBodyText(raw []byte) string {
	text := strings.ToValidUTF8(string(raw), "\uFFFD")
	text = strings.ReplaceAll(text, "\x00", "")

	if len(text) <= maxWebhookResponseBodySize {
		return text
	}

	cut := maxWebhookResponseBodySize - len(webhookResponseTruncatedMarker)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}

	return text[:cut] + webhookResponseTruncatedMarker
}
