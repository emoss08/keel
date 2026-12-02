package seed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/emoss08/keel"
)

// Reason says why a seed runs, or why it does not.
type Reason uint8

const (
	// New: the seed has never been applied to the database.
	New Reason = iota + 1
	// InputChanged: an input file was added, removed or edited since the seed was applied;
	// PlanItem.Changed names the paths.
	InputChanged
	// VersionChanged: the seed's Version differs from the applied one.
	VersionChanged
	// CodeChanged: the seed's Fingerprint function returns a different value.
	CodeChanged
	// Forced: Options.Force runs the seed whatever its state.
	Forced
	// UpToDate: the reference seed was applied with its current fingerprint; it does not run.
	UpToDate
	// FixtureApplied: the fixture was applied once; fixtures never run again.
	FixtureApplied
	// Excluded: the seed is not named in Options.Only, nor needed by a seed that is.
	Excluded
	// Refused: the seed is a fixture and the database is marked production.
	Refused
	// OnceApplied: the once seed was applied; once seeds never run again.
	OnceApplied
	// Deferred: the seed would run, but Options.SkipTenants or Options.OnlyTenants leaves it for
	// another run.
	Deferred
	// TenantsAdded: the PerTenant seed is applied, but tenants were created that it has not been
	// applied to: by a CreatesTenants seed this run runs, or by an earlier run that left them
	// pending (Options.SkipTenants, Options.Only, a failure). It runs for the tenants not yet
	// applied with its fingerprint.
	TenantsAdded
)

// String returns the reason in lower case.
func (r Reason) String() string {
	switch r {
	case New:
		return "new"
	case InputChanged:
		return "input changed"
	case VersionChanged:
		return "version changed"
	case CodeChanged:
		return "code changed"
	case Forced:
		return "forced"
	case UpToDate:
		return "up to date"
	case FixtureApplied:
		return "fixture applied"
	case Excluded:
		return "excluded"
	case Refused:
		return "refused"
	case OnceApplied:
		return "once applied"
	case Deferred:
		return "deferred"
	case TenantsAdded:
		return "tenants added"
	}
	return "unknown"
}

// Runs reports whether a seed with this reason runs.
func (r Reason) Runs() bool { return r >= New && r <= Forced || r == TenantsAdded }

// Plan is what Apply would do.
type Plan struct {
	// Environment is the environment recorded on the database; empty when it is not marked.
	Environment Env
	// Seeds lists every registered seed in dependency order.
	Seeds []PlanItem
}

// Runs returns the items of the seeds that run, in the order they start with Parallel 1.
func (p Plan) Runs() []PlanItem {
	var out []PlanItem
	for _, it := range p.Seeds {
		if it.Run {
			out = append(out, it)
		}
	}
	return out
}

// PlanItem is one seed of a plan.
type PlanItem struct {
	// Seed is the registered seed.
	Seed *Seed
	// Reason is why the seed runs or does not.
	Reason Reason
	// Run reports whether the seed runs.
	Run bool
	// Changed lists the input paths added, removed or edited since the seed was applied.
	Changed []string
	// Detail explains the reason in words, naming every change found.
	Detail string
	// Fingerprint is the seed's current fingerprint.
	Fingerprint string
	// AppliedAt is when the seed was last applied; zero when it never was.
	AppliedAt time.Time
	// TenantsApplied is the number of tenants a PerTenant seed has applied with its current
	// fingerprint, including those of an unfinished run.
	TenantsApplied int
	// Drifted reports that a fixture or once seed, which never runs again, was applied with
	// another fingerprint than its current one; Changed and Detail say what changed.
	Drifted bool
}

// Plan returns what Apply would do with opts, without writing anything or taking the lock.
func (g *Registry) Plan(ctx context.Context, db *keel.DB, opts Options) (Plan, error) {
	gr, err := prepare(g.list())
	if err != nil {
		return Plan{}, err
	}
	st, err := loadState(ctx, keel.Pool(db))
	if err != nil {
		return Plan{}, err
	}
	return gr.plan(st, opts)
}

