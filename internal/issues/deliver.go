// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package issues

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/openartifact/openartifact/internal/crypto"
	"github.com/openartifact/openartifact/internal/database"
	"github.com/openartifact/openartifact/internal/database/models"
	"github.com/openartifact/openartifact/pkg/logger"
)

const (
	// DefaultPollInterval is how often the Deliverer looks for due links.
	DefaultPollInterval = 15 * time.Second
	// claimBatch is how many links one claim takes. The links of a batch run
	// one after the other, each under linkTimeout, so claimLease outlives the batch.
	claimBatch  = 5
	linkTimeout = 40 * time.Second
	claimLease  = 4 * time.Minute
	// writeTimeout bounds the write of an attempt's outcome.
	writeTimeout = 10 * time.Second
	// maxBackoff caps the wait between two attempts of a link.
	maxBackoff = time.Hour
)

// DeliveryStore is the part of the database the Deliverer needs.
type DeliveryStore interface {
	ClaimDueIssueLinks(ctx context.Context, limit int, lease time.Duration) ([]*models.IssueLink, error)
	GetIssueConnector(ctx context.Context, id string) (*models.IssueConnector, error)
	UpdateIssueLinkResult(ctx context.Context, id string, res database.IssueLinkResult) error
}

// Deliverer works the queue of issue links: it creates the issue of a new
// finding, closes the issue of a resolved one, and schedules a failed attempt
// again with exponential backoff until the connector's max_retries is reached.
type Deliverer struct {
	db      DeliveryStore
	log     *logger.Logger
	client  *http.Client // nil: the SSRF-safe client of NewHTTPClient
	poll    time.Duration
	webURL  string
	now     func() time.Time
	wg      sync.WaitGroup
	cancel  context.CancelFunc
	started bool
}

// NewDeliverer creates a stopped Deliverer. webURL is the public URL of the
// server (empty: issues carry no link back).
func NewDeliverer(db DeliveryStore, log *logger.Logger, webURL string) *Deliverer {
	return &Deliverer{db: db, log: log, poll: DefaultPollInterval, webURL: webURL, now: time.Now}
}

