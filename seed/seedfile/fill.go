package seedfile

import (
	"slices"
)

// column reports whether r may write col, reporting why not: a column written twice, unknown to
// the manifest, computed, or a tenant column (filled from the row's tenant).
func (l *loader) column(b *block, r *row, col string, at pos) bool {
	switch {
	case r.get(col) != nil:
		l.ps.add(at, "the row writes %s twice", col)
	case b.via == col:
		l.ps.add(at, "%s.%s is filled with the parent row's ID", b.table, col)
	case b.info == nil:
		if slices.Contains(l.cfg.Tenants.Columns, col) {
			l.ps.add(at, "tenant column %s is filled from the row's tenant; it cannot be written", col)
			return false
		}
		return true
	case b.info.columns[col] == nil:
		l.ps.add(at, "unknown column %s.%s", b.table, col)
	case b.info.columns[col].Computed:
		l.ps.add(at, "%s.%s is computed by queries and not stored", b.table, col)
	case b.info.isTenant(col):
		l.ps.add(at, "tenant column %s is filled from the row's tenant; it cannot be written", col)
	default:
		return true
	}
	return false
}

// tenantColumns returns the tenant columns rows of b get: the manifest's, or without one every
// tenant column the seed's tenants fill.
func (l *loader) tenantColumns(b *block, root map[string]string) []string {
	if b.info != nil {
		return b.info.m.Tenant
	}
	if b.file.perTenant {
		return l.cfg.Tenants.Columns
	}
	var out []string
	for _, c := range l.cfg.Tenants.Columns {
		if _, ok := root[c]; ok {
			out = append(out, c)
		}
	}
	return out
}

// fill adds the columns a row gets without writing them: its derived ID, its tenant columns and,
// for a child row, its parent's ID.
func (l *loader) fill(r *row, tenant *named, parent *row) {
	b := r.block
	if b.info != nil && b.info.autoID != "" && r.get(b.info.autoID) == nil {
		id := &idExpr{prefix: b.info.m.IDPrefix, base: r.ident, uuid: b.info.columns[b.info.autoID].Type == "uuid",
			perTenant: b.file.perTenant}
		if b.gen > 0 {
			id.generated, id.key, id.base, id.suffix = true, r.keyExpr, r.genBase, iterSuffix(r.iter)
		}
		r.cells = append(r.cells, &cell{col: b.info.autoID, at: r.at, e: id})
	}
	if parent != nil {
		e := &refExpr{at: r.at, to: parent}
		l.refs = append(l.refs, &pendingRef{e: e, from: r, fromCol: b.via, what: "the parent row"})
		r.cells = append(r.cells, &cell{col: b.via, at: r.at, e: e})
	}
	switch {
	case b.file.perTenant:
		for _, tc := range l.tenantColumns(b, nil) {
			i := slices.Index(l.cfg.Tenants.Columns, tc)
			if i < 0 {
				l.ps.add(r.at, "tenant column %s.%s is not one of the tenant columns (%v)", b.table, tc,
					l.cfg.Tenants.Columns)
				continue
			}
			r.cells = append(r.cells, &cell{col: tc, at: r.at, e: tenantExpr(i)})
		}
	case parent != nil:
		r.tenant = parent.tenant
		for _, tc := range l.tenantColumns(b, nil) {
			e := &refExpr{at: r.at, to: parent, col: tc}
			l.refs = append(l.refs, &pendingRef{e: e, from: r, fromCol: tc, what: "the parent row's tenant"})
			r.cells = append(r.cells, &cell{col: tc, at: r.at, e: e})
		}
	case tenant != nil:
		r.tenant = tenant
		l.fillTenant(r, tenant)
	default:
		if b.info != nil && len(b.info.m.Tenant) > 0 {
			l.ps.add(r.at, "%s is a tenant table: give the row a tenant (tenant: or forEach:)", b.table)
		}
	}
}

// fillTenant fills r's tenant columns from the tenant root row tenant names.
func (l *loader) fillTenant(r *row, tenant *named) {
	k, ok := parseKeyRef(tenant.name)
	if !ok {
		l.ps.add(tenant.at, "%q is not a tenant ref ([database:]table/key)", tenant.name)
		return
	}
	root, ok := l.cfg.Tenants.Roots[k.table]
	if !ok {
		l.ps.add(tenant.at, "%s is not a tenant table (tenants.roots)", k.table)
		return
	}
	for _, tc := range l.tenantColumns(r.block, root) {
		rc, ok := root[tc]
		if !ok {
			l.ps.add(tenant.at, "a %s tenant does not fill %s.%s", k.table, r.block.table, tc)
			continue
		}
		e := &refExpr{at: tenant.at}
		l.refs = append(l.refs, &pendingRef{e: e, ref: k, from: r, fromCol: tc, toCol: rc, tenant: true,
			what: "tenant " + tenant.name})
		r.cells = append(r.cells, &cell{col: tc, at: tenant.at, e: e})
	}
}
