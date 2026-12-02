package seed_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"slices"
	"sync"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/internal/testmodels/fleet"
	"github.com/emoss08/keel/internal/testmodels/fleet/fleetdb"
	"github.com/emoss08/keel/seed"
)

// batches records the tenant keys of each RunTenants call.
type batches struct {
	mu    sync.Mutex
	calls [][]string
	fail  string
}

// run inserts one customer per tenant of the batch in one statement under the System scope, and
// fails the batch holding the tenant b.fail names.
func (b *batches) run(ctx context.Context, r *seed.Run, tenants []seed.Tenant) error {
	keys := make([]string, len(tenants))
	orgs := make([]string, len(tenants))
	units := make([]string, len(tenants))
	for i, t := range tenants {
		keys[i], orgs[i], units[i] = t.Key, t.Values[0], t.Values[1]
	}
	b.mu.Lock()
	b.calls = append(b.calls, keys)
	fail := b.fail != "" && slices.Contains(keys, b.fail)
	b.mu.Unlock()
	n, err := keel.Exec(ctx, r.DB, `INSERT INTO customers (id, organization_id, business_unit_id, name, code,
    created_at, updated_at)
SELECT 'cus_' || k, o, u, upper(k), 'C-' || k, 0, 0 FROM unnest($1::text[], $2::text[], $3::text[]) AS t(k, o, u)
ON CONFLICT (organization_id, business_unit_id, code) DO NOTHING`, keys, orgs, units)
	if err != nil {
		return err
	}
	r.Changed(n, 0, 0)
	if fail {
		return errors.New("the batch is broken")
	}
	return nil
}

func (b *batches) sizes() []int {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]int, len(b.calls))
	for i, c := range b.calls {
		out[i] = len(c)
	}
	return out
}

func customersIn(t *testing.T, d *keel.DB, key string) int64 {
	t.Helper()
	return must(fleetdb.Customers.Query().Count(tenantContext(context.Background(), key), d))(t)
}

func TestRunTenantsBatches(t *testing.T) {
	keys := []string{"t1", "t2", "t3", "t4", "t5"}
	cases := []struct {
		batch int
		sizes []int
	}{
		{0, []int{5}},
		{1, []int{1, 1, 1, 1, 1}},
		{2, []int{2, 2, 1}},
		{4, []int{4, 1}},
		{5, []int{5}},
		{6, []int{5}},
	}
	for _, c := range cases {
		t.Run(fmt.Sprintf("batch%d", c.batch), func(t *testing.T) {
			ctx := context.Background()
			d := newDB(t)
			b := &batches{}
			g := seed.NewRegistry()
			g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: b.run})
			rec := &recorder{}
			o := opts(rec)
			o.Tenants = tenantList(keys...)
			o.TenantBatch = c.batch
			rep := must(g.Apply(ctx, d, o))(t)
			eq(t, slices.Equal(b.sizes(), c.sizes), true)
			res := result(t, rep, "customers")
			eq(t, res.Ran, true)
			eq(t, res.Tenants, 5)
			eq(t, res.Inserted, int64(5))
			eq(t, res.Rows, int64(5))
			for _, k := range keys {
				eq(t, customersIn(t, d, k), int64(1))
			}
			starts := rec.of(seed.TenantStart)
			eq(t, len(starts), len(c.sizes))
			done := 0
			for i, e := range rec.of(seed.TenantEnd) {
				eq(t, e.Batch, c.sizes[i])
				eq(t, e.Tenant, b.calls[i][0])
				done += e.Batch
				eq(t, e.TenantsDone, done)
				eq(t, e.Inserted, int64(c.sizes[i]))
			}
			eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants WHERE name = 'customers'"), int64(5))
			eq(t, scalar[int64](t, d, "SELECT rows FROM keel_seeds WHERE name = 'customers'"), int64(5))
			eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_runs"), int64(len(c.sizes)))
			eq(t, scalar[int64](t, d, "SELECT sum(tenant_count) FROM keel_seed_runs WHERE outcome = 'applied'"), int64(5))
			eq(t, scalar[int64](t, d, "SELECT sum(inserted) FROM keel_seed_runs"), int64(5))
			eq(t, scalar[int64](t, d, "SELECT count(DISTINCT run_id) FROM keel_seed_runs WHERE run_id = $1", rep.RunID), int64(1))
		})
	}
}

