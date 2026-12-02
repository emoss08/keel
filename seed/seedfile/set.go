package seedfile

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/emoss08/keel/seed"
)

// formatVersion joins every data seed's fingerprint; it changes when a change to this package
// changes what the same file writes.
const formatVersion = "seedfile/1"

// Set is the data seeds of one database, loaded and checked.
type Set struct {
	cfg    Config
	tables map[string]*table
	files  []*seedFile
	keys   map[string]*row
	fx     *effects
	reg    *seed.Registry
}

// Info describes one seed of a Set, for inventories.
type Info struct {
	// Name is the seed's name: its file name without .yaml.
	Name string
	// Kind is "reference", "once" or "fixture".
	Kind string
	// PerTenant reports whether the seed writes its rows for every tenant.
	PerTenant bool
	// Description is the file's description.
	Description string
	// Tables are the tables the seed writes, in the order it writes them.
	Tables []string
}

// Load reads every seed file of cfg.Seeds and cfg.Fixtures, resolves their keys, refs, tenants
// and order, and checks them against cfg.Manifest and the effects' contracts. Every problem is
// reported, joined, each at its file:line:col. Nothing touches a database.
func Load(cfg Config) (*Set, error) {
	l := &loader{cfg: cfg, tables: tablesOf(cfg.Manifest), byName: map[string]*seedFile{}, keys: map[string]*row{}}
	l.parseDir(cfg.Seeds, cfg.SeedsDir, false)
	l.parseDir(cfg.Fixtures, cfg.FixturesDir, true)
	l.link()
	l.checkOn()
	l.order()
	fx := l.compileEffects()
	l.checkKinds()
	if err := l.ps.err(); err != nil {
		return nil, err
	}
	s := &Set{cfg: cfg, tables: l.tables, files: l.files, keys: l.keys, fx: fx}
	s.reg = s.registry()
	return s, nil
}

// parseDir parses every *.yaml file at the root of fsys.
func (l *loader) parseDir(fsys fs.FS, dir string, fixtures bool) {
	if fsys == nil {
		return
	}
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		l.ps.add(pos{file: cmp.Or(dir, ".")}, "list the seed files: %v", unwrapPathError(err))
		return
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".yaml") {
			l.parseFile(fsys, dir, e.Name(), fixtures)
		}
	}
}

// checkOn refuses a row of a block with on: that does not write an on: column or writes it as
// null: such a row matches no existing row, so every run would insert it again.
func (l *loader) checkOn() {
	for _, f := range l.files {
		for _, b := range f.blocks {
			for _, r := range b.rows {
				for _, name := range b.on {
					c := r.get(name)
					if c == nil {
						l.ps.add(r.at, "on: the row does not write %s, which %s rows are matched on", name, b.table)
						continue
					}
					if v, ok := staticJSON(c.e); ok && bytes.Equal(v, jsonNull) {
						l.ps.add(r.at, "on: the row's %s is null, which matches no row, so every run would insert it "+
							"again", name)
					}
				}
			}
		}
	}
}

// checkKinds refuses what the seed engine would: a perTenant once seed, and a reference or once
// seed that runs after a fixture.
func (l *loader) checkKinds() {
	for _, f := range l.files {
		if f.kind == seed.Once && f.perTenant {
			l.ps.add(f.at, "a once seed cannot be perTenant: a new tenant would run it again")
		}
		for _, d := range f.deps {
			if f.kind != seed.Fixture && d.to.kind == seed.Fixture {
				l.ps.add(d.at, "a %s seed cannot run after fixture %s (%s)", f.kind, d.to.name, d.what)
			}
		}
	}
}

// registry builds one seed.Seed per file.
func (s *Set) registry() *seed.Registry {
	g := seed.NewRegistry()
	byFile := make(map[*seedFile]*seed.Seed, len(s.files))
	for _, f := range s.files {
		sd := seed.Seed{Name: f.name, Kind: f.kind, Description: f.description, PerTenant: f.perTenant,
			Version: formatVersion, Inputs: seed.Files(f.src.fsys, append([]string{f.path}, f.src.files...)...),
			Fingerprint: fingerprintOnce(func() string { return s.fingerprint(f) })}
		sd.CreatesTenants = s.createsTenants(f)
		if f.perTenant {
			sd.RunTenants = func(ctx context.Context, r *seed.Run, tenants []seed.Tenant) error {
				return s.runTenants(ctx, r, f, tenants)
			}
		} else {
			sd.Run = func(ctx context.Context, r *seed.Run) error {
				return s.apply(ctx, r, f, []*seed.Tenant{nil})
			}
		}
		byFile[f] = g.Add(sd)
		f.seed = byFile[f]
	}
	for _, f := range s.files {
		for _, d := range f.deps {
			if to := byFile[d.to]; !slices.Contains(f.seed.After, to) {
				f.seed.After = append(f.seed.After, to)
			}
		}
	}
	return g
}

