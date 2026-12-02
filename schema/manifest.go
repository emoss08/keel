package schema

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// ManifestVersion is the version of the manifest format NewManifest writes and ReadManifest reads.
// Version 2 added what keel verify compares with a database: each column's field, Go kind, declared
// SQL type and readonly, noselect and default options, and the many-to-many joins.
const ManifestVersion = 2

// Manifest describes a database's tables as keel's models declare them, for tools that work
// without the Go code: keel gen -manifest writes it as JSON (keel.schema.json), data seeds
// (package seed/seedfile) read it to derive IDs, fill tenant columns and keel's own columns, and
// check seed files before anything runs, and keel verify compares it with a live database through
// SchemaTables and keel.Verify.
type Manifest struct {
	// Version is ManifestVersion.
	Version int `json:"version"`
	// Tables lists every table, by name.
	Tables []ManifestTable `json:"tables"`
}

// ManifestTable is one table of a Manifest.
type ManifestTable struct {
	// Name is the table's name.
	Name string `json:"name"`
	// Model is the model's Go name, package-qualified (tenant.Organization).
	Model string `json:"model"`
	// IDPrefix is the prefix of the IDs keel mints for the table's auto ID column.
	IDPrefix string `json:"idPrefix,omitempty"`
	// PrimaryKey lists the primary key columns, in the model's order.
	PrimaryKey []string `json:"primaryKey"`
	// Tenant lists the tenant columns, in the model's order.
	Tenant []string `json:"tenant,omitempty"`
	// Columns lists every column, in the model's order.
	Columns []ManifestColumn `json:"columns"`
	// References lists the foreign keys the models' relations declare.
	References []ManifestReference `json:"references,omitempty"`
	// Joins lists the model's many-to-many relations, in the model's order.
	Joins []ManifestJoin `json:"joins,omitempty"`
}

// ManifestColumn is one column of a ManifestTable.
type ManifestColumn struct {
	// Name is the column's name.
	Name string `json:"name"`
	// Field is the model's Go field the column is read into.
	Field string `json:"field,omitempty"`
	// Kind is the field's Go storage kind (string, int64, time, json, stringArray, ...); empty for
	// a scanner or other custom type, whose Scan method decides what it accepts.
	Kind string `json:"kind,omitempty"`
	// Type is the column's SQL type as the model implies it: the tag's sqltype, else the type of
	// the field's Go kind (text, bigint, timestamptz, jsonb, text[], ...). It is empty when the
	// Go type says nothing about it (a scanner type). The live catalog decides at run time.
	Type string `json:"type,omitempty"`
	// Declared reports that Type is the tag's sqltype, which the column's type must be.
	Declared bool `json:"declared,omitempty"`
	// Nullable reports whether the field can hold NULL.
	Nullable bool `json:"nullable,omitempty"`
	// AutoID marks the column keel fills with a new ID on insert.
	AutoID bool `json:"autoId,omitempty"`
	// Version marks the optimistic-locking version column keel increments on update.
	Version bool `json:"version,omitempty"`
	// CreatedAt marks the column keel sets to the time on insert.
	CreatedAt bool `json:"createdAt,omitempty"`
	// UpdatedAt marks the column keel sets to the time on insert and update.
	UpdatedAt bool `json:"updatedAt,omitempty"`
	// JSON marks a jsonb column.
	JSON bool `json:"json,omitempty"`
	// Computed marks a field queries fill with an expression; it is not stored.
	Computed bool `json:"computed,omitempty"`
	// ReadOnly marks a column keel reads but never writes (the tag's readonly option).
	ReadOnly bool `json:"readOnly,omitempty"`
	// NoSelect marks a column queries read only when they pick it (the tag's noselect option).
	NoSelect bool `json:"noSelect,omitempty"`
	// Default marks a column whose database default an insert takes when the field is unset (the
	// tag's default option), so the column must have one.
	Default bool `json:"default,omitempty"`
	// Enum lists the values of the column's named Go type's constants, in declaration order.
	Enum []string `json:"enum,omitempty"`
}

// ManifestReference is a foreign key: Columns of the table refer to ToColumns of Table.
type ManifestReference struct {
	Columns   []string `json:"columns"`
	Table     string   `json:"table"`
	ToColumns []string `json:"toColumns"`
}

// ManifestJoin is a many-to-many relation: Columns of the table and ToColumns of Table are joined
// through JoinTable, whose JoinColumns refer to the first and JoinToColumns to the second.
type ManifestJoin struct {
	// Field is the relation's Go field.
	Field         string   `json:"field"`
	Columns       []string `json:"columns"`
	Table         string   `json:"table"`
	ToColumns     []string `json:"toColumns"`
	JoinTable     string   `json:"joinTable"`
	JoinColumns   []string `json:"joinColumns"`
	JoinToColumns []string `json:"joinToColumns"`
}