// Start launches the delivery loop; it runs until Stop or ctx is done.
func (d *Deliverer) Start(ctx context.Context) {
	ctx, d.cancel = context.WithCancel(ctx)
	d.started = true

	d.wg.Go(func() {
		ticker := time.NewTicker(d.poll)
		defer ticker.Stop()

		for {
			d.RunOnce(ctx)

			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

// Stop ends the loop and waits for the attempt in flight, which is cut short
// and left for the next process to retry (its claim lease expires).
func (d *Deliverer) Stop() {
	if !d.started {
		return
	}

	d.cancel()
	d.wg.Wait()
}

// RunOnce delivers every link that is due now and returns how many it handled.
func (d *Deliverer) RunOnce(ctx context.Context) int {
	handled := 0
	connectors := map[string]*connectorState{}

	for ctx.Err() == nil {
		links, err := d.db.ClaimDueIssueLinks(ctx, claimBatch, claimLease)
		if err != nil {
			if ctx.Err() == nil {
				d.log.Errorw("issue connectors: claiming links failed", "error", err)
			}

			return handled
		}

		for _, link := range links {
			if ctx.Err() != nil {
				return handled
			}

			d.deliver(ctx, link, connectors)

			handled++
		}

		if len(links) < claimBatch {
			return handled
		}
	}

	return handled
}

// connectorState is a connector and its tracker, built once per RunOnce.
type connectorState struct {
	conn    *models.IssueConnector
	tracker Tracker
	err     error
	last    time.Time
}

func (d *Deliverer) connectorFor(ctx context.Context, id string, cache map[string]*connectorState) (*connectorState, error) {
	if st, ok := cache[id]; ok {
		return st, nil
	}

	conn, err := d.db.GetIssueConnector(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("read connector: %w", err)
	}

	st := &connectorState{conn: conn}
	cache[id] = st

	if conn == nil {
		return st, nil
	}

	credential, derr := crypto.Decrypt(conn.CredentialsEnc)
	if derr != nil {
		st.err = fmt.Errorf("decrypt credentials: %w", derr)
		return st, nil
	}

	st.tracker, st.err = NewTracker(conn, credential, d.client)

	return st, nil
}

// deliver makes the tracker hold what one link wants and records the outcome.
func (d *Deliverer) deliver(ctx context.Context, link *models.IssueLink, cache map[string]*connectorState) {
	st, err := d.connectorFor(ctx, link.ConnectorID, cache)
	if err != nil {
		d.log.Errorw("issue connectors: reading the connector failed", "connector_id", link.ConnectorID, "error", err)
		return
	}

	if st.conn == nil {
		return // deleted meanwhile; its links go with it
	}

	var res database.IssueLinkResult

	if st.err != nil {
		res = d.failure(link, st.conn, st.err)
	} else {
		d.pace(ctx, st)

		attemptCtx, cancel := context.WithTimeout(ctx, linkTimeout)
		res, err = d.attempt(attemptCtx, st, link)

		cancel()

		if err != nil {
			if ctx.Err() != nil {
				return // shutting down: the lease expires and the link is retried
			}

			res = d.failure(link, st.conn, err)
		}
	}

	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), writeTimeout)
	defer cancel()

	if err := d.db.UpdateIssueLinkResult(writeCtx, link.ID, res); err != nil {
		d.log.Errorw("issue connectors: recording the outcome failed", "link_id", link.ID, "error", err)
		return
	}

	if res.OK {
		d.log.Infow("issue connector: link synced", "connector_id", st.conn.ID, "link_id", link.ID,
			"issue", res.ExternalKey, "state", res.NewState)
	} else {
		d.log.Warnw("issue connector: link failed", "connector_id", st.conn.ID, "link_id", link.ID,
			"attempts", res.Attempts, "status", res.FailureStatus, "error", res.Error)
	}
}

// pace waits out the tracker's minimum interval between two writes.
func (d *Deliverer) pace(ctx context.Context, st *connectorState) {
	if wait := st.tracker.MinInterval() - d.now().Sub(st.last); wait > 0 && !st.last.IsZero() {
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
	}

	st.last = d.now()
}

// attempt does what the link needs: open the issue of a finding that has none
// (or whose issue was closed and came back), close the issue of a resolved one.
func (d *Deliverer) attempt(ctx context.Context, st *connectorState, link *models.IssueLink) (database.IssueLinkResult, error) {
	switch {
	case link.DesiredState == models.IssueStateOpen && link.SyncedState != models.IssueStateOpen:
		ref, err := st.tracker.Create(ctx, Render(link.Finding, st.conn.Labels, d.webURL))
		if err != nil {
			return database.IssueLinkResult{}, err
		}

		return database.IssueLinkResult{OK: true, NewState: models.IssueStateOpen, ExternalKey: ref.Key, ExternalURL: ref.URL}, nil

	case link.DesiredState == models.IssueStateClosed && link.SyncedState == models.IssueStateOpen:
		if err := st.tracker.Close(ctx, Ref{Key: link.ExternalKey, URL: link.ExternalURL}, ResolvedComment); err != nil {
			return database.IssueLinkResult{}, err
		}

		return database.IssueLinkResult{
			OK: true, NewState: models.IssueStateClosed, ExternalKey: link.ExternalKey, ExternalURL: link.ExternalURL,
		}, nil

	default:
		// The tracker already holds what is wanted.
		return database.IssueLinkResult{
			OK: true, NewState: link.SyncedState, ExternalKey: link.ExternalKey, ExternalURL: link.ExternalURL,
		}, nil
	}
}

// failure is the outcome of a failed attempt: the link stays pending and is due
// again after a backoff, or fails once the connector's attempts are used up.
func (d *Deliverer) failure(link *models.IssueLink, conn *models.IssueConnector, cause error) database.IssueLinkResult {
	attempts := link.Attempts + 1
	res := database.IssueLinkResult{Attempts: attempts, Error: cause.Error()}

	if attempts >= conn.MaxRetries {
		res.FailureStatus = models.IssueLinkFailed
		res.NextAttempt = d.now()

		return res
	}

	wait := backoff(attempts)

	if apiErr, ok := errors.AsType[*Error](cause); ok && apiErr.RetryAfter > wait {
		wait = min(apiErr.RetryAfter, maxBackoff)
	}

	res.FailureStatus = models.IssueLinkPending
	res.NextAttempt = d.now().Add(wait)

	return res
}

// backoff is 30s doubled per attempt already made, capped at an hour.
func backoff(attempts int) time.Duration {
	exp := max(attempts-1, 0)

	return time.Duration(min(math.Pow(2, float64(exp))*30, maxBackoff.Seconds())) * time.Second
}
