package seedfile_test

import (
	"context"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

const tenantsSeed = `
kind: reference
description: The development tenants
tables:
  - table: business_units
    rows:
      - {key: default, name: Default}
  - table: organizations
    tenant: business_units/default
    rows:
      - {key: trenova-logistics, name: Trenova Logistics, state: CA}
      - {key: trenova-transportation, name: Trenova Transportation}
`

const adminFixture = `
description: A user who administers every development organization
tables:
  - table: roles
    forEach: [organizations/trenova-logistics, organizations/trenova-transportation]
    rows:
      - key: administrator
        name: Administrator
        kind: Administrator
        assignments:
          via: role_assignments.role_id
          rows: [{user_id: !ref users/devadmin}]
  - table: users
    rows:
      - key: devadmin
        tenant: business_units/default
        name: Development Administrator
        username: devadmin
        email: admin@example.com
        credentials:
          via: user_credentials.user_id
          rows: [{password_hash: !hash argon2id harbor-lantern-2026}]
`

func TestApplyWritesTheFiles(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, config(t, files("tenants.yaml", tenantsSeed), files("admin.yaml", adminFixture)))
	bu := keel.DerivedID("bu_", "business_units/default")
	org := keel.DerivedID("org_", "organizations/trenova-logistics")
	org2 := keel.DerivedID("org_", "organizations/trenova-transportation")
	usr := keel.DerivedID("usr_", "users/devadmin")
	rol := keel.DerivedID("rol_", "roles/administrator@trenova-logistics")
	rol2 := keel.DerivedID("rol_", "roles/administrator@trenova-transportation")
	rep := apply(t, db, s, seed.Options{})

	equal(t, "organizations", query(t, db, `SELECT id, business_unit_id, name, state, version, created_at > 0,
		created_at = updated_at FROM organizations ORDER BY name`), []string{
		org + "|" + bu + "|Trenova Logistics|CA|0|true|true",
		org2 + "|" + bu + "|Trenova Transportation|NULL|0|true|true",
	})
	equal(t, "users", query(t, db, `SELECT id, business_unit_id, username FROM users`),
		[]string{usr + "|" + bu + "|devadmin"})
	equal(t, "credentials", query(t, db, `SELECT id, business_unit_id, user_id, password_hash FROM user_credentials`),
		[]string{keel.DerivedID("ucr_", "users/devadmin/user_credentials#0") + "|" + bu + "|" + usr +
			"|$argon2id$v=19$m=19456,t=2,p=1$aflP4GU8A+ABDW7eDjEfkA$nW+pRAv5gG3No6by9sUhkUxZbUTSA3K8f6gWmCmbmE0"})
	equal(t, "roles", query(t, db, `SELECT id, organization_id, business_unit_id, kind FROM roles ORDER BY organization_id`),
		sortedBy(org, org2, rol+"|"+org+"|"+bu+"|Administrator", rol2+"|"+org2+"|"+bu+"|Administrator"))
	equal(t, "assignments", query(t, db, `SELECT role_id, organization_id, user_id FROM role_assignments
		ORDER BY organization_id`), sortedBy(org, org2, rol+"|"+org+"|"+usr, rol2+"|"+org2+"|"+usr))

	tenants := result(t, rep, "tenants")
	if tenants.Inserted != 3 || tenants.Updated != 0 || tenants.Deleted != 0 || tenants.Rows != 3 {
		t.Fatalf("tenants counted %+v", tenants)
	}
	admin := result(t, rep, "admin")
	if admin.Inserted != 6 {
		t.Fatalf("admin inserted %d rows, want 6", admin.Inserted)
	}
	var changes []string
	for _, c := range admin.Changes {
		changes = append(changes, c.Action+" "+c.Table+" "+c.Key)
	}
	equal(t, "changes", changes, []string{
		"insert roles roles/administrator@trenova-logistics",
		"insert roles roles/administrator@trenova-transportation",
		"insert users users/devadmin",
		"insert role_assignments roles/administrator@trenova-logistics/role_assignments#0",
		"insert role_assignments roles/administrator@trenova-transportation/role_assignments#0",
		"insert user_credentials users/devadmin/user_credentials#0",
	})
}

// sortedBy returns a and b ordered as their keys ka and kb sort.
func sortedBy(ka, kb, a, b string) []string {
	if ka < kb {
		return []string{a, b}
	}
	return []string{b, a}
}

func TestApplyIsIdempotent(t *testing.T) {
	db := newDB(t)
	s := mustLoad(t, config(t, files("tenants.yaml", tenantsSeed, "roles.yaml", `
tables:
  - table: roles
    forEach: [organizations/trenova-logistics]
    rows:
      - {key: viewer, name: Viewer, kind: Member, tags: [read, list], meta: {level: 1, scopes: [a]}}
`), nil))
	apply(t, db, s, seed.Options{})
	before := query(t, db, `SELECT * FROM roles`)
	rep := apply(t, db, s, seed.Options{Force: true})
	for _, r := range rep.Results {
		if r.Inserted+r.Updated+r.Deleted != 0 || len(r.Changes) != 0 {
			t.Fatalf("%s changed rows on its second run: %+v", r.Name, r)
		}
	}
	equal(t, "roles", query(t, db, `SELECT * FROM roles`), before)
}

func TestReferenceSeedConverges(t *testing.T) {
	db := newDB(t)
	v1 := `
tables:
  - table: plants
    rows:
      - {code: P1, name: One}
      - {code: P2, name: Two}
      - {code: P3, name: Three}
`
	apply(t, db, mustLoad(t, config(t, files("plants.yaml", v1), nil)), seed.Options{})
	if _, err := keel.Exec(context.Background(), db, `INSERT INTO plants VALUES ('MINE', 'Not the seed''s')`); err != nil {
		t.Fatal(err)
	}
	v2 := `
tables:
  - table: plants
    rows:
      - {code: P1, name: One}
      - {code: P2, name: Second}
      - {code: P4, name: Four}
`
	rep := apply(t, db, mustLoad(t, config(t, files("plants.yaml", v2), nil)), seed.Options{})
	equal(t, "plants", query(t, db, `SELECT code, name FROM plants ORDER BY code`),
		[]string{"MINE|Not the seed's", "P1|One", "P2|Second", "P4|Four"})
	r := result(t, rep, "plants")
	if r.Inserted != 1 || r.Updated != 1 || r.Deleted != 1 {
		t.Fatalf("counts %+v", r)
	}
	var changes []string
	for _, c := range r.Changes {
		changes = append(changes, c.Action+" "+c.Key+" "+strings.Join(c.Columns, ","))
	}
	equal(t, "changes", changes, []string{`delete plants {"code": "P3"} `, "update plants/plants#0.1 name",
		"insert plants/plants#0.2 "})
}
