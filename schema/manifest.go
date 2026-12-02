package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ManifestVersion is the version of the manifest format NewManifest writes and ReadManifest reads.
const ManifestVersion = 1

// Manifest describes a database's tables as keel's models declare them, for tools that work
// without the Go code: keel gen -manifest writes it as JSON (keel.schema.json), and data seeds
// (package seed/seedfile) read it to derive IDs, fill tenant columns and keel's own columns, and
// check seed files before anything runs.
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
}

// ManifestColumn is one column of a ManifestTable.
type ManifestColumn struct {
	// Name is the column's name.
	Name string `json:"name"`
	// Type is the column's SQL type as the model implies it: the tag's sqltype, else the type of
	// the field's Go kind (text, bigint, timestamptz, jsonb, text[], ...). It is empty when the
	// Go type says nothing about it (a scanner type). The live catalog decides at run time.
	Type string `json:"type,omitempty"`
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
	// Enum lists the values of the column's named Go type's constants, in declaration order.
	Enum []string `json:"enum,omitempty"`
}

// ManifestReference is a foreign key: Columns of the table refer to ToColumns of Table.
type ManifestReference struct {
	Columns   []string `json:"columns"`
	Table     string   `json:"table"`
	ToColumns []string `json:"toColumns"`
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
		m.Tables = append(m.Tables, mt)
	}
	slices.SortFunc(m.Tables, func(a, b ManifestTable) int { return strings.Compare(a.Name, b.Name) })
	return m
}

func manifestColumn(c *Column) ManifestColumn {
	mc := ManifestColumn{
		Name:      c.Name,
		Type:      c.SQLType,
		Nullable:  c.MayBeNull(),
		AutoID:    c.Flags.Has(FlagAutoID),
		Version:   c.Flags.Has(FlagVersion),
		CreatedAt: c.Flags.Has(FlagAutoCreate),
		UpdatedAt: c.Flags.Has(FlagAutoUpdate),
		JSON:      c.Kind == KindJSON,
		Computed:  c.Flags.Has(FlagComputed),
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

// ReadManifest decodes a manifest NewManifest's JSON encoding wrote, refusing unknown fields, other
// versions, and tables or columns that are unnamed or named twice.
func ReadManifest(b []byte) (*Manifest, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("schema: read manifest: %w", err)
	}
	if dec.More() {
		return nil, errors.New("schema: read manifest: data after the manifest")
	}
	if m.Version != ManifestVersion {
		return nil, fmt.Errorf("schema: read manifest: version %d is not supported (want %d)", m.Version,
			ManifestVersion)
	}
	var errs []error
	tables := map[string]bool{}
	for _, t := range m.Tables {
		switch {
		case t.Name == "":
			errs = append(errs, errors.New("a table has no name"))
			continue
		case tables[t.Name]:
			errs = append(errs, fmt.Errorf("table %q is listed twice", t.Name))
		}
		tables[t.Name] = true
		errs = append(errs, checkManifestTable(&t)...)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("schema: read manifest: %w", errors.Join(errs...))
	}
	return &m, nil
}

func checkManifestTable(t *ManifestTable) []error {
	var errs []error
	cols := map[string]bool{}
	for _, c := range t.Columns {
		switch {
		case c.Name == "":
			errs = append(errs, fmt.Errorf("table %q has a column without a name", t.Name))
		case cols[c.Name]:
			errs = append(errs, fmt.Errorf("table %q lists column %q twice", t.Name, c.Name))
		}
		cols[c.Name] = true
	}
	check := func(what string, list []string) {
		for _, n := range list {
			if !cols[n] {
				errs = append(errs, fmt.Errorf("table %q: %s column %q is not a column", t.Name, what, n))
			}
		}
	}
	check("primary key", t.PrimaryKey)
	check("tenant", t.Tenant)
	for _, r := range t.References {
		check("reference", r.Columns)
		if r.Table == "" || len(r.Columns) == 0 || len(r.Columns) != len(r.ToColumns) {
			errs = append(errs, fmt.Errorf("table %q: reference %v → %s%v is malformed", t.Name, r.Columns,
				r.Table, r.ToColumns))
		}
	}
	return errs
}

// Encode returns m as indented JSON with a trailing newline, the form keel gen writes.
func (m *Manifest) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("schema: encode manifest: %w", err)
	}
	return append(b, '\n'), nil
}