// plan decides, for every seed, whether it runs and why.
func (gr *graph) plan(st *state, opts Options) (Plan, error) {
	if err := checkEnv(opts.Environment, st.env); err != nil {
		return Plan{}, err
	}
	if opts.SkipTenants && opts.OnlyTenants {
		return Plan{}, errors.New("seed: SkipTenants and OnlyTenants cannot be combined")
	}
	included, forced, err := gr.selection(opts.Only, opts.Force)
	if err != nil {
		return Plan{}, err
	}
	production := st.env == Production || opts.Environment == Production
	base := make([]PlanItem, len(gr.seeds))
	for i, ps := range gr.seeds {
		it := decide(ps, st.seeds[ps.seed.Name], included[ps.seed], forced[ps.seed], production)
		it.TenantsApplied = st.tenants[tenantKey{ps.seed.Name, ps.fingerprint}]
		if _, marked := st.newTenants[ps.seed.Name]; marked && owesTenants(it) {
			it.Reason, it.Run = TenantsAdded, true
			it.Detail = "applied, but a seed created tenants since that it was not applied to"
		}
		base[i] = it
	}
	items := deferAll(base, opts, nil)
	if creators := creating(items); len(creators) > 0 {
		addCreatedTenants(base, creators)
		items = deferAll(base, opts, creatorsFirst(items))
	}
	return Plan{Environment: st.env, Seeds: items}, nil
}

// deferAll returns a copy of items with every seed that would run but is left for another run
// Deferred, in dependency order. The seeds of keep are never Deferred: see creatorsFirst.
func deferAll(items []PlanItem, opts Options, keep map[*Seed]bool) []PlanItem {
	out := slices.Clone(items)
	deferred := map[*Seed]bool{}
	for i := range out {
		it := &out[i]
		if !it.Run || keep[it.Seed] {
			continue
		}
		if detail := deferral(it.Seed, opts, deferred); detail != "" {
			it.Reason, it.Run, it.Detail = Deferred, false, detail
			deferred[it.Seed] = true
		}
	}
	return out
}

// creating returns the names of the CreatesTenants seeds of items that run.
func creating(items []PlanItem) []string {
	var out []string
	for _, it := range items {
		if it.Run && it.Seed.CreatesTenants {
			out = append(out, it.Seed.Name)
		}
	}
	return out
}

// creatorsFirst returns the CreatesTenants seeds of items that run and every seed of items they
// run after that runs. Those run whatever addCreatedTenants then defers: an applied PerTenant seed
// is Deferred only for the tenants the creators insert, so deferring the creators (or what they
// wait for) with it would create none, and leave the PerTenant seed nothing to wait for.
func creatorsFirst(items []PlanItem) map[*Seed]bool {
	runs := map[*Seed]bool{}
	for _, it := range items {
		runs[it.Seed] = it.Run
	}
	keep := map[*Seed]bool{}
	var add func(s *Seed)
	add = func(s *Seed) {
		if keep[s] || !runs[s] {
			return
		}
		keep[s] = true
		for _, a := range s.After {
			add(a)
		}
	}
	for _, it := range items {
		if it.Run && it.Seed.CreatesTenants {
			add(it.Seed)
		}
	}
	return keep
}

// owesTenants reports whether a PerTenant seed's item, which does not run, is applied and so owes
// new tenants its rows: up to date, or a fixture applied and unchanged since. A drifted fixture is
// not applied to new tenants, since its file no longer says what it wrote.
func owesTenants(it PlanItem) bool {
	return it.Seed.PerTenant && (it.Reason == UpToDate || it.Reason == FixtureApplied && !it.Drifted)
}

// addCreatedTenants makes every applied PerTenant seed of items run as TenantsAdded, since the
// CreatesTenants seeds named in creators run, and names the creators in the detail of every
// PerTenant seed that runs: Apply applies them to the tenants the creators insert. A run that
// defers tenants then defers them, and the seeds that run after them, so the created tenants stay
// pending for a later run.
func addCreatedTenants(items []PlanItem, creators []string) {
	also := "the tenants " + strings.Join(creators, ", ") + " create"
	for i := range items {
		it := &items[i]
		switch {
		case owesTenants(*it):
			it.Reason, it.Run, it.Detail = TenantsAdded, true, "applied; runs for "+also
		case it.Run && it.Seed.PerTenant:
			it.Detail += "; then for " + also
		}
	}
}