// NewManifest describes tables. The result is deterministic: tables by name, columns in each
// model's order, references sorted, so its JSON can be checked in and compared.
func NewManifest(tables []*Table) *Manifest {
	m := &Manifest{Version: ManifestVersion, Tables: make([]ManifestTable, 0, len(tables))}
	refs := map[string][]ManifestReference{}
	for _, t := range tables {
		for i := range t.Relations {
			r := &t.Relations[i]
			if r.Target == nil || len(r.Local) == 0 || len(r.Local) != len(r.Remote) {
				continue
			}
			switch r.Kind {
			case BelongsTo:
				refs[t.Name] = append(refs[t.Name], ManifestReference{Columns: names(t, r.Local),
					Table: r.Target.Name, ToColumns: names(r.Target, r.Remote)})
			case HasOne, HasMany:
				refs[r.Target.Name] = append(refs[r.Target.Name], ManifestReference{
					Columns: names(r.Target, r.Remote), Table: t.Name, ToColumns: names(t, r.Local)})
			}
		}
	}
	for _, t := range tables {
		mt := ManifestTable{Name: t.Name, Model: t.Model, IDPrefix: t.IDPrefix,
			PrimaryKey: names(t, t.PK), Tenant: names(t, t.Tenant),
			Columns: make([]ManifestColumn, 0, len(t.Columns)), References: dedupeRefs(refs[t.Name])}
		if mt.PrimaryKey == nil {
			mt.PrimaryKey = []string{}
		}
		for i := range t.Columns {
			mt.Columns = append(mt.Columns, manifestColumn(&t.Columns[i]))
		}
		for i := range t.Relations {
			r := &t.Relations[i]
			if r.Kind == ManyToMany && r.Target != nil && len(r.JoinLocal) > 0 && len(r.JoinRemote) > 0 {
				mt.Joins = append(mt.Joins, ManifestJoin{Field: r.Name, Columns: names(t, r.Local),
					Table: r.Target.Name, ToColumns: names(r.Target, r.Remote), JoinTable: r.JoinTable,
					JoinColumns: r.JoinLocal, JoinToColumns: r.JoinRemote})
			}
		}
		m.Tables = append(m.Tables, mt)
	}
	slices.SortFunc(m.Tables, func(a, b ManifestTable) int { return strings.Compare(a.Name, b.Name) })
	return m
}

func manifestColumn(c *Column) ManifestColumn {
	mc := ManifestColumn{
		Name:      c.Name,
		Field:     c.Field,
		Kind:      kindNames[c.Kind],
		Type:      c.SQLType,
		Declared:  c.SQLType != "",
		Nullable:  c.MayBeNull(),
		AutoID:    c.Flags.Has(FlagAutoID),
		Version:   c.Flags.Has(FlagVersion),
		CreatedAt: c.Flags.Has(FlagAutoCreate),
		UpdatedAt: c.Flags.Has(FlagAutoUpdate),
		JSON:      c.Kind == KindJSON,
		Computed:  c.Flags.Has(FlagComputed),
		ReadOnly:  c.Flags.Has(FlagReadOnly),
		NoSelect:  c.Flags.Has(FlagNoSelect),
		Default:   c.Flags.Has(FlagDefault),
	}
	if mc.Type == "" {
		mc.Type = kindSQLType[c.Kind]
	}
	for _, e := range c.Enum {
		mc.Enum = append(mc.Enum, e.Value)
	}
	return mc
}

// kindSQLType is the SQL type a Go kind implies.
var kindSQLType = map[Kind]string{
	KindString:      "text",
	KindInt16:       "smallint",
	KindInt32:       "integer",
	KindInt64:       "bigint",
	KindFloat32:     "real",
	KindFloat64:     "double precision",
	KindBool:        "boolean",
	KindBytes:       "bytea",
	KindTime:        "timestamptz",
	KindJSON:        "jsonb",
	KindStringArray: "text[]",
	KindInt64Array:  "bigint[]",
	KindTSVector:    "tsvector",
}

// kindNames names each Go storage kind in a manifest; KindOther has no name.
var kindNames = map[Kind]string{
	KindString:      "string",
	KindInt16:       "int16",
	KindInt32:       "int32",
	KindInt64:       "int64",
	KindFloat32:     "float32",
	KindFloat64:     "float64",
	KindBool:        "bool",
	KindBytes:       "bytes",
	KindTime:        "time",
	KindJSON:        "json",
	KindStringArray: "stringArray",
	KindInt64Array:  "int64Array",
	KindTSVector:    "tsvector",
}

func names(t *Table, idx []int32) []string {
	if len(idx) == 0 {
		return nil
	}
	out := make([]string, 0, len(idx))
	for _, i := range idx {
		if i >= 0 && int(i) < len(t.Columns) {
			out = append(out, t.Columns[i].Name)
		}
	}
	return out
}

func dedupeRefs(refs []ManifestReference) []ManifestReference {
	key := func(r ManifestReference) string {
		return strings.Join(r.Columns, ",") + "\x00" + r.Table + "\x00" + strings.Join(r.ToColumns, ",")
	}
	slices.SortFunc(refs, func(a, b ManifestReference) int { return strings.Compare(key(a), key(b)) })
	return slices.CompactFunc(refs, func(a, b ManifestReference) bool { return key(a) == key(b) })
}

// Encode returns m as indented JSON with a trailing newline, the form keel gen writes.
func (m *Manifest) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("schema: encode manifest: %w", err)
	}
	return append(b, '\n'), nil
}
