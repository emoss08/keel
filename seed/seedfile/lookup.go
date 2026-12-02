package seedfile

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/emoss08/keel"
	"github.com/jackc/pgx/v5"
)

// lookups reads every row the seed's !lookup values name, one query per table and column, and
// returns each one's value by the text it was looked up by. A value two rows match is refused.
func (w *writer) lookups(ctx context.Context) (map[lookupKey]map[string][]byte, error) {
	if len(w.f.lookups) == 0 {
		return nil, nil
	}
	keys := w.f.lookupKeys()
	out := make(map[lookupKey]map[string][]byte, len(keys))
	for _, k := range keys {
		found, err := lookup(ctx, w.db, w.cat[k.table], k, w.f.lookups[k])
		if err != nil {
			return nil, err
		}
		out[k] = found
	}
	return out, nil
}

// lookupKeys returns the keys of f's lookups in a stable order.
func (f *seedFile) lookupKeys() []lookupKey {
	return slices.SortedFunc(maps.Keys(f.lookups), func(a, b lookupKey) int {
		return cmp.Or(cmp.Compare(a.table, b.table), cmp.Compare(a.match, b.match), cmp.Compare(a.result, b.result))
	})
}

// lookupRow is a row a lookup found: its match column's text and its result as JSON.
type lookupRow struct {
	Match string
	Value string
}

// lookup reads the rows of one lookup key: the rows of ct whose match column is one of the values
// written at the positions in vals.
func lookup(ctx context.Context, db *keel.DB, ct *catTable, k lookupKey, vals map[string]pos) (map[string][]byte, error) {
	at := firstPos(vals)
	match := ct.byName[k.match]
	if match == nil {
		return nil, errorAt(at, "!lookup: column %s.%s does not exist", k.table, k.match)
	}
	result := k.result
	if result == "" {
		if len(ct.pk) != 1 {
			return nil, errorAt(at, "!lookup: %s has no one-column primary key to return", k.table)
		}
		result = ct.pk[0]
	}
	rc := ct.byName[result]
	if rc == nil {
		return nil, errorAt(at, "!lookup: column %s.%s does not exist", k.table, result)
	}
	q := "SELECT " + match.quoted + "::text, to_jsonb(" + rc.quoted + ")::text FROM " + ct.quoted + " WHERE " +
		match.quoted + " = ANY($1::text[]::" + match.typ + "[])"
	values := slices.Sorted(maps.Keys(vals))
	rows, err := keel.QueryAll(ctx, db, pgx.RowToStructByPos[lookupRow], q, values)
	if err != nil {
		return nil, fmt.Errorf("seedfile: %s: !lookup %s: %w", at, k.table, err)
	}
	found := make(map[string][]byte, len(values))
	for _, r := range rows {
		if _, ok := found[r.Match]; ok {
			return nil, errorAt(vals[r.Match], "!lookup: more than one %s row has %s = %q", k.table, k.match, r.Match)
		}
		found[r.Match] = []byte(r.Value)
	}
	return found, nil
}
