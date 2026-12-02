package seed_test

import (
	"context"
	"errors"
	"iter"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/jackc/pgx/v5"
)

// tenantTable keeps the test's tenants in a table, so a seed creates tenants by inserting rows
// in its transaction and Options.Tenants lists what is committed.
type tenantTable struct {
	d *keel.DB
}

func newTenantTable(t *testing.T, d *keel.DB, keys ...string) tenantTable {
	t.Helper()
	_, err := keel.Pool(d).Exec(context.Background(), `CREATE TABLE test_tenants (key text PRIMARY KEY)`)
	ok(t, err)
	_, err = keel.Pool(d).Exec(context.Background(), `INSERT INTO test_tenants SELECT unnest($1::text[])`, keys)
	ok(t, err)
	return tenantTable{d: d}
}

// list lists the committed tenants (or, in a seed's transaction, the ones it sees), as tenantList
// does.
func (tt tenantTable) list(ctx context.Context, d *keel.DB) iter.Seq2[seed.Tenant, error] {
	keys, err := keel.QueryAll(ctx, d, pgx.RowTo[string], `SELECT key FROM test_tenants ORDER BY key`)
	if err != nil {
		return func(yield func(seed.Tenant, error) bool) { yield(seed.Tenant{}, err) }
	}
	return tenantList(keys...)(ctx, d)
}

// creator returns a seed's Run that inserts the tenants keys and reports them created.
func (tt tenantTable) creator(keys ...string) func(context.Context, *seed.Run) error {
	return func(ctx context.Context, r *seed.Run) error {
		n, err := keel.Exec(ctx, r.DB, `INSERT INTO test_tenants SELECT unnest($1::text[])`, keys)
		if err != nil {
			return err
		}
		r.Changed(n, 0, 0)
		r.TenantsCreated()
		return nil
	}
}

// tenantsOf records the tenant of each run of a Run seed.
type tenantsOf struct {
	mu   sync.Mutex
	keys []string
}

func (s *tenantsOf) run(_ context.Context, r *seed.Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = append(s.keys, r.Tenant.Key)
	r.Changed(1, 0, 0)
	return nil
}

func (s *tenantsOf) sorted() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(slices.Sorted(slices.Values(s.keys)), ",")
}

// createdTenants is a registry where creator inserts the tenants t2 and t3, customers (RunTenants)
// and settings (Run) are PerTenant, and after runs after the creator and customers and counts
// the customers of t2 and t3 it sees.
type createdTenants struct {
	g                  *seed.Registry
	b                  *batches
	settings           *tenantsOf
	customers, creator *seed.Seed
	seen               *int64
}

func newCreatedTenants(tt tenantTable) *createdTenants {
	c := &createdTenants{g: seed.NewRegistry(), b: &batches{}, settings: &tenantsOf{}, seen: new(int64)}
	c.customers = c.g.Add(seed.Seed{Name: "customers", Kind: seed.Reference, PerTenant: true, RunTenants: c.b.run})
	c.g.Add(seed.Seed{Name: "settings", Kind: seed.Reference, PerTenant: true, Run: c.settings.run})
	c.creator = c.g.Add(seed.Seed{Name: "creator", Kind: seed.Reference, CreatesTenants: true,
		Run: tt.creator("t2", "t3")})
	c.g.Add(seed.Seed{Name: "after", Kind: seed.Reference, After: []*seed.Seed{c.creator, c.customers},
		Run: func(ctx context.Context, r *seed.Run) error {
			n, err := keel.QueryValue[int64](ctx, r.DB, `SELECT count(*) FROM customers WHERE code IN ('C-t2', 'C-t3')`)
			*c.seen = n
			return err
		}})
	return c
}

