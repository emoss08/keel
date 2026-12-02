package seedfile_test

import (
	"context"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
)

func TestPeersNameAnotherDatabasesRows(t *testing.T) {
	identityCfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser), nil)
	identityCfg.Database = "identity"
	identity := mustLoad(t, identityCfg)
	root, ok := identity.Key("users", "root")
	if want := keel.DerivedID("usr_", "users/root"); !ok || root != want {
		t.Fatalf("Key(users, root) = %q, %v; want %q", root, ok, want)
	}
	if _, ok := identity.Key("users", "nobody"); ok {
		t.Fatal("Key found an undeclared key")
	}

	app := config(t, files("plants.yaml", `
kind: reference
tables:
  - table: plants
    rows:
      - code: P1
        name: !ref identity:users/root
`), nil)
	app.Peers = map[string]*seedfile.Set{"identity": identity}
	db := newDB(t)
	apply(t, db, mustLoad(t, app), seed.Options{})
	equal(t, "plants", query(t, db, `SELECT code, name FROM plants`), []string{"P1|" + root})

	app.Seeds = files("plants.yaml", `
tables:
  - table: plants
    rows:
      - code: P1
        name: !ref billing:users/root
      - code: P2
        name: !ref identity:users/nobody
`)
	equal(t, "problems", loadErr(t, app), []string{
		"seedfile: seeds/plants.yaml:5:15: !ref billing:users/root: unknown database billing",
		"seedfile: seeds/plants.yaml:7:15: !ref identity:users/nobody: no seed declares identity:users/nobody",
	})
}

func TestSeedsDescribesTheSet(t *testing.T) {
	s := mustLoad(t, config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", perTenantRoles),
		files("loads.yaml", "description: Sample loads\ntables:\n  - table: loads\n    tenant: organizations/trenova-logistics\n"+
			"    rows: [{pro_number: 1, customer: c}]\n")))
	var got []string
	for _, in := range s.Seeds() {
		got = append(got, strings.Join([]string{in.Name, in.Kind, strings.Join(in.Tables, ","),
			map[bool]string{true: "perTenant", false: "once"}[in.PerTenant], in.Description}, "|"))
	}
	equal(t, "seeds", got, []string{
		"loads|fixture|loads|once|Sample loads",
		"roles|reference|roles,role_assignments|perTenant|Every tenant's built-in roles",
		"root|reference|users|once|",
		"tenants|reference|business_units,organizations|once|The development tenants",
	})
	if id, ok := s.Key("roles", "admin"); ok {
		t.Fatalf("Key found %q for a perTenant row", id)
	}
	var names []string
	for _, sd := range s.Registry().Seeds() {
		names = append(names, sd.Name)
	}
	equal(t, "registry", names, []string{"tenants", "root", "roles", "loads"})
}

func TestFingerprintFollowsWhatTheSeedWrites(t *testing.T) {
	fp := func(cfg seedfile.Config, name string) string {
		t.Helper()
		for _, sd := range mustLoad(t, cfg).Registry().Seeds() {
			if sd.Name == name {
				v, err := sd.Fingerprint()
				if err != nil {
					t.Fatal(err)
				}
				return v
			}
		}
		t.Fatalf("no seed %s", name)
		return ""
	}
	base := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", perTenantRoles), nil)
	before := fp(base, "roles")
	if again := fp(base, "roles"); again != before {
		t.Fatal("the fingerprint is not deterministic")
	}
	renamed := config(t, files("tenants.yaml", tenantsSeed, "root.yaml",
		strings.Replace(rootUser, "key: root", "key: root, id: usr_fixed", 1), "roles.yaml", perTenantRoles), nil)
	if fp(renamed, "roles") == before {
		t.Fatal("a ref's value in another file changed and the fingerprint did not")
	}
	effects := base
	effectsConfig(&effects)
	if fp(effects, "roles") == before {
		t.Fatal("an effect on the seed's tables changed and the fingerprint did not")
	}
	if fp(effects, "root") != fp(base, "root") {
		t.Fatal("an effect on other tables changed the fingerprint")
	}
}

func TestCheckCatalog(t *testing.T) {
	db := newDB(t)
	for _, q := range []string{
		`ALTER TABLE plants ADD COLUMN region text NOT NULL`,
		`ALTER TABLE users DROP COLUMN email`,
		`DROP TABLE role_assignments`,
		`ALTER TABLE outbox_events DROP COLUMN payload`,
	} {
		if _, err := keel.Exec(context.Background(), db, q); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows:
      - {key: root, name: Root, username: root, email: root@example.com}
`, "roles.yaml", perTenantRoles), files("f.yaml", `
tables:
  - table: plants
    rows:
      - {code: P1, name: !lookup us_states abbreviation=ZZ}
      - {code: P2, name: !lookup us_states abbreviation=CA}
      - {code: P3, name: !lookup us_states abbreviation=YY}
  - table: loads
    tenant: organizations/trenova-logistics
    rows:
      - {pro_number: 1, customer: c}
      - {pro_number: twelve, customer: c}
`))
	effectsConfig(&cfg)
	s := mustLoad(t, cfg)
	err := s.CheckCatalog(context.Background(), db)
	if err == nil {
		t.Fatal("CheckCatalog passed")
	}
	equal(t, "problems", strings.Split(err.Error(), "\n"), []string{
		"seedfile: outbox: column outbox_events.payload does not exist",
		"seedfile: seeds/roles.yaml:12:5: table role_assignments does not exist",
		"seedfile: seeds/root.yaml:5:56: column users.email does not exist (or is generated)",
		"seedfile: fixtures/f.yaml:4:10: the row does not write plants.region, which is NOT NULL without a default",
		`seedfile: fixtures/f.yaml:11:22: loads.pro_number: ERROR: invalid input syntax for type bigint: "twelve" ` +
			"(SQLSTATE 22P02)",
		`seedfile: fixtures/f.yaml:4:26: !lookup: no us_states row has abbreviation = "ZZ"`,
		`seedfile: fixtures/f.yaml:6:26: !lookup: no us_states row has abbreviation = "YY"`,
	})

	clean := newDB(t)
	ok := mustLoad(t, config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser, "roles.yaml", perTenantRoles), nil))
	if err := ok.CheckCatalog(context.Background(), clean); err != nil {
		t.Fatal(err)
	}
	equal(t, "nothing written", query(t, clean, `SELECT count(*) FROM organizations`), []string{"0"})
}
