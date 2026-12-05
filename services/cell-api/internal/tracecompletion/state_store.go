// SPDX-License-Identifier: FSL-1.1-Apache-2.0

package tracecompletion

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Open-message states as stored. done is a message completed within the
// last few minutes, kept only so the next tick's overlap does not count it
// again.
const (
	openPending = "pending"
	openDelayed = "delayed"
	openDone    = "done"
)

// progress is how far a rule's state has been read, and for which
// definition (see ruleDefinition).
type progress struct {
	Definition   string
	ScannedUntil time.Time
	ReconciledAt time.Time
}

// openTrace is one message of a rule the evaluator is still following.
type openTrace struct {
	TraceID  string
	Baseline time.Time
	Env      string
	State    string
	Stage    int
	Seen     traceProgress
}

// countKey is a row of trace_completion_counts.
type countKey struct {
	Bucket time.Time
	Env    string
}

// tickChanges is what one tick of one rule writes, in one transaction.
type tickChanges struct {
	// Replace drops the rule's open messages and counts first (a full
	// rebuild).
	Replace   bool
	Upserts   []openTrace
	Deletes   []string
	Completed map[countKey]int
	// Counts before this bucket are past the lookback and dropped.
	PruneCountsBefore time.Time
	Progress          progress
}

func (s *Store) loadProgress(ctx context.Context, ruleID uuid.UUID) (progress, bool, error) {
	var p progress
	err := s.pool.QueryRow(ctx, `
		SELECT definition, scanned_until, reconciled_at FROM trace_completion_progress WHERE rule_id = $1`,
		ruleID).Scan(&p.Definition, &p.ScannedUntil, &p.ReconciledAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return progress{}, false, nil
	}
	if err != nil {
		return progress{}, false, fmt.Errorf("load completion progress: %w", err)
	}
	p.ScannedUntil, p.ReconciledAt = p.ScannedUntil.UTC(), p.ReconciledAt.UTC()
	return p, true, nil
}

func (s *Store) loadOpen(ctx context.Context, ruleID uuid.UUID) (map[string]*openTrace, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT trace_id, baseline_at, environment, state, stage, sightings
		FROM trace_completion_open WHERE rule_id = $1`, ruleID)
	if err != nil {
		return nil, fmt.Errorf("load open messages: %w", err)
	}
	defer rows.Close()
	out := map[string]*openTrace{}
	for rows.Next() {
		var o openTrace
		var raw []byte
		if err := rows.Scan(&o.TraceID, &o.Baseline, &o.Env, &o.State, &o.Stage, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &o.Seen); err != nil {
			return nil, fmt.Errorf("open message %s: %w", o.TraceID, err)
		}
		o.Baseline = o.Baseline.UTC()
		out[o.TraceID] = &o
	}
	return out, rows.Err()
}

// commitTick writes one tick's changes for a rule atomically, so a crash
// between them never leaves counts that disagree with the open messages.
func (s *Store) commitTick(ctx context.Context, ruleID uuid.UUID, c tickChanges) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback(ctx)
	b := &pgx.Batch{}
	if c.Replace {
		b.Queue(`DELETE FROM trace_completion_open WHERE rule_id = $1`, ruleID)
		b.Queue(`DELETE FROM trace_completion_counts WHERE rule_id = $1`, ruleID)
	}
	if len(c.Deletes) > 0 {
		b.Queue(`DELETE FROM trace_completion_open WHERE rule_id = $1 AND trace_id = ANY($2::text[])`, ruleID, c.Deletes)
	}
	for _, o := range c.Upserts {
		raw, err := json.Marshal(o.Seen)
		if err != nil {
			return err
		}
		b.Queue(`
			INSERT INTO trace_completion_open (rule_id, trace_id, baseline_at, environment, state, stage, sightings, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, now())
			ON CONFLICT (rule_id, trace_id) DO UPDATE
			SET baseline_at = EXCLUDED.baseline_at, environment = EXCLUDED.environment, state = EXCLUDED.state,
			    stage = EXCLUDED.stage, sightings = EXCLUDED.sightings, updated_at = now()`,
			ruleID, o.TraceID, o.Baseline, o.Env, o.State, o.Stage, raw)
	}
	for k, n := range c.Completed {
		b.Queue(`
			INSERT INTO trace_completion_counts (rule_id, bucket, environment, completed) VALUES ($1, $2, $3, $4)
			ON CONFLICT (rule_id, bucket, environment) DO UPDATE
			SET completed = trace_completion_counts.completed + EXCLUDED.completed`,
			ruleID, k.Bucket, k.Env, n)
	}
	if !c.PruneCountsBefore.IsZero() {
		b.Queue(`DELETE FROM trace_completion_counts WHERE rule_id = $1 AND bucket < $2`, ruleID, c.PruneCountsBefore)
	}
	b.Queue(`
		INSERT INTO trace_completion_progress (rule_id, definition, scanned_until, reconciled_at, updated_at)
		VALUES ($1, $2, $3, $4, now())
		ON CONFLICT (rule_id) DO UPDATE
		SET definition = EXCLUDED.definition, scanned_until = EXCLUDED.scanned_until,
		    reconciled_at = EXCLUDED.reconciled_at, updated_at = now()`,
		ruleID, c.Progress.Definition, c.Progress.ScannedUntil, c.Progress.ReconciledAt)
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("commit completion tick: %w", err)
	}
	return tx.Commit(ctx)
}

// storedCounts is a rule's chips from its stored state: completed
// messages that started since `since`, and the pending and delayed ones
// in flight that started since then.
func (s *Store) storedCounts(ctx context.Context, ruleID uuid.UUID, since time.Time) (Counts, error) {
	var c Counts
	err := s.pool.QueryRow(ctx, `
		SELECT
		  COALESCE((SELECT sum(completed) FROM trace_completion_counts WHERE rule_id = $1 AND bucket >= date_trunc('minute', $2::timestamptz)), 0),
		  (SELECT count(*) FROM trace_completion_open WHERE rule_id = $1 AND state = 'pending' AND baseline_at >= $2),
		  (SELECT count(*) FROM trace_completion_open WHERE rule_id = $1 AND state = 'delayed' AND baseline_at >= $2)`,
		ruleID, since).Scan(&c.Completed, &c.Pending, &c.Delayed)
	if err != nil {
		return Counts{}, fmt.Errorf("stored completion counts: %w", err)
	}
	return c, nil
}
