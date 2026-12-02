package seedfile_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/schema"
	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
)

const perTenantRoles = `
perTenant: true
description: Every tenant's built-in roles
tables:
  - table: roles
    rows:
      - key: admin
        name: Administrator
        kind: Administrator
      - key: member
        name: Member
        kind: Member
  - table: role_assignments
    rows:
      - {role_id: !ref roles/admin, user_id: !ref users/root}
`

const rootUser = `
tables:
  - table: users
    tenant: business_units/default
    rows: [{key: root, name: Root, username: root}]
`

func TestPerTenantSeed(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", perTenantRoles), nil)
	s := mustLoad(t, cfg)
	rep := apply(t, db, s, seed.Options{TenantBatch: 1})
	org := keel.DerivedID("org_", "organizations/trenova-logistics")
	org2 := keel.DerivedID("org_", "organizations/trenova-transportation")
	bu := keel.DerivedID("bu_", "business_units/default")
	key := func(o, k string) string { return keel.DerivedID("rol_", "roles/"+k+"@"+o+"/"+bu) }
	var roles []string
	for _, o := range sortedBy(org, org2, org, org2) {
		roles = append(roles, key(o, "admin")+"|"+o+"|"+bu+"|Administrator", key(o, "member")+"|"+o+"|"+bu+"|Member")
	}
	equal(t, "roles", query(t, db, `SELECT id, organization_id, business_unit_id, name FROM roles ORDER BY organization_id, name`),
		roles)
	equal(t, "assignments", query(t, db, `SELECT role_id, organization_id FROM role_assignments ORDER BY organization_id`),
		sortedBy(org, org2, key(org, "admin")+"|"+org, key(org2, "admin")+"|"+org2))
	if r := result(t, rep, "roles"); r.Tenants != 2 || r.Inserted != 6 {
		t.Fatalf("roles %+v", r)
	}

	if _, err := keel.Exec(context.Background(), db, `INSERT INTO organizations (id, business_unit_id, name, created_at, updated_at)
		VALUES ('org_new', $1, 'New', 0, 0)`, bu); err != nil {
		t.Fatal(err)
	}
	tenant := seed.Tenant{Key: "org_new/" + bu, Name: "New", Values: []string{"org_new", bu}}
	trep, err := seed.ApplyTenant(context.Background(), db, s.Registry(), tenant, seed.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if r := result(t, trep, "roles"); r.Inserted != 3 {
		t.Fatalf("the new tenant got %+v", r)
	}
	equal(t, "the new tenant's roles", query(t, db, `SELECT id, name FROM roles WHERE organization_id = 'org_new' ORDER BY name`),
		[]string{key("org_new", "admin") + "|Administrator", key("org_new", "member") + "|Member"})
	equal(t, "other tenants are untouched", query(t, db, `SELECT count(*) FROM roles WHERE organization_id <> 'org_new'`),
		[]string{"4"})

	cfg.Seeds = files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", `
perTenant: true
tables:
  - table: roles
    rows:
      - {key: admin, name: Admin, kind: Administrator}
  - table: role_assignments
    rows:
      - {role_id: !ref roles/admin, user_id: !ref users/root}
`)
	rep = apply(t, db, mustLoad(t, cfg), seed.Options{})
	if r := result(t, rep, "roles"); r.Tenants != 3 || r.Updated != 3 || r.Deleted != 3 || r.Inserted != 0 {
		t.Fatalf("the changed seed %+v", r)
	}
	equal(t, "every tenant converged", query(t, db, `SELECT DISTINCT name FROM roles`), []string{"Admin"})
}

func TestPerTenantSeedChecksTenantValues(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", perTenantRoles), nil)
	cfg.Tenants.Columns = []string{"organization_id", "business_unit_id", "region_id"}
	err := applyErr(t, db, mustLoad(t, cfg))
	bu := keel.DerivedID("bu_", "business_units/default")
	first := min(keel.DerivedID("org_", "organizations/trenova-logistics"),
		keel.DerivedID("org_", "organizations/trenova-transportation")) + "/" + bu
	want := "seedfile: seeds/roles.yaml: tenant " + first + " has 2 tenant values, want one per tenant column " +
		"([organization_id business_unit_id region_id])"
	if !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("got\n%v\nwant it to end with\n%s", err, want)
	}
}

func TestOwnDeletesChildrenFirst(t *testing.T) {
	db := newDB(t)
	v1 := `
tables:
  - table: roles
    tenant: organizations/trenova-logistics
    rows:
      - key: old
        name: Old
        kind: Member
        members:
          via: role_assignments.role_id
          rows: [{user_id: !ref users/root}]
`
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", v1), nil)
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "assignments", query(t, db, `SELECT count(*) FROM role_assignments`), []string{"1"})
	cfg.Seeds = files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", `
tables:
  - table: roles
    tenant: organizations/trenova-logistics
    rows: [{key: new, name: New, kind: Member}]
`)
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	r := result(t, rep, "roles")
	var actions []string
	for _, c := range r.Changes {
		actions = append(actions, c.Action+" "+c.Table)
	}
	equal(t, "changes", actions, []string{"delete role_assignments", "delete roles", "insert roles"})
	equal(t, "roles", query(t, db, `SELECT name FROM roles`), []string{"New"})
	equal(t, "ownership", query(t, db, `SELECT seed, tbl, tenant, pk->>'id' FROM keel_seed_rows WHERE seed = 'roles'`),
		[]string{"roles|roles||" + keel.DerivedID("rol_", "roles/new")})
}

func TestUpsertMatchesOnColumns(t *testing.T) {
	db := newDB(t)
	if _, err := keel.Exec(context.Background(), db, `CREATE UNIQUE INDEX ON us_states (abbreviation)`); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, nil, files("states.yaml", `
tables:
  - table: us_states
    sync: upsert
    on: [abbreviation]
    rows:
      - {abbreviation: CA, name: California!}
      - {abbreviation: NY, name: New York}
`))
	cfg.Manifest = nil
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "states", query(t, db, `SELECT id, abbreviation, name FROM us_states ORDER BY id`),
		[]string{"1|CA|California!", "2|TX|Texas", "3|NY|New York"})
}

func TestSecondTenantSeesNothing(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, config(t, files("tenants.yaml", tenantsSeed), files("f.yaml", `
tables:
  - table: loads
    tenant: organizations/trenova-logistics
    rows: [{pro_number: 1, customer: One}]
`)))
	apply(t, db, s, seed.Options{})
	equal(t, "the other tenant", query(t, db, `SELECT count(*) FROM loads WHERE organization_id = $1`,
		keel.DerivedID("org_", "organizations/trenova-transportation")), []string{"0"})
	equal(t, "the tenant", query(t, db, `SELECT count(*) FROM loads WHERE organization_id = $1 AND business_unit_id = $2`,
		keel.DerivedID("org_", "organizations/trenova-logistics"), keel.DerivedID("bu_", "business_units/default")),
		[]string{"1"})
}

func TestUpsertOnColumnsStaysInTenant(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed, "roles.yaml", `
tables:
  - table: roles
    tenant: organizations/trenova-logistics
    sync: upsert
    on: [name]
    rows: [{key: admin, name: Administrator, kind: Administrator}]
`), nil)
	s := mustLoad(t, cfg)
	apply(t, db, mustLoad(t, config(t, files("tenants.yaml", tenantsSeed), nil)), seed.Options{})
	other := keel.DerivedID("org_", "organizations/trenova-transportation")
	bu := keel.DerivedID("bu_", "business_units/default")
	if _, err := keel.Exec(context.Background(), db, `INSERT INTO roles (id, organization_id, business_unit_id, name, kind,
		created_at, updated_at) VALUES ('rol_other', $1, $2, 'Administrator', 'Member', 0, 0)`, other, bu); err != nil {
		t.Fatal(err)
	}
	apply(t, db, s, seed.Options{})
	equal(t, "the other tenant's role", query(t, db, `SELECT kind::text FROM roles WHERE organization_id = $1`, other),
		[]string{"Member"})
	equal(t, "the tenant's role", query(t, db, `SELECT kind::text FROM roles WHERE organization_id = $1`,
		keel.DerivedID("org_", "organizations/trenova-logistics")), []string{"Administrator"})
}

func TestOwnToUpsertKeepsListedRows(t *testing.T) {
	db := newDB(t)
	roles := func(sync string) string {
		return `
tables:
  - table: roles
    tenant: organizations/trenova-logistics` + sync + `
    rows:
      - {key: admin, name: Administrator, kind: Administrator}
      - {key: old, name: Old, kind: Member}
`
	}
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", roles("")), nil)
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	if _, err := keel.Exec(context.Background(), db, `INSERT INTO role_assignments (id, organization_id, business_unit_id,
		role_id, user_id) SELECT 'ras_1', organization_id, business_unit_id, id, $2 FROM roles WHERE id = $1`,
		keel.DerivedID("rol_", "roles/admin"), keel.DerivedID("usr_", "users/root")); err != nil {
		t.Fatal(err)
	}
	cfg.Seeds = files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", `
tables:
  - table: roles
    tenant: organizations/trenova-logistics
    sync: upsert
    rows:
      - {key: admin, name: Administrator, kind: Administrator}
`)
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	if r := result(t, rep, "roles"); r.Inserted != 0 || r.Deleted != 1 {
		t.Fatalf("roles %+v", r)
	}
	equal(t, "roles", query(t, db, `SELECT name FROM roles`), []string{"Administrator"})
	equal(t, "the listed role's assignment", query(t, db, `SELECT id FROM role_assignments`), []string{"ras_1"})
	equal(t, "ownership", query(t, db, `SELECT count(*) FROM keel_seed_rows WHERE seed = 'roles'`), []string{"0"})
}

func TestOwnDeletesGoneTablesChildrenFirst(t *testing.T) {
	db := newDB(t)
	v1 := `
tables:
  - table: plants
    rows: [{code: p1, name: Plant}]
  - table: organizations
    tenant: business_units/default
    rows: [{key: gone, name: Gone}]
  - table: roles
    tenant: organizations/gone
    rows:
      - key: old
        name: Old
        kind: Member
        members:
          via: role_assignments.role_id
          rows: [{user_id: !ref users/root}]
`
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "org.yaml", v1), nil)
	for i := range cfg.Manifest.Tables {
		if mt := &cfg.Manifest.Tables[i]; mt.Name == "roles" {
			mt.References = append(mt.References, schema.ManifestReference{Columns: []string{"organization_id"},
				Table: "organizations", ToColumns: []string{"id"}})
		}
	}
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	cfg.Seeds = files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "org.yaml", `
tables:
  - table: plants
    rows: [{code: p1, name: Plant}]
`)
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	if r := result(t, rep, "org"); r.Deleted != 3 {
		t.Fatalf("org %+v", r)
	}
	equal(t, "the gone organization", query(t, db, `SELECT count(*) FROM organizations WHERE name = 'Gone'`),
		[]string{"0"})
}

func TestPerTenantSeedRefusesRowsSharedByEveryTenant(t *testing.T) {
	db := newDB(t)
	apply(t, db, mustLoad(t, config(t, files("tenants.yaml", tenantsSeed), nil)), seed.Options{})
	cfg := config(t, files("tenants.yaml", tenantsSeed, "p.yaml", `
perTenant: true
tables:
  - table: plants
    rows: [{code: p1, name: Plant}]
`), nil)
	err := applyErr(t, db, mustLoad(t, cfg))
	want := "seedfile: seeds/p.yaml:4:13: the perTenant seed writes this plants row for every tenant, but its code " +
		"is the same for each, so the tenants would write one row: move the block to a seed that is not perTenant"
	if !strings.HasSuffix(err.Error(), want) {
		t.Fatalf("got\n%v\nwant it to end with\n%s", err, want)
	}
}

func TestOnColumnsMustHaveValues(t *testing.T) {
	got := loadErr(t, config(t, nil, files("states.yaml", `
tables:
  - table: us_states
    sync: upsert
    on: [abbreviation]
    rows:
      - {abbreviation: null, name: Nowhere}
      - {name: Absent}
      - {abbreviation: CA, name: California}
`)))
	equal(t, "problems", got, []string{
		"seedfile: fixtures/states.yaml:6:10: on: the row's abbreviation is null, which matches no row, so every " +
			"run would insert it again",
		"seedfile: fixtures/states.yaml:7:10: on: the row does not write abbreviation, which us_states rows are " +
			"matched on",
	})
}

func TestOwnDeletesCurrentChildrenBeforeGoneParents(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed, "org.yaml", `
tables:
  - table: organizations
    tenant: business_units/default
    rows: [{key: gone, name: Gone}]
  - table: roles
    rows:
      - {key: old, tenant: organizations/gone, name: Old, kind: Member}
      - {key: keep, tenant: organizations/trenova-logistics, name: Keep, kind: Member}
`), nil)
	for i := range cfg.Manifest.Tables {
		if mt := &cfg.Manifest.Tables[i]; mt.Name == "roles" {
			mt.References = append(mt.References, schema.ManifestReference{Columns: []string{"organization_id"},
				Table: "organizations", ToColumns: []string{"id"}})
		}
	}
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	cfg.Seeds = files("tenants.yaml", tenantsSeed, "org.yaml", `
tables:
  - table: roles
    rows:
      - {key: keep, tenant: organizations/trenova-logistics, name: Keep, kind: Member}
`)
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	var actions []string
	for _, c := range result(t, rep, "org").Changes {
		actions = append(actions, c.Action+" "+c.Table)
	}
	equal(t, "changes", actions, []string{"delete roles", "delete organizations"})
	equal(t, "roles", query(t, db, `SELECT name FROM roles`), []string{"Keep"})
}

func TestApplyTenantAndApplyRunATenantOnce(t *testing.T) {
	db := newDB(t)
	roles := strings.ReplaceAll(perTenantRoles, "    rows:", "    sync: upsert\n    rows:")
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", roles), nil)
	cfg.Effects = []seedfile.Effect{{Tables: []string{"roles"},
		PerTenant: `SELECT pg_sleep(1) WHERE $1::text <> '' AND $2::text <> ''`}}
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	bu := keel.DerivedID("bu_", "business_units/default")
	if _, err := keel.Exec(context.Background(), db, `INSERT INTO organizations (id, business_unit_id, name, created_at,
		updated_at) VALUES ('org_new', $1, 'New', 0, 0)`, bu); err != nil {
		t.Fatal(err)
	}
	cfg.Seeds = files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml",
		strings.Replace(roles, "name: Member", "name: Members", 1))
	s := mustLoad(t, cfg)
	tenant := seed.Tenant{Key: "org_new/" + bu, Name: "New", Values: []string{"org_new", bu}}
	var wg sync.WaitGroup
	var tenantRep, applyRep seed.Report
	var tenantErr, applyErr error
	wg.Go(func() {
		tenantRep, tenantErr = seed.ApplyTenant(context.Background(), db, s.Registry(), tenant, seed.Options{})
	})
	wg.Go(func() {
		applyRep, applyErr = s.Registry().Apply(context.Background(), db, seed.Options{Environment: seed.Development,
			Tenants: tenantList})
	})
	wg.Wait()
	if err := errors.Join(tenantErr, applyErr); err != nil {
		t.Fatal(err)
	}
	inserted := 0
	for _, rep := range []seed.Report{tenantRep, applyRep} {
		for _, c := range result(t, rep, "roles").Changes {
			if c.Action == seed.ActionInsert && strings.Contains(c.Key, "@org_new/") {
				inserted++
			}
		}
	}
	runs := result(t, applyRep, "roles").Tenants - 2
	if result(t, tenantRep, "roles").Ran {
		runs++
	}
	if inserted != 3 || runs != 1 {
		t.Fatalf("the new tenant's rows were inserted %d times by %d runs, want 3 by 1", inserted, runs)
	}
	equal(t, "the new tenant's roles", query(t, db, `SELECT name FROM roles WHERE organization_id = 'org_new' ORDER BY name`),
		[]string{"Administrator", "Members"})
}
