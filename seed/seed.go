// Package seed applies the data a database needs, reference data and development fixtures, as
// declared seeds that re-run exactly when what they are made from changes.
//
// A Registry holds Seeds. Apply runs each one in its own transaction (a keel.Write, or the
// application's through Options.Transact), in After order, together with its bookkeeping row, so
// a seed either applies and is recorded or leaves no trace. A Reference seed runs again when its
// fingerprint (its name, Version, Inputs and Fingerprint function) changes; a Once seed runs once
// in every environment, like a migration; a Fixture seed runs once and refuses to run against a
// database marked production. Every run of a seed is kept in keel_seed_runs (History), with the
// rows it inserted, updated and deleted.
package seed

import (
	"context"
	"io/fs"
	"slices"
	"sync"
	"time"
)

// Kind says what a seed's data is for.
type Kind uint8

const (
	// Reference data is data production needs: states, hazmat references, roles. It re-runs when
	// its fingerprint changes and must therefore be idempotent (upserts).
	Reference Kind = iota + 1
	// Fixture data is development data: test organizations, workers, shipments. It runs once per
	// database and never against a database marked production.
	Fixture
	// Once data is a backfill recorded like a migration: it runs once in every environment,
	// production included, and never again, even when its fingerprint changes (Status reports
	// that as Drifted). A Once seed cannot be PerTenant, since a re-run for a new tenant could apply
	// it twice to shared data, and cannot run after a Fixture.
	Once
)

// String returns "reference", "fixture" or "once".
func (k Kind) String() string {
	switch k {
	case Reference:
		return "reference"
	case Fixture:
		return "fixture"
	case Once:
		return "once"
	}
	return "unknown"
}

// Seed declares one seed. Register it with Registry.Add and refer to it by the pointer Add returns.
type Seed struct {
	// Name is the seed's stable identity, the key of its bookkeeping row.
	Name string
	// Kind is Reference, Once or Fixture.
	Kind Kind
	// Description says what the seed writes, for status output.
	Description string
	// After lists seeds that must have run first. They must be in the same (merged) registry.
	After []*Seed
	// Inputs are the files the seed reads. Their contents join the fingerprint, and they are the
	// only files YAML, JSON, CSV, CSVEach and Run.Open read.
	Inputs []Input
	// Fingerprint returns a value that joins the fingerprint, for data built from code (a
	// permission registry, template starters). An error fails Plan, Status and Apply, naming the
	// seed.
	Fingerprint func() (string, error)
	// Version joins the fingerprint; change it when a change to Run changes what it writes.
	Version string
	// PerTenant runs the seed for every tenant: Run once per tenant, each in its own transaction
	// with the tenant's scope, or RunTenants once per batch of tenants.
	PerTenant bool
	// CreatesTenants declares that the seed may insert tenants: rows Options.Tenants lists. Its run
	// reports the tenants it did insert with Run.TenantsCreated; once it commits, Apply lists the
	// tenants again and applies every PerTenant seed the run includes and that is applied (in this
	// run or an earlier one) to the new tenants, in its usual transactions, before any seed that
	// runs after it starts. Plan reports those PerTenant seeds as TenantsAdded. A PerTenant seed
	// cannot create tenants.
	CreatesTenants bool
	// Timeout bounds one run of the seed, or of one tenant (one batch with RunTenants) for a
	// PerTenant seed. Zero means none.
	Timeout time.Duration
	// Run does the work. Its context carries the seed's transaction and scope, so every keel call
	// made with it joins the transaction. Exactly one of Run and RunTenants is set.
	Run func(ctx context.Context, r *Run) error
	// RunTenants does the work of a PerTenant seed for up to Options.TenantBatch pending tenants
	// at once, in one transaction under the System scope, so set-based writes cover a batch of
	// tenants in one statement. The tenants' keel_seed_tenants rows are written in the same
	// transaction. Each Tenant carries its tenant column values in Values. r.Tenant is zero.
	RunTenants func(ctx context.Context, r *Run, tenants []Tenant) error
}

// Input is one file a seed reads.
type Input struct {
	// FS holds the file, typically an embed.FS.
	FS fs.FS
	// Path is the file's path in FS, or a fs.Glob pattern that must match at least one file.
	Path string
}

// Files declares input files of fsys. A path may be a glob pattern (data/*.csv).
func Files(fsys fs.FS, paths ...string) []Input {
	in := make([]Input, len(paths))
	for i, p := range paths {
		in[i] = Input{FS: fsys, Path: p}
	}
	return in
}

// Registry is a set of seeds. Registries are usually package variables filled by Add at package
// initialisation; they are safe for concurrent use.
type Registry struct {
	mu    sync.Mutex
	seeds []*Seed
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{} }

// Add registers a copy of s and returns it, so other seeds can name it in After. Problems with the
// seed are reported by Validate, Plan and Apply, all at once.
func (g *Registry) Add(s Seed) *Seed {
	p := &s
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seeds = append(g.seeds, p)
	return p
}

// Merge returns a registry holding the seeds of every registry given, for a binary that applies
// reference seeds and fixtures together. A seed in several of them is added once. It takes the seeds
// registered when it is called.
func Merge(regs ...*Registry) *Registry {
	out := NewRegistry()
	for _, g := range regs {
		for _, s := range g.list() {
			if !slices.Contains(out.seeds, s) {
				out.seeds = append(out.seeds, s)
			}
		}
	}
	return out
}

// Seeds returns the registered seeds in dependency order: every seed after the seeds it names in
// After, otherwise in registration order. Seeds caught in a cycle come last, in registration order.
func (g *Registry) Seeds() []*Seed { return order(g.list()) }

// Validate reports every problem with the registry at once: missing names, duplicate names,
// unknown or cyclic After seeds, Reference or Once seeds after Fixture seeds, PerTenant Once
// seeds, seeds with neither or both of Run and RunTenants, failing Fingerprint functions and
// unreadable inputs.
func (g *Registry) Validate() error {
	_, err := prepare(g.list())
	return err
}

func (g *Registry) list() []*Seed {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seeds)
}
