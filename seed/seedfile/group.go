package seedfile

import (
	"slices"
	"strings"
)

// group is the rows of one block that write the same columns, written by one statement per
// chunk.
type group struct {
	b      *block
	rows   []*row
	cols   []*catColumn
	key    []*catColumn
	keyed  bool
	update []*catColumn
	names  [][]byte
	sql    string
	now    bool
	emit   bool
	touch  bool
	// secrets are the columns whose values are secrets in some row, which errors must not show.
	secrets []string
}

// groups splits b's rows by the columns they write and builds each group's statement against the
// catalog table ct.
func (w *writer) groups(b *block, ct *catTable) ([]*group, error) {
	bySig := map[string]*group{}
	var out []*group
	for _, r := range b.rows {
		sig := make([]string, len(r.cells))
		for i, c := range r.cells {
			sig[i] = c.col
		}
		slices.Sort(sig)
		k := strings.Join(sig, "\x00")
		g := bySig[k]
		if g == nil {
			var err error
			if g, err = w.newGroup(b, ct, r); err != nil {
				return nil, err
			}
			bySig[k] = g
			out = append(out, g)
		}
		if b.file.perTenant && g.keyed && sameForEveryTenant(r, g.key) {
			return nil, errorAt(r.at, "the perTenant seed writes this %s row for every tenant, but its %s is the same "+
				"for each, so the tenants would write one row: move the block to a seed that is not perTenant",
				b.table, columnNames(g.key))
		}
		g.rows = append(g.rows, r)
	}
	for _, g := range out {
		g.secrets = secretColumns(g.rows)
	}
	return out, nil
}

// sameForEveryTenant reports whether r's values of the key columns are known at load, and so the
// same for every tenant of a perTenant seed.
func sameForEveryTenant(r *row, key []*catColumn) bool {
	for _, k := range key {
		if _, ok := staticJSON(r.get(k.name).e); !ok {
			return false
		}
	}
	return true
}

// newGroup starts the group of the rows that write what r writes.
func (w *writer) newGroup(b *block, ct *catTable, r *row) (*group, error) {
	g := &group{b: b}
	for _, n := range b.on {
		if ct.byName[n] == nil {
			return nil, errorAt(b.onAt, "on: column %s.%s does not exist", b.table, n)
		}
	}
	written := map[string]bool{}
	for _, c := range r.cells {
		cc := ct.byName[c.col]
		if cc == nil {
			return nil, errorAt(c.at, "column %s.%s does not exist (or is generated)", b.table, c.col)
		}
		written[c.col] = true
		g.cols = append(g.cols, cc)
	}
	order := make(map[*catColumn]int, len(ct.cols))
	for i, c := range ct.cols {
		order[c] = i
	}
	slices.SortFunc(g.cols, func(a, b *catColumn) int { return order[a] - order[b] })
	keyNames := b.on
	if len(keyNames) == 0 {
		keyNames = ct.pk
	} else {
		keyNames = withTenantColumns(keyNames, w.set.cfg.Tenants.Columns, ct, written)
	}
	g.keyed = len(keyNames) > 0
	for _, n := range keyNames {
		kc := ct.byName[n]
		g.key = append(g.key, kc)
		g.keyed = g.keyed && written[n]
	}
	if b.sync != syncInsert && !g.keyed {
		if len(keyNames) == 0 {
			return nil, errorAt(b.at, "%s has no primary key: name the columns rows match on with on:", b.table)
		}
		return nil, errorAt(r.at, "the row does not write %s, which %s rows are matched on", strings.Join(keyNames, ", "),
			b.table)
	}
	for _, c := range g.cols {
		if !slices.Contains(g.key, c) && c.pk == 0 {
			g.update = append(g.update, c)
		}
	}
	g.names = make([][]byte, len(g.cols))
	for i, c := range g.cols {
		g.names[i] = append(append([]byte{','}, appendString(nil, c.name)...), ':')
	}
	g.emit = len(w.set.fx.rows[b.table]) > 0
	src, missing := tenantSource(w.set.cfg.Tenants, b.table, ct.has)
	g.touch = (g.emit || len(w.set.fx.byTable[b.table]) > 0) && missing == "" && len(src) > 0
	g.sql = g.merge(ct, written, src)
	return g, nil
}

