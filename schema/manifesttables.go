package schema

// SchemaTables describes the manifest's tables as the schema tables keel.Verify compares with a
// database, so a manifest is verified exactly as generated tables are: each column with its field,
// kind, flags, declared SQL type and enum values, the primary and tenant keys, each reference as a
// belongs-to relation of the referring table, and each join as a many-to-many relation. A
// reference or join to a table the manifest does not list targets a table of just the columns it
// names. The tables carry metadata only (no New, Ptr or hooks), so nothing can read rows with
// them; constraint names are not part of a manifest and are not described. A reference or join
// naming a column its table lacks, which ReadManifest refuses, is left out.
func (m *Manifest) SchemaTables() []*Table {
	out := make([]*Table, 0, len(m.Tables))
	byName := make(map[string]*Table, len(m.Tables))
	for i := range m.Tables {
		t := manifestTable(&m.Tables[i])
		byName[t.Name] = t
		out = append(out, t)
	}
	stubs := map[string]*Table{}
	target := func(name string, cols []string) *Table {
		if t := byName[name]; t != nil {
			return t
		}
		t := stubs[name]
		if t == nil {
			t = &Table{Name: name}
			stubs[name] = t
		}
		for _, c := range cols {
			if t.Column(c) < 0 {
				t.Columns = append(t.Columns, Column{Name: c})
			}
		}
		Derive(t)
		return t
	}
	for i := range m.Tables {
		mt, t := &m.Tables[i], out[i]
		for _, r := range mt.References {
			to := target(r.Table, r.ToColumns)
			local, remote, ok := keys(t, r.Columns, to, r.ToColumns)
			if ok {
				t.Relations = append(t.Relations, Relation{Kind: BelongsTo, Target: to, Local: local, Remote: remote})
			}
		}
		for _, j := range mt.Joins {
			to := target(j.Table, j.ToColumns)
			local, remote, ok := keys(t, j.Columns, to, j.ToColumns)
			if ok {
				t.Relations = append(t.Relations, Relation{Name: j.Field, Kind: ManyToMany, Target: to,
					Local: local, Remote: remote, JoinTable: j.JoinTable, JoinLocal: j.JoinColumns,
					JoinRemote: j.JoinToColumns})
			}
		}
		Derive(t)
	}
	return out
}

// manifestTable describes one manifest table's columns and keys.
func manifestTable(mt *ManifestTable) *Table {
	t := &Table{Name: mt.Name, Model: mt.Model, IDPrefix: mt.IDPrefix, Columns: make([]Column, len(mt.Columns))}
	for i := range mt.Columns {
		mc := &mt.Columns[i]
		kind, _ := kindOf(mc.Kind)
		c := Column{Name: mc.Name, Field: mc.Field, Kind: kind}
		if mc.Declared {
			c.SQLType = mc.Type
		}
		for _, v := range mc.Enum {
			c.Enum = append(c.Enum, EnumValue{Value: v})
		}
		for _, f := range []struct {
			on   bool
			flag ColFlag
		}{
			{mc.Nullable, FlagNullable}, {mc.AutoID, FlagAutoID}, {mc.Version, FlagVersion},
			{mc.CreatedAt, FlagAutoCreate}, {mc.UpdatedAt, FlagAutoUpdate}, {mc.JSON, FlagJSONB},
			{mc.Computed, FlagComputed}, {mc.ReadOnly, FlagReadOnly}, {mc.NoSelect, FlagNoSelect},
			{mc.Default, FlagDefault},
		} {
			if f.on {
				c.Flags |= f.flag
			}
		}
		t.Columns[i] = c
	}
	for _, n := range mt.PrimaryKey {
		if i := t.Column(n); i >= 0 {
			t.Columns[i].Flags |= FlagPK
		}
	}
	for _, n := range mt.Tenant {
		if i := t.Column(n); i >= 0 {
			t.Columns[i].Flags |= FlagTenant
		}
	}
	return t
}

// keys returns the indexes of from's columns named cols and of to's named toCols, false when a
// name is not a column.
func keys(from *Table, cols []string, to *Table, toCols []string) (local, remote []int32, ok bool) {
	local, remote = make([]int32, len(cols)), make([]int32, len(toCols))
	for i, n := range cols {
		if local[i] = from.Column(n); local[i] < 0 {
			return nil, nil, false
		}
	}
	for i, n := range toCols {
		if remote[i] = to.Column(n); remote[i] < 0 {
			return nil, nil, false
		}
	}
	return local, remote, true
}
