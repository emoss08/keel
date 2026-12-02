package seedfile

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/jackc/pgx/v5"
)

// ownTable is a table own blocks of the seed write: the rows they list now, matched on key.
// A table no own block of the seed lists rows of any more keeps the key names it recorded
// (keyNames) and is released: its ownership is dropped, and of its owned rows only those no
// block of the seed still writes (groups) are deleted.
type ownTable struct {
	table    string
	at       pos
	key      []*catColumn
	keyNames []string
	groups   []*group
	release  bool
}

// selectGoneTables lists the tables seed $1 recorded rows of for the tenants in $2 that are not
// in $3, each with the key columns it recorded.
const selectGoneTables = `SELECT r.tbl, array_agg(DISTINCT k.k ORDER BY k.k)
FROM keel_seed_rows r, jsonb_object_keys(r.pk) AS k(k)
WHERE r.seed = $1 AND r.tenant = ANY($2::text[]) AND NOT r.tbl = ANY($3::text[])
GROUP BY r.tbl ORDER BY r.tbl`

// goneRow is a table selectGoneTables lists, with the key columns its rows were recorded by.
type goneRow struct {
	Table string
	Keys  []string
}

// goneTables returns the tables the seed owned rows of before whose rows no own block lists now
// (owned lists the tables some do), so own deletes those rows too.
func (w *writer) goneTables(ctx context.Context, owned []string) ([]*ownTable, error) {
	rows, err := keel.QueryAll(ctx, w.db, pgx.RowToStructByPos[goneRow], selectGoneTables, w.f.name,
		w.tenantKeys(), owned)
	if err != nil {
		return nil, fmt.Errorf("seedfile: %s: read the tables the seed owned rows of: %w", w.f.at, err)
	}
	out := make([]*ownTable, len(rows))
	for i, r := range rows {
		out[i] = &ownTable{table: r.Table, at: w.f.at, keyNames: r.Keys, release: true}
	}
	return out, nil
}

// childrenFirst orders tables so that every table comes before the tables it refers to, directly
// or through others, keeping the given order otherwise; tables in a reference cycle keep theirs.
func (w *writer) childrenFirst(tables []*ownTable) []*ownTable {
	out := make([]*ownTable, 0, len(tables))
	left := slices.Clone(tables)
	for len(left) > 0 {
		i := slices.IndexFunc(left, func(t *ownTable) bool {
			return !slices.ContainsFunc(left, func(o *ownTable) bool {
				return o != t && w.refersTo(o.table, t.table)
			})
		})
		if i < 0 {
			return append(out, left...)
		}
		out = append(out, left[i])
		left = slices.Delete(left, i, i+1)
	}
	return out
}

// refersTo reports whether the manifest has a reference from table from to table to.
func (w *writer) refersTo(from, to string) bool {
	t := w.set.tables[from]
	if t == nil {
		return false
	}
	for col := range t.refs {
		if slices.Contains(refTables(t, col), to) {
			return true
		}
	}
	return false
}

// tenantKeys returns the keys keel_seed_rows records the run's tenants under ("" outside
// perTenant seeds).
func (w *writer) tenantKeys() []string {
	keys := make([]string, len(w.tenants))
	for i, tn := range w.tenants {
		if tn != nil {
			keys[i] = tn.Key
		}
	}
	return keys
}

// own deletes the rows the seed's own blocks wrote before and no longer list, and records the
// rows they list now in keel_seed_rows, one statement per table: gone tables (those no own block
// lists rows of any more) and the own blocks' tables together, children (by the manifest's
// references) before their parents, else gone tables first and own blocks' tables in reverse
// block order.
func (w *writer) own(ctx context.Context, gone []*ownTable, plans [][]*group) error {
	for _, t := range gone {
		ct := w.cat[t.table]
		if ct == nil {
			return errorAt(t.at, "the seed owned rows of %s, which no longer exists", t.table)
		}
		if err := w.checkTenantColumns(t.at, ct); err != nil {
			return err
		}
		for _, name := range t.keyNames {
			c := ct.byName[name]
			if c == nil {
				return errorAt(t.at, "the seed owned rows of %s by %s, which no longer exists", t.table, name)
			}
			t.key = append(t.key, c)
		}
		t.groups = listing(plans, t)
	}
	var tables []*ownTable
	for _, gs := range plans {
		for _, g := range gs {
			if g.b.sync != syncOwn {
				continue
			}
			i := slices.IndexFunc(tables, func(t *ownTable) bool { return t.table == g.b.table })
			if i < 0 {
				tables = append(tables, &ownTable{table: g.b.table, at: g.b.at, key: g.key})
				i = len(tables) - 1
			}
			t := tables[i]
			if !slices.Equal(t.key, g.key) {
				return errorAt(g.b.at, "own blocks of %s match on different columns (%s at %s)", g.b.table,
					columnNames(t.key), t.at)
			}
			t.groups = append(t.groups, g)
		}
	}
	all := slices.Clone(gone)
	for _, t := range slices.Backward(tables) {
		all = append(all, t)
	}
	for _, t := range w.childrenFirst(all) {
		if err := w.ownTable(ctx, t); err != nil {
			return err
		}
	}
	return nil
}

