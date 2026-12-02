package seedfile_test

import (
	"context"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
)

const administratorRole = `
perTenant: true
description: Every organization's Administrator role
tables:
  - table: roles
    rows:
      - {key: administrator, name: Administrator, kind: Administrator}
`

const defaultTenancy = `
description: The development organizations and their administrator
tables:
  - table: business_units
    rows: [{key: default, name: Default}]
  - table: organizations
    tenant: business_units/default
    rows:
      - {key: acme, name: Acme}
      - {key: globex, name: Globex}
  - table: users
    tenant: business_units/default
    rows: [{key: devadmin, name: Development Administrator, username: devadmin}]
`

const developmentAdministrator = `
description: The administrator administers every development organization
tables:
  - table: role_assignments
    forEach: [organizations/acme, organizations/globex]
    rows: [{role_id: !ref roles/administrator, user_id: !ref users/devadmin}]
`

// perTenantRefs returns the configuration of the three files: a perTenant reference seed, a
// fixture creating the tenants and a fixture naming the perTenant seed's rows in each.
func perTenantRefs(t *testing.T, more ...string) seedfile.Config {
	fixtures := append([]string{"default_tenancy.yaml", defaultTenancy,
		"development_administrator.yaml", developmentAdministrator}, more...)
	return config(t, files("administrator_role.yaml", administratorRole), files(fixtures...))
}

// administratorID is the ID administrator_role gives the Administrator role of organization key.
func administratorID(key string) string {
	bu := keel.DerivedID("bu_", "business_units/default")
	return keel.DerivedID("rol_", "roles/administrator@"+keel.DerivedID("org_", "organizations/"+key)+"/"+bu)
}

func TestFixtureNamesPerTenantRowsOfTenantsItsRunCreates(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, perTenantRefs(t))
	plan, err := s.Registry().Plan(context.Background(), db, seed.Options{Environment: seed.Development})
	if err != nil {
		t.Fatal(err)
	}
	if it := plan.Seeds[0]; it.Seed.Name != "administrator_role" || it.Reason != seed.New ||
		it.Detail != "never applied; then for the tenants default_tenancy create" {
		t.Fatalf("plan %+v", it)
	}
	rep := apply(t, db, s, seed.Options{})
	if r := result(t, rep, "administrator_role"); !r.Ran || r.Tenants != 2 || r.Inserted != 2 {
		t.Fatalf("administrator_role %+v", r)
	}
	org := func(k string) string { return keel.DerivedID("org_", "organizations/"+k) }
	equal(t, "roles", query(t, db, `SELECT id, organization_id FROM roles ORDER BY organization_id`),
		sortedBy(org("acme"), org("globex"), administratorID("acme")+"|"+org("acme"),
			administratorID("globex")+"|"+org("globex")))
	equal(t, "each organization's assignment names its own organization's role",
		query(t, db, `SELECT a.organization_id = r.organization_id, r.id FROM role_assignments a
			JOIN roles r ON r.id = a.role_id AND r.organization_id = a.organization_id ORDER BY r.id`),
		sortedBy(administratorID("acme"), administratorID("globex"), "true|"+administratorID("acme"),
			"true|"+administratorID("globex")))
	equal(t, "no tenants are left pending", query(t, db, `SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'`),
		[]string{"0"})

	rep = apply(t, db, s, seed.Options{})
	for _, r := range rep.Results {
		if r.Ran || r.Rows != 0 {
			t.Fatalf("the second run ran %s: %+v", r.Name, r)
		}
	}

	ctx := context.Background()
	if _, err := keel.Exec(ctx, db, `INSERT INTO organizations (id, business_unit_id, name, created_at, updated_at)
		VALUES ('org_runtime', $1, 'Runtime', 0, 0)`, keel.DerivedID("bu_", "business_units/default")); err != nil {
		t.Fatal(err)
	}
	bu := keel.DerivedID("bu_", "business_units/default")
	tenant := seed.Tenant{Key: "runtime", Name: "Runtime", Values: []string{"org_runtime", bu}}
	if _, err := seed.ApplyTenant(ctx, db, s.Registry(), tenant, seed.Options{}); err != nil {
		t.Fatal(err)
	}
	equal(t, "ApplyTenant derives the ID from the tenant's values, whatever its key",
		query(t, db, `SELECT id FROM roles WHERE organization_id = 'org_runtime'`),
		[]string{keel.DerivedID("rol_", "roles/administrator@org_runtime/"+bu)})
}

