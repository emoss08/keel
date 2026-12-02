package seed

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/emoss08/keel"
	"github.com/jackc/pgx/v5"
)

// ErrNotReady is returned by ApplyTenant when the database has no seed bookkeeping tables yet: the
// seeds were never applied to it.
var ErrNotReady = errors.New("seed: the seed bookkeeping tables do not exist; apply the seeds first")

const (
	selectTenantFingerprints = `SELECT name, fingerprint FROM keel_seed_tenants WHERE tenant = $1`
	// lockTenantSQL takes the seed lock Apply holds for its run, for the rest of the transaction.
	lockTenantSQL = `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`
	// selectTenantDone reports whether the seed $1 was applied for the tenant $2 at the fingerprint
	// $3.
	selectTenantDone = `SELECT EXISTS (SELECT 1 FROM keel_seed_tenants WHERE name = $1 AND tenant = $2
    AND fingerprint = $3)`
)

// ApplyTenant applies every PerTenant Reference seed of g for one tenant, in dependency order, for
// an application that creates a tenant at run time: the same seeds Apply runs for every tenant,
// run for the new one in the transaction that creates it.
//
// When ctx carries a keel transaction on db, every seed runs in it, and an error leaves the
// transaction for the caller to roll back. A Run seed runs under t.Context(ctx) and a RunTenants
// seed under Options.System, and keel refuses work under another scope than the transaction's
// (keel.ErrScopeMismatch), so the transaction's scope must be the one the seeds run under: the
// System scope for RunTenants seeds (data seeds). Without a transaction on ctx, each seed runs in a
// transaction of its own (Options.Transact, else keel.Write), as Apply runs a tenant.
//
// Each seed's keel_seed_tenants row is written at its current fingerprint in the seed's
// transaction, so a later Apply does not run the seed for the tenant again; a seed already applied
// for the tenant at its fingerprint is skipped (Reason UpToDate). Each seed's transaction takes the
// seed lock Apply holds for its run, until it ends, and reads again whether the seed was applied
// for the tenant: a concurrent Apply that runs the seed for the tenant first leaves nothing for
// ApplyTenant to do, and one that starts later finds the tenant applied, so the work is done once
// and never fails on the other's rows. Inside the caller's transaction the lock is held until it
// commits, so a running Apply delays it. It writes no keel_seed_runs history and requires the
// bookkeeping tables, returning ErrNotReady on a database never seeded. Of opts it reads System,
// Transact, Environment (checked against the database's mark like Apply, ErrEnvironment on a
// mismatch, and given to Run.Environment; the database's mark when empty) and ChangeLimit.
//
// The Report lists the PerTenant Reference seeds, in dependency order.
func ApplyTenant(ctx context.Context, db *keel.DB, g *Registry, t Tenant, opts Options) (Report, error) {
	start := time.Now()
	if err := checkOptions(opts); err != nil {
		return Report{}, err
	}
	gr, err := prepare(g.list())
	if err != nil {
		return Report{}, err
	}
	var seeds []*prepared
	for _, p := range gr.seeds {
		if p.seed.PerTenant && p.seed.Kind == Reference {
			seeds = append(seeds, p)
		}
	}
	if err := checkApplyTenant(t, seeds, len(db.TenantColumns())); err != nil {
		return Report{}, err
	}
	st, err := loadState(ctx, keel.Pool(db))
	if err != nil {
		return Report{}, err
	}
	if !st.ready {
		return Report{}, ErrNotReady
	}
	if err := checkEnv(opts.Environment, st.env); err != nil {
		return Report{}, err
	}
	done, err := tenantFingerprints(ctx, db, t.Key)
	if err != nil {
		return Report{}, err
	}
	opts.Rollback = false
	a := newApplier(db, opts)
	a.env, a.ready = cmp.Or(opts.Environment, st.env), true
	rep := Report{Environment: st.env, Results: make([]Result, 0, len(seeds))}
	var errs []error
	for _, p := range seeds {
		res := Result{Seed: p.seed, Name: p.seed.Name, Reason: New}
		switch {
		case len(errs) > 0:
			res.Err = ErrAborted
		case done[p.seed.Name] == p.fingerprint:
			res.Reason = UpToDate
		default:
			res = a.applyTenant(ctx, p, t, res)
			if res.Err != nil {
				errs = append(errs, res.Err)
			}
		}
		rep.Results = append(rep.Results, res)
	}
	rep.Duration = time.Since(start)
	return rep, errors.Join(errs...)
}

