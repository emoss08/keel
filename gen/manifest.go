package gen

import (
	"path/filepath"

	"github.com/emoss08/keel/schema"
)

// manifestFile renders the schema manifest of models at o.Manifest.
func manifestFile(o Options, models []*model) (File, error) {
	content, err := schema.NewManifest(manifestTables(models)).Encode()
	if err != nil {
		return File{}, err
	}
	path := o.Manifest
	if !filepath.IsAbs(path) && o.Dir != "" {
		path = filepath.Join(o.Dir, path)
	}
	return File{Path: path, Content: content}, nil
}

// manifestTables describes models as the schema tables the manifest is made from: columns with
// their flags, enum values and SQL types, primary and tenant keys, ID prefixes and relations.
func manifestTables(models []*model) []*schema.Table {
	byModel := make(map[*model]*schema.Table, len(models))
	tables := make([]*schema.Table, 0, len(models))
	for _, m := range models {
		t := m.derived()
		t.Model = m.pkg.name + "." + m.name
		for i, c := range m.columns {
			col := &t.Columns[i]
			col.Enum = c.values
			col.SQLType = c.tag.SQLType
			if col.SQLType == "" && c.scanner && c.named != nil && c.named.Obj().Name() == "UUID" {
				col.SQLType = "uuid"
			}
			if c.tag.Flags.Has(schema.FlagAutoID) {
				t.IDPrefix = c.tag.IDPrefix
			}
		}
		byModel[m] = t
		tables = append(tables, t)
	}
	for _, m := range models {
		t := byModel[m]
		for _, r := range m.rels {
			target := byModel[r.target]
			if target == nil {
				continue
			}
			t.Relations = append(t.Relations, schema.Relation{Name: r.field, Kind: r.kind, Target: target,
				Local: r.local, Remote: r.remote})
		}
	}
	return tables
}
