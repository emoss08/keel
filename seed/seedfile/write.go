package seedfile

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/jackc/pgx/v5"
)

// chunkRows is the most rows one statement writes.
const chunkRows = 5000

// writer applies one run of one seed file: for one tenant batch of a perTenant seed, or once.
type writer struct {
	set     *Set
	f       *seedFile
	db      *keel.DB
	run     *seed.Run
	ev      *eval
	cat     map[string]*catTable
	tenants []*seed.Tenant
	events  []event
	touched []map[string][]string
	// outboxTenant reports whether the outbox table has every tenant column, which each event
	// then fills from its tenant.
	outboxTenant bool
}

// unit is one row a statement writes: a row for a tenant (nil outside perTenant seeds), with the
// index of a generated row.
type unit struct {
	r      *row
	tenant *seed.Tenant
	index  int
}

// apply runs f for tenants, in the transaction on ctx: it reads the catalog and the lookups,
// deletes the rows own blocks no longer list, writes every block in order, then runs the
// effects.
func (s *Set) apply(ctx context.Context, run *seed.Run, f *seedFile, tenants []*seed.Tenant) error {
	w := &writer{set: s, f: f, db: run.DB, run: run, tenants: tenants,
		ev:      &eval{now: time.Now().UTC().Truncate(time.Microsecond)},
		touched: make([]map[string][]string, len(s.fx.tenant))}
	for i := range w.touched {
		w.touched[i] = map[string][]string{}
	}
	gone, err := w.goneTables(ctx, f.ownedTables())
	if err != nil {
		return err
	}
	names := f.tables()
	for _, g := range gone {
		if !slices.Contains(names, g.table) {
			names = append(names, g.table)
		}
	}
	ob := s.fx.outbox
	if s.fx.emits && !slices.Contains(names, ob.Table) {
		names = append(names, ob.Table)
	}
	cat, err := loadCatalog(ctx, w.db, names)
	if err != nil {
		return err
	}
	w.cat = cat
	if s.fx.emits && cat[ob.Table] != nil && len(s.cfg.Tenants.Columns) > 0 {
		_, missing := tenantSource(Tenants{Columns: s.cfg.Tenants.Columns}, ob.Table, cat[ob.Table].has)
		w.outboxTenant = missing == ""
	}
	if err := w.checkTables(); err != nil {
		return err
	}
	if w.ev.lookups, err = w.lookups(ctx); err != nil {
		return err
	}
	plans := make([][]*group, len(f.blocks))
	for i, b := range f.blocks {
		if plans[i], err = w.groups(b, cat[b.table]); err != nil {
			return err
		}
	}
	if err := w.own(ctx, gone, plans); err != nil {
		return err
	}
	for _, gs := range plans {
		for _, g := range gs {
			if err := w.write(ctx, g); err != nil {
				return err
			}
		}
	}
	if err := w.emitTenants(); err != nil {
		return err
	}
	if err := w.writeEvents(ctx, f.at); err != nil {
		return err
	}
	return w.runPerTenant(ctx)
}

// ownedTables returns the tables f's own blocks list rows of, each once; never nil, since
// selectGoneTables compares with it and a NULL array matches nothing.
func (f *seedFile) ownedTables() []string {
	out := []string{}
	for _, b := range f.blocks {
		if b.sync == syncOwn && len(b.rows) > 0 && !slices.Contains(out, b.table) {
			out = append(out, b.table)
		}
	}
	return out
}

// tables returns the tables f writes and looks up, each once, in block order.
func (f *seedFile) tables() []string {
	var out []string
	for _, b := range f.blocks {
		if !slices.Contains(out, b.table) {
			out = append(out, b.table)
		}
	}
	for k := range f.lookups {
		if !slices.Contains(out, k.table) {
			out = append(out, k.table)
		}
	}
	return out
}

// checkTenantColumns refuses a table without a tenant column when effects run per tenant of its
// rows.
func (w *writer) checkTenantColumns(at pos, ct *catTable) error {
	if len(w.set.fx.byTable[ct.name]) == 0 {
		return nil
	}
	if _, missing := tenantSource(w.set.cfg.Tenants, ct.name, ct.has); missing != "" {
		return errorAt(at, "%s has no tenant column %s, which its per-tenant effects need", ct.name, missing)
	}
	return nil
}

// checkTables refuses a table the catalog does not have, and one without the columns the
// effects on it read.
func (w *writer) checkTables() error {
	for _, b := range w.f.blocks {
		ct := w.cat[b.table]
		if ct == nil {
			return errorAt(b.at, "table %s does not exist", b.table)
		}
		if err := w.checkTenantColumns(b.at, ct); err != nil {
			return err
		}
		if len(w.set.fx.rows[b.table]) > 0 && w.outboxTenant {
			if _, missing := tenantSource(w.set.cfg.Tenants, b.table, ct.has); missing != "" {
				return errorAt(b.at, "%s has no tenant column %s, which the events its rows emit need: the outbox %s "+
					"is scoped by tenant", b.table, missing, w.set.fx.outbox.Table)
			}
		}
		for _, em := range w.set.fx.rows[b.table] {
			for _, c := range em.payload.columns() {
				if ct.byName[c] == nil {
					return errorAt(b.at, "%s has no column %s, which event %s reads", b.table, c, em.typ)
				}
			}
		}
	}
	for _, k := range w.f.lookupKeys() {
		if w.cat[k.table] == nil {
			return errorAt(firstPos(w.f.lookups[k]), "!lookup: table %s does not exist", k.table)
		}
	}
	return nil
}