// withTenantColumns returns the on: columns followed by every tenant column of ct the rows write
// and on: leaves out, so a row matches only rows of its own tenant: another tenant's row with the
// same natural key is never updated or deleted.
func withTenantColumns(on, tenantCols []string, ct *catTable, written map[string]bool) []string {
	out := slices.Clone(on)
	for _, c := range tenantCols {
		if ct.byName[c] != nil && written[c] && !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

// merge returns the group's statement: a MERGE of the rows in $1 (a JSON array of objects)
// into the table, matching on the key; with a sync other than insert, rows whose written columns
// differ are updated, with the version incremented and the update time set to $2, and the
// columns each update changed returned. It returns every row it inserted or updated.
func (g *group) merge(ct *catTable, written map[string]bool, tenantCols []string) string {
	var sb strings.Builder
	upsert := g.b.sync != syncInsert
	def := make([]string, 0, len(g.cols)+1)
	def = append(def, `"keel_ord" integer`)
	for _, c := range g.cols {
		def = append(def, c.quoted+" "+c.typ)
	}
	recordset := "jsonb_to_recordset($1::jsonb) AS s(" + strings.Join(def, ", ") + ")"
	on, join := "FALSE", ""
	if g.keyed {
		conds := make([]string, len(g.key))
		joins := make([]string, len(g.key))
		for i, k := range g.key {
			conds[i] = "t." + k.quoted + " = s." + k.quoted
			joins[i] = "o." + k.quoted + " = s." + k.quoted
		}
		on, join = strings.Join(conds, " AND "), strings.Join(joins, " AND ")
	}
	sb.WriteString("MERGE INTO " + ct.quoted + " AS t USING (")
	if upsert {
		changed := make([]string, len(g.update))
		for i, c := range g.update {
			o, s := "o."+c.quoted, "s."+c.quoted
			if c.textEq {
				o, s = o+"::text", s+"::text"
			}
			changed[i] = "CASE WHEN " + o + " IS DISTINCT FROM " + s + " THEN " + quoteLiteral(c.name) + " END"
		}
		sb.WriteString("SELECT s.*, CASE WHEN o.ctid IS NULL THEN NULL ELSE array_remove(ARRAY[" +
			strings.Join(changed, ", ") + "]::text[], NULL) END AS keel_changed FROM " + recordset +
			" LEFT JOIN " + ct.quoted + " AS o ON " + join)
	} else {
		sb.WriteString("SELECT s.*, NULL::text[] AS keel_changed FROM " + recordset)
	}
	sb.WriteString(") AS s ON " + on)
	info := g.b.info
	keelCol := func(name string) *catColumn {
		if info == nil || name == "" || written[name] {
			return nil
		}
		return ct.byName[name]
	}
	if upsert && len(g.update) > 0 {
		sets := make([]string, 0, len(g.update)+2)
		for _, c := range g.update {
			sets = append(sets, c.quoted+" = s."+c.quoted)
		}
		if v := keelCol(infoField(info, func(t *table) string { return t.version })); v != nil {
			sets = append(sets, v.quoted+" = t."+v.quoted+" + 1")
		}
		if u := keelCol(infoField(info, func(t *table) string { return t.updated })); u != nil {
			sets = append(sets, u.quoted+" = "+g.nowAs(u))
		}
		sb.WriteString(" WHEN MATCHED AND cardinality(s.keel_changed) > 0 THEN UPDATE SET " + strings.Join(sets, ", "))
	}
	cols := make([]string, 0, len(g.cols)+2)
	vals := make([]string, 0, len(g.cols)+2)
	for _, c := range g.cols {
		cols = append(cols, c.quoted)
		vals = append(vals, "s."+c.quoted)
	}
	for _, name := range []string{infoField(info, func(t *table) string { return t.created }),
		infoField(info, func(t *table) string { return t.updated })} {
		if c := keelCol(name); c != nil {
			cols = append(cols, c.quoted)
			vals = append(vals, g.nowAs(c))
		}
	}
	sb.WriteString(" WHEN NOT MATCHED THEN INSERT (" + strings.Join(cols, ", ") + ") VALUES (" +
		strings.Join(vals, ", ") + ")")
	sb.WriteString(" RETURNING merge_action(), s.\"keel_ord\", s.keel_changed")
	if g.emit {
		sb.WriteString(", to_jsonb(t.*)")
	} else {
		sb.WriteString(", NULL::jsonb")
	}
	if g.touch {
		sb.WriteString(", " + tenantTuple("t", tenantCols, ct))
	} else {
		sb.WriteString(", NULL::text[]")
	}
	return sb.String()
}

// nowAs returns $2, the run's instant, in column c's type: Unix seconds for a numeric column.
func (g *group) nowAs(c *catColumn) string {
	g.now = true
	if c.numeric {
		return "CAST(floor(extract(epoch FROM $2::timestamptz)) AS " + c.typ + ")"
	}
	return "CAST($2::timestamptz AS " + c.typ + ")"
}

// infoField returns a field of info, "" without a manifest.
func infoField(info *table, f func(*table) string) string {
	if info == nil {
		return ""
	}
	return f(info)
}

// tenantTuple returns the expression a statement returns a written row's (aliased alias) tenant
// with: the values of cols (its tenantSource) as text.
func tenantTuple(alias string, cols []string, ct *catTable) string {
	parts := make([]string, len(cols))
	for i, c := range cols {
		parts[i] = alias + "." + ct.byName[c].quoted + "::text"
	}
	return "ARRAY[" + strings.Join(parts, ", ") + "]"
}

// quoteLiteral returns s as an SQL string literal.
func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