// listing returns the groups of plans that still write rows of the released table t, each writing
// every column t's rows were recorded by, so those rows are kept when t is released.
func listing(plans [][]*group, t *ownTable) []*group {
	var out []*group
	for _, gs := range plans {
		for _, g := range gs {
			if g.b.table != t.table {
				continue
			}
			if !slices.ContainsFunc(t.key, func(k *catColumn) bool { return !slices.Contains(g.cols, k) }) {
				out = append(out, g)
			}
		}
	}
	return out
}

// columnNames joins the names of cols.
func columnNames(cols []*catColumn) string {
	names := make([]string, len(cols))
	for i, c := range cols {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}

// ownTable reconciles one table's owned rows: it deletes the owned rows t's groups no longer list
// and records the ones they list, or, for a released table, drops its ownership and deletes the
// owned rows its groups do not list.
func (w *writer) ownTable(ctx context.Context, t *ownTable) error {
	ct := w.cat[t.table]
	buf := []byte{'['}
	n := 0
	for _, g := range t.groups {
		err := w.each(g, func(u unit) error {
			if n > 0 {
				buf = append(buf, ',')
			}
			n++
			var err error
			buf, err = w.ownEntry(buf, u, t.key)
			return err
		})
		if err != nil {
			return err
		}
	}
	buf = append(buf, ']')
	match := make([]string, len(t.key))
	for i, k := range t.key {
		match[i] = "d." + k.quoted + " IS NOT DISTINCT FROM p." + k.quoted
	}
	tuple := "NULL::text[]"
	if src, missing := tenantSource(w.set.cfg.Tenants, t.table, ct.has); len(w.set.fx.byTable[t.table]) > 0 &&
		missing == "" {
		tuple = tenantTuple("d", src, ct)
	}
	q := `WITH cur AS (SELECT c.t, c.k FROM jsonb_to_recordset($3::jsonb) AS c(t text, k jsonb)),
gone AS (DELETE FROM keel_seed_rows r WHERE r.seed = $1 AND r.tbl = $2 AND r.tenant = ANY($4::text[])
    AND ($5 OR NOT EXISTS (SELECT 1 FROM cur WHERE cur.t = r.tenant AND cur.k = r.pk)) RETURNING r.tenant, r.pk),
kept AS (INSERT INTO keel_seed_rows (seed, tbl, tenant, pk) SELECT $1, $2, cur.t, cur.k FROM cur WHERE NOT $5
    ON CONFLICT DO NOTHING)
DELETE FROM ` + ct.quoted + ` AS d USING gone g, LATERAL jsonb_populate_record(NULL::` + ct.quoted +
		`, g.pk) AS p WHERE ` + strings.Join(match, " AND ") +
		` AND NOT EXISTS (SELECT 1 FROM cur WHERE cur.t = g.tenant AND cur.k = g.pk) RETURNING g.pk::text, ` + tuple
	rows, err := keel.QueryAll(ctx, w.db, pgx.RowToStructByPos[deletedRow], q, w.f.name, t.table, string(buf),
		w.tenantKeys(), t.release)
	if err != nil {
		var secrets []string
		for _, g := range t.groups {
			secrets = append(secrets, g.secrets...)
		}
		if len(secrets) > 0 {
			slices.Sort(secrets)
			return fmt.Errorf("seedfile: %s: delete the %s rows the seed no longer lists (the values of %s are not "+
				"shown): %w", t.at, t.table, strings.Join(slices.Compact(secrets), ", "), redact(err))
		}
		return fmt.Errorf("seedfile: %s: delete the %s rows the seed no longer lists: %w", t.at, t.table, err)
	}
	for _, r := range rows {
		w.run.Change(seed.Change{Table: t.table, Action: seed.ActionDelete, Key: t.table + " " + r.Key})
		w.touch(t.table, r.Tenant)
	}
	w.run.Changed(0, 0, int64(len(rows)))
	return nil
}

// deletedRow is a row an own statement deleted: its recorded key and its tenant's values.
type deletedRow struct {
	Key    string
	Tenant []string
}

// ownEntry appends u's ownership entry: its tenant key ("" outside perTenant seeds) and its key
// columns' values.
func (w *writer) ownEntry(b []byte, u unit, key []*catColumn) ([]byte, error) {
	ev := w.ev
	ev.tenant, ev.index = u.tenant, u.index
	b = append(b, `{"t":`...)
	if u.tenant != nil {
		b = appendString(b, u.tenant.Key)
	} else {
		b = append(b, `""`...)
	}
	b = append(b, `,"k":{`...)
	for i, k := range key {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(appendString(b, k.name), ':')
		ev.column = k
		var err error
		if b, err = u.r.get(k.name).e.appendJSON(b, ev); err != nil {
			ev.column = nil
			return nil, err
		}
	}
	ev.column = nil
	return append(b, '}', '}'), nil
}
