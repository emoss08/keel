package seed_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/jackc/pgx/v5"
)

// plantSeed upserts the plants named by codes and reports each insert and update through Changed
// and Change, as a data seed does: an unchanged row is neither.
func plantSeed(codes ...string) func(context.Context, *seed.Run) error {
	return func(ctx context.Context, r *seed.Run) error {
		return keel.QueryRows(ctx, r.DB, func(row pgx.CollectableRow) error {
			var code string
			var inserted bool
			if err := row.Scan(&code, &inserted); err != nil {
				return err
			}
			c := seed.Change{Table: "plants", Action: seed.ActionInsert, Key: "plants/" + code}
			if inserted {
				r.Changed(1, 0, 0)
			} else {
				r.Changed(0, 1, 0)
				c.Action, c.Columns = seed.ActionUpdate, []string{"name"}
			}
			r.Change(c)
			return nil
		}, `INSERT INTO plants (code, name) SELECT c, 'Plant ' || c FROM unnest($1::text[]) AS c
ON CONFLICT (code) DO UPDATE SET name = EXCLUDED.name WHERE plants.name IS DISTINCT FROM EXCLUDED.name
RETURNING code, xmax = 0`, codes)
	}
}

func TestRollbackReportsChangesAndLeavesNothing(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Run: plantSeed("P1", "P2")})
	g.Add(seed.Seed{Name: "owned", Kind: seed.Reference, Run: func(ctx context.Context, r *seed.Run) error {
		n, err := keel.Exec(ctx, r.DB, `INSERT INTO keel_seed_rows (seed, tbl, tenant, pk) VALUES ('owned', 'plants', '', '"P9"')`)
		r.Changed(n, 0, 0)
		return err
	}})
	g.Add(seed.Seed{Name: "demo", Kind: seed.Fixture, PerTenant: true, Run: func(ctx context.Context, r *seed.Run) error {
		r.Changed(1, 0, 0)
		return nil
	}})
	rec := &recorder{}
	o := opts(rec)
	o.Tenants = tenantList("t1", "t2")
	o.Rollback = true

	rep := must(g.Apply(ctx, d, o))(t)
	eq(t, rep.RunID, "")
	res := result(t, rep, "plants")
	eq(t, res.Ran, true)
	eq(t, res.Reason, seed.New)
	eq(t, res.Inserted, int64(2))
	eq(t, res.Rows, int64(2))
	eq(t, fmt.Sprint(res.Changes), "[{plants insert plants/P1 []} {plants insert plants/P2 []}]")
	eq(t, result(t, rep, "owned").Inserted, int64(1))
	eq(t, result(t, rep, "demo").Tenants, 2)
	eq(t, result(t, rep, "demo").Inserted, int64(2))
	eq(t, rec.of(seed.SeedEnd)[0].Inserted, int64(2))
	for _, table := range []string{"keel_seeds", "keel_seed_tenants", "keel_seed_runs", "keel_seed_rows", "keel_meta"} {
		eq(t, scalar[bool](t, d, "SELECT to_regclass($1) IS NULL", table), true)
	}
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM plants"), int64(0))

	o.Rollback = false
	applied := must(g.Apply(ctx, d, o))(t)
	runs := scalar[int64](t, d, "SELECT count(*) FROM keel_seed_runs")
	seeds := scalar[string](t, d, "SELECT string_agg(name || fingerprint || applied_at, ',' ORDER BY name) FROM keel_seeds")

	g2 := seed.NewRegistry()
	g2.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Version: "2", Run: plantSeed("P1", "P3")})
	g2.Add(seed.Seed{Name: "demo", Kind: seed.Fixture, PerTenant: true, Run: noop})
	o.Rollback, o.Tenants = true, tenantList("t1", "t2", "t3")
	dbExec(t, d, "UPDATE plants SET name = 'renamed' WHERE code = 'P1'")
	rep = must(g2.Apply(ctx, d, o))(t)
	res = result(t, rep, "plants")
	eq(t, res.Reason, seed.VersionChanged)
	eq(t, res.Inserted, int64(1))
	eq(t, res.Updated, int64(1))
	eq(t, fmt.Sprint(res.Changes), "[{plants update plants/P1 [name]} {plants insert plants/P3 []}]")
	eq(t, result(t, rep, "demo").Reason, seed.FixtureApplied)
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_runs"), runs)
	eq(t, scalar[string](t, d, "SELECT string_agg(name || fingerprint || applied_at, ',' ORDER BY name) FROM keel_seeds"), seeds)
	eq(t, scalar[string](t, d, "SELECT string_agg(code || ':' || name, ',' ORDER BY code) FROM plants"),
		"P1:renamed,P2:Plant P2")
	eq(t, scalar[string](t, d, "SELECT pk::text FROM keel_seed_rows"), `"P9"`)
	eq(t, len(applied.RunID) > 0, true)

	failing := seed.NewRegistry()
	failing.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Version: "3", Run: func(context.Context, *seed.Run) error {
		return errors.New("broken")
	}})
	_, err := failing.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: plants: broken")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_runs"), runs)
}