func TestRunTenantsFailingBatch(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	b := &batches{fail: "t3"}
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: b.run})
	o := opts(nil)
	o.Tenants = tenantList("t1", "t2", "t3", "t4", "t5")
	o.TenantBatch = 2

	rep, err := g.Apply(ctx, d, o)
	eq(t, err.Error(), `seed: customers: tenants "t3" to "t4": the batch is broken`)
	res := result(t, rep, "customers")
	eq(t, res.Ran, false)
	eq(t, res.Tenants, 2)
	eq(t, res.Inserted, int64(2))
	eq(t, slices.Equal(b.sizes(), []int{2, 2}), true)
	eq(t, customersIn(t, d, "t2"), int64(1))
	eq(t, customersIn(t, d, "t3"), int64(0))
	eq(t, customersIn(t, d, "t5"), int64(0))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seeds"), int64(0))
	eq(t, scalar[string](t, d, "SELECT string_agg(tenant, ',' ORDER BY tenant) FROM keel_seed_tenants"), "t1,t2")
	eq(t, scalar[string](t, d, `SELECT string_agg(outcome || ':' || tenant_count || ':' || inserted, ',' ORDER BY id)
FROM keel_seed_runs`), "applied:2:2,failed:2:0")
	eq(t, scalar[string](t, d, "SELECT error FROM keel_seed_runs WHERE outcome = 'failed'"),
		`tenants "t3" to "t4": the batch is broken`)

	b.fail = ""
	rep = must(g.Apply(ctx, d, o))(t)
	res = result(t, rep, "customers")
	eq(t, res.Tenants, 3)
	eq(t, res.Inserted, int64(3))
	eq(t, slices.Equal(b.sizes(), []int{2, 2, 2, 1}), true)
	eq(t, b.calls[2][0], "t3")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants"), int64(5))
	eq(t, scalar[int64](t, d, "SELECT rows FROM keel_seeds"), int64(3))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_runs"), int64(4))
}

func TestRunTenantsWithoutTenantsRecordsOneRun(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	b := &batches{}
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: b.run})
	o := opts(nil)
	o.Tenants = tenantList()
	rep := must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Ran, true)
	eq(t, len(b.calls), 0)
	eq(t, scalar[string](t, d, "SELECT outcome || ':' || tenant_count FROM keel_seed_runs"), "applied:0")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seeds"), int64(1))
}

func TestTenantsTheSeedsCannotRunFor(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tenants := func(ts ...seed.Tenant) seed.Options {
		o := opts(nil)
		o.Tenants = func(context.Context, *keel.DB) iter.Seq2[seed.Tenant, error] {
			return func(yield func(seed.Tenant, error) bool) {
				for _, t := range ts {
					if !yield(t, nil) {
						return
					}
				}
			}
		}
		return o
	}
	scoped := func(ctx context.Context) context.Context { return ctx }
	batched := seed.NewRegistry()
	batched.Add(seed.Seed{Name: "batched", Kind: seed.Reference, PerTenant: true, RunTenants: (&batches{}).run})
	_, err := batched.Apply(ctx, d, tenants(seed.Tenant{Key: "t1", Values: []string{"org_t1"}},
		seed.Tenant{Name: "nameless"}, seed.Tenant{Key: "t1", Values: []string{"org_t1", "bu_t1"}}))
	eq(t, err.Error(), "seed: batched: tenant \"t1\" has 1 Values; the database has 2 tenant columns\n"+
		"tenant \"nameless\" has no Key\ntenant \"t1\" is listed twice")
	eq(t, scalar[string](t, d, "SELECT outcome || ':' || tenant_count FROM keel_seed_runs"), "failed:0")

	single := seed.NewRegistry()
	single.Add(seed.Seed{Name: "single", Kind: seed.Reference, PerTenant: true, Run: noop})
	_, err = single.Apply(ctx, d, tenants(seed.Tenant{Key: "t1"}, seed.Tenant{Key: "t2", Context: scoped}))
	eq(t, err.Error(), `seed: single: tenant "t1" has no Context`)

	listing := seed.NewRegistry()
	listing.Add(seed.Seed{Name: "listing", Kind: seed.Reference, PerTenant: true, Run: noop})
	o := opts(nil)
	o.Tenants = func(context.Context, *keel.DB) iter.Seq2[seed.Tenant, error] {
		return func(yield func(seed.Tenant, error) bool) { yield(seed.Tenant{}, errors.New("no tenants table")) }
	}
	_, err = listing.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: listing: list tenants: no tenants table")
}

