package seedfile

import (
	"context"
	"fmt"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/schema"
	"github.com/jackc/pgx/v5"
)

// minServerVersion is the first Postgres whose MERGE returns rows (RETURNING merge_action()).
const minServerVersion = 170000

// catColumn is a column as the live catalog describes it.
type catColumn struct {
	name     string
	quoted   string
	typ      string
	notNull  bool
	defaults bool
	numeric  bool
	date     bool
	textEq   bool
	pk       int
}

// catTable is a table as the live catalog describes it.
type catTable struct {
	name   string
	quoted string
	cols   []*catColumn
	byName map[string]*catColumn
	pk     []string
}

// has reports whether t has column col.
func (t *catTable) has(col string) bool { return t.byName[col] != nil }

// selectCatalog describes the columns of the tables named (quoted) in $1. A column's type is
// numeric or a date when its base type (a domain's) is; textEq marks types without equality
// (json, xml, geometry), compared as text.
const selectCatalog = `SELECT t.ord::int, a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull,
    a.atthasdef OR a.attidentity <> '' OR a.attgenerated <> '',
    bt.typcategory = 'N', bt.typname = 'date',
    et.typname IN ('json', 'xml') OR et.typcategory = 'G',
    coalesce((SELECT k.n FROM unnest(i.indkey) WITH ORDINALITY AS k(attnum, n) WHERE k.attnum = a.attnum), 0)::int,
    current_setting('server_version_num')::int
FROM unnest($1::text[]) WITH ORDINALITY AS t(name, ord)
JOIN pg_attribute a ON a.attrelid = to_regclass(t.name) AND a.attnum > 0 AND NOT a.attisdropped
    AND a.attgenerated = ''
JOIN pg_type ty ON ty.oid = a.atttypid
JOIN pg_type bt ON bt.oid = CASE WHEN ty.typtype = 'd' THEN ty.typbasetype ELSE ty.oid END
JOIN pg_type et ON et.oid = CASE WHEN bt.typcategory = 'A' THEN bt.typelem ELSE bt.oid END
LEFT JOIN pg_index i ON i.indrelid = a.attrelid AND i.indisprimary
ORDER BY t.ord, a.attnum`

// catalogRow is one column selectCatalog describes.
type catalogRow struct {
	Ord      int
	Name     string
	Type     string
	NotNull  bool
	Defaults bool
	Numeric  bool
	Date     bool
	TextEq   bool
	PK       int
	Version  int
}

// loadCatalog describes the tables named, in one query; a table that does not exist is absent
// from the result.
func loadCatalog(ctx context.Context, db *keel.DB, names []string) (map[string]*catTable, error) {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = schema.Quote(n)
	}
	rows, err := keel.QueryAll(ctx, db, pgx.RowToStructByPos[catalogRow], selectCatalog, quoted)
	if err != nil {
		return nil, fmt.Errorf("seedfile: read the catalog: %w", err)
	}
	out := make(map[string]*catTable, len(names))
	version := 0
	for _, r := range rows {
		version = r.Version
		c := &catColumn{name: r.Name, quoted: schema.Quote(r.Name), typ: r.Type, notNull: r.NotNull,
			defaults: r.Defaults, numeric: r.Numeric, date: r.Date, textEq: r.TextEq, pk: r.PK}
		name := names[r.Ord-1]
		t := out[name]
		if t == nil {
			t = &catTable{name: name, quoted: quoted[r.Ord-1], byName: map[string]*catColumn{}}
			out[name] = t
		}
		t.cols = append(t.cols, c)
		t.byName[c.name] = c
	}
	if version != 0 && version < minServerVersion {
		return nil, fmt.Errorf("seedfile: data seeds need Postgres 17 or later (the server is %d)", version)
	}
	for _, t := range out {
		pk := map[int]string{}
		for _, c := range t.cols {
			if c.pk > 0 {
				pk[c.pk] = c.name
			}
		}
		for i := 1; i <= len(pk); i++ {
			t.pk = append(t.pk, pk[i])
		}
	}
	return out, nil
}