// dbExec runs one statement with plain SQL.
func dbExec(t *testing.T, d *keel.DB, sql string, args ...any) {
	t.Helper()
	must(keel.Pool(d).Exec(context.Background(), sql, args...))(t)
}

func TestRollbackRefusesFixturesOnProduction(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	ok(t, seed.MarkEnvironment(ctx, d, seed.Production, false))
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "demo", Kind: seed.Fixture, Run: noop})
	o := opts(nil)
	o.Environment, o.Rollback = "", true
	_, err := g.Apply(ctx, d, o)
	eq(t, errors.Is(err, seed.ErrRefused), true)
	o.Environment = seed.Development
	_, err = g.Apply(ctx, d, o)
	eq(t, errors.Is(err, seed.ErrEnvironment), true)
}

func TestChangesAreCountedAndCapped(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	report := func(ctx context.Context, r *seed.Run) error {
		r.Count(2)
		r.Changed(3, 2, 1)
		for i := range 4 {
			r.Change(seed.Change{Table: "plants", Action: seed.ActionDelete, Key: fmt.Sprintf("%s/%d", r.Tenant.Key, i)})
		}
		return nil
	}
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "global", Kind: seed.Reference, Run: report})
	g.Add(seed.Seed{Name: "per", Kind: seed.Reference, PerTenant: true, Run: report})
	g.Add(seed.Seed{Name: "quiet", Kind: seed.Reference, Run: func(ctx context.Context, r *seed.Run) error {
		r.Change(seed.Change{Table: "plants", Action: seed.ActionInsert, Key: "x"})
		return nil
	}})
	rec := &recorder{}
	o := opts(rec)
	o.Tenants = tenantList("t1", "t2", "t3")
	o.ChangeLimit = 3
	rep := must(g.Apply(ctx, d, o))(t)

	global := result(t, rep, "global")
	eq(t, global.Rows, int64(8))
	eq(t, global.Inserted, int64(3))
	eq(t, global.Updated, int64(2))
	eq(t, global.Deleted, int64(1))
	eq(t, len(global.Changes), 3)
	eq(t, global.ChangesTruncated, true)
	per := result(t, rep, "per")
	eq(t, per.Rows, int64(24))
	eq(t, per.Inserted, int64(9))
	eq(t, len(per.Changes), 3)
	eq(t, per.Changes[0].Key, "t1/0")
	eq(t, per.ChangesTruncated, true)
	quiet := result(t, rep, "quiet")
	eq(t, len(quiet.Changes), 1)
	eq(t, quiet.ChangesTruncated, false)
	end := rec.of(seed.SeedEnd)[0]
	eq(t, fmt.Sprint(end.Rows, end.Inserted, end.Updated, end.Deleted), "8 3 2 1")
	tenantEnd := rec.of(seed.TenantEnd)[0]
	eq(t, fmt.Sprint(tenantEnd.Rows, tenantEnd.Inserted, tenantEnd.Updated, tenantEnd.Deleted), "8 3 2 1")
	eq(t, scalar[string](t, d, `SELECT string_agg(name || ':' || rows || ':' || inserted || ':' || updated || ':' ||
    deleted || ':' || tenant_count, ',' ORDER BY name) FROM keel_seed_runs`), "global:8:3:2:1:0,per:24:9:6:3:3,quiet:0:0:0:0:0")
	eq(t, scalar[int64](t, d, "SELECT rows FROM keel_seeds WHERE name = 'per'"), int64(24))

	o.Force, o.ChangeLimit = true, -1
	_, err := g.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: ChangeLimit -1 is negative")
	o.ChangeLimit, o.TenantBatch, o.Parallel = 0, -2, -3
	_, err = g.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: TenantBatch -2 is negative\nseed: Parallel -3 is negative")
	_, err = seed.ApplyTenant(ctx, d, g, tenant("t9"), o)
	eq(t, err.Error(), "seed: TenantBatch -2 is negative\nseed: Parallel -3 is negative")

	o.TenantBatch, o.Parallel = 0, 0
	rep = must(g.Apply(ctx, d, o))(t)
	eq(t, len(result(t, rep, "global").Changes), 4)
	eq(t, result(t, rep, "global").ChangesTruncated, false)
	eq(t, strings.Count(fmt.Sprint(result(t, rep, "per").Changes), "delete"), 12)
}
