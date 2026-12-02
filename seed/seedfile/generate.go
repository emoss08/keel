package seedfile

import (
	"strconv"
)

// parseGenerate parses generate: {count: N, row: {...}} for the iteration iter: a row template
// the run expands count times, each row with its index for !seq, !fake, !pick and its ID.
func (l *loader) parseGenerate(b *block, x node, iter string, tenant *named) {
	x = l.include(x)
	entries, ok := x.mapping()
	if !ok {
		if !x.dead {
			l.ps.add(x.at(), "generate is a mapping (count, row)")
		}
		return
	}
	count := 0
	var tmpl node
	for _, e := range entries {
		switch e.key {
		case "count":
			n, err := strconv.Atoi(l.text(e.val, e.key))
			if err != nil || n < 1 {
				l.ps.add(e.val.at(), "count takes a positive integer")
				return
			}
			count = n
		case "row":
			tmpl = l.include(e.val)
		default:
			l.ps.add(e.at, "unknown key %q (count, row)", e.key)
		}
	}
	fields, ok := tmpl.mapping()
	switch {
	case count == 0:
		l.ps.add(x.at(), "generate has no count")
		return
	case !ok:
		l.ps.add(x.at(), "generate has no row mapping")
		return
	}
	b.gen = count
	r := &row{block: b, at: tmpl.at(), iter: iter}
	r.ident = b.table + "/" + b.file.name + "#" + strconv.Itoa(b.index) + "*" + iterSuffix(iter)
	r.genBase = b.table + "/" + b.file.name + "#" + strconv.Itoa(b.index)
	r.label = r.ident
	gs := &genState{seqs: map[string][]*seqExpr{}}
	c := &compiler{l: l, f: b.file, r: r, gen: gs}
	for _, e := range fields {
		switch {
		case e.key == "key":
			c.col, c.path = "", "key"
			r.keyExpr = c.value(e.val)
			r.genBase = b.table + "/"
		case e.key == "tenant":
			tenant = &named{name: l.text(e.val, e.key), at: e.val.at()}
			l.checkRowTenant(b, e.at)
		case isChild(e.val):
			l.ps.add(e.at, "generated rows cannot have child rows")
		case l.column(b, r, e.key, e.at):
			c.col, c.path = e.key, e.key
			r.cells = append(r.cells, &cell{col: e.key, at: e.val.at(), e: c.value(e.val)})
		}
	}
	for name, uses := range gs.seqs {
		base := uses[0].start
		for _, u := range uses {
			u.stride = int64(len(uses))
		}
		b.file.seq[name] = base + int64(count*len(uses))
	}
	l.fill(r, tenant, nil)
	b.rows = append(b.rows, r)
}
