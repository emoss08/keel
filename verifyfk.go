package keel

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/emoss08/keel/schema"
)

// catalogFK is a foreign key as the catalog describes it: its columns, the table it refers to and
// the columns there, in the constraint's order.
type catalogFK struct {
	name   string
	cols   []string
	target int64
	table  string
	toCols []string
}

// verifyForeignKeysSQL lists the foreign keys of every named table with their columns and the
// table and columns they refer to, in the constraint's column order.
const verifyForeignKeysSQL = `SELECT n.name, k.conname::text, k.confrelid::int8, k.confrelid::regclass::text,
       array(SELECT a.attname::text FROM unnest(k.conkey) WITH ORDINALITY AS u(num, ord)
               JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = u.num ORDER BY u.ord),
       array(SELECT a.attname::text FROM unnest(k.confkey) WITH ORDINALITY AS u(num, ord)
               JOIN pg_attribute a ON a.attrelid = k.confrelid AND a.attnum = u.num ORDER BY u.ord)
  FROM unnest($1::text[]) AS n(name)
  JOIN pg_constraint k ON k.conrelid = to_regclass(n.name) AND k.contype = 'f'
 ORDER BY n.name, k.conname`

// loadForeignKeys reads the foreign keys of the tables a relation's keys live in: the model's for
// a belongs-to relation, the target's for has-one and has-many.
func (v *verifier) loadForeignKeys(ctx context.Context, db *DB) error {
	var names []string
	for _, t := range v.tables {
		for i := range t.Relations {
			r := &t.Relations[i]
			switch {
			case r.Kind == schema.BelongsTo && !slices.Contains(names, t.Quoted):
				names = append(names, t.Quoted)
			case (r.Kind == schema.HasOne || r.Kind == schema.HasMany) && r.Target != nil &&
				!slices.Contains(names, r.Target.Quoted):
				names = append(names, r.Target.Quoted)
			}
		}
	}
	v.fks, v.fkSeen = map[string][]catalogFK{}, map[string]bool{}
	if len(names) == 0 {
		return nil
	}
	rows, err := db.pool.Query(ctx, verifyForeignKeysSQL, names)
	if err != nil {
		return fmt.Errorf("keel: verify: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		var fk catalogFK
		if err := rows.Scan(&table, &fk.name, &fk.target, &fk.table, &fk.cols, &fk.toCols); err != nil {
			return fmt.Errorf("keel: verify: %w", err)
		}
		v.fks[table] = append(v.fks[table], fk)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("keel: verify: %w", err)
	}
	return nil
}

// foreignKey checks the foreign keys on the key columns cols of child, which a relation joins to
// the columns toCols of parent. A relation needs no foreign key; but a foreign key on exactly those
// columns, give or take child's tenant columns, must refer to parent's columns as the relation does.
// Each pair of keys is checked once, however many relations join them.
func (v *verifier) foreignKey(child *schema.Table, cols []int32, parent *schema.Table, toCols []int32,
	field string) {
	if parent == nil || len(cols) == 0 || len(cols) != len(toCols) {
		return
	}
	from, to := v.rels[child.Quoted], v.rels[parent.Quoted]
	if from == nil || to == nil || view(from.kind) || view(to.kind) {
		return
	}
	names := make([]string, len(cols))
	toNames := make([]string, len(toCols))
	for i := range cols {
		names[i], toNames[i] = child.Columns[cols[i]].Name, parent.Columns[toCols[i]].Name
		if from.cols[names[i]] == nil || to.cols[toNames[i]] == nil {
			return
		}
	}
	key := child.Quoted + "(" + strings.Join(names, ",") + ")" + parent.Quoted + "(" + strings.Join(toNames, ",") + ")"
	if v.fkSeen[key] {
		return
	}
	v.fkSeen[key] = true
	tenant := make([]string, 0, len(child.Tenant))
	for _, ci := range child.Tenant {
		tenant = append(tenant, child.Columns[ci].Name)
	}
	var other *catalogFK
	for i := range v.fks[child.Quoted] {
		fk := &v.fks[child.Quoted][i]
		if !fk.covers(names, tenant) {
			continue
		}
		if fk.joins(to.oid, names, toNames) {
			return
		}
		if other == nil {
			other = fk
		}
	}
	if other == nil {
		return
	}
	quoted := make([]string, len(toNames))
	for i, n := range toNames {
		quoted[i] = schema.Quote(n)
	}
	v.add(Drift{Kind: DriftForeignKey, Table: child.Name, Column: strings.Join(names, ", "), Field: field,
		Detail: fmt.Sprintf("the foreign key %s on (%s) refers to %s (%s), but the relation joins %s (%s)",
			other.name, strings.Join(other.cols, ", "), other.table, strings.Join(other.toCols, ", "),
			parent.Name, strings.Join(toNames, ", ")),
		Fix: fmt.Sprintf("point the foreign key at %s (%s) in a migration, or fix %s's keel tag",
			parent.Quoted, strings.Join(quoted, ", "), field)})
}

// covers reports whether the foreign key's columns are cols and some of tenant.
func (fk *catalogFK) covers(cols, tenant []string) bool {
	for _, c := range cols {
		if !slices.Contains(fk.cols, c) {
			return false
		}
	}
	for _, c := range fk.cols {
		if !slices.Contains(cols, c) && !slices.Contains(tenant, c) {
			return false
		}
	}
	return true
}

// joins reports whether the foreign key refers to the table whose oid is target and maps each of
// cols to the column of toCols at the same position.
func (fk *catalogFK) joins(target int64, cols, toCols []string) bool {
	if fk.target != target {
		return false
	}
	for i, c := range cols {
		at := slices.Index(fk.cols, c)
		if fk.toCols[at] != toCols[i] {
			return false
		}
	}
	return true
}
