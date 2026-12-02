package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/emoss08/keel/keelcli/seedport"
)

const tenantBatch = 50

// Graph lists the registered seeds in dependency order.
func (x Seeds) Graph() []seedport.Seed {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]seedport.Seed, 0, len(e.seeds))
	for _, s := range e.seeds {
		out = append(out, s.s)
	}
	return out
}

func (e *Engine) seedStatusLocked() []seedport.Status {
	out := make([]seedport.Status, 0, len(e.seeds)+len(e.orphans))
	for _, s := range e.seeds {
		reason := e.reasonLocked(s, false)
		st := seedport.Status{
			Seed:      s.s,
			Reason:    reason,
			AppliedAt: s.appliedAt,
			Duration:  s.duration,
			Rows:      s.rows,
			Tenants:   s.tenantsDone,
		}
		switch {
		case s.drifted:
			st.State = seedport.Drifted
			st.Detail = "once seeds run once; changed since applied: inputs changed: " + strings.Join(reason.Inputs, ", ")
		case reason.Runs() && s.s.PerTenant && s.tenantsDone > 0 && s.tenantsDone < s.tenants:
			st.State = seedport.Partial
		case reason.Runs() || reason.Kind == seedport.Refused:
			st.State = seedport.Due
		default:
			st.State = seedport.Applied
		}
		out = append(out, st)
	}
	return append(out, e.orphans...)
}

func (e *Engine) reasonLocked(s *seed, force bool) seedport.Reason {
	switch {
	case s.s.Kind == seedport.Fixture && e.env == seedport.Production:
		return seedport.Reason{Kind: seedport.Refused}
	case s.s.Kind == seedport.Once && s.applied:
		return s.reason
	case force:
		return seedport.Reason{Kind: seedport.Forced}
	case s.s.Kind == seedport.Fixture && s.applied:
		return seedport.Reason{Kind: seedport.FixtureApplied}
	case s.s.Kind == seedport.Fixture:
		return seedport.Reason{Kind: seedport.New}
	default:
		return s.reason
	}
}

// Plan lists every seed with the reason it runs or does not; seeds outside opts.Only and their
// dependencies are excluded, and SkipTenants and OnlyTenants defer seeds as the real engine does.
func (x Seeds) Plan(_ context.Context, opts seedport.PlanOptions) ([]seedport.PlanItem, error) {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seedPlanLocked(opts)
}

func (e *Engine) seedPlanLocked(opts seedport.PlanOptions) ([]seedport.PlanItem, error) {
	if opts.SkipTenants && opts.OnlyTenants {
		return nil, errors.New("fake: SkipTenants and OnlyTenants cannot be combined")
	}
	selected, err := e.closureLocked(opts.Only)
	if err != nil {
		return nil, err
	}
	deferred := map[string]bool{}
	out := make([]seedport.PlanItem, 0, len(e.seeds))
	for _, s := range e.seeds {
		reason := seedport.Reason{Kind: seedport.Excluded}
		if selected == nil || selected[s.s.Name] {
			reason = e.reasonLocked(s, opts.Force && (selected == nil || slices.Contains(opts.Only, s.s.Name)))
		}
		if reason.Runs() && deferral(s.s, opts, deferred) {
			reason = seedport.Reason{Kind: seedport.Deferred}
			deferred[s.s.Name] = true
		}
		out = append(out, seedport.PlanItem{Seed: s.s, Reason: reason})
	}
	return out, nil
}

// deferral reports whether a seed that would run is left for another run: a per-tenant seed under
// SkipTenants, any other under OnlyTenants, and a seed after a deferred one.
func deferral(s seedport.Seed, opts seedport.PlanOptions, deferred map[string]bool) bool {
	if opts.SkipTenants && s.PerTenant || opts.OnlyTenants && !s.PerTenant {
		return true
	}
	return slices.ContainsFunc(s.After, func(a string) bool { return deferred[a] })
}

func (e *Engine) closureLocked(only []string) (map[string]bool, error) {
	if len(only) == 0 {
		return nil, nil
	}
	byName := map[string]*seed{}
	for _, s := range e.seeds {
		byName[s.s.Name] = s
	}
	selected := map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		s, ok := byName[name]
		if !ok {
			return fmt.Errorf("fake: unknown seed %q", name)
		}
		if selected[name] {
			return nil
		}
		selected[name] = true
		for _, dep := range s.s.After {
			if err := visit(dep); err != nil {
				return err
			}
		}
		return nil
	}
	for _, name := range only {
		if err := visit(name); err != nil {
			return nil, err
		}
	}
	return selected, nil
}

// Status lists every registered seed with its state, then the recorded seeds no longer registered.
func (x Seeds) Status(context.Context) ([]seedport.Status, error) {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.seedStatusLocked(), nil
}

// errRefused is the error of a run that would apply fixtures to a production database.
var errRefused = errors.New("fake: fixtures refused on a production database")

