package seedfile

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

// errRolledBack ends a check's transaction without keeping anything.
var errRolledBack = errors.New("seedfile: rolled back")

// CheckCatalog checks the set against the live catalog of db without changing it: every table
// and column exists, every NOT NULL column without a default is written (or filled by keel), the
// values known at load cast to their columns' types, each block's statement prepares, and every
// !lookup finds its row. Every problem is reported, joined, at its file:line:col.
func (s *Set) CheckCatalog(ctx context.Context, db *keel.DB) error {
	names := s.tableNames()
	if s.fx.emits {
		names = append(names, s.cfg.Outbox.Table)
	}
	cat, err := loadCatalog(ctx, db, names)
	if err != nil {
		return err
	}
	var ps problems
	s.checkOutbox(&ps, cat)
	for _, f := range s.files {
		w := &writer{set: s, f: f, db: db, cat: cat, ev: &eval{now: time.Now().UTC()}, tenants: []*seed.Tenant{nil}}
		if err := w.checkTables(); err != nil {
			ps.addErr(err)
			continue
		}
		for _, b := range f.blocks {
			groups, err := w.groups(b, cat[b.table])
			if err != nil {
				ps.addErr(err)
				continue
			}
			for _, g := range groups {
				w.checkGroup(ctx, &ps, g)
			}
		}
		found, err := w.lookups(ctx)
		if err != nil {
			ps.addErr(err)
			continue
		}
		w.checkLookups(&ps, found)
	}
	return ps.err()
}

// checkOutbox checks the outbox table has the columns events are written to.
func (s *Set) checkOutbox(ps *problems, cat map[string]*catTable) {
	ob := s.cfg.Outbox
	if !s.fx.emits {
		return
	}
	at := pos{file: "outbox"}
	ct := cat[ob.Table]
	if ct == nil {
		ps.add(at, "table %s does not exist", ob.Table)
		return
	}
	for _, c := range []string{ob.IDColumn, ob.TypeColumn, ob.PayloadColumn} {
		if c != "" && ct.byName[c] == nil {
			ps.add(at, "column %s.%s does not exist", ob.Table, c)
		}
	}
}

// checkGroup checks one group's required columns, static values and statement.
func (w *writer) checkGroup(ctx context.Context, ps *problems, g *group) {
	ct := w.cat[g.b.table]
	written := map[string]bool{}
	for _, c := range g.cols {
		written[c.name] = true
	}
	for _, c := range ct.cols {
		if c.notNull && !c.defaults && !written[c.name] && (g.b.info == nil || !g.b.info.filled(c.name)) {
			ps.add(g.rows[0].at, "the row does not write %s.%s, which is NOT NULL without a default", g.b.table, c.name)
		}
	}
	if err := w.checkValues(ctx, g); err != nil {
		ps.addErr(err)
	}
	args := []any{"[]"}
	if g.now {
		args = append(args, w.ev.now)
	}
	err := keel.Write(ctx, w.db, func(ctx context.Context) error {
		_, err := keel.Exec(ctx, w.db, g.sql, args...)
		return cmp.Or(err, errRolledBack)
	})
	if err != nil && !errors.Is(err, errRolledBack) {
		ps.add(g.b.at, "the %s statement does not prepare: %v", g.b.table, err)
	}
}

// checkValues casts the values g's rows give at load to their columns' types; on a failure it
// finds the first value that does not cast.
func (w *writer) checkValues(ctx context.Context, g *group) error {
	if g.b.gen > 0 {
		return nil
	}
	def := make([]string, len(g.cols))
	for i, c := range g.cols {
		def[i] = c.quoted + " " + c.typ
	}
	q := "SELECT count(*) FROM jsonb_to_recordset($1::jsonb) AS s(" + strings.Join(def, ", ") + ")"
	try := func(cells []*cell) error {
		b := []byte{'['}
		for i, c := range cells {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(append(appendString(append(b, '{'), c.col), ':'), staticOrNull(c.e)...)
			b = append(b, '}')
		}
		_, err := keel.QueryValue[int64](ctx, w.db, q, string(append(b, ']')))
		return err
	}
	var all []*cell
	for _, r := range g.rows {
		all = append(all, r.cells...)
	}
	errAll := try(all)
	if errAll == nil {
		return nil
	}
	for _, c := range all {
		if err := try([]*cell{c}); err != nil {
			return errorAt(c.at, "%s.%s: %v", g.b.table, c.col, err)
		}
	}
	return errorAt(g.b.at, "%s: %v", g.b.table, errAll)
}

// staticOrNull returns e's encoding when it is known at load, else null.
func staticOrNull(e expr) []byte {
	if v, ok := staticJSON(e); ok {
		return v
	}
	return jsonNull
}

// checkLookups reports every looked-up value no row has.
func (w *writer) checkLookups(ps *problems, found map[lookupKey]map[string][]byte) {
	for _, k := range w.f.lookupKeys() {
		vals := w.f.lookups[k]
		for _, v := range slices.SortedFunc(maps.Keys(vals), func(a, b string) int {
			return comparePos(vals[a], vals[b])
		}) {
			if _, ok := found[k][v]; !ok {
				ps.add(vals[v], "!lookup: no %s row has %s = %q", k.table, k.match, v)
			}
		}
	}
}
