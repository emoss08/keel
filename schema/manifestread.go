package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ReadManifest decodes a manifest NewManifest's JSON encoding wrote, refusing other versions (an
// older one is to be written again with keel gen -manifest), unknown fields and kinds, and tables,
// columns, references and joins that are unnamed, named twice or name columns the table lacks.
func ReadManifest(b []byte) (*Manifest, error) {
	var head struct {
		Version int `json:"version"`
	}
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(&head); err != nil {
		return nil, fmt.Errorf("schema: read manifest: %w", err)
	}
	switch {
	case head.Version < ManifestVersion:
		return nil, fmt.Errorf("schema: read manifest: version %d was written by an older keel gen; "+
			"run keel gen -manifest again to write version %d", head.Version, ManifestVersion)
	case head.Version > ManifestVersion:
		return nil, fmt.Errorf("schema: read manifest: version %d is newer than this keel reads (%d); upgrade keel",
			head.Version, ManifestVersion)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("schema: read manifest: %w", err)
	}
	if dec.More() {
		return nil, errors.New("schema: read manifest: data after the manifest")
	}
	var errs []error
	tables := map[string]*ManifestTable{}
	for i := range m.Tables {
		t := &m.Tables[i]
		switch {
		case t.Name == "":
			errs = append(errs, errors.New("a table has no name"))
			continue
		case tables[t.Name] != nil:
			errs = append(errs, fmt.Errorf("table %q is listed twice", t.Name))
		}
		tables[t.Name] = t
		errs = append(errs, checkManifestTable(t)...)
	}
	for _, t := range m.Tables {
		errs = append(errs, checkTargets(&t, tables)...)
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
		if _, ok := kindOf(c.Kind); !ok {
			errs = append(errs, fmt.Errorf("table %q: column %q has the unknown kind %q", t.Name, c.Name, c.Kind))
		}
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
	for _, j := range t.Joins {
		check("join", j.Columns)
		if j.Table == "" || j.JoinTable == "" || len(j.Columns) == 0 || len(j.ToColumns) == 0 ||
			len(j.JoinColumns) == 0 || len(j.JoinToColumns) == 0 {
			errs = append(errs, fmt.Errorf("table %q: join %s through %s is malformed", t.Name, j.Field, j.JoinTable))
		}
	}
	return errs
}

// checkTargets checks that each reference and join of t to a table the manifest lists names that
// table's columns; a table it does not list is another package's or database's.
func checkTargets(t *ManifestTable, tables map[string]*ManifestTable) []error {
	var errs []error
	check := func(what, table string, cols []string) {
		to := tables[table]
		if to == nil {
			return
		}
		for _, n := range cols {
			if !slices.ContainsFunc(to.Columns, func(c ManifestColumn) bool { return c.Name == n }) {
				errs = append(errs, fmt.Errorf("table %q: %s column %q is not a column of %q", t.Name, what, n, table))
			}
		}
	}
	for _, r := range t.References {
		check("reference", r.Table, r.ToColumns)
	}
	for _, j := range t.Joins {
		check("join", j.Table, j.ToColumns)
	}
	return errs
}

// kindOf is the Go storage kind a manifest names: KindOther for none, false for an unknown name.
func kindOf(name string) (Kind, bool) {
	if name == "" {
		return KindOther, true
	}
	for k, n := range kindNames {
		if n == name {
			return k, true
		}
	}
	return KindOther, false
}