// firstPos returns the earliest of the positions.
func firstPos(ps map[string]pos) pos {
	return slices.MinFunc(slices.Collect(maps.Values(ps)), comparePos)
}

// each calls fn for every unit of g: each tenant, each row, each generated index.
func (w *writer) each(g *group, fn func(u unit) error) error {
	count := max(g.b.gen, 1)
	for _, t := range w.tenants {
		for _, r := range g.rows {
			for i := range count {
				if err := fn(unit{r: r, tenant: t, index: i}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// label returns how Changes and messages name u.
func (w *writer) label(u unit) (string, error) {
	r := u.r
	l := r.label
	if r.block.gen > 0 {
		w.ev.tenant, w.ev.index = u.tenant, u.index
		if r.keyExpr != nil {
			k, err := textOf(r.keyExpr, w.ev)
			if err != nil {
				return "", err
			}
			l = r.genBase + k + iterSuffix(r.iter)
		} else {
			l = r.genBase + "#" + strconv.Itoa(u.index) + iterSuffix(r.iter)
		}
	}
	if u.tenant != nil {
		l += "@" + u.tenant.Key
	}
	return l, nil
}

// encode appends u as a recordset object: its ordinal, then every column of g.
func (w *writer) encode(b []byte, g *group, u unit, ord int) ([]byte, error) {
	ev := w.ev
	ev.tenant, ev.index = u.tenant, u.index
	b = append(b, `{"keel_ord":`...)
	b = strconv.AppendInt(b, int64(ord), 10)
	for i, c := range g.cols {
		b = append(b, g.names[i]...)
		ev.column = c
		var err error
		if b, err = u.r.get(c.name).e.appendJSON(b, ev); err != nil {
			ev.column = nil
			return nil, err
		}
	}
	ev.column = nil
	return append(b, '}'), nil
}

// write writes g's units in chunks, counting and recording what each statement changed.
func (w *writer) write(ctx context.Context, g *group) error {
	units := make([]unit, 0, chunkRows)
	flush := func() error {
		if len(units) == 0 {
			return nil
		}
		err := w.statement(ctx, g, units)
		units = units[:0]
		return err
	}
	err := w.each(g, func(u unit) error {
		units = append(units, u)
		if len(units) == chunkRows {
			return flush()
		}
		return nil
	})
	if err != nil {
		return err
	}
	return flush()
}

// mergeRow is a row a write statement returns: what it did to the unit at Ord, the columns an
// update changed, the written row (when per-row events need it) and its tenant (when per-tenant
// effects need it).
type mergeRow struct {
	Action  string
	Ord     int
	Changed []string
	Row     map[string]json.RawMessage
	Tenant  []string
}

// statement writes one chunk of g.
func (w *writer) statement(ctx context.Context, g *group, units []unit) error {
	buf := make([]byte, 0, 64*len(units))
	buf = append(buf, '[')
	labels := make([]string, len(units))
	for i, u := range units {
		if i > 0 {
			buf = append(buf, ',')
		}
		var err error
		if labels[i], err = w.label(u); err != nil {
			return err
		}
		if buf, err = w.encode(buf, g, u, i); err != nil {
			return err
		}
	}
	buf = append(buf, ']')
	args := []any{string(buf)}
	if g.now {
		args = append(args, w.ev.now)
	}
	rows, err := keel.QueryAll(ctx, w.db, pgx.RowToStructByPos[mergeRow], g.sql, args...)
	if err != nil {
		if len(g.secrets) > 0 {
			return fmt.Errorf("seedfile: %s: write %s (the values of %s are not shown): %w", g.b.at, g.b.table,
				strings.Join(g.secrets, ", "), redact(err))
		}
		return fmt.Errorf("seedfile: %s: write %s: %w", g.b.at, g.b.table, err)
	}
	returned := make([]bool, len(units))
	var inserted, updated int64
	for _, r := range rows {
		returned[r.Ord] = true
		action := seed.ActionUpdate
		if r.Action == "INSERT" {
			action = seed.ActionInsert
			inserted++
		} else {
			updated++
		}
		w.run.Change(seed.Change{Table: g.b.table, Action: action, Key: labels[r.Ord], Columns: r.Changed})
		w.touch(g.b.table, r.Tenant)
		if r.Row != nil {
			if err := w.emitRow(g.b, units[r.Ord].r.at, action, r.Row, r.Tenant, labels[r.Ord]); err != nil {
				return err
			}
		}
	}
	w.run.Changed(inserted, updated, 0)
	if inserted > 0 && w.run.Seed.CreatesTenants {
		if _, root := w.set.cfg.Tenants.Roots[g.b.table]; root {
			w.run.TenantsCreated()
		}
	}
	if err := w.writeEvents(ctx, g.b.at); err != nil {
		return err
	}
	if i := slices.Index(returned, false); i >= 0 && g.b.sync == syncInsert && g.keyed {
		return errorAt(units[i].r.at, "%s already exists in %s (sync: insert; use upsert or own to update it)",
			labels[i], g.b.table)
	}
	return nil
}