// refusedLocked refuses a plan that runs fixtures on a production database, as the real engine does
// before it starts anything.
func refusedLocked(plan []seedport.PlanItem) error {
	var names []string
	for _, p := range plan {
		if p.Reason.Kind == seedport.Refused {
			names = append(names, p.Seed.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return fmt.Errorf("%w: %s", errRefused, strings.Join(names, ", "))
}

// Apply runs the seeds the plan selects, one tenant transaction at a time for per-tenant seeds,
// resuming a per-tenant seed where its last run stopped, and records each run in the history.
func (x Seeds) Apply(ctx context.Context, opts seedport.ApplyOptions, observe seedport.Observer) error {
	e := x.e
	e.mu.Lock()
	plan, err := e.seedPlanLocked(seedport.PlanOptions(opts))
	if err == nil {
		err = refusedLocked(plan)
	}
	e.runs++
	runID := fmt.Sprintf("%s-%08x", e.opts.Now().UTC().Format("20060102T150405Z"), e.runs)
	e.mu.Unlock()
	if err != nil {
		observe(seedport.Event{Kind: seedport.RunEnd, Err: err})
		return err
	}
	var run []*seed
	for i, p := range plan {
		s := p.Seed
		observe(seedport.Event{Kind: seedport.Planned, Seed: &s, Reason: p.Reason, Index: i + 1, Total: len(plan)})
		if p.Reason.Runs() {
			run = append(run, e.seedNamed(s.Name))
		}
	}
	wait := 400 * time.Millisecond
	observe(seedport.Event{Kind: seedport.LockWait})
	if err := e.sleep(ctx, wait); err != nil {
		observe(seedport.Event{Kind: seedport.RunEnd, Err: err})
		return err
	}
	observe(seedport.Event{Kind: seedport.LockAcquired, Duration: wait})
	total := wait
	for i, s := range run {
		d, err := e.runSeed(ctx, s, plan, step{index: i + 1, total: len(run), runID: runID}, observe)
		total += d
		if err != nil {
			observe(seedport.Event{Kind: seedport.RunEnd, Total: i, Duration: total, Err: err})
			return err
		}
	}
	observe(seedport.Event{Kind: seedport.RunEnd, Total: len(run), Duration: total})
	return nil
}

// step is a seed's place in a run.
type step struct {
	index, total int
	runID        string
}

// Diff reports what applying the seeds the plan selects would change, without changing anything.
func (x Seeds) Diff(_ context.Context, opts seedport.PlanOptions) ([]seedport.Result, error) {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	plan, err := e.seedPlanLocked(opts)
	if err != nil {
		return nil, err
	}
	out := make([]seedport.Result, len(plan))
	for i, p := range plan {
		out[i] = seedport.Result{Seed: p.Seed, Reason: p.Reason}
	}
	if err := refusedLocked(plan); err != nil {
		return out, err
	}
	for i, p := range plan {
		if !p.Reason.Runs() {
			continue
		}
		s := e.seedNamed(p.Seed.Name)
		tenants := 1
		if s.s.PerTenant {
			tenants = e.opts.Tenants
			if p.Reason.Kind != seedport.Forced && s.tenantsDone < tenants {
				tenants -= s.tenantsDone
			}
			out[i].Tenants = tenants
		}
		c := s.script.times(int64(tenants))
		out[i].Ran, out[i].Duration = true, s.script.duration
		out[i].Rows, out[i].Inserted, out[i].Updated, out[i].Deleted = c.rows, c.inserted, c.updated, c.deleted
		out[i].Changes = s.script.changes
		out[i].Truncated = int64(len(s.script.changes)) < c.inserted+c.updated+c.deleted
	}
	return out, nil
}

// History lists the recorded runs of the named seed, or of every seed, newest first.
func (x Seeds) History(_ context.Context, name string, limit int) ([]seedport.HistoryEntry, error) {
	if limit < 0 {
		return nil, fmt.Errorf("fake: history limit %d is negative", limit)
	}
	if limit == 0 {
		limit = 50
	}
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []seedport.HistoryEntry
	for _, h := range e.history {
		if len(out) == limit {
			break
		}
		if name == "" || h.Name == name {
			out = append(out, h)
		}
	}
	return out, nil
}

func (e *Engine) seedNamed(name string) *seed {
	for _, s := range e.seeds {
		if s.s.Name == name {
			return s
		}
	}
	return nil
}

func (e *Engine) runSeed(ctx context.Context, s *seed, plan []seedport.PlanItem, at step, observe seedport.Observer) (time.Duration, error) {
	def := s.s
	reason := seedport.Reason{}
	for _, p := range plan {
		if p.Seed.Name == def.Name {
			reason = p.Reason
		}
	}
	tenants := 0
	if def.PerTenant {
		tenants = e.opts.Tenants
	}
	started := e.opts.Now()
	observe(seedport.Event{Kind: seedport.SeedStart, Seed: &def, Reason: reason, Index: at.index, Total: at.total, Tenants: tenants})
	var d time.Duration
	var c counts
	var done int
	var err error
	if def.PerTenant {
		d, c, done, err = e.runTenants(ctx, s, &def, at, observe)
	} else {
		d, c = s.script.duration, s.script.times(1)
		err = e.sleep(ctx, d)
	}
	observe(seedport.Event{Kind: seedport.SeedEnd, Seed: &def, Index: at.index, Total: at.total, Tenants: tenants,
		Rows: c.rows, Inserted: c.inserted, Updated: c.updated, Deleted: c.deleted, Duration: d, Err: err})
	e.mu.Lock()
	defer e.mu.Unlock()
	h := seedport.HistoryEntry{RunID: at.runID, Name: def.Name, Kind: def.Kind.String(),
		Fingerprint: checksum(def.Name)[:16], Environment: string(e.env), Outcome: "applied", Tenants: done,
		StartedAt: started, Duration: d, Rows: c.rows, Inserted: c.inserted, Updated: c.updated, Deleted: c.deleted}
	if err != nil {
		h.Outcome, h.Error = "failed", err.Error()
	}
	e.history = append([]seedport.HistoryEntry{h}, e.history...)
	if err != nil {
		return d, err
	}
	s.applied, s.appliedAt, s.duration, s.rows = true, e.opts.Now(), d, c.rows
	if s.s.Kind == seedport.Reference {
		s.reason = seedport.Reason{Kind: seedport.UpToDate}
	}
	if s.s.Kind == seedport.Once {
		s.reason = seedport.Reason{Kind: seedport.OnceApplied}
	}
	return d, nil
}

// counts are rows a run touched, inserted, updated and deleted.
type counts struct {
	rows, inserted, updated, deleted int64
}

// times is what n runs of the script count.
func (sc seedScript) times(n int64) counts {
	return counts{rows: sc.rows * n, inserted: sc.inserted * n, updated: sc.updated * n, deleted: sc.deleted * n}
}

func (c *counts) add(o counts) {
	c.rows += o.rows
	c.inserted += o.inserted
	c.updated += o.updated
	c.deleted += o.deleted
}

func (e *Engine) runTenants(ctx context.Context, s *seed, def *seedport.Seed, at step, observe seedport.Observer) (time.Duration, counts, int, error) {
	e.mu.Lock()
	n := e.opts.Tenants
	start := 0
	if s.tenantsDone > 0 && s.tenantsDone < n {
		start = s.tenantsDone
	}
	s.tenants = n
	e.mu.Unlock()
	per := s.script.duration / time.Duration(n)
	var c counts
	var elapsed time.Duration
	event := func(kind seedport.EventKind, tenant string, done int, err error) {
		observe(seedport.Event{Kind: kind, Seed: def, Index: at.index, Total: at.total, Tenant: tenant, Tenants: n,
			TenantsDone: done, Rows: c.rows, Inserted: c.inserted, Updated: c.updated, Deleted: c.deleted, Err: err})
	}
	for t := start; t < n; t++ {
		tenant := fmt.Sprintf("org_%05d", t+1)
		event(seedport.TenantStart, tenant, t, nil)
		if (t+1)%tenantBatch == 0 {
			if err := e.sleep(ctx, per*tenantBatch); err != nil {
				e.recordTenants(s, t)
				return elapsed, c, t - start, err
			}
		}
		elapsed += per
		if s.script.failAt == t+1 {
			err := fmt.Errorf("tenant %s: %w", tenant, errDuplicate)
			event(seedport.TenantEnd, tenant, t, err)
			e.recordTenants(s, t)
			e.mu.Lock()
			s.script.failAt = 0
			e.mu.Unlock()
			return elapsed, c, t - start, err
		}
		c.add(s.script.times(1))
		event(seedport.TenantEnd, tenant, t+1, nil)
	}
	e.recordTenants(s, n)
	return elapsed, c, n - start, nil
}

var errDuplicate = errors.New(`ERROR: duplicate key value violates unique constraint "role_permissions_role_id_resource_key" (SQLSTATE 23505)`)

func (e *Engine) recordTenants(s *seed, done int) {
	e.mu.Lock()
	s.tenantsDone = done
	e.mu.Unlock()
}

// Prune deletes the records of seeds that are no longer registered.
func (x Seeds) Prune(context.Context) ([]seedport.Status, error) {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	pruned := e.orphans
	e.orphans = nil
	return pruned, nil
}

// Environment reads the database's environment mark.
func (x Seeds) Environment(context.Context) (seedport.Environment, error) {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.env, nil
}

// MarkEnvironment records the database's environment mark.
func (x Seeds) MarkEnvironment(_ context.Context, env seedport.Environment) error {
	e := x.e
	e.mu.Lock()
	defer e.mu.Unlock()
	e.env = env
	return nil
}

func (e *Engine) resetSeedsLocked(now time.Time) {
	for _, s := range e.seeds {
		if s.s.Kind == seedport.Fixture {
			s.applied, s.appliedAt, s.duration, s.rows = false, time.Time{}, 0, 0
			continue
		}
		s.applied, s.appliedAt = true, now
		s.reason = seedport.Reason{Kind: seedport.UpToDate}
		if s.s.PerTenant {
			s.tenants, s.tenantsDone = e.opts.Tenants, e.opts.Tenants
		}
	}
}