func TestSkipAndOnlyTenantsDefer(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	c := newCounter()
	g := seed.NewRegistry()
	global := g.Add(seed.Seed{Name: "global", Kind: seed.Reference, Run: c.run("global")})
	per := g.Add(seed.Seed{Name: "per", Kind: seed.Reference, PerTenant: true, After: []*seed.Seed{global},
		Run: c.run("per")})
	g.Add(seed.Seed{Name: "after_per", Kind: seed.Reference, After: []*seed.Seed{per}, Run: c.run("after_per")})
	o := opts(nil)
	o.Tenants = tenantList("t1", "t2")

	o.SkipTenants, o.OnlyTenants = true, true
	_, err := g.Plan(ctx, d, o)
	eq(t, err.Error(), "seed: SkipTenants and OnlyTenants cannot be combined")
	_, err = g.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: SkipTenants and OnlyTenants cannot be combined")

	o.SkipTenants, o.OnlyTenants = false, true
	plan := must(g.Plan(ctx, d, o))(t)
	eq(t, item(t, plan, "global").Detail, "not per tenant; this run applies only tenants")
	eq(t, item(t, plan, "per").Reason, seed.Deferred)
	eq(t, item(t, plan, "per").Detail, "runs after deferred seed global")

	o.SkipTenants, o.OnlyTenants = true, false
	rep := must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "global").Ran, true)
	eq(t, result(t, rep, "per").Reason, seed.Deferred)
	eq(t, result(t, rep, "per").Ran, false)
	eq(t, result(t, rep, "after_per").Reason, seed.Deferred)
	eq(t, c.count("per"), 0)
	eq(t, c.count("after_per"), 0)
	plan = must(g.Plan(ctx, d, o))(t)
	eq(t, item(t, plan, "per").Detail, "tenants deferred")
	eq(t, item(t, plan, "per").Run, false)
	eq(t, item(t, plan, "after_per").Detail, "runs after deferred seed per")
	eq(t, seed.Deferred.String(), "deferred")
	eq(t, seed.Deferred.Runs(), false)
	st := must(g.Status(ctx, d))(t)
	eq(t, st[1].Name, "per")
	eq(t, st[1].State, seed.Pending)
	eq(t, st[2].State, seed.Pending)

	o.SkipTenants, o.OnlyTenants = false, true
	rep = must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "global").Reason, seed.UpToDate)
	eq(t, result(t, rep, "per").Ran, true)
	eq(t, result(t, rep, "per").Tenants, 2)
	eq(t, result(t, rep, "after_per").Reason, seed.Deferred)
	eq(t, result(t, rep, "after_per").Ran, false)
	eq(t, c.count("per"), 2)

	o.OnlyTenants = false
	rep = must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "per").Reason, seed.UpToDate)
	eq(t, result(t, rep, "after_per").Ran, true)
	eq(t, c.count("global"), 1)
}

func TestApplyTenant(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	b := &batches{}
	var settings []string
	var mu sync.Mutex
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "global", Kind: seed.Reference, Run: noop})
	customers := g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: b.run})
	g.Add(seed.Seed{Name: "settings", Kind: seed.Reference, PerTenant: true, After: []*seed.Seed{customers},
		Run: func(ctx context.Context, r *seed.Run) error {
			mu.Lock()
			settings = append(settings, r.Tenant.Key+":"+string(r.Environment))
			mu.Unlock()
			r.Changed(0, 1, 0)
			r.Change(seed.Change{Table: "customers", Action: seed.ActionUpdate, Key: "customers/" + r.Tenant.Key,
				Columns: []string{"name"}})
			return nil
		}})
	g.Add(seed.Seed{Name: "demo", Kind: seed.Fixture, PerTenant: true, Run: noop})
	o := opts(nil)
	t3 := tenant("t3")

	_, err := seed.ApplyTenant(ctx, d, g, t3, o)
	eq(t, errors.Is(err, seed.ErrNotReady), true)

	o.Tenants = tenantList("t1", "t2")
	must(g.Apply(ctx, d, o))(t)

	rep, err := seed.ApplyTenant(ctx, d, g, t3, o)
	ok(t, err)
	eq(t, rep.RunID, "")
	eq(t, rep.Environment, seed.Test)
	eq(t, len(rep.Results), 2)
	eq(t, rep.Results[0].Name, "customers")
	eq(t, rep.Results[0].Ran, true)
	eq(t, rep.Results[0].Reason, seed.New)
	eq(t, rep.Results[0].Tenants, 1)
	eq(t, rep.Results[0].Inserted, int64(1))
	eq(t, rep.Results[1].Name, "settings")
	eq(t, rep.Results[1].Updated, int64(1))
	eq(t, rep.Results[1].Changes[0].Key, "customers/t3")
	eq(t, customersIn(t, d, "t3"), int64(1))
	eq(t, settings[len(settings)-1], "t3:test")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants WHERE tenant = 't3'"), int64(2))
	eq(t, scalar[int64](t, d, `SELECT count(*) FROM keel_seed_tenants t JOIN keel_seeds s USING (name)
WHERE t.tenant = 't3' AND t.fingerprint = s.fingerprint`), int64(2))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_runs WHERE tenant_count = 1"), int64(0))

	rep = must(seed.ApplyTenant(ctx, d, g, t3, o))(t)
	eq(t, rep.Results[0].Reason, seed.UpToDate)
	eq(t, rep.Results[0].Ran, false)
	eq(t, rep.Results[1].Reason, seed.UpToDate)
	eq(t, len(b.calls), 2)

	o.Tenants = tenantList("t1", "t2", "t3")
	plan := must(g.Plan(ctx, d, o))(t)
	eq(t, item(t, plan, "customers").Reason, seed.UpToDate)
	eq(t, item(t, plan, "customers").TenantsApplied, 3)

	wrongEnv := o
	wrongEnv.Environment = seed.Production
	_, err = seed.ApplyTenant(ctx, d, g, tenant("t4"), wrongEnv)
	eq(t, errors.Is(err, seed.ErrEnvironment), true)

	_, err = seed.ApplyTenant(ctx, d, g, seed.Tenant{Name: "nameless", Values: []string{"x"}}, o)
	eq(t, err.Error(), "seed: tenant \"nameless\" has no Key\n"+
		"seed: tenant \"\" has no Context, which seed \"settings\" needs\n"+
		"seed: tenant \"\" has 1 Values; the database has 2 tenant columns, which seed \"customers\" needs")
}

