package seedfile

import (
	"io/fs"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/emoss08/keel/seed"
)

// kinds names the seed kinds as files write them.
var kinds = map[string]seed.Kind{"reference": seed.Reference, "once": seed.Once, "fixture": seed.Fixture}

// parseFile parses the seed file at p of fsys, a seeds or a fixtures directory.
func (l *loader) parseFile(fsys fs.FS, dir, p string, fixtureDir bool) {
	src := newSource(fsys, dir, p)
	name := strings.TrimSuffix(path.Base(p), ".yaml")
	at := pos{file: src.name(p), line: 1, col: 1}
	if prev, ok := l.byName[name]; ok {
		l.ps.add(at, "seed %s is already defined by %s", name, prev.at.file)
		return
	}
	data, err := fs.ReadFile(fsys, p)
	if err != nil {
		l.ps.add(pos{file: src.name(p)}, "%v", unwrapPathError(err))
		return
	}
	f := &seedFile{name: name, path: p, at: at, src: src, fixtureDir: fixtureDir,
		lookups: map[lookupKey]map[string]pos{}, seq: map[string]int64{}}
	f.kind = seed.Reference
	if fixtureDir {
		f.kind = seed.Fixture
	}
	l.byName[name] = f
	l.files = append(l.files, f)
	root, err := parseYAML(at.file, data, src)
	if err != nil {
		l.ps.addErr(err)
		return
	}
	root.d.path = p
	root = l.include(root)
	entries, ok := root.mapping()
	if !ok {
		if !root.dead {
			l.ps.add(root.at(), "a seed file is a mapping (kind, description, tables)")
		}
		return
	}
	var tenant *named
	var tables node
	for _, e := range entries {
		switch e.key {
		case "kind":
			l.parseKind(f, e)
		case "description":
			f.description = l.text(e.val, e.key)
		case "after":
			for _, x := range l.list(e.val, e.key) {
				if s := l.text(x, e.key); s != "" {
					f.after = append(f.after, named{name: s, at: x.at()})
				}
			}
		case "perTenant":
			f.perTenant = l.flag(e.val, e.key)
		case "tenant":
			tenant = &named{name: l.text(e.val, e.key), at: e.val.at()}
		case "tables":
			tables = e.val
		default:
			l.ps.add(e.at, "unknown key %q (kind, description, after, perTenant, tenant, tables)", e.key)
		}
	}
	if f.perTenant && tenant != nil {
		l.ps.add(tenant.at, "a perTenant seed writes every tenant's rows; it cannot name a tenant")
		tenant = nil
	}
	if tables.n == nil {
		l.ps.add(at, "the file has no tables")
		return
	}
	for _, x := range l.list(tables, "tables") {
		l.parseBlock(f, l.include(x), nil, tenant)
	}
}

// parseKind reads the file's kind, which must suit its directory.
func (l *loader) parseKind(f *seedFile, e entry) {
	s := l.text(e.val, e.key)
	k, ok := kinds[s]
	switch {
	case s == "":
	case !ok:
		l.ps.add(e.val.at(), "unknown kind %q (reference, once or fixture)", s)
	case k == seed.Fixture && !f.fixtureDir:
		l.ps.add(e.val.at(), "a fixture belongs in the fixtures directory")
	case k != seed.Fixture && f.fixtureDir:
		l.ps.add(e.val.at(), "a %s seed belongs in the seeds directory", s)
	default:
		f.kind = k
	}
}

// blockSpec is a table block's keys as the file writes them.
type blockSpec struct {
	at       pos
	table    string
	via      named
	sync     named
	on       []named
	onAt     pos
	tenant   *named
	forEach  []named
	rows     node
	generate node
}

