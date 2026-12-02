package seedfile_test

import (
	"context"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

func BenchmarkGenerate50000(b *testing.B) {
	s := mustLoad(b, config(b, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:], "loads.yaml", `
tables:
  - table: loads
    tenant: organizations/trenova-logistics
    generate:
      count: 50000
      row:
        pro_number: !seq pro 100000
        customer: !fake company
        email: !fake email
        weight: !fake int 100 40000
        picked_up_at: !ago 3d
`)))
	for b.Loop() {
		b.StopTimer()
		db := newDB(b)
		b.StartTimer()
		rep := apply(b, db, s, seed.Options{})
		if r := result(b, rep, "loads"); r.Inserted != 50000 {
			b.Fatalf("loads %+v", r)
		}
	}
	b.ReportMetric(50000, "rows/op")
}

func BenchmarkPerTenant2000(b *testing.B) {
	s := mustLoad(b, config(b, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", perTenantRoles), nil))
	for b.Loop() {
		b.StopTimer()
		db := newDB(b)
		if _, err := keel.Exec(context.Background(), db, `INSERT INTO business_units (id, name, created_at, updated_at)
			VALUES ($1, 'Default', 0, 0)`, keel.DerivedID("bu_", "business_units/default")); err != nil {
			b.Fatal(err)
		}
		if _, err := keel.Exec(context.Background(), db, `INSERT INTO organizations (id, business_unit_id, name,
			created_at, updated_at) SELECT 'org_' || lpad(i::text, 26, '0'), $1, 'Org ' || i, 0, 0
			FROM generate_series(1, 1998) AS i`, keel.DerivedID("bu_", "business_units/default")); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		rep := apply(b, db, s, seed.Options{})
		if r := result(b, rep, "roles"); r.Tenants != 2000 || r.Inserted != 6000 {
			b.Fatalf("roles %+v", r)
		}
	}
	b.ReportMetric(2000, "tenants/op")
}