func TestNewTenantFixtureGetsPerTenantRowsOnALaterRun(t *testing.T) {
	db := newDB(t)
	apply(t, db, mustLoad(t, perTenantRefs(t)), seed.Options{})
	cfg := perTenantRefs(t, "initech.yaml", `
tables:
  - table: organizations
    tenant: business_units/default
    rows: [{key: initech, name: Initech}]
`, "initech_administrator.yaml", `
tables:
  - table: role_assignments
    tenant: organizations/initech
    rows: [{role_id: !ref roles/administrator, user_id: !ref users/devadmin}]
`)
	s := mustLoad(t, cfg)
	plan, err := s.Registry().Plan(context.Background(), db, seed.Options{Environment: seed.Development})
	if err != nil {
		t.Fatal(err)
	}
	if it := plan.Seeds[0]; it.Reason != seed.TenantsAdded || !it.Run ||
		it.Detail != "applied; runs for the tenants initech create" {
		t.Fatalf("plan %+v", it)
	}
	rep := apply(t, db, s, seed.Options{})
	if r := result(t, rep, "administrator_role"); r.Reason != seed.TenantsAdded || r.Tenants != 1 || r.Inserted != 1 {
		t.Fatalf("administrator_role %+v", r)
	}
	equal(t, "initech's assignment", query(t, db, `SELECT role_id FROM role_assignments WHERE organization_id = $1`,
		keel.DerivedID("org_", "organizations/initech")), []string{administratorID("initech")})
	equal(t, "every organization has one role", query(t, db, `SELECT count(*), count(DISTINCT organization_id) FROM roles`),
		[]string{"3|3"})
	if r := result(t, apply(t, db, s, seed.Options{}), "administrator_role"); r.Reason != seed.UpToDate {
		t.Fatalf("the third run %+v", r)
	}
}

func TestDeferredTenantsWaitForTheirRun(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, perTenantRefs(t))
	rep := apply(t, db, s, seed.Options{SkipTenants: true})
	if r := result(t, rep, "default_tenancy"); !r.Ran {
		t.Fatalf("default_tenancy %+v", r)
	}
	for _, name := range []string{"administrator_role", "development_administrator"} {
		if r := result(t, rep, name); r.Reason != seed.Deferred || r.Ran {
			t.Fatalf("%s %+v", name, r)
		}
	}
	equal(t, "roles", query(t, db, `SELECT count(*) FROM roles`), []string{"0"})
	equal(t, "pending", query(t, db, `SELECT key FROM keel_meta WHERE key LIKE 'new_tenants/%'`),
		[]string{"new_tenants/administrator_role"})

	rep = apply(t, db, s, seed.Options{OnlyTenants: true})
	if r := result(t, rep, "administrator_role"); !r.Ran || r.Tenants != 2 {
		t.Fatalf("administrator_role %+v", r)
	}
	if r := result(t, rep, "development_administrator"); r.Reason != seed.Deferred {
		t.Fatalf("development_administrator %+v", r)
	}
	equal(t, "pending", query(t, db, `SELECT count(*) FROM keel_meta WHERE key LIKE 'new_tenants/%'`), []string{"0"})

	rep = apply(t, db, s, seed.Options{})
	if r := result(t, rep, "development_administrator"); !r.Ran || r.Inserted != 2 {
		t.Fatalf("development_administrator %+v", r)
	}
	equal(t, "assignments", query(t, db, `SELECT count(*) FROM role_assignments a JOIN roles r ON r.id = a.role_id`),
		[]string{"2"})
}