// deferral explains why a seed that would run is left for another run, or returns "" when it runs.
// deferred holds the seeds deferred so far, which come first in dependency order.
func deferral(s *Seed, opts Options, deferred map[*Seed]bool) string {
	switch {
	case opts.SkipTenants && s.PerTenant:
		return "tenants deferred"
	case opts.OnlyTenants && !s.PerTenant:
		return "not per tenant; this run applies only tenants"
	}
	for _, a := range s.After {
		if deferred[a] {
			return "runs after deferred seed " + a.Name
		}
	}
	return ""
}

// selection returns the seeds a run includes (those named in only and their After seeds, or every
// seed) and those it forces.
func (gr *graph) selection(only []string, force bool) (included, forced map[*Seed]bool, err error) {
	included = map[*Seed]bool{}
	forced = map[*Seed]bool{}
	if len(only) == 0 {
		for _, p := range gr.seeds {
			included[p.seed] = true
			forced[p.seed] = force
		}
		return included, forced, nil
	}
	var errs []error
	var include func(s *Seed)
	include = func(s *Seed) {
		if included[s] {
			return
		}
		included[s] = true
		for _, a := range s.After {
			include(a)
		}
	}
	for _, name := range only {
		p, ok := gr.byName[name]
		if !ok {
			errs = append(errs, fmt.Errorf("seed: no seed named %q is registered", name))
			continue
		}
		include(p.seed)
		forced[p.seed] = force
	}
	return included, forced, errors.Join(errs...)
}

// decide returns a seed's plan item from its stored row.
func decide(p *prepared, s *stored, included, forced, production bool) PlanItem {
	it := PlanItem{Seed: p.seed, Fingerprint: p.fingerprint}
	if s != nil {
		it.AppliedAt = s.appliedAt
	}
	switch {
	case !included:
		it.Reason, it.Detail = Excluded, "not selected"
	case p.seed.Kind == Fixture && production:
		it.Reason, it.Detail = Refused, "fixtures never run against a production database"
	case s == nil:
		it.Reason, it.Detail = New, "never applied"
	case p.seed.Kind == Once:
		it.Reason, it.Detail = OnceApplied, "once seeds run once"
		drift(&it, p, s)
	case forced:
		it.Reason, it.Detail = Forced, "forced"
	case p.seed.Kind == Fixture:
		it.Reason, it.Detail = FixtureApplied, "fixtures run once"
		drift(&it, p, s)
	case s.fingerprint == p.fingerprint:
		it.Reason, it.Detail = UpToDate, "fingerprint unchanged"
	default:
		it.Reason, it.Changed, it.Detail = changes(p, s)
	}
	it.Run = it.Reason.Runs()
	return it
}

// drift marks a seed that never runs again as drifted when its fingerprint changed since it ran.
func drift(it *PlanItem, p *prepared, s *stored) {
	if s.fingerprint == p.fingerprint {
		return
	}
	var detail string
	it.Drifted = true
	_, it.Changed, detail = changes(p, s)
	it.Detail += "; changed since applied: " + detail
}

// changes explains why a seed's fingerprint differs from the stored one. Every change is named in
// the detail; the reason is the first of input, version and code changes.
func changes(p *prepared, s *stored) (Reason, []string, string) {
	var reasons []Reason
	var details []string
	changed := changedInputs(p.inputs, s.inputs)
	if len(changed) > 0 {
		reasons = append(reasons, InputChanged)
		details = append(details, "inputs changed: "+strings.Join(changed, ", "))
	}
	if s.version != p.seed.Version {
		reasons = append(reasons, VersionChanged)
		details = append(details, fmt.Sprintf("version %q → %q", s.version, p.seed.Version))
	}
	if s.code != p.code {
		reasons = append(reasons, CodeChanged)
		details = append(details, "Fingerprint function result changed")
	}
	if len(reasons) == 0 {
		return CodeChanged, nil, "fingerprint changed"
	}
	return reasons[0], changed, strings.Join(details, "; ")
}

// changedInputs returns the paths whose hash differs between cur and old, or that only one has.
func changedInputs(cur, old map[string]string) []string {
	set := map[string]bool{}
	for path, h := range cur {
		if old[path] != h {
			set[path] = true
		}
	}
	for path := range old {
		if _, ok := cur[path]; !ok {
			set[path] = true
		}
	}
	return slices.Sorted(maps.Keys(set))
}