// readBlock reads a table block's keys; child is set for a child block (via instead of table).
func (l *loader) readBlock(x node, child bool) (blockSpec, bool) {
	sp := blockSpec{at: x.at()}
	entries, ok := x.mapping()
	if !ok {
		if !x.dead {
			l.ps.add(x.at(), "a table block is a mapping (table, rows, ...)")
		}
		return sp, false
	}
	for _, e := range entries {
		switch e.key {
		case "table":
			if child {
				l.ps.add(e.at, "child rows name their table in via")
				continue
			}
			sp.table = l.text(e.val, e.key)
		case "via":
			if !child {
				l.ps.add(e.at, "via is only for child rows, nested under a row")
				continue
			}
			sp.via = named{name: l.text(e.val, e.key), at: e.val.at()}
		case "sync":
			sp.sync = named{name: l.text(e.val, e.key), at: e.val.at()}
		case "on":
			sp.onAt = e.val.at()
			for _, c := range l.list(e.val, e.key) {
				sp.on = append(sp.on, named{name: l.text(c, e.key), at: c.at()})
			}
		case "tenant":
			sp.tenant = &named{name: l.text(e.val, e.key), at: e.val.at()}
		case "forEach":
			for _, t := range l.list(e.val, e.key) {
				sp.forEach = append(sp.forEach, named{name: l.text(t, e.key), at: t.at()})
			}
		case "rows":
			sp.rows = e.val
		case "generate":
			sp.generate = e.val
		default:
			l.ps.add(e.at, "unknown key %q (table, sync, on, tenant, forEach, rows, generate)", e.key)
		}
	}
	switch {
	case !child && sp.table == "":
		l.ps.add(sp.at, "the block has no table")
		return sp, false
	case sp.rows.n == nil && sp.generate.n == nil:
		l.ps.add(sp.at, "the block has neither rows nor generate")
		return sp, false
	case sp.rows.n != nil && sp.generate.n != nil:
		l.ps.add(sp.at, "a block has rows or generate, not both")
		return sp, false
	}
	return sp, true
}

// parseBlock parses a top-level table block.
func (l *loader) parseBlock(f *seedFile, x node, parent *block, fileTenant *named) {
	sp, ok := l.readBlock(x, false)
	if !ok {
		return
	}
	b := l.newBlock(f, sp, sp.table)
	if b == nil {
		return
	}
	b.parent = parent
	if f.perTenant && (sp.tenant != nil || len(sp.forEach) > 0) {
		l.ps.add(sp.at, "a perTenant seed writes every tenant's rows; its blocks cannot name tenants")
		sp.tenant, sp.forEach = nil, nil
	}
	if sp.tenant != nil && len(sp.forEach) > 0 {
		l.ps.add(sp.tenant.at, "a block has tenant or forEach, not both")
	}
	type iteration struct {
		tenant *named
		key    string
	}
	iters := []iteration{{tenant: cmpTenant(sp.tenant, fileTenant)}}
	if len(sp.forEach) > 0 {
		iters = iters[:0]
		seen := map[string]bool{}
		for _, t := range sp.forEach {
			k, ok := parseKeyRef(t.name)
			if !ok {
				l.ps.add(t.at, "%q is not a tenant ref ([database:]table/key)", t.name)
				continue
			}
			if seen[k.key] {
				l.ps.add(t.at, "forEach lists tenant key %s twice", k.key)
				continue
			}
			seen[k.key] = true
			iters = append(iters, iteration{tenant: &named{name: t.name, at: t.at}, key: k.key})
		}
	}
	if sp.generate.n != nil {
		for _, it := range iters {
			l.parseGenerate(b, sp.generate, it.key, it.tenant)
		}
		return
	}
	items := l.rowItems(sp.rows)
	for _, it := range iters {
		for _, item := range items {
			l.parseRow(b, item, it.key, it.tenant, nil)
		}
	}
}

// cmpTenant returns the first tenant set.
func cmpTenant(ts ...*named) *named {
	for _, t := range ts {
		if t != nil {
			return t
		}
	}
	return nil
}