// createsTenants reports whether f, a seed that is not perTenant, writes a tenant root table
// (Tenants.Roots), and so may insert tenants.
func (s *Set) createsTenants(f *seedFile) bool {
	if f.perTenant {
		return false
	}
	for _, b := range f.blocks {
		if _, ok := s.cfg.Tenants.Roots[b.table]; ok {
			return true
		}
	}
	return false
}

// runTenants runs a perTenant seed for a batch of tenants.
func (s *Set) runTenants(ctx context.Context, r *seed.Run, f *seedFile, tenants []seed.Tenant) error {
	ts := make([]*seed.Tenant, len(tenants))
	for i := range tenants {
		t := &tenants[i]
		if len(t.Values) != len(s.cfg.Tenants.Columns) {
			return fmt.Errorf("seedfile: %s: tenant %s has %d tenant values, want one per tenant column (%v)",
				f.at.file, t.Key, len(t.Values), s.cfg.Tenants.Columns)
		}
		if err := checkTenantValues(t.Values); err != nil {
			return fmt.Errorf("seedfile: %s: tenant %s: %w", f.at.file, t.Key, err)
		}
		ts[i] = t
	}
	return s.apply(ctx, r, f, ts)
}

// fingerprint returns what, besides the file and the files it includes, decides what f writes:
// the manifest's description of its tables, the tenant settings, the effects on its tables and
// their contracts, and the values its refs resolve to in other files and databases.
func (s *Set) fingerprint(f *seedFile) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			h.Write([]byte(p))
			h.Write([]byte{0})
		}
	}
	write(fmt.Sprintf("%#v", s.cfg.Tenants))
	for _, t := range f.tables() {
		if info := s.tables[t]; info != nil {
			write(fmt.Sprintf("%#v", info.m))
		}
		for _, em := range s.fx.rows[t] {
			write("emit", em.describe())
		}
		for _, i := range s.fx.byTable[t] {
			if te := s.fx.tenant[i]; te.emit != nil {
				write("emit per tenant", te.emit.describe())
			} else {
				write("per tenant", te.sql)
			}
		}
	}
	for _, b := range f.blocks {
		for _, r := range b.rows {
			for _, c := range r.cells {
				if ref, ok := c.e.(*refExpr); ok && ref.to != nil && ref.to.block.file != f {
					v, _ := staticJSON(ref)
					write(r.ident, c.col, string(v))
				}
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// fingerprintOnce adapts fp to seed.Seed.Fingerprint, computing it once.
func fingerprintOnce(fp func() string) func() (string, error) {
	once := sync.OnceValue(fp)
	return func() (string, error) { return once(), nil }
}

// Registry returns the set's seeds, one per file, ordered by their refs and after: lists. The
// same registry is returned on every call.
func (s *Set) Registry() *seed.Registry { return s.reg }

// Seeds describes every seed, by name.
func (s *Set) Seeds() []Info {
	out := make([]Info, 0, len(s.files))
	for _, f := range s.files {
		in := Info{Name: f.name, Kind: f.kind.String(), PerTenant: f.perTenant, Description: f.description}
		for _, b := range f.blocks {
			if !slices.Contains(in.Tables, b.table) {
				in.Tables = append(in.Tables, b.table)
			}
		}
		out = append(out, in)
	}
	slices.SortFunc(out, func(a, b Info) int { return cmp.Compare(a.Name, b.Name) })
	return out
}

// Key returns the ID the row declared as key in table gets (its derived or written ID), for other
// databases' refs and for tests. ok is false for an undeclared key and for a row whose ID is only
// known when it is written (a perTenant seed's).
func (s *Set) Key(table, key string) (string, bool) {
	r, ok := s.keys[table+"/"+key]
	if !ok {
		return "", false
	}
	col := cmp.Or(refColumn(nil, "", table, r.block.info), "id")
	c := r.get(col)
	if c == nil {
		return "", false
	}
	v, ok := staticJSON(c.e)
	if !ok {
		return "", false
	}
	return jsonText(v), true
}

// tableNames returns every table the set's seeds write or look up, each once.
func (s *Set) tableNames() []string {
	seen := map[string]bool{}
	for _, f := range s.files {
		for _, t := range f.tables() {
			seen[t] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}
