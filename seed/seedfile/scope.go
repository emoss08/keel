package seedfile

import (
	"errors"
	"strings"

	"github.com/emoss08/keel/seed"
)

// tenantIdent returns the identity, and so the derived ID's input, of a perTenant seed's row in
// one tenant: base (the row's identity in its file, "roles/administrator") followed by "@" and
// the tenant's tenant column values in Tenants.Columns order, joined with "/"
// ("roles/administrator@org_1/bu_1"). The perTenant seed takes the values from the seed.Tenant's
// Values, which Options.Tenants lists; a ref from a row of one tenant takes them from that
// tenant's root row, through Tenants.Roots. Both are the tenant's own column values, so both
// sides derive the same ID whatever key the lister or the application gives the tenant. Values
// are checked with checkTenantValues first, so no two tenants share an identity.
func tenantIdent(base string, values []string) string {
	n := len(base) + len(values)
	for _, v := range values {
		n += len(v)
	}
	var b strings.Builder
	b.Grow(n)
	b.WriteString(base)
	for i, v := range values {
		if i == 0 {
			b.WriteByte('@')
		} else {
			b.WriteByte('/')
		}
		b.WriteString(v)
	}
	return b.String()
}

// checkTenantValues refuses tenant column values that tenantIdent cannot tell apart: a value
// holding "/".
func checkTenantValues(values []string) error {
	for _, v := range values {
		if strings.Contains(v, "/") {
			return errors.New("tenant value " + v + " holds a /, which perTenant seeds' row IDs cannot be " +
				"derived from")
		}
	}
	return nil
}

// scopedExpr is a value of a perTenant seed's row as the seed writes it for one tenant, named by
// a ref from a row of that tenant: e evaluated with the tenant whose tenant column values values
// hold, in Tenants.Columns order.
type scopedExpr struct {
	at     pos
	e      expr
	values []*refExpr
}

func (e *scopedExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	t := &seed.Tenant{Values: make([]string, len(e.values))}
	for i, v := range e.values {
		var err error
		if t.Values[i], err = textOf(v, ev); err != nil {
			return nil, err
		}
	}
	if err := checkTenantValues(t.Values); err != nil {
		return nil, errorAt(e.at, "%v", err)
	}
	saved := ev.tenant
	ev.tenant = t
	defer func() { ev.tenant = saved }()
	b, err := e.e.appendJSON(b, ev)
	if err != nil {
		return nil, errorAt(e.at, "%v", err)
	}
	return b, nil
}

// static returns the value when it is known at load: the tenant's values are, and e is a tenant
// column, the derived ID of a perTenant row that is not generated, or a value known at load
// whatever the tenant.
func (e *scopedExpr) static() ([]byte, bool) {
	values := make([]string, len(e.values))
	for i, v := range e.values {
		b, ok := staticJSON(v)
		if !ok {
			return nil, false
		}
		values[i] = jsonText(b)
	}
	switch v := e.e.(type) {
	case tenantExpr:
		return appendString(nil, values[v]), true
	case *idExpr:
		if !v.perTenant {
			break
		}
		if v.generated || checkTenantValues(values) != nil {
			return nil, false
		}
		return appendString(nil, deriveID(v.prefix, tenantIdent(v.base, values), v.uuid)), true
	}
	return staticJSON(e.e)
}

// scope makes p, a ref from a row of a seed that is not perTenant to the row to of a perTenant
// seed, name that row as the perTenant seed writes it for the referring row's tenant, and
// reports whether it could: the row must belong to one tenant (tenant:, forEach:, or its
// parent's), that tenant's root must fill every tenant column, and its root row must be
// written by another seed, after which Apply gives the new tenant the perTenant seeds.
func (l *loader) scope(p *pendingRef, to *row) bool {
	from := p.from
	t := from.tenant
	if t == nil {
		l.ps.add(p.e.at, "%s: %s is written for each tenant by perTenant seed %s; name it from a row of "+
			"one tenant (tenant: or forEach:) or from a perTenant seed", p.what, to.label, to.block.file.name)
		return false
	}
	k, ok := parseKeyRef(t.name)
	root := l.cfg.Tenants.Roots[k.table]
	if !ok || root == nil {
		return false
	}
	cols := make([]string, len(l.cfg.Tenants.Columns))
	for i, c := range l.cfg.Tenants.Columns {
		if cols[i], ok = root[c]; !ok {
			l.ps.add(p.e.at, "%s: perTenant seed %s writes %s for each tenant, but a %s tenant (%s) fills no %s, "+
				"so it is not one of those tenants", p.what, to.block.file.name, to.label, k.table, t.name, c)
			return false
		}
	}
	if r, peer, found := l.find(k, ""); found && !peer && r.block.file == from.block.file {
		l.ps.add(p.e.at, "%s: tenant %s is created by this seed, and perTenant seed %s runs for it only once "+
			"this seed commits: name %s from a later seed", p.what, t.name, to.block.file.name, to.label)
		return false
	}
	p.e.scope = make([]*refExpr, len(cols))
	for i, c := range l.cfg.Tenants.Columns {
		e := &refExpr{at: t.at}
		l.refs = append(l.refs, &pendingRef{e: e, ref: k, from: from, fromCol: c, toCol: cols[i], tenant: true,
			what: "tenant " + t.name})
		p.e.scope[i] = e
	}
	return true
}