// newBlock starts the block of table, appended to f.
func (l *loader) newBlock(f *seedFile, sp blockSpec, tbl string) *block {
	b := &block{file: f, at: sp.at, table: tbl, index: len(f.blocks)}
	if l.tables != nil {
		b.info = l.tables[tbl]
		if b.info == nil {
			l.ps.add(sp.at, "unknown table %s", tbl)
			return nil
		}
	}
	b.sync = syncOwn
	if f.kind != seed.Reference {
		b.sync = syncInsert
	}
	if sp.sync.name != "" {
		m, ok := syncModes[sp.sync.name]
		if !ok {
			l.ps.add(sp.sync.at, "unknown sync %q (insert, upsert or own)", sp.sync.name)
		} else {
			b.sync = m
		}
	}
	b.onAt = sp.onAt
	for _, c := range sp.on {
		if b.info != nil && b.info.columns[c.name] == nil {
			l.ps.add(c.at, "on: unknown column %s.%s", tbl, c.name)
		}
		b.on = append(b.on, c.name)
	}
	if sp.generate.n != nil && f.kind != seed.Fixture {
		l.ps.add(sp.generate.at(), "generate is only for fixtures")
	}
	f.blocks = append(f.blocks, b)
	return b
}

// rowItems returns the rows of a rows: value: a sequence of mappings, or the rows of a CSV or
// JSON file.
func (l *loader) rowItems(x node) []rowItem {
	tag, arg := x.tag()
	switch tag {
	case "!csv":
		return l.csvRows(x.at(), arg)
	case "!json":
		return l.jsonRows(x.at(), arg)
	}
	items := l.list(l.include(x), "rows")
	out := make([]rowItem, 0, len(items))
	for _, it := range items {
		out = append(out, rowItem{node: l.include(it)})
	}
	return out
}

// rowItem is one row as a file gives it: a YAML mapping, or a CSV record or JSON object.
type rowItem struct {
	node   node
	at     pos
	fields []field
}

// field is one value of a CSV record or a JSON object.
type field struct {
	name  string
	value litExpr
	text  string
}

// parseRow parses one row of b (or of a child block) for the iteration iter, whose tenant is
// tenant; parent is the row a child row hangs from.
func (l *loader) parseRow(b *block, item rowItem, iter string, tenant *named, parent *row) {
	r := &row{block: b, at: item.at, iter: iter}
	var entries []entry
	if item.node.n != nil {
		r.at = item.node.at()
		var ok bool
		if entries, ok = item.node.mapping(); !ok {
			if !item.node.dead {
				l.ps.add(item.node.at(), "a row is a mapping of columns")
			}
			return
		}
		item.fields = nil
		for _, e := range entries {
			switch e.key {
			case "key":
				r.key = l.key(e.val)
			case "tenant":
				tenant = &named{name: l.text(e.val, e.key), at: e.val.at()}
				l.checkRowTenant(b, e.at)
			}
		}
	}
	for _, fd := range item.fields {
		switch fd.name {
		case "key":
			r.key = fd.text
		case "tenant":
			tenant = &named{name: fd.text, at: item.at}
			l.checkRowTenant(b, item.at)
		default:
			if l.column(b, r, fd.name, item.at) {
				r.cells = append(r.cells, &cell{col: fd.name, at: item.at, e: fd.value})
			}
		}
	}
	l.identify(r, parent)
	var children []entry
	c := &compiler{l: l, f: b.file, r: r}
	for _, e := range entries {
		switch {
		case e.key == "key" || e.key == "tenant":
		case isChild(e.val):
			children = append(children, e)
		case l.column(b, r, e.key, e.at):
			c.col, c.path = e.key, e.key
			r.cells = append(r.cells, &cell{col: e.key, at: e.val.at(), e: c.value(e.val)})
		}
	}
	l.fill(r, tenant, parent)
	b.rows = append(b.rows, r)
	if r.key != "" {
		l.declare(r)
	}
	for _, e := range children {
		l.parseChild(r, e)
	}
}