// checkApplyTenant refuses a tenant the seeds cannot run for.
func checkApplyTenant(t Tenant, seeds []*prepared, columns int) error {
	var errs []error
	if t.Key == "" {
		errs = append(errs, fmt.Errorf("seed: tenant %q has no Key", t.Name))
	}
	for _, p := range seeds {
		if p.seed.RunTenants == nil && t.Context == nil {
			errs = append(errs, fmt.Errorf("seed: tenant %q has no Context, which %s needs", t.Key,
				label(p.seed)))
			break
		}
	}
	for _, p := range seeds {
		if p.seed.RunTenants != nil && len(t.Values) != columns {
			errs = append(errs, fmt.Errorf("seed: tenant %q has %d Values; the database has %d tenant "+
				"columns, which %s needs", t.Key, len(t.Values), columns, label(p.seed)))
			break
		}
	}
	return errors.Join(errs...)
}

// tenantFingerprints returns the fingerprint each seed was applied with for tenant.
func tenantFingerprints(ctx context.Context, db *keel.DB, tenant string) (map[string]string, error) {
	out := map[string]string{}
	err := queryRows(ctx, keel.Pool(db), selectTenantFingerprints, []any{tenant}, func(rows pgx.Rows) error {
		var name, fp string
		if err := rows.Scan(&name, &fp); err != nil {
			return fmt.Errorf("seed: read bookkeeping: %w", err)
		}
		out[name] = fp
		return nil
	})
	return out, err
}

// applyTenant runs one seed for tenant t, in the transaction on ctx or in one of its own, under the
// seed lock; a seed the tenant was applied with meanwhile is skipped (Reason UpToDate).
func (a *applier) applyTenant(ctx context.Context, p *prepared, t Tenant, res Result) Result {
	start := time.Now()
	var r *Run
	var scoped context.Context
	if p.seed.RunTenants != nil {
		r, scoped = a.newRun(p, Tenant{}, []Tenant{t}), a.system(ctx)
	} else {
		r, scoped = a.newRun(p, t, nil), t.Context(ctx)
	}
	done := false
	body := func(ctx context.Context) error {
		if _, err := keel.Exec(ctx, a.db, lockTenantSQL, lockKey); err != nil {
			return fmt.Errorf("take the seed lock: %w", err)
		}
		var err error
		if done, err = keel.QueryValue[bool](ctx, a.db, selectTenantDone, p.seed.Name, t.Key,
			p.fingerprint); err != nil {
			return fmt.Errorf("read bookkeeping: %w", err)
		}
		if done {
			return nil
		}
		if err := call(ctx, r); err != nil {
			return err
		}
		return writeTenants(ctx, a.db, p, []string{t.Key})
	}
	inTx := keel.InTx(ctx, a.db)
	err := bounded(scoped, r.Seed.Timeout, func(ctx context.Context) error {
		if inTx {
			return body(ctx)
		}
		return a.tx(ctx, body)
	})
	res.Duration = time.Since(start)
	if err != nil {
		res.Err = fmt.Errorf("seed: %s: tenant %q: %w", p.seed.Name, t.Key, err)
		return res
	}
	if done {
		res.Reason = UpToDate
		return res
	}
	tl := tallyOf(r)
	res.Ran, res.Tenants = true, 1
	res.Rows, res.Inserted, res.Updated, res.Deleted = tl.rows, tl.inserted, tl.updated, tl.deleted
	res.Changes, res.ChangesTruncated = tl.changes, tl.truncated
	return res
}