func TestCreatedTenantsGetThePerTenantSeedsBeforeTheNextSeed(t *testing.T) {
	for _, parallel := range []int{1, 4} {
		t.Run(strings.Repeat("p", parallel), func(t *testing.T) {
			ctx := context.Background()
			d := newDB(t)
			tt := newTenantTable(t, d, "t1")
			c := newCreatedTenants(tt)
			rec := &recorder{}
			o := opts(rec)
			o.Tenants, o.Parallel, o.TenantBatch = tt.list, parallel, 1

			plan := must(c.g.Plan(ctx, d, o))(t)
			eq(t, item(t, plan, "customers").Detail, "never applied; then for the tenants creator create")
			rep := must(c.g.Apply(ctx, d, o))(t)
			eq(t, *c.seen, int64(2))
			eq(t, result(t, rep, "customers").Tenants, 3)
			eq(t, result(t, rep, "customers").Inserted, int64(3))
			eq(t, result(t, rep, "settings").Tenants, 3)
			eq(t, c.settings.sorted(), "t1,t2,t3")
			eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_seed_tenants"), int64(6))
			eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(0))
			var tenantEnds []string
			for _, e := range rec.of(seed.TenantEnd) {
				tenantEnds = append(tenantEnds, e.Seed.Name+":"+e.Tenant)
			}
			slices.Sort(tenantEnds)
			eq(t, strings.Join(tenantEnds, ","),
				"customers:t1,customers:t2,customers:t3,settings:t1,settings:t2,settings:t3")

			rep = must(c.g.Apply(ctx, d, o))(t)
			for _, r := range rep.Results {
				eq(t, r.Ran, false)
			}
			eq(t, len(c.b.calls), 3)
		})
	}
}

func TestPlanRunsAppliedPerTenantSeedsForANewCreator(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	o := opts(nil)
	o.Tenants = tt.list
	must(c.g.Apply(ctx, d, o))(t)

	c.g.Add(seed.Seed{Name: "creator2", Kind: seed.Fixture, CreatesTenants: true, Run: tt.creator("t4")})
	plan := must(c.g.Plan(ctx, d, o))(t)
	eq(t, item(t, plan, "customers").Reason, seed.TenantsAdded)
	eq(t, item(t, plan, "customers").Run, true)
	eq(t, item(t, plan, "customers").Detail, "applied; runs for the tenants creator2 create")
	eq(t, item(t, plan, "after").Reason, seed.UpToDate)
	eq(t, seed.TenantsAdded.String(), "tenants added")
	eq(t, seed.TenantsAdded.Runs(), true)

	rep := must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Reason, seed.TenantsAdded)
	eq(t, result(t, rep, "customers").Tenants, 1)
	eq(t, result(t, rep, "settings").Tenants, 1)
	eq(t, c.settings.sorted(), "t1,t2,t3,t4")
	eq(t, customersIn(t, d, "t4"), int64(1))
	eq(t, scalar[int64](t, d, `SELECT count(*) FROM keel_seed_runs WHERE name = 'settings'`), int64(3))
}

func TestCreatedTenantsWaitWhileTenantsAreDeferred(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	o := opts(nil)
	o.Tenants = tt.list
	o.SkipTenants = true

	rep := must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "creator").Ran, true)
	eq(t, result(t, rep, "customers").Reason, seed.Deferred)
	eq(t, result(t, rep, "after").Reason, seed.Deferred)
	eq(t, len(c.b.calls), 0)
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(2))

	o.SkipTenants, o.OnlyTenants = false, true
	rep = must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Tenants, 3)
	eq(t, result(t, rep, "after").Reason, seed.Deferred)
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(0))

	o.OnlyTenants = false
	rep = must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "after").Ran, true)
	eq(t, *c.seen, int64(2))
}

func TestCreatedTenantsOfAnExcludedSeedStayPending(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	o := opts(nil)
	o.Tenants = tt.list
	must(c.g.Apply(ctx, d, o))(t)
	c.g.Add(seed.Seed{Name: "creator2", Kind: seed.Reference, CreatesTenants: true, Run: tt.creator("t4")})

	o.Only = []string{"creator2"}
	rep := must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Reason, seed.Excluded)
	st := must(c.g.Status(ctx, d))(t)
	eq(t, st[0].Name, "customers")
	eq(t, st[0].State, seed.Changed)
	eq(t, st[0].Reason, seed.TenantsAdded)
	eq(t, st[0].Detail, "applied, but a seed created tenants since that it was not applied to")

	o.Only = nil
	rep = must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Reason, seed.TenantsAdded)
	eq(t, result(t, rep, "customers").Tenants, 1)
	eq(t, customersIn(t, d, "t4"), int64(1))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(0))
}

