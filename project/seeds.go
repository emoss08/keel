package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/emoss08/keel/schema"
	"github.com/emoss08/keel/seed/seedfile"
)

// Seeds loads db's data seeds: the files of its seeds directory and, when fixtures is true, of
// its fixtures directory, checked against its schema manifest, tenants, outbox, effects and the
// project's event contracts. Cross-database refs ("!ref identity:organizations/acme") resolve
// against the other databases' seeds: every database with seed files is loaded, each with the
// databases loaded before it as peers, until no more load, so databases that refer to each other
// in any order (but not in a cycle) all resolve. When db does not load, the error also carries
// the errors of the other databases that did not load or resolve, since a ref to one of them
// fails only because of that database's own problems.
//
// Each seed tree is opened with os.OpenRoot, so neither a symbolic link nor an include inside
// it reaches a file outside it. The set reads its files again when it runs, so the trees of the
// sets loaded stay open until the project's Close; a load that fails closes its own at once.
func (p *Project) Seeds(db *Database, fixtures bool) (*seedfile.Set, error) {
	pending := []*Database{db}
	failed := map[string]error{}
	for _, name := range p.Names() {
		if name == db.Name {
			continue
		}
		other, err := p.Database(name)
		switch {
		case err != nil:
			failed[name] = err
		case other.Seeds != "" || other.Fixtures != "":
			pending = append(pending, other)
		}
	}
	loaded := map[string]*seedfile.Set{}
	for progress := true; progress; {
		progress = false
		for _, d := range pending {
			if loaded[d.Name] != nil {
				continue
			}
			set, roots, err := p.loadSeeds(d, fixtures, loaded)
			if err != nil {
				failed[d.Name] = err
				continue
			}
			delete(failed, d.Name)
			loaded[d.Name], progress = set, true
			p.mu.Lock()
			p.roots = append(p.roots, roots...)
			p.mu.Unlock()
		}
	}
	if set := loaded[db.Name]; set != nil {
		return set, nil
	}
	errs := []error{failed[db.Name]}
	for _, name := range p.Names() {
		if err := failed[name]; err != nil && name != db.Name {
			errs = append(errs, err)
		}
	}
	return nil, errors.Join(errs...)
}

// loadSeeds loads db's set with peers and returns the roots it reads from; when it fails, it
// closes them itself.
func (p *Project) loadSeeds(db *Database, fixtures bool, peers map[string]*seedfile.Set) (_ *seedfile.Set, roots []*os.Root, err error) {
	cfg := seedfile.Config{
		Database: db.Name,
		Tenants:  seedfile.Tenants{Columns: db.Tenants.Columns, Roots: db.Tenants.Roots},
		Peers:    make(map[string]*seedfile.Set, len(peers)),
	}
	for name, set := range peers {
		if name != db.Name {
			cfg.Peers[name] = set
		}
	}
	var errs []error
	defer func() {
		if err != nil {
			for _, r := range roots {
				err = errors.Join(err, r.Close())
			}
			roots = nil
		}
	}()
	open := func(rel, what string) fs.FS {
		if rel == "" {
			return nil
		}
		info, err := os.Stat(p.Abs(rel))
		if err == nil && !info.IsDir() {
			errs = append(errs, fmt.Errorf("project: %s: %s directory %s is not a directory", db.Name, what, rel))
			return nil
		}
		root, err := os.OpenRoot(p.Abs(rel))
		if err != nil {
			errs = append(errs, fmt.Errorf("project: %s: %s directory: %w", db.Name, what, err))
			return nil
		}
		roots = append(roots, root)
		return root.FS()
	}
	cfg.Seeds, cfg.SeedsDir = open(db.Seeds, "seeds"), db.Seeds
	if fixtures {
		cfg.Fixtures, cfg.FixturesDir = open(db.Fixtures, "fixtures"), db.Fixtures
	}
	cfg.Contracts = open(p.Events.Contracts, "events.contracts")
	if db.Schema != "" {
		data, err := os.ReadFile(p.Abs(db.Schema))
		if err != nil {
			errs = append(errs, fmt.Errorf("project: %s: schema manifest (keel gen -manifest %s writes it): %w", db.Name, db.Schema, err))
		} else if cfg.Manifest, err = schema.ReadManifest(data); err != nil {
			errs = append(errs, fmt.Errorf("project: %s: %s: %w", db.Name, db.Schema, err))
		}
	}
	if o := db.Outbox; o != nil {
		cfg.Outbox = &seedfile.Outbox{Table: o.Table, IDPrefix: o.IDPrefix, IDColumn: o.IDColumn,
			TypeColumn: o.TypeColumn, PayloadColumn: o.PayloadColumn}
	}
	for _, e := range db.Effects {
		out := seedfile.Effect{Tables: e.Tables, PerTenant: e.PerTenant}
		if e.Emit != nil {
			out.Emit = &seedfile.Emit{Type: e.Emit.Type, On: e.Emit.On, Per: e.Emit.Per, Payload: e.Emit.Payload}
		}
		cfg.Effects = append(cfg.Effects, out)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, roots, err
	}
	set, err := seedfile.Load(cfg)
	if err != nil {
		return nil, roots, fmt.Errorf("project: %s: %w", db.Name, err)
	}
	return set, roots, nil
}
