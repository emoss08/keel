package seed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/emoss08/keel"
	"github.com/sourcegraph/conc/pool"
)

// job is one seed a run executes.
type job struct {
	item    PlanItem
	prep    *prepared
	index   int
	total   int
	deps    int
	next    []*job
	started bool
	res     *Result
}

func (j *job) event(kind EventKind) Event {
	return Event{Kind: kind, Seed: j.prep.seed, Reason: j.item.Reason, Index: j.index, Total: j.total}
}

// execute runs the plan's seeds, filling their results.
func (a *applier) execute(ctx context.Context, gr *graph, plan Plan, results []Result) error {
	bySeed := map[*Seed]*job{}
	var jobs []*job
	for i, it := range plan.Seeds {
		if !it.Run {
			continue
		}
		j := &job{item: it, prep: gr.bySeed[it.Seed], index: len(jobs), res: &results[i]}
		bySeed[it.Seed] = j
		jobs = append(jobs, j)
	}
	for _, j := range jobs {
		j.total = len(jobs)
		for _, s := range j.item.Seed.After {
			if dep, ok := bySeed[s]; ok {
				j.deps++
				dep.next = append(dep.next, j)
			}
		}
	}
	for _, p := range gr.seeds {
		if p.seed.PerTenant {
			a.perTenant = append(a.perTenant, p.seed.Name)
		}
	}
	a.jobs = jobs
	err := a.schedule(ctx, jobs)
	a.watch.merge(a.limit)
	return err
}

// schedule starts each job once the jobs it runs after have finished, up to Parallel at once and
// lowest index first, and starts nothing more once one fails.
func (a *applier) schedule(ctx context.Context, jobs []*job) error {
	done := make(chan *job)
	running := 0
	var errs []error
	for {
		for running < a.parallel && len(errs) == 0 {
			j := firstReady(jobs)
			if j == nil {
				break
			}
			j.started = true
			running++
			go func() {
				a.runSeed(ctx, j)
				done <- j
			}()
		}
		if running == 0 {
			break
		}
		j := <-done
		running--
		if j.res.Err != nil {
			errs = append(errs, j.res.Err)
			continue
		}
		for _, n := range j.next {
			n.deps--
		}
	}
	for _, j := range jobs {
		if !j.started {
			j.res.Err = ErrAborted
		}
	}
	return errors.Join(errs...)
}

func firstReady(jobs []*job) *job {
	for _, j := range jobs {
		if !j.started && j.deps == 0 {
			return j
		}
	}
	return nil
}

func (a *applier) runSeed(ctx context.Context, j *job) {
	start := time.Now()
	if j.prep.seed.PerTenant {
		a.runPerTenant(ctx, j, start)
		return
	}
	if err := a.acquire(ctx); err != nil {
		a.emit(j.event(SeedStart))
		a.finish(j, start, tally{}, 0, 0, err)
		return
	}
	a.emit(j.event(SeedStart))
	r := a.newRun(j.prep, Tenant{}, nil)
	sys := a.system(ctx)
	var token string
	err := a.transact(sys, r, a.creating(r), func(ctx context.Context) error {
		if r.created.Load() {
			token = a.watch.next(a.runID)
			if err := markNewTenants(ctx, a.db, a.perTenant, token); err != nil {
				return err
			}
		}
		if err := writeSeed(ctx, a.db, j.prep, time.Since(start), r.Rows()); err != nil {
			return err
		}
		return writeRun(ctx, a.db, a.runRec(j.prep, start, 0, tallyOf(r), nil))
	})
	a.release()
	var t tally
	if err == nil {
		t = tallyOf(r)
	} else {
		err = a.recordFailure(ctx, a.runRec(j.prep, start, 0, tally{}, err))
	}
	if err == nil && token != "" {
		err = a.catchUp(ctx, a.watch.created(token))
	}
	a.finish(j, start, t, 0, 0, err)
}

// finish records a seed's result and reports its end. t counts committed (or, in a Rollback run,
// rolled back) work only.
func (a *applier) finish(j *job, start time.Time, t tally, tenants, applied int, err error) {
	if err != nil {
		err = fmt.Errorf("seed: %s: %w", j.prep.seed.Name, err)
	}
	d := time.Since(start)
	*j.res = Result{Seed: j.prep.seed, Name: j.prep.seed.Name, Reason: j.item.Reason, Ran: err == nil,
		Tenants: applied, Rows: t.rows, Inserted: t.inserted, Updated: t.updated, Deleted: t.deleted,
		Changes: t.changes, ChangesTruncated: t.truncated, Duration: d, Err: err}
	e := j.event(SeedEnd)
	e.Tenants, e.TenantsDone, e.Duration, e.Err = tenants, applied, d, err
	e.Rows, e.Inserted, e.Updated, e.Deleted = t.rows, t.inserted, t.updated, t.deleted
	a.emit(e)
}