// key reads a row's key: text without spaces, slashes or colons, which refs could not name.
func (l *loader) key(x node) string {
	k := l.text(x, "key")
	if strings.ContainsAny(k, "/: \t") || strings.Count(k, "@") > 1 {
		l.ps.add(x.at(), "key %q may not hold /, :, spaces or more than one @", k)
		return ""
	}
	return k
}

// checkRowTenant refuses tenant: on a row of a perTenant seed or a child block.
func (l *loader) checkRowTenant(b *block, at pos) {
	switch {
	case b.file.perTenant:
		l.ps.add(at, "a perTenant seed writes every tenant's rows; its rows cannot name a tenant")
	case b.parent != nil:
		l.ps.add(at, "child rows take their parent's tenant")
	}
}

// identify sets a row's label and the identity its derived ID is made from: table/key, or for a
// row without a key its place in the file (table/seed#n, or parent/child#n for a child row), with
// "@<iteration>" in a forEach block.
func (l *loader) identify(r *row, parent *row) {
	b := r.block
	n := 0
	for _, o := range b.rows {
		if o.key == "" && o.iter == r.iter && (parent == nil || strings.HasPrefix(o.ident, parent.ident+"/")) {
			n++
		}
	}
	suffix := iterSuffix(r.iter)
	switch {
	case r.key != "":
		if r.iter != "" && !strings.Contains(r.key, "@") {
			r.key += suffix
		}
		r.ident = b.table + "/" + r.key
	case parent != nil:
		r.ident = parent.ident + "/" + b.table + "#" + strconv.Itoa(n)
	default:
		r.ident = b.table + "/" + b.file.name + "#" + strconv.Itoa(b.index) + "." + strconv.Itoa(n) + suffix
	}
	r.label = r.ident
}

// iterSuffix returns what a forEach iteration appends to keys: "@<tenant key>", or "".
func iterSuffix(iter string) string {
	if iter == "" {
		return ""
	}
	return "@" + iter
}

// isChild reports whether a row's value is a child block: a mapping with via.
func isChild(x node) bool {
	entries, ok := x.mapping()
	if !ok {
		return false
	}
	return slices.ContainsFunc(entries, func(e entry) bool { return e.key == "via" })
}

// parseChild parses the child rows of r under the key e.
func (l *loader) parseChild(r *row, e entry) {
	sp, _ := l.readBlock(e.val, true)
	switch {
	case sp.tenant != nil || len(sp.forEach) > 0:
		l.ps.add(sp.at, "child rows take their parent's tenant")
	case sp.generate.n != nil:
		l.ps.add(sp.generate.at(), "child rows cannot be generated")
		return
	}
	tbl, col, ok := strings.Cut(sp.via.name, ".")
	if !ok || tbl == "" || col == "" {
		l.ps.add(sp.via.at, "via is <child table>.<column>, not %q", sp.via.name)
		return
	}
	b := l.childBlock(r.block, e.key, sp, tbl, col)
	if b == nil {
		return
	}
	for _, item := range l.rowItems(sp.rows) {
		l.parseRow(b, item, r.iter, nil, r)
	}
}

// childBlock returns the block the child rows under key of parent's rows go to, made on first
// use; every row's child spec under the same key must agree.
func (l *loader) childBlock(parent *block, key string, sp blockSpec, tbl, col string) *block {
	f := parent.file
	for _, b := range f.blocks {
		if b.parent == parent && b.childKey == key {
			if b.table != tbl || b.via != col {
				l.ps.add(sp.via.at, "child rows under %s go to %s.%s elsewhere in the block", key, b.table, b.via)
				return nil
			}
			return b
		}
	}
	b := l.newBlock(f, sp, tbl)
	if b == nil {
		return nil
	}
	b.parent, b.via, b.childKey = parent, col, key
	if b.info != nil && b.info.columns[col] == nil {
		l.ps.add(sp.via.at, "unknown column %s.%s", tbl, col)
	}
	if sp.sync.name == "" {
		b.sync = parent.sync
	}
	return b
}