func TestApplyTenantStopsAtAFailingSeed(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	b := &batches{fail: "t3"}
	g := seed.NewRegistry()
	customers := g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: b.run})
	g.Add(seed.Seed{Name: "settings", Kind: seed.Reference, PerTenant: true, After: []*seed.Seed{customers},
		Run: noop})
	o := opts(nil)
	o.Tenants = tenantList("t1")
	must(g.Apply(ctx, d, o))(t)

	rep, err := seed.ApplyTenant(ctx, d, g, tenant("t3"), o)
	eq(t, err.Error(), `seed: customers: tenant "t3": the batch is broken`)
	eq(t, rep.Results[0].Ran, false)
	eq(t, errors.Is(rep.Results[1].Err, seed.ErrAborted), true)
	eq(t, customersIn(t, d, "t3"), int64(0))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants WHERE tenant = 't3'"), int64(0))
}

func TestApplyTenantJoinsTheCallersTransaction(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	b := &batches{}
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: b.run})
	o := opts(nil)
	o.Tenants = tenantList("t1")
	must(g.Apply(ctx, d, o))(t)

	errCreate := errors.New("creating the organization failed")
	err := keel.Write(system(ctx), d, func(ctx context.Context) error {
		rep, err := seed.ApplyTenant(ctx, d, g, tenant("t2"), o)
		if err != nil {
			return err
		}
		eq(t, rep.Results[0].Ran, true)
		eq(t, customersIn(t, d, "t2"), int64(0))
		return errCreate
	})
	eq(t, errors.Is(err, errCreate), true)
	eq(t, customersIn(t, d, "t2"), int64(0))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants WHERE tenant = 't2'"), int64(0))

	ok(t, keel.Write(system(ctx), d, func(ctx context.Context) error {
		_, err := seed.ApplyTenant(ctx, d, g, tenant("t2"), o)
		return err
	}))
	eq(t, customersIn(t, d, "t2"), int64(1))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants WHERE tenant = 't2'"), int64(1))

	scopedSeed := seed.NewRegistry()
	scopedSeed.Add(seed.Seed{Name: "scoped", Kind: seed.Reference, PerTenant: true,
		Run: func(ctx context.Context, r *seed.Run) error {
			return fleetdb.Customers.Create(ctx, r.DB, &fleet.Customer{Code: "SCOPED", Name: "scoped"})
		}})
	must(scopedSeed.Apply(ctx, d, o))(t)
	ok(t, keel.Write(tenantContext(ctx, "t3"), d, func(ctx context.Context) error {
		_, err := seed.ApplyTenant(ctx, d, scopedSeed, tenant("t3"), o)
		return err
	}))
	eq(t, customersIn(t, d, "t3"), int64(1))
	err = keel.Write(tenantContext(ctx, "t4"), d, func(ctx context.Context) error {
		_, err := seed.ApplyTenant(ctx, d, scopedSeed, tenant("t5"), o)
		return err
	})
	eq(t, errors.Is(err, keel.ErrScopeMismatch), true)
	eq(t, customersIn(t, d, "t5"), int64(0))
}

// tenant returns the tenant tenantList lists for key.
func tenant(key string) seed.Tenant {
	for t := range tenantList(key)(context.Background(), nil) {
		return t
	}
	return seed.Tenant{}
}
