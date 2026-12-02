package seedfile

// tenantColumn returns the column of table that holds tenant column col's value: col itself, or
// for a tenant root the column cfg.Roots maps it to (an organization's organization_id is its id).
func tenantColumn(cfg Tenants, table, col string) string {
	if c, ok := cfg.Roots[table][col]; ok {
		return c
	}
	return col
}

// tenantSource returns, in the order of cfg.Columns, the column of table holding each tenant
// column's value (tenantColumn). When table has no such column for one of them (has reports
// whether a column exists), it returns no columns and that tenant column as missing.
func tenantSource(cfg Tenants, table string, has func(col string) bool) (src []string, missing string) {
	src = make([]string, len(cfg.Columns))
	for i, c := range cfg.Columns {
		src[i] = tenantColumn(cfg, table, c)
		if !has(src[i]) {
			return nil, c
		}
	}
	return src, ""
}
