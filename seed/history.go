package seed

import (
	"context"
	"fmt"
	"time"

	"github.com/emoss08/keel"
	"github.com/jackc/pgx/v5"
)

// Outcomes of a run recorded in keel_seed_runs.
const (
	OutcomeApplied = "applied"
	OutcomeFailed  = "failed"
)

// HistoryEntry is one recorded run of a seed: one per seed per Apply, and one per committed batch
// of a RunTenants seed.
type HistoryEntry struct {
	// RunID identifies the Apply the run was part of (Report.RunID).
	RunID string
	// Name is the seed's name.
	Name string
	// Kind is the seed's kind: reference, once or fixture.
	Kind string
	// Fingerprint is the fingerprint the seed ran with.
	Fingerprint string
	// Environment is the environment of the run.
	Environment string
	// Revision and Version are Options.Revision and Options.Version.
	Revision, Version string
	// Outcome is OutcomeApplied or OutcomeFailed.
	Outcome string
	// Error is why a failed run failed.
	Error string
	// Tenants is the number of tenants the run applied (a PerTenant seed), or tried in a failed
	// batch.
	Tenants int
	// StartedAt is when the run started.
	StartedAt time.Time
	// Duration is how long it ran.
	Duration time.Duration
	// Rows, Inserted, Updated and Deleted are the counts the seed reported.
	Rows, Inserted, Updated, Deleted int64
}

// HistoryRequest selects history entries.
type HistoryRequest struct {
	// Name limits the entries to one seed; empty for every seed.
	Name string
	// Limit is the number of entries returned, newest first. Defaults to 50.
	Limit int
}

const defaultHistoryLimit = 50

const (
	historyColumns = `SELECT run_id, name, kind, fingerprint, environment, revision, version, outcome, error,
    tenant_count, started_at, duration_ms, rows, inserted, updated, deleted
  FROM keel_seed_runs`
	// selectHistory and selectSeedHistory are separate statements so the one seed's history reads
	// keel_seed_runs_name_idx.
	selectHistory     = historyColumns + ` ORDER BY started_at DESC, id DESC LIMIT $1`
	selectSeedHistory = historyColumns + ` WHERE name = $2 ORDER BY started_at DESC, id DESC LIMIT $1`
)

// History returns the recorded runs of the seeds, newest first. A database that has never been
// seeded has none.
func History(ctx context.Context, db *keel.DB, req HistoryRequest) ([]HistoryEntry, error) {
	if req.Limit < 0 {
		return nil, fmt.Errorf("seed: history limit %d is negative", req.Limit)
	}
	limit := req.Limit
	if limit == 0 {
		limit = defaultHistoryLimit
	}
	pool := keel.Pool(db)
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT to_regclass('keel_seed_runs') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("seed: read history: %w", err)
	}
	if !exists {
		return nil, nil
	}
	query, args := selectHistory, []any{limit}
	if req.Name != "" {
		query, args = selectSeedHistory, []any{limit, req.Name}
	}
	var out []HistoryEntry
	err := queryRows(ctx, pool, query, args, func(rows pgx.Rows) error {
		var e HistoryEntry
		var ms int64
		if err := rows.Scan(&e.RunID, &e.Name, &e.Kind, &e.Fingerprint, &e.Environment, &e.Revision,
			&e.Version, &e.Outcome, &e.Error, &e.Tenants, &e.StartedAt, &ms, &e.Rows, &e.Inserted,
			&e.Updated, &e.Deleted); err != nil {
			return fmt.Errorf("seed: read history: %w", err)
		}
		e.Duration = time.Duration(ms) * time.Millisecond
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
