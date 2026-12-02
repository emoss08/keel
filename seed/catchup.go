package seed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// creating returns the body of the transaction of r, a seed that is not PerTenant: its Run, which
// may report tenants created only when the seed declares CreatesTenants. In a Rollback run, a
// CreatesTenants seed's transaction also previews the RunTenants seeds of the run for the tenants
// it created, since they roll back with it (preview).
func (a *applier) creating(r *Run) func(ctx context.Context) error {
	run := func(ctx context.Context) error {
		if err := call(ctx, r); err != nil {
			return err
		}
		if r.created.Load() && !r.Seed.CreatesTenants {
			return errors.New("the run reports tenants created (Run.TenantsCreated), but the seed does not " +
				"declare CreatesTenants")
		}
		return nil
	}
	if !a.opts.Rollback || !r.Seed.CreatesTenants {
		return run
	}
	return func(ctx context.Context) error {
		jobs := a.previewed()
		if len(jobs) == 0 {
			return run(ctx)
		}
		before, err := a.listTenants(ctx, true)
		if err != nil {
			return err
		}
		if err := run(ctx); err != nil || !r.created.Load() {
			return err
		}
		after, err := a.listTenants(ctx, true)
		if err != nil {
			return err
		}
		created := slices.DeleteFunc(after, func(t Tenant) bool {
			return slices.ContainsFunc(before, func(b Tenant) bool { return b.Key == t.Key })
		})
		for _, j := range jobs {
			if err := a.preview(ctx, j, created); err != nil {
				return err
			}
		}
		return nil
	}
}

// previewed returns the PerTenant seeds of the run a Rollback run previews for created tenants:
// those with RunTenants, which run under the System scope of the creating seed's transaction. A
// Run seed runs in each tenant's scope, which that transaction cannot take, so it is not
// previewed.
func (a *applier) previewed() []*job {
	var out []*job
	for _, j := range a.jobs {
		if j.prep.seed.RunTenants != nil {
			out = append(out, j)
		}
	}
	return out
}

// preview runs j's seed for the created tenants in the transaction on ctx, which rolls back, one
// call per TenantBatch, adding what it reports to j's result.
func (a *applier) preview(ctx context.Context, j *job, created []Tenant) error {
	for unit := range slices.Chunk(created, a.batch) {
		r := a.newRun(j.prep, Tenant{}, unit)
		if err := call(ctx, r); err != nil {
			return fmt.Errorf("preview %s for the tenants created: %w", j.prep.seed.Name, err)
		}
		a.watch.add(j, tallyOf(r), len(unit), a.limit)
	}
	return nil
}

// catchUp applies each PerTenant seed of jobs, all finished, to the tenants created since it
// listed its own, one catch-up at a time, and again while creations keep committing meanwhile.
// It runs unless the run defers tenants; the caller holds no slot.
func (a *applier) catchUp(ctx context.Context, jobs []*job) error {
	if a.opts.SkipTenants || len(jobs) == 0 {
		return nil
	}
	a.watch.work.Lock()
	defer a.watch.work.Unlock()
	for _, j := range jobs {
		for {
			mark := a.watch.mark(j.prep.seed.Name)
			if err := a.catchUpPass(ctx, j, mark); err != nil {
				return fmt.Errorf("apply %s to the tenants created: %w", j.prep.seed.Name, err)
			}
			if !a.watch.settle(j, mark) {
				break
			}
		}
	}
	return nil
}

// catchUpPass applies j's seed to the tenants not yet applied with its fingerprint, in the
// transactions a run of the seed uses (a tenant, or a batch of TenantBatch tenants, each), then
// clears its new tenants mark when it still holds mark.
func (a *applier) catchUpPass(ctx context.Context, j *job, mark string) error {
	start := time.Now()
	sys := a.system(ctx)
	p := j.prep
	pending, err := a.pendingTenants(ctx, sys, p, false)
	if err != nil {
		return err
	}
	tr := &tenantRun{a: a, j: j, total: len(pending), units: a.units(p.seed, pending),
		tally: &sharedTally{limit: a.limit}}
	err = tr.run(ctx)
	t, applied := tr.tally.get(), int(tr.applied.Load())
	a.watch.add(j, t, applied, a.limit)
	if err != nil {
		if !tr.recorded.Load() {
			err = a.recordFailure(ctx, a.runRec(p, start, applied, t, err))
		}
		return err
	}
	err = a.recordPass(sys, p, start, t, applied, p.seed.RunTenants == nil && applied > 0, mark, false)
	if err != nil {
		return a.recordFailure(ctx, a.runRec(p, start, applied, t, err))
	}
	return nil
}
