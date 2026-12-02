package seedfile

import (
	"slices"

	"github.com/emoss08/keel/schema"
)

// table is what the manifest says about one table, indexed for the checks and fills Load does.
type table struct {
	m       *schema.ManifestTable
	columns map[string]*schema.ManifestColumn
	autoID  string
	version string
	created string
	updated string
	refs    map[string][]schema.ManifestReference
}

// tablesOf indexes the manifest's tables by name; nil without a manifest.
func tablesOf(m *schema.Manifest) map[string]*table {
	if m == nil {
		return nil
	}
	out := make(map[string]*table, len(m.Tables))
	for i := range m.Tables {
		mt := &m.Tables[i]
		t := &table{m: mt, columns: make(map[string]*schema.ManifestColumn, len(mt.Columns)),
			refs: map[string][]schema.ManifestReference{}}
		for j := range mt.Columns {
			c := &mt.Columns[j]
			t.columns[c.Name] = c
			switch {
			case c.AutoID:
				t.autoID = c.Name
			case c.Version:
				t.version = c.Name
			case c.CreatedAt:
				t.created = c.Name
			case c.UpdatedAt:
				t.updated = c.Name
			}
		}
		for _, r := range mt.References {
			for _, c := range r.Columns {
				t.refs[c] = append(t.refs[c], r)
			}
		}
		out[mt.Name] = t
	}
	return out
}

// isTenant reports whether col is one of the table's tenant columns.
func (t *table) isTenant(col string) bool { return slices.Contains(t.m.Tenant, col) }

// has reports whether the manifest records column col of t.
func (t *table) has(col string) bool { return t.columns[col] != nil }

// filled reports whether keel fills col when a seed leaves it out: the auto ID, the timestamps
// and the version.
func (t *table) filled(col string) bool {
	return col == t.autoID || col == t.created || col == t.updated || col == t.version
}

// refColumn returns the column of target a value of t's column col names: the column its
// reference to target points at, else target's auto ID column, else its one primary key column,
// else "" (unknown without a manifest). target is nil when the manifest does not describe it.
func refColumn(t *table, col string, targetName string, target *table) string {
	if t != nil {
		for _, r := range t.refs[col] {
			if r.Table == targetName {
				return r.ToColumns[slices.Index(r.Columns, col)]
			}
		}
	}
	if target != nil {
		if target.autoID != "" {
			return target.autoID
		}
		if len(target.m.PrimaryKey) == 1 {
			return target.m.PrimaryKey[0]
		}
	}
	return ""
}

// refTables returns the tables t's column col refers to, by the manifest's references.
func refTables(t *table, col string) []string {
	if t == nil {
		return nil
	}
	var out []string
	for _, r := range t.refs[col] {
		if !slices.Contains(out, r.Table) {
			out = append(out, r.Table)
		}
	}
	return out
}