func TestDeferringAppliedPerTenantSeedLeavesNewTenantsPending(t *testing.T) {
	db := newDB(t)
	apply(t, db, mustLoad(t, perTenantRefs(t)), seed.Options{})
	s := mustLoad(t, perTenantRefs(t, "initech.yaml", `
tables:
  - table: organizations
    tenant: business_units/default
    rows: [{key: initech, name: Initech}]
`))
	rep := apply(t, db, s, seed.Options{SkipTenants: true})
	if r := result(t, rep, "administrator_role"); r.Reason != seed.Deferred {
		t.Fatalf("administrator_role %+v", r)
	}
	st, err := s.Registry().Status(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	if st[0].Name != "administrator_role" || st[0].State != seed.Changed || st[0].Reason != seed.TenantsAdded ||
		st[0].Tenants != 2 {
		t.Fatalf("status %+v", st[0])
	}
	rep = apply(t, db, s, seed.Options{})
	if r := result(t, rep, "administrator_role"); r.Reason != seed.TenantsAdded || r.Tenants != 1 {
		t.Fatalf("administrator_role %+v", r)
	}
	equal(t, "roles", query(t, db, `SELECT count(*) FROM roles`), []string{"3"})
}

func TestDiffPreviewsPerTenantSeedsForCreatedTenants(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, perTenantRefs(t))
	opts := seed.Options{Environment: seed.Development, Tenants: tenantList, DryRun: true}
	rep, err := s.Registry().Apply(context.Background(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	if r := result(t, rep, "administrator_role"); r.Reason != seed.New || r.Ran {
		t.Fatalf("dry run %+v", r)
	}
	opts.DryRun, opts.Rollback = false, true
	opts.Only = []string{"administrator_role", "default_tenancy"}
	rep, err = s.Registry().Apply(context.Background(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	r := result(t, rep, "administrator_role")
	if r.Tenants != 2 || r.Inserted != 2 || len(r.Changes) != 2 || !strings.HasPrefix(r.Changes[0].Key, "roles/administrator@") {
		t.Fatalf("preview %+v", r)
	}
	equal(t, "nothing written", query(t, db, `SELECT count(*) FROM organizations`), []string{"0"})
}

func TestRefToPerTenantRowsNeedsOneTenant(t *testing.T) {
	got := loadErr(t, perTenantRefs(t, "global.yaml", `
tables:
  - table: plants
    rows: [{code: A, name: !ref roles/administrator}]
  - table: users
    tenant: business_units/default
    rows: [{name: B, username: b, email: !ref roles/administrator}]
`, "together.yaml", `
tables:
  - table: organizations
    tenant: business_units/default
    rows: [{key: hooli, name: Hooli}]
  - table: role_assignments
    tenant: organizations/hooli
    rows: [{role_id: !ref roles/administrator, user_id: !ref users/devadmin}]
`))
	equal(t, "problems", got, []string{
		"seedfile: fixtures/global.yaml:3:28: !ref roles/administrator: roles/administrator is written for each " +
			"tenant by perTenant seed administrator_role; name it from a row of one tenant (tenant: or forEach:) or " +
			"from a perTenant seed",
		"seedfile: fixtures/global.yaml:6:42: !ref roles/administrator: perTenant seed administrator_role writes " +
			"roles/administrator for each tenant, but a business_units tenant (business_units/default) fills no " +
			"organization_id, so it is not one of those tenants",
		"seedfile: fixtures/together.yaml:7:22: !ref roles/administrator: tenant organizations/hooli is created by " +
			"this seed, and perTenant seed administrator_role runs for it only once this seed commits: name " +
			"roles/administrator from a later seed",
	})
}

func TestPerTenantSeedRefusesTenantValuesWithASlash(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, perTenantRefs(t))
	apply(t, db, s, seed.Options{})
	_, err := seed.ApplyTenant(context.Background(), db, s.Registry(),
		seed.Tenant{Key: "x", Values: []string{"org/x", "bu"}}, seed.Options{})
	if err == nil || !strings.HasSuffix(err.Error(),
		"seedfile: seeds/administrator_role.yaml: tenant x: tenant value org/x holds a /, which perTenant seeds' "+
			"row IDs cannot be derived from") {
		t.Fatalf("got %v", err)
	}
}
