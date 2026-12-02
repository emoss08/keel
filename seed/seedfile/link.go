package seedfile

import (
	"cmp"
	"slices"
	"strings"

	"github.com/emoss08/keel/seed"
)

// maxRefChain bounds how many refs a value may pass through before reaching a value of its own,
// which also stops a cycle of refs.
const maxRefChain = 32

// link resolves every ref and pick now that every file is parsed, and records the order they
// imply.
func (l *loader) link() {
	for i := 0; i < len(l.refs); i++ {
		l.target(l.refs[i])
	}
	for _, p := range l.refs {
		if p.e.to != nil {
			l.finish(p.e, p.from.at)
		}
	}
	for _, p := range l.picks {
		l.linkPick(p)
	}
}

// find returns the row ref names, from a row of the iteration iter: the iteration's own row
// (<key>@<iter>) first, then the key itself. peer is set for another database's row.
func (l *loader) find(ref keyRef, iter string) (r *row, peer bool, ok bool) {
	keys := l.keys
	if ref.db != "" && ref.db != l.cfg.Database {
		ps, found := l.cfg.Peers[ref.db]
		if !found || ps == nil {
			return nil, true, false
		}
		keys, peer = ps.keys, true
	}
	if iter != "" && !strings.Contains(ref.key, "@") {
		if r, ok := keys[ref.table+"/"+ref.key+"@"+iter]; ok {
			return r, peer, true
		}
	}
	r, ok = keys[ref.table+"/"+ref.key]
	return r, peer, ok
}

// target finds the row and column a ref names and checks it may name them.
func (l *loader) target(p *pendingRef) {
	from := p.from
	to, peer := p.e.to, false
	if to == nil {
		var ok bool
		to, peer, ok = l.find(p.ref, p.iter)
		if !ok {
			if peer && l.cfg.Peers[p.ref.db] == nil {
				l.ps.add(p.e.at, "%s: unknown database %s", p.what, p.ref.db)
			} else {
				l.ps.add(p.e.at, "%s: no seed declares %s", p.what, p.ref)
			}
			return
		}
	}
	tb := to.block
	if !p.tenant && p.e.col == "" {
		if tables := refTables(from.block.info, p.fromCol); p.e.to == nil && len(tables) > 0 &&
			!slices.Contains(tables, tb.table) {
			l.ps.add(p.e.at, "%s: %s.%s refers to %s, not %s", p.what, from.block.table, p.fromCol,
				strings.Join(tables, ", "), tb.table)
			return
		}
	}
	switch {
	case from.block.file.kind != seed.Fixture && tb.file.kind == seed.Fixture:
		l.ps.add(p.e.at, "%s: a %s seed cannot name a fixture's row (%s, declared at %s)", p.what,
			from.block.file.kind, to.label, to.at)
		return
	case tb.file.perTenant && (peer || p.tenant):
		l.ps.add(p.e.at, "%s: %s is written for each tenant by a perTenant seed; only perTenant seeds "+
			"name it", p.what, to.label)
		return
	case tb.file.perTenant && !from.block.file.perTenant:
		if !l.scope(p, to) {
			return
		}
	}
	col := cmp.Or(p.toCol, p.e.col, refColumn(from.block.info, p.fromCol, tb.table, tb.info), "id")
	p.e.to, p.e.col = to, col
	if peer {
		return
	}
	switch {
	case tb.file != from.block.file:
		from.block.file.deps = append(from.block.file.deps, dep{to: tb.file, at: p.e.at, what: p.what})
	case tb != from.block && !slices.Contains(from.block.deps, tb):
		from.block.deps = append(from.block.deps, tb)
	}
}

// finish links e to the value its row and column hold, following refs that name refs. A ref
// scoped to a tenant links to that value evaluated in the tenant; a chain that reaches another
// scoped ref links to it, which keeps its own tenant.
func (l *loader) finish(e *refExpr, at pos) {
	cur := e
	for range maxRefChain {
		c := cur.to.get(cur.col)
		if c == nil {
			l.ps.add(e.at, "%s does not write %s and nothing derives it", cur.to.label, cur.col)
			e.to = nil
			return
		}
		next, ok := c.e.(*refExpr)
		switch {
		case !ok && e.scope != nil:
			e.link = &scopedExpr{at: e.at, e: c.e, values: e.scope}
			return
		case !ok:
			e.link = c.e
			return
		case next.to == nil:
			e.to = nil
			return
		case next.scope != nil:
			e.link = next
			return
		}
		cur = next
	}
	l.ps.add(at, "the refs from %s go round in a cycle", e.to.label)
	e.to = nil
}

// linkPick fills a pick with the IDs of the rows it may choose from.
func (l *loader) linkPick(p *pendingPick) {
	from := p.from.block.file
	var names []string
	for name, r := range l.keys {
		tb := r.block
		if tb.table == p.table && (from.kind == seed.Fixture || tb.file.kind != seed.Fixture) &&
			(from.perTenant || !tb.file.perTenant) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		r := l.keys[name]
		e := &refExpr{at: p.at, to: r, col: cmp.Or(refColumn(p.from.block.info, p.col, p.table, r.block.info), "id")}
		l.finish(e, p.at)
		if e.to == nil {
			return
		}
		p.e.from = append(p.e.from, e)
		if r.block.file != from {
			from.deps = append(from.deps, dep{to: r.block.file, at: p.at, what: "!pick " + p.table + "/*"})
		} else if r.block != p.from.block && !slices.Contains(p.from.block.deps, r.block) {
			p.from.block.deps = append(p.from.block.deps, r.block)
		}
	}
	if len(p.e.from) == 0 {
		l.ps.add(p.at, "!pick %s/*: no seed declares a %s row this seed may name", p.table, p.table)
	}
}
