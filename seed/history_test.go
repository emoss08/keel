package seed_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

func TestHistoryRecordsEveryRun(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)

	none, err := seed.History(ctx, d, seed.HistoryRequest{})
	ok(t, err)
	eq(t, len(none), 0)

	fail := true
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Run: plantSeed("P1", "P2")})
	g.Add(seed.Seed{Name: "flaky", Kind: seed.Fixture, Run: func(ctx context.Context, r *seed.Run) error {
		r.Changed(5, 0, 0)
		if fail {
			return errors.New("flaky failed")
		}
		return nil
	}})
	o := opts(nil)
	o.Revision, o.Version = "4f1c2ab", "v0.13.0"
	first, err := g.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: flaky: flaky failed")
	eq(t, strings.HasPrefix(first.RunID, time.Now().UTC().Format("20060102T")), true)
	eq(t, len(first.RunID), len("20060102T150405Z-")+8)

	fail = false
	second := must(g.Apply(ctx, d, o))(t)
	eq(t, second.RunID != first.RunID, true)

	all := must(seed.History(ctx, d, seed.HistoryRequest{}))(t)
	eq(t, len(all), 3)
	eq(t, all[0].Name, "flaky")
	eq(t, all[0].RunID, second.RunID)
	eq(t, all[0].Outcome, seed.OutcomeApplied)
	eq(t, all[0].Inserted, int64(5))
	eq(t, all[0].Kind, "fixture")
	failed := all[1]
	eq(t, failed.Name, "flaky")
	eq(t, failed.RunID, first.RunID)
	eq(t, failed.Outcome, seed.OutcomeFailed)
	eq(t, failed.Error, "flaky failed")
	eq(t, failed.Rows, int64(0))
	eq(t, failed.Environment, "test")
	eq(t, failed.Revision, "4f1c2ab")
	eq(t, failed.Version, "v0.13.0")
	applied := all[2]
	eq(t, applied.Name, "plants")
	eq(t, applied.Kind, "reference")
	eq(t, applied.Inserted, int64(2))
	eq(t, applied.Rows, int64(2))
	eq(t, applied.Fingerprint, item(t, must(g.Plan(ctx, d, o))(t), "plants").Fingerprint)
	eq(t, applied.StartedAt.IsZero(), false)
	eq(t, applied.Duration >= 0, true)
	eq(t, applied.Tenants, 0)

	plants := must(seed.History(ctx, d, seed.HistoryRequest{Name: "plants"}))(t)
	eq(t, len(plants), 1)
	eq(t, plants[0].Name, "plants")
	latest := must(seed.History(ctx, d, seed.HistoryRequest{Name: "flaky", Limit: 1}))(t)
	eq(t, len(latest), 1)
	eq(t, latest[0].Outcome, seed.OutcomeApplied)
	eq(t, len(must(seed.History(ctx, d, seed.HistoryRequest{Limit: 2}))(t)), 2)
	eq(t, len(must(seed.History(ctx, d, seed.HistoryRequest{Name: "unknown"}))(t)), 0)
	_, err = seed.History(ctx, d, seed.HistoryRequest{Limit: -1})
	eq(t, err.Error(), "seed: history limit -1 is negative")

	for range 55 {
		dbExec(t, d, `INSERT INTO keel_seed_runs (run_id, name, kind, fingerprint, started_at, duration_ms, outcome)
VALUES ('old', 'old', 'reference', '', now() - interval '1 day', 0, 'applied')`)
	}
	eq(t, len(must(seed.History(ctx, d, seed.HistoryRequest{}))(t)), 50)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = seed.History(cancelled, d, seed.HistoryRequest{})
	eq(t, errors.Is(err, context.Canceled), true)
}

func TestFailuresAreRecordedAfterTheirTransaction(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "slow", Kind: seed.Reference, Timeout: 50 * time.Millisecond,
		Run: func(ctx context.Context, r *seed.Run) error {
			_, err := keel.Exec(ctx, r.DB, "SELECT pg_sleep(5)")
			return err
		}})
	_, err := g.Apply(ctx, d, opts(nil))
	eq(t, strings.Contains(err.Error(), "seed: slow: timed out after 50ms"), true)
	h := must(seed.History(ctx, d, seed.HistoryRequest{}))(t)
	eq(t, h[0].Outcome, seed.OutcomeFailed)
	eq(t, strings.HasPrefix(h[0].Error, "timed out after 50ms"), true)

	g2 := seed.NewRegistry()
	g2.Add(seed.Seed{Name: "panics", Kind: seed.Reference, Run: func(context.Context, *seed.Run) error {
		panic(strings.Repeat("x", 20<<10))
	}})
	_, err = g2.Apply(ctx, d, opts(nil))
	eq(t, strings.HasPrefix(err.Error(), "seed: panics: panic: xxx"), true)
	text := scalar[string](t, d, "SELECT error FROM keel_seed_runs WHERE name = 'panics'")
	eq(t, len(text), 16<<10+len("…"))
	eq(t, strings.HasSuffix(text, "…"), true)

	g3 := seed.NewRegistry()
	g3.Add(seed.Seed{Name: "hides_history", Kind: seed.Reference, Run: func(ctx context.Context, r *seed.Run) error {
		if _, err := keel.Pool(r.DB).Exec(ctx, "ALTER TABLE keel_seed_runs RENAME TO keel_seed_runs_hidden"); err != nil {
			return err
		}
		return errors.New("broken")
	}})
	_, err = g3.Apply(ctx, d, opts(nil))
	eq(t, strings.HasPrefix(err.Error(), "seed: hides_history: broken\nrecord the failure: record the run in keel_seed_runs: "), true)
	eq(t, strings.Contains(err.Error(), `relation "keel_seed_runs" does not exist`), true)
}

