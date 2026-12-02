package keeltest

import (
	"context"
	"testing"

	"github.com/emoss08/keel"
)

// Rows returns every row of table, decoded as the table's row type and ordered by its primary key,
// and fails the test when the read fails. Pass a generated table (fleetdb.Customers) and T is
// inferred; it is generic only because the row type is the table's. A test reads what seeds wrote
// with it and checks each row with the model's own validation, the guarantees a seed bypasses by
// writing rows instead of calling the domain:
//
//	for _, c := range keeltest.Rows(t, systemCtx, db, fleetdb.Customers) {
//		if err := c.Validate(); err != nil {
//			t.Errorf("customer %s: %v", c.ID, err)
//		}
//	}
//
// Rows reads across tenants, so ctx must carry the system scope for a table with tenant columns;
// a table without them reads under any scope or none.
func Rows[T any](t testing.TB, ctx context.Context, db *keel.DB, table keel.Handle[T]) []T {
	t.Helper()
	ref := table.TableRef()
	order := make([]keel.Order, len(ref.Table.PK))
	for i, c := range ref.Table.PK {
		order[i] = keel.Col{Ref: ref, Index: c}.Asc()
	}
	rows, err := table.AllTenants().Order(order...).All(ctx, db)
	if err != nil {
		t.Fatalf("keeltest: read %s: %v", ref.Table.Name, err)
	}
	return rows
}
