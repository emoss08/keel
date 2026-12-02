package keeltest_test

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/internal/testmodels/fleet"
	"github.com/emoss08/keel/internal/testmodels/fleet/fleetdb"
	"github.com/emoss08/keel/internal/testmodels/ids"
	"github.com/emoss08/keel/keeltest"
	"github.com/emoss08/keel/migrate"
)

// modelsDB returns a database holding the test models' tables, cloned from a template of the
// repository's test migrations that later runs reuse.
func modelsDB(t *testing.T) *keel.DB {
	t.Helper()
	requirePostgres(t)
	return keeltest.Database(t, t.Context(), keeltest.TemplateOptions{
		Admin:      adminDSN(),
		Migrations: migrate.Sources(migrate.Source{Name: "testdata", FS: os.DirFS("../testdata/migrations")}),
		Config:     testConfig(),
	})
}

// rows runs Rows with a recording TB.
func rows[T any](t *testing.T, ctx context.Context, db *keel.DB, table keel.Handle[T]) ([]T, *recordingTB) {
	t.Helper()
	r := &recordingTB{TB: t}
	var out []T
	var wg sync.WaitGroup
	wg.Go(func() { out = keeltest.Rows(r, ctx, db, table) })
	wg.Wait()
	return out, r
}

func TestRowsReadsEveryTenantInPrimaryKeyOrder(t *testing.T) {
	db := modelsDB(t)
	sys := systemCtx(t.Context())
	if got := keeltest.Rows(t, sys, db, fleetdb.Customers); len(got) != 0 {
		t.Fatalf("an empty table read %d rows", len(got))
	}

	email := "ops@b.test"
	for _, c := range []*fleet.Customer{
		{ID: "cus_2", OrganizationID: "org_b", BusinessUnitID: "bu_b", Name: "Two", Code: "C2"},
		{ID: "cus_1", OrganizationID: "org_b", BusinessUnitID: "bu_b", Name: "One B", Code: "C1", Email: &email},
		{ID: "cus_1", OrganizationID: "org_a", BusinessUnitID: "bu_a", Name: "One A", Code: "C1"},
	} {
		if err := fleetdb.Customers.Create(tenantCtx(c.OrganizationID, c.BusinessUnitID), db, c); err != nil {
			t.Fatal(err)
		}
	}

	got := keeltest.Rows(t, sys, db, fleetdb.Customers)
	want := []struct {
		id    ids.ID
		org   ids.ID
		name  string
		email string
	}{
		{"cus_1", "org_a", "One A", ""},
		{"cus_1", "org_b", "One B", email},
		{"cus_2", "org_b", "Two", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("%d rows, want %d", len(got), len(want))
	}
	for i, w := range want {
		c := got[i]
		gotEmail := ""
		if c.Email != nil {
			gotEmail = *c.Email
		}
		if c.ID != w.id || c.OrganizationID != w.org || c.Name != w.name || gotEmail != w.email ||
			c.CreatedAt == 0 {
			t.Errorf("row %d is %+v, want %+v", i, c, w)
		}
	}
}

func TestRowsReadsATableWithoutTenantsUnderAnyScope(t *testing.T) {
	db := modelsDB(t)
	ctx := context.Background()
	if got := keeltest.Rows(t, ctx, db, fleetdb.Plants); len(got) != 0 {
		t.Fatalf("an empty table read %v", got)
	}
	if _, err := keel.Exec(ctx, db, "INSERT INTO plants (code, name) VALUES ('P2', 'Two'), ('P1', 'One')"); err != nil {
		t.Fatal(err)
	}
	for _, scoped := range []context.Context{ctx, tenantCtx("org_a", "bu_a"), systemCtx(ctx)} {
		got := keeltest.Rows(t, scoped, db, fleetdb.Plants)
		if len(got) != 2 || *got[0] != (fleet.Plant{Code: "P1", Name: "One"}) ||
			*got[1] != (fleet.Plant{Code: "P2", Name: "Two"}) {
			t.Fatalf("plants %+v, want P1 then P2", got)
		}
	}
}

func TestRowsFailsWithoutTheSystemScope(t *testing.T) {
	db := modelsDB(t)
	got, r := rows(t, tenantCtx("org_a", "bu_a"), db, fleetdb.Customers)
	if got != nil || !strings.HasPrefix(r.fatal, "keeltest: read customers: ") ||
		!strings.Contains(r.fatal, "system scope") {
		t.Fatalf("rows %v, fatal %q", got, r.fatal)
	}
}