// sabotage makes inserts into table fail, in the transaction on ctx or, with keel.Pool, for good.
const sabotage = `ALTER TABLE %s ADD CONSTRAINT sabotage CHECK (false) NOT VALID`

func TestBookkeepingFailuresFailTheSeed(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	o := opts(nil)
	o.Tenants = tenantList("t1", "t2")

	inTx := seed.NewRegistry()
	inTx.Add(seed.Seed{Name: "seed_row", Kind: seed.Reference, Run: func(ctx context.Context, r *seed.Run) error {
		_, err := keel.Exec(ctx, r.DB, fmt.Sprintf(sabotage, "keel_seeds"))
		return err
	}})
	inTx.Add(seed.Seed{Name: "tenant_rows", Kind: seed.Reference, PerTenant: true,
		RunTenants: func(ctx context.Context, r *seed.Run, _ []seed.Tenant) error {
			_, err := keel.Exec(ctx, r.DB, fmt.Sprintf(sabotage, "keel_seed_tenants"))
			return err
		}})
	o.Parallel = 2
	_, err := inTx.Apply(ctx, d, o)
	lines := strings.Split(err.Error(), "\n")
	slices.Sort(lines)
	eq(t, strings.Join(lines, "\n"), "seed: seed_row: record the run: keel: check violation of sabotage on keel_seeds\n"+
		`seed: tenant_rows: tenants "t1" to "t2": record the tenants' run: keel: check violation of sabotage on `+
		"keel_seed_tenants")
	eq(t, scalar[string](t, d, "SELECT string_agg(name || ':' || outcome, ',' ORDER BY name) FROM keel_seed_runs"),
		"seed_row:failed,tenant_rows:failed")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants"), int64(0))
	o.Parallel = 1

	final := seed.NewRegistry()
	final.Add(seed.Seed{Name: "per", Kind: seed.Reference, PerTenant: true,
		Run: func(ctx context.Context, r *seed.Run) error {
			if r.Tenant.Key != "t2" {
				return nil
			}
			_, err := keel.Pool(r.DB).Exec(ctx, fmt.Sprintf(sabotage, "keel_seeds"))
			return err
		}})
	rep, err := final.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: per: record the run: keel: check violation of sabotage on keel_seeds")
	eq(t, result(t, rep, "per").Tenants, 2)
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants WHERE name = 'per'"), int64(2))
	eq(t, scalar[string](t, d, "SELECT outcome || ':' || tenant_count FROM keel_seed_runs WHERE name = 'per'"), "failed:2")
}

func TestBookkeepingTablesThatCannotBeCreated(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	dbExec(t, d, "CREATE TYPE keel_seed_runs AS (a int)")
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Run: plantSeed("P1")})
	_, err := g.Apply(ctx, d, opts(nil))
	// Postgres versions word the refusal differently; the type named like the table is in it.
	eq(t, strings.HasPrefix(err.Error(), "seed: create bookkeeping tables: ERROR: "), true)
	eq(t, strings.Contains(err.Error(), `"keel_seed_runs"`), true)
	o := opts(nil)
	o.Rollback = true
	rep, err := g.Apply(ctx, d, o)
	eq(t, strings.HasPrefix(err.Error(), "seed: plants: create bookkeeping tables: ERROR: "), true)
	eq(t, result(t, rep, "plants").Ran, false)
	_, err = seed.ApplyTenant(ctx, d, g, tenant("t1"), opts(nil))
	eq(t, errors.Is(err, seed.ErrNotReady), true)
}

func TestApplyTenantTimesOutInTheCallersTransaction(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "slow", Kind: seed.Reference, PerTenant: true, Timeout: 50 * time.Millisecond,
		RunTenants: func(ctx context.Context, r *seed.Run, _ []seed.Tenant) error {
			_, err := keel.Exec(ctx, r.DB, "SELECT pg_sleep(5)")
			return err
		}})
	o := opts(nil)
	o.Tenants = tenantList()
	must(g.Apply(ctx, d, o))(t)
	err := keel.Write(system(ctx), d, func(ctx context.Context) error {
		_, err := seed.ApplyTenant(ctx, d, g, tenant("t1"), o)
		return err
	})
	eq(t, strings.HasPrefix(err.Error(), `seed: slow: tenant "t1": timed out after 50ms: `), true)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = seed.ApplyTenant(cancelled, d, g, tenant("t1"), o)
	eq(t, errors.Is(err, context.Canceled), true)
}