// runPerTenant runs a PerTenant seed for each tenant not yet applied with its fingerprint, one
// tenant (Run) or one batch of tenants (RunTenants) per transaction, then records the seed once
// every tenant succeeded.
func (a *applier) runPerTenant(ctx context.Context, j *job, start time.Time) {
	sys := a.system(ctx)
	mark := a.watch.mark(j.prep.seed.Name)
	pending, err := a.pendingTenants(ctx, sys, j.prep, j.item.Reason == Forced)
	if err != nil {
		a.emit(j.event(SeedStart))
		a.finish(j, start, tally{}, 0, 0, a.recordFailure(ctx, a.runRec(j.prep, start, 0, tally{}, err)))
		return
	}
	e := j.event(SeedStart)
	e.Tenants = len(pending)
	a.emit(e)
	tr := &tenantRun{a: a, j: j, total: len(pending), units: a.units(j.prep.seed, pending),
		tally: &sharedTally{limit: a.limit}}
	err = tr.run(ctx)
	t, applied := tr.tally.get(), int(tr.applied.Load())
	switch {
	case err != nil && !tr.recorded.Load():
		err = a.recordFailure(ctx, a.runRec(j.prep, start, applied, t, err))
	case err == nil && !a.opts.Rollback:
		added := j.item.Reason == TenantsAdded
		history := j.prep.seed.RunTenants == nil || len(pending) == 0
		if added {
			history = j.prep.seed.RunTenants == nil && applied > 0
		}
		err = a.recordPass(sys, j.prep, start, t, applied, history, mark, !added)
		if err != nil {
			err = a.recordFailure(ctx, a.runRec(j.prep, start, applied, t, err))
		}
	}
	if err == nil && !a.opts.Rollback && a.watch.settle(j, mark) {
		err = a.catchUp(ctx, []*job{j})
	}
	a.finish(j, start, t, len(pending), applied, err)
}

// units splits the pending tenants into the transactions that seed them: one tenant each for Run,
// up to TenantBatch for RunTenants.
func (a *applier) units(s *Seed, pending []Tenant) [][]Tenant {
	size := 1
	if s.RunTenants != nil {
		size = a.batch
	}
	units := make([][]Tenant, 0, (len(pending)+size-1)/size)
	for chunk := range slices.Chunk(pending, size) {
		units = append(units, chunk)
	}
	return units
}

// recordPass finishes one pass of a PerTenant seed over its pending tenants, in a transaction of
// its own: it writes the seed's bookkeeping row when seedRow is set, clears the seed's new tenants
// mark when it still holds mark (the tenants the pass listed include those it marks), and writes
// the seed's keel_seed_runs row when history is set (batches record their own). A pass with
// nothing to write starts no transaction.
func (a *applier) recordPass(ctx context.Context, p *prepared, start time.Time, t tally, tenants int,
	history bool, mark string, seedRow bool,
) error {
	if !seedRow && !history && mark == "" {
		return nil
	}
	if err := a.acquire(ctx); err != nil {
		return err
	}
	defer a.release()
	return a.tx(ctx, func(ctx context.Context) error {
		if seedRow {
			if err := writeSeed(ctx, a.db, p, time.Since(start), t.rows); err != nil {
				return err
			}
		}
		if err := clearNewTenants(ctx, a.db, p.seed.Name, mark); err != nil {
			return err
		}
		if !history {
			return nil
		}
		return writeRun(ctx, a.db, a.runRec(p, start, tenants, t, nil))
	})
}

// pendingTenants lists the tenants a PerTenant seed runs for: every tenant when all is set (a
// forced run), otherwise those not yet applied with the seed's fingerprint.
func (a *applier) pendingTenants(ctx, sys context.Context, p *prepared, all bool) ([]Tenant, error) {
	done := map[string]bool{}
	if !all && a.ready {
		var err error
		if done, err = doneTenants(ctx, keel.Pool(a.db), p); err != nil {
			return nil, err
		}
	}
	tenants, err := a.listTenants(sys, p.seed.RunTenants != nil)
	if err != nil {
		return nil, err
	}
	pending := tenants[:0]
	for _, t := range tenants {
		if !done[t.Key] {
			pending = append(pending, t)
		}
	}
	return pending, nil
}

