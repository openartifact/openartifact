// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

package tiering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/openartifact/openartifact/internal/workq"
)

// MoverRequestKind identifies a durable manual tier mover request.
const MoverRequestKind = "tiering:run"

var (
	errMoverGenerationExhausted = errors.New("tier mover generation exhausted")
	errMoverInvalidPass         = errors.New("invalid tier mover pass statistics")
	errMoverInvalidGeneration   = errors.New("invalid tier mover generation")
)

// MoverControl stores shared manual-pass admission and completion state.
type MoverControl struct {
	db *sql.DB
}

// NewMoverControl returns the shared state store.
func NewMoverControl(db *sql.DB) *MoverControl {
	return &MoverControl{db: db}
}

// MoverReceipt identifies the pending generation. Started is true only when
// this transaction created the request; it does not mean a worker is running.
type MoverReceipt struct {
	Generation int64
	Started    bool
}

// MoverControlState reports durable request and completion state.
type MoverControlState struct {
	RequestedGeneration int64
	CompletedGeneration int64
	RequestedAt         *time.Time
	CompletedAt         *time.Time
	LastPass            *PassStats
	LastManualPass      *PassStats
}

// Request creates one pending generation and queue row atomically, or returns
// the already pending generation. It does not execute a pass.
func (c *MoverControl) Request(ctx context.Context) (MoverReceipt, error) {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return MoverReceipt{}, fmt.Errorf("begin tier mover request: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var requested, completed int64

	err = tx.QueryRowContext(ctx, `
		SELECT requested_generation, completed_generation
		FROM storage_tier_mover_state WHERE id = 1 FOR UPDATE`).Scan(&requested, &completed)
	if err != nil {
		return MoverReceipt{}, fmt.Errorf("lock tier mover request: %w", err)
	}

	receipt := MoverReceipt{Generation: requested}

	if requested == completed {
		if requested == math.MaxInt64 {
			return MoverReceipt{}, errMoverGenerationExhausted
		}

		receipt.Generation++
		receipt.Started = true

		_, err := tx.ExecContext(ctx, `
			UPDATE storage_tier_mover_state
			SET requested_generation = $1, requested_at = clock_timestamp() WHERE id = 1`, receipt.Generation)
		if err != nil {
			return MoverReceipt{}, fmt.Errorf("record tier mover request: %w", err)
		}

		if err := workq.PutTx(ctx, tx, MoverRequestKind, strconv.FormatInt(receipt.Generation, 10), nil); err != nil {
			return MoverReceipt{}, fmt.Errorf("enqueue tier mover request: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return MoverReceipt{}, fmt.Errorf("commit tier mover request: %w", err)
	}

	return receipt, nil
}

// Status reads the same state on every replica, without inferring worker status.
func (c *MoverControl) Status(ctx context.Context) (MoverControlState, error) {
	var (
		st                   MoverControlState
		requested, completed sql.NullTime
		lastPass, lastManual []byte
	)

	err := c.db.QueryRowContext(ctx, `
		SELECT requested_generation, completed_generation, requested_at, completed_at, last_pass, last_manual_pass
		FROM storage_tier_mover_state WHERE id = 1`).Scan(
		&st.RequestedGeneration, &st.CompletedGeneration, &requested, &completed, &lastPass, &lastManual)
	if err != nil {
		return MoverControlState{}, fmt.Errorf("read tier mover status: %w", err)
	}

	if requested.Valid {
		st.RequestedAt = &requested.Time
	}

	if completed.Valid {
		st.CompletedAt = &completed.Time
	}

	st.LastPass, err = decodeMoverPass(lastPass)
	if err != nil {
		return MoverControlState{}, err
	}

	st.LastManualPass, err = decodeMoverPass(lastManual)
	if err != nil {
		return MoverControlState{}, err
	}

	return st, nil
}

func validateMoverPass(st PassStats) error {
	if st.StartedAt.IsZero() || st.FinishedAt.IsZero() || st.FinishedAt.Before(st.StartedAt) ||
		st.Recovered < 0 || st.Promoted < 0 || st.Moved < 0 || st.Skipped < 0 ||
		st.Failed < 0 || st.Bytes < 0 || st.Scanned < 0 {
		return errMoverInvalidPass
	}

	return nil
}

func decodeMoverPass(raw []byte) (*PassStats, error) {
	if raw == nil {
		return nil, nil //nolint:nilnil // A NULL pass is an absent status, not an error.
	}

	var st PassStats

	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, fmt.Errorf("decode tier mover pass: %w", err)
	}

	if err := validateMoverPass(st); err != nil {
		return nil, err
	}

	return &st, nil
}

func encodeMoverPass(st PassStats) ([]byte, error) {
	if err := validateMoverPass(st); err != nil {
		return nil, err
	}

	raw, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("encode tier mover pass: %w", err)
	}

	return raw, nil
}

// Complete records a finished manual pass only for the pending generation.
// The worker calls this under the existing cluster mover lock,
// before settling its queue request. Stale or future deliveries cannot
// overwrite the latest state.
func (c *MoverControl) Complete(ctx context.Context, generation int64, st PassStats) (bool, error) {
	if generation <= 0 {
		return false, errMoverInvalidGeneration
	}

	raw, err := encodeMoverPass(st)
	if err != nil {
		return false, err
	}

	result, err := c.db.ExecContext(ctx, `
		UPDATE storage_tier_mover_state
		SET completed_generation = $1, completed_at = clock_timestamp(),
		    last_pass = $2::jsonb, last_manual_pass = $2::jsonb
		WHERE id = 1 AND requested_generation = $1 AND completed_generation = $1 - 1`, generation, raw)
	if err != nil {
		return false, fmt.Errorf("complete tier mover request: %w", err)
	}

	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("tier mover completion rows: %w", err)
	}

	return n == 1, nil
}

// RecordScheduledPass updates only the latest general pass, not the result or
// completion of a pending manual request.
func (c *MoverControl) RecordScheduledPass(ctx context.Context, st PassStats) error {
	raw, err := encodeMoverPass(st)
	if err != nil {
		return err
	}

	result, err := c.db.ExecContext(ctx, `
		UPDATE storage_tier_mover_state SET last_pass = $1::jsonb WHERE id = 1`, raw)
	if err != nil {
		return fmt.Errorf("record scheduled tier mover pass: %w", err)
	}

	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("scheduled tier mover pass rows: %w", err)
	}

	if n != 1 {
		return sql.ErrNoRows
	}

	return nil
}

// RepairOutstanding restores a missing queue row for an outstanding generation,
// without refreshing its age. A worker must revalidate the generation before
// executing, since completion may race this repair.
func (c *MoverControl) RepairOutstanding(ctx context.Context) error {
	_, err := c.db.ExecContext(ctx, `
		INSERT INTO worker_requests (kind, key)
		SELECT $1, requested_generation::text FROM storage_tier_mover_state
		WHERE id = 1 AND requested_generation > completed_generation
		ON CONFLICT (kind, key) DO NOTHING`, MoverRequestKind)
	if err != nil {
		return fmt.Errorf("repair tier mover request: %w", err)
	}

	return nil
}