func TestAFailedCatchUpIsRetried(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	c.b.fail = "t3"
	o := opts(nil)
	o.Tenants, o.TenantBatch = tt.list, 1

	rep, err := c.g.Apply(ctx, d, o)
	eq(t, err.Error(), `seed: creator: apply customers to the tenants created: tenant "t3": the batch is broken`)
	eq(t, result(t, rep, "creator").Ran, false)
	eq(t, errors.Is(result(t, rep, "after").Err, seed.ErrAborted), true)
	eq(t, customersIn(t, d, "t2"), int64(1))
	eq(t, customersIn(t, d, "t3"), int64(0))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(2))

	c.b.fail = ""
	rep = must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Reason, seed.TenantsAdded)
	eq(t, result(t, rep, "customers").Tenants, 1)
	eq(t, result(t, rep, "settings").Reason, seed.TenantsAdded)
	eq(t, result(t, rep, "settings").Tenants, 2)
	eq(t, result(t, rep, "after").Ran, true)
	eq(t, *c.seen, int64(2))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(0))
}

func TestRollbackPreviewsCreatedTenants(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	o := opts(nil)
	o.Tenants, o.Rollback, o.TenantBatch = tt.list, true, 1

	rep := must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Tenants, 3)
	eq(t, result(t, rep, "customers").Inserted, int64(3))
	eq(t, result(t, rep, "settings").Tenants, 1)
	eq(t, *c.seen, int64(0))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM test_tenants"), int64(1))
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM customers"), int64(0))
}

func TestTenantsCreatedNeedsCreatesTenants(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "sneaky", Kind: seed.Reference, Run: tt.creator("t2")})
	o := opts(nil)
	o.Tenants = tt.list
	_, err := g.Apply(ctx, d, o)
	eq(t, err.Error(), "seed: sneaky: the run reports tenants created (Run.TenantsCreated), but the seed does not "+
		"declare CreatesTenants")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM test_tenants"), int64(1))

	bad := seed.NewRegistry()
	bad.Add(seed.Seed{Name: "per", Kind: seed.Reference, PerTenant: true, CreatesTenants: true, Run: noop})
	eq(t, bad.Validate().Error(), `seed: seed "per" is PerTenant and CreatesTenants; a seed that runs for every `+
		"tenant cannot create tenants")
}

func TestPruneDeletesNewTenantsMarks(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	o := opts(nil)
	o.Tenants, o.SkipTenants = tt.list, true
	must(c.g.Apply(ctx, d, o))(t)

	kept := seed.NewRegistry()
	kept.Add(seed.Seed{Name: "creator", Kind: seed.Reference, CreatesTenants: true, Run: tt.creator("t2", "t3")})
	eq(t, strings.Join(must(kept.Prune(ctx, d))(t), ","), "customers,settings")
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'"), int64(0))
}

func TestACreatorAfterAnAppliedPerTenantSeedRunsWhileTenantsAreDeferred(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	tt := newTenantTable(t, d, "t1")
	c := newCreatedTenants(tt)
	o := opts(nil)
	o.Tenants = tt.list
	must(c.g.Apply(ctx, d, o))(t)
	mid := c.g.Add(seed.Seed{Name: "mid", Kind: seed.Reference, After: []*seed.Seed{c.customers}, Run: noop})
	c.g.Add(seed.Seed{Name: "creator2", Kind: seed.Reference, CreatesTenants: true,
		After: []*seed.Seed{mid}, Run: tt.creator("t4")})

	o.SkipTenants = true
	rep := must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "mid").Ran, true)
	eq(t, result(t, rep, "creator2").Ran, true)
	eq(t, result(t, rep, "customers").Reason, seed.Deferred)
	eq(t, scalar[int64](t, d, "SELECT count(*) FROM test_tenants WHERE key = 't4'"), int64(1))

	o.SkipTenants, o.OnlyTenants = false, true
	rep = must(c.g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "customers").Tenants, 1)
	eq(t, customersIn(t, d, "t4"), int64(1))
}