// listTenants lists the tenants through Options.Tenants under ctx, refusing those a seed cannot run
// for: batched is set for RunTenants seeds, which need every tenant's Values.
func (a *applier) listTenants(ctx context.Context, batched bool) ([]Tenant, error) {
	columns := len(a.db.TenantColumns())
	seen := map[string]bool{}
	var out []Tenant
	var errs []error
	for t, err := range a.opts.Tenants(ctx, a.db) {
		if err != nil {
			return nil, fmt.Errorf("list tenants: %w", err)
		}
		if err := checkTenant(t, seen, batched, columns); err != nil {
			errs = append(errs, err)
		} else {
			out = append(out, t)
		}
		seen[t.Key] = true
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// checkTenant refuses a tenant a seed cannot run for: one without a key, listed twice, without a
// Context for a Run seed, or without a value per tenant column for a RunTenants seed.
func checkTenant(t Tenant, seen map[string]bool, batched bool, columns int) error {
	switch {
	case t.Key == "":
		return fmt.Errorf("tenant %q has no Key", t.Name)
	case seen[t.Key]:
		return fmt.Errorf("tenant %q is listed twice", t.Key)
	case !batched && t.Context == nil:
		return fmt.Errorf("tenant %q has no Context", t.Key)
	case batched && len(t.Values) != columns:
		return fmt.Errorf("tenant %q has %d Values; the database has %d tenant columns", t.Key, len(t.Values),
			columns)
	}
	return nil
}

// tenantRun runs one PerTenant seed across its tenants, one unit (a tenant, or a batch of tenants)
// per transaction, up to Parallel at once, and starts no unit after one fails.
type tenantRun struct {
	a     *applier
	j     *job
	units [][]Tenant
	total int
	tally *sharedTally
	// done counts the tenants finished, applied those committed.
	done    atomic.Int64
	applied atomic.Int64
	failed  atomic.Bool
	// recorded reports that a failed batch wrote its keel_seed_runs row.
	recorded atomic.Bool
}

// run seeds the units on a pool of up to Parallel goroutines and returns their errors joined.
func (t *tenantRun) run(ctx context.Context) error {
	p := pool.New().WithErrors().WithMaxGoroutines(max(min(t.a.parallel, len(t.units)), 1))
	for _, u := range t.units {
		if t.failed.Load() {
			break
		}
		p.Go(func() error {
			if t.failed.Load() {
				return nil
			}
			err := t.one(ctx, u)
			if err != nil {
				t.failed.Store(true)
			}
			return err
		})
	}
	return p.Wait()
}

// one runs the seed for one unit: a tenant in the tenant's scope (Run), or a batch of tenants under
// the System scope (RunTenants), recording the tenants (and a batch's run) in the same transaction.
func (t *tenantRun) one(ctx context.Context, unit []Tenant) error {
	a, p := t.a, t.j.prep
	first := unit[0]
	if err := a.acquire(ctx); err != nil {
		return fmt.Errorf("tenant %q: %w", first.Key, err)
	}
	defer a.release()
	e := t.j.event(TenantStart)
	e.Tenant, e.Batch, e.Tenants, e.TenantsDone = first.Key, len(unit), t.total, int(t.done.Load())
	a.emit(e)
	start := time.Now()
	keys := make([]string, len(unit))
	for i, tn := range unit {
		keys[i] = tn.Key
	}
	var r *Run
	var err error
	if p.seed.RunTenants != nil {
		r = a.newRun(p, Tenant{}, unit)
		err = a.transact(a.system(ctx), r, runner(r), func(ctx context.Context) error {
			if err := writeTenants(ctx, a.db, p, keys); err != nil {
				return err
			}
			return writeRun(ctx, a.db, a.runRec(p, start, len(unit), tallyOf(r), nil))
		})
	} else {
		r = a.newRun(p, first, nil)
		err = a.transact(first.Context(ctx), r, runner(r), func(ctx context.Context) error {
			return writeTenants(ctx, a.db, p, keys)
		})
	}
	var tl tally
	if err != nil {
		err = t.fail(ctx, unit, start, err)
	} else {
		tl = tallyOf(r)
		t.tally.add(tl)
		t.applied.Add(int64(len(unit)))
	}
	e = t.j.event(TenantEnd)
	e.Tenant, e.Batch, e.Tenants, e.TenantsDone = first.Key, len(unit), t.total, int(t.done.Add(int64(len(unit))))
	e.Rows, e.Inserted, e.Updated, e.Deleted = tl.rows, tl.inserted, tl.updated, tl.deleted
	e.Duration, e.Err = time.Since(start), err
	a.emit(e)
	return err
}

// fail names the unit in its error and, for a batch, records the failed run.
func (t *tenantRun) fail(ctx context.Context, unit []Tenant, start time.Time, err error) error {
	if len(unit) == 1 {
		err = fmt.Errorf("tenant %q: %w", unit[0].Key, err)
	} else {
		err = fmt.Errorf("tenants %q to %q: %w", unit[0].Key, unit[len(unit)-1].Key, err)
	}
	if t.j.prep.seed.RunTenants == nil {
		return err
	}
	t.recorded.Store(true)
	return t.a.recordFailure(ctx, t.a.runRec(t.j.prep, start, len(unit), tally{}, err))
}
