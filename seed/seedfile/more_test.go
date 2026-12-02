package seedfile_test

import (
	"context"
	"strconv"

	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"

	"github.com/emoss08/keel/seed/seedfile"
)

func TestLoadRefusesValues(t *testing.T) {
	cases := []loadCase{
		{name: "scalars", fixtures: files("a.yaml", `
tables:
  - table: plants
    rows:
      - {code: a, name: .inf}
      - {code: b, name: .nan}
      - {code: d, name: !json data/bad.json}
      - {code: e, name: !ago 1.2.3d}
      - {code: f, name: !ago 1.2.3h}
`, "data/bad.json", "{"), want: []string{
			"seedfile: fixtures/a.yaml:4:25: .inf cannot be written to a column",
			"seedfile: fixtures/a.yaml:5:25: .nan cannot be written to a column",
			"seedfile: fixtures/a.yaml:6:25: data/bad.json is not JSON: unexpected end of JSON input",
			`seedfile: fixtures/a.yaml:7:25: !ago takes a duration such as 90m, 36h, 7d or 2w, not "1.2.3d"`,
			`seedfile: fixtures/a.yaml:8:25: !ago takes a duration such as 90m, 36h, 7d or 2w, not "1.2.3h"`,
		}},
		{name: "a tenant column without a manifest", cfg: noManifest, fixtures: files("a.yaml", `
tables:
  - table: plants
    rows: [{code: a, business_unit_id: x}]
`), want: []string{"seedfile: fixtures/a.yaml:3:22: tenant column business_unit_id is filled from the row's tenant; " +
			"it cannot be written"}},
		{name: "a tenant column the configuration does not list", cfg: func(cfg *seedfile.Config) {
			cfg.Tenants.Columns = []string{"organization_id"}
		}, seeds: files("a.yaml", "perTenant: true\ntables:\n  - table: roles\n    rows: [{name: A, kind: Member}]\n"),
			want: []string{"seedfile: seeds/a.yaml:4:13: tenant column roles.business_unit_id is not one of the tenant " +
				"columns ([organization_id])"}},
		{name: "a ref to a column not written", fixtures: files("a.yaml", `
tables:
  - table: plants
    rows:
      - {key: p, name: P}
  - table: plants
    rows:
      - {code: Q, name: !ref plants/p}
`), want: []string{"seedfile: fixtures/a.yaml:7:25: plants/p does not write code and nothing derives it"}},
		{name: "a pick of a column not written", fixtures: files("a.yaml", `
tables:
  - table: plants
    rows:
      - {key: p, name: P}
  - table: devices
    rows:
      - {name: !pick plants/*}
`), want: []string{"seedfile: fixtures/a.yaml:7:16: plants/p does not write code and nothing derives it"}},
		{name: "a cycle two ways", seeds: files("a.yaml", `
after: [b]
tables:
  - table: plants
    rows: [{key: a, code: A, name: !ref plants/b}]
`, "b.yaml", `
after: [a]
tables:
  - table: plants
    rows: [{key: b, code: B, name: !ref plants/a}]
`), want: []string{"seedfile: seeds/a.yaml:1:1: seeds a → b → a run after each other in a cycle: " +
			"!ref plants/b at seeds/a.yaml:4:36; !ref plants/a at seeds/b.yaml:4:36"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config(t, c.seeds, c.fixtures)
			if c.cfg != nil {
				c.cfg(&cfg)
			}
			equal(t, "problems", loadErr(t, cfg), c.want)
		})
	}
}

func TestLoadRefusesYAMLEdges(t *testing.T) {
	cases := []loadCase{
		{name: "a tag at the end", fixtures: files("a.yaml", "tables:\n  - table: plants\n    rows:\n      - code: !env"),
			want: []string{"seedfile: fixtures/a.yaml:4:15: !env takes a value"}},
		{name: "a JSON column twice", fixtures: files("a.yaml", "tables:\n  - table: plants\n    rows: !json p.json\n",
			"p.json", `[{"code": "a", "code": "b"}]`),
			want: []string{"seedfile: fixtures/p.json:1:1: the row writes code twice"}},
		{name: "a literal block", seeds: files("a.yaml", "kind: |-\n  weekly\ntables: []\n"),
			want: []string{`seedfile: seeds/a.yaml:1:7: unknown kind "weekly" (reference, once or fixture)`}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config(t, c.seeds, c.fixtures)
			equal(t, "problems", loadErr(t, cfg), c.want)
		})
	}
}

func TestApplyEdges(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files(fixtureTenants, tenantsSeed, "s.yaml", `
kind: reference
tables:
  - table: docs
    rows: [{key: a, body: {"v": 1}}]
  - table: us_states
    rows: [{id: -3, abbreviation: ZZ, name: !json data/name.json}, {id: 4, abbreviation: YY, name: .5}]
`, "data/name.json", `"Nowhere"`), files("f.yaml", `
tables:
  - table: roles
    forEach: [organizations/trenova-logistics]
    rows: [{key: admin, name: Admin, kind: Administrator}]
  - table: role_assignments
    forEach: [organizations/trenova-logistics]
    rows: [{role_id: !ref roles/admin, user_id: !ref users/root}]
  - table: users
    tenant: business_units/default
    rows: [{key: root, name: Root, username: root, email: !lookup us_states abbreviation=ZZ}]
  - table: users
    tenant: business_units/default
    rows: [{name: Other, username: other, email: !lookup us_states name=Nowhere}]
`))
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "states", query(t, db, `SELECT id, name FROM us_states ORDER BY id`), []string{"-3|Nowhere", "1|California", "2|Texas", "4|0.5"})
	equal(t, "lookups", query(t, db, `SELECT email FROM users ORDER BY username`), []string{"-3", "-3"})
	equal(t, "an iteration's ref", query(t, db, `SELECT count(*) FROM role_assignments a JOIN roles r
		ON r.id = a.role_id AND r.organization_id = a.organization_id`), []string{"1"})
	cfg.Seeds = files(fixtureTenants, tenantsSeed, "s.yaml", `
kind: reference
tables:
  - table: docs
    rows: [{key: a, body: {"v": 2}}]
`)
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	if r := result(t, rep, "s"); r.Updated != 1 || r.Deleted != 2 {
		t.Fatalf("s %+v", r)
	}
	equal(t, "json compared as text", query(t, db, `SELECT body::text, updated_at > now() - interval '1 minute'
		FROM docs`), []string{`{"v": 2}|true`})
}

func TestOwnReconcilesTablesNoLongerWritten(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files(fixtureTenants, tenantsSeed, "u.yaml", `
kind: reference
tables:
  - table: users
    tenant: business_units/default
    rows:
      - key: root
        name: Root
        username: root
        credentials:
          via: user_credentials.user_id
          rows: [{password_hash: x}]
`), nil)
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	cfg.Seeds = files(fixtureTenants, tenantsSeed, "u.yaml", "kind: reference\ntables:\n  - table: plants\n    rows: []\n")
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	if r := result(t, rep, "u"); r.Deleted != 2 {
		t.Fatalf("u %+v", r)
	}
	for _, c := range []struct{ name, src, ddl, want string }{
		{"a dropped table", "kind: reference\ntables:\n  - table: plants\n    rows: [{code: A, name: A}]\n",
			"DROP TABLE plants", "seed: u: seedfile: seeds/u.yaml:1:1: the seed owned rows of plants, which no longer exists"},
		{"a dropped key", "kind: reference\ntables:\n  - table: plants\n    rows: [{code: A, name: A}]\n",
			"ALTER TABLE plants DROP COLUMN code", "seed: u: seedfile: seeds/u.yaml:1:1: the seed owned rows of plants by code, " +
				"which no longer exists"},
		{"keys that differ", "kind: reference\ntables:\n  - table: plants\n    rows: [{code: A, name: A}]\n" +
			"  - table: plants\n    on: [name]\n    rows: [{code: B, name: B}]\n", "",
			"seed: u: seedfile: seeds/u.yaml:5:5: own blocks of plants match on different columns (code at seeds/u.yaml:3:5)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db := newDB(t)
			cfg := config(t, files("u.yaml", c.src), nil)
			if c.ddl != "" {
				apply(t, db, mustLoad(t, cfg), seed.Options{})
				if _, err := keel.Exec(context.Background(), db, c.ddl); err != nil {
					t.Fatal(err)
				}
				cfg.Seeds = files("u.yaml", "kind: reference\ntables:\n  - table: notes\n    sync: insert\n    rows: [{body: x}]\n")
				cfg.Manifest = nil
			}
			_, err := mustLoad(t, cfg).Registry().Apply(context.Background(), db, seed.Options{Force: true})
			if err == nil || err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
		})
	}
}

func TestGeneratedOwnKeyFailsAtRun(t *testing.T) {
	db := newDB(t)
	cfg := config(t, nil, files("d.yaml", "tables:\n  - table: devices\n    sync: own\n    generate:\n      count: 1\n"+
		"      row: {key: !env KEEL_SEEDFILE_NOPE, name: x}\n"))
	err := applyErr(t, db, mustLoad(t, cfg))
	if want := "seed: d: seedfile: fixtures/d.yaml:6:18: environment variable KEEL_SEEDFILE_NOPE is not set"; err.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", err, want)
	}
}

func TestCheckCatalogWithoutTheOutbox(t *testing.T) {
	db := newDB(t)
	if _, err := keel.Exec(context.Background(), db, "DROP TABLE outbox_events"); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, files("tenants.yaml", tenantsSeed), files("g.yaml", "tables:\n  - table: plants\n"+
		"    generate: {count: 2, row: {code: !seq p, name: x}}\n"))
	effectsConfig(&cfg)
	err := mustLoad(t, cfg).CheckCatalog(context.Background(), db)
	if want := "seedfile: outbox: table outbox_events does not exist"; err == nil || err.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", err, want)
	}
}

func TestLoadRefusesJSONRows(t *testing.T) {
	src := "tables:\n"
	var fs []string
	for i, data := range []string{`[["a"]]`, `["a"]`, `[true]`, `[null]`, `[{1: 2}]`, `[{"a": 1]`} {
		name := "j" + strconv.Itoa(i) + ".json"
		src += "  - table: plants\n    rows: !json " + name + "\n"
		fs = append(fs, name, data)
	}
	equal(t, "problems", loadErr(t, config(t, nil, files(append([]string{"a.yaml", src}, fs...)...))), []string{
		"seedfile: fixtures/j0.json:1:1: a row must be a JSON object, not array",
		"seedfile: fixtures/j1.json:1:1: a row must be a JSON object, not string",
		"seedfile: fixtures/j2.json:1:1: a row must be a JSON object, not bool",
		"seedfile: fixtures/j3.json:1:1: a row must be a JSON object, not null",
		"seedfile: fixtures/j4.json:1:1: object member name must be a string",
		"seedfile: fixtures/j5.json:1:1: invalid character ']' after object key:value pair",
	})
}

func TestTextEncoding(t *testing.T) {
	db := newDB(t)
	cfg := config(t, nil, files("p.yaml", "tables:\n  - table: plants\n    rows: !csv p.csv\n",
		"p.csv", "code,name\na,caf\u00e9\nb,bad\xffbyte\n"))
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "names", query(t, db, `SELECT name FROM plants ORDER BY code`), []string{"caf\u00e9", "bad\ufffdbyte"})
}

// tenantsWithIDs are the tenants with the IDs a database without a manifest needs written.
const tenantsWithIDs = `
kind: reference
tables:
  - table: business_units
    rows: [{key: default, id: bu1, name: Default, created_at: 0, updated_at: 0}]
  - table: organizations
    tenant: business_units/default
    rows: [{key: one, id: org1, name: One, created_at: 0, updated_at: 0}, {key: two, id: org2, name: Two, created_at: 0, updated_at: 0}]
`

func TestWithoutAManifest(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsWithIDs, "root.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows: [{key: root, id: u1, name: Root, username: root, created_at: 0, updated_at: 0}]
`, "roles.yaml", "perTenant: true\nafter: [tenants]\ntables:\n  - table: roles\n    rows: [{key: admin, id: r1, name: A, kind: Member, created_at: 0, updated_at: 0}]\n"),
		nil)
	noManifest(&cfg)
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "rows", query(t, db, `SELECT (SELECT string_agg(organization_id || '/' || business_unit_id, ',' ORDER BY
		organization_id) FROM roles), (SELECT business_unit_id FROM users)`), []string{"org1/bu1,org2/bu1|bu1"})
}

func TestGoneTablesDeleteChildrenFirst(t *testing.T) {
	for _, manifest := range []bool{true, false} {
		t.Run(strconv.FormatBool(manifest), func(t *testing.T) {
			db := newDB(t)
			cfg := config(t, files("tenants.yaml", tenantsSeed), nil)
			if !manifest {
				cfg = config(t, files("tenants.yaml", tenantsWithIDs), nil)
				noManifest(&cfg)
			}
			apply(t, db, mustLoad(t, cfg), seed.Options{})
			cfg.Seeds = files("tenants.yaml", "kind: reference\ntables:\n  - table: plants\n    rows: []\n")
			rep, err := mustLoad(t, cfg).Registry().Apply(context.Background(), db, seed.Options{})
			if !manifest {
				want := "seed: tenants: seedfile: seeds/tenants.yaml:1:1: delete the business_units rows the seed no " +
					"longer lists: keel: foreign key violation of organizations_business_unit_id_fkey on organizations"
				if err == nil || err.Error() != want {
					t.Fatalf("got\n%v\nwant\n%s", err, want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r := result(t, rep, "tenants"); r.Deleted != 3 {
				t.Fatalf("tenants %+v", r)
			}
		})
	}
}

func TestGoneTableChecks(t *testing.T) {
	notes := "kind: reference\ntables:\n  - table: notes\n    sync: own\n    on: [body]\n    rows: [{body: x}]\n"
	empty := "kind: reference\ntables:\n  - table: plants\n    rows: []\n"
	t.Run("tenant columns", func(t *testing.T) {
		db := newDB(t)
		cfg := config(t, files("n.yaml", notes), nil)
		noManifest(&cfg)
		apply(t, db, mustLoad(t, cfg), seed.Options{})
		cfg.Seeds = files("n.yaml", empty)
		cfg.Effects = []seedfile.Effect{{Tables: []string{"notes"}, PerTenant: "SELECT $1::text, $2::text"}}
		err := applyErr(t, db, mustLoad(t, cfg))
		if want := "seed: n: seedfile: seeds/n.yaml:1:1: notes has no tenant column organization_id, which its " +
			"per-tenant effects need"; err.Error() != want {
			t.Fatalf("got\n%v\nwant\n%s", err, want)
		}
	})
	t.Run("delete", func(t *testing.T) {
		db := faultyDB(t, "gone AS (DELETE", 1, -1)
		cfg := config(t, files("n.yaml", notes), nil)
		apply(t, db, mustLoad(t, cfg), seed.Options{})
		cfg.Seeds = files("n.yaml", empty)
		err := applyErr(t, db, mustLoad(t, cfg))
		if want := "seed: n: seedfile: seeds/n.yaml:1:1: delete the notes rows the seed no longer lists: timeout: " +
			"context already done: context canceled"; err.Error() != want {
			t.Fatalf("got\n%v\nwant\n%s", err, want)
		}
	})
}

func TestLookupResultColumnRenamed(t *testing.T) {
	db := newDB(t)
	if _, err := keel.Exec(context.Background(), db, "ALTER TABLE us_states RENAME COLUMN id TO state_id"); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, files("tenants.yaml", tenantsSeed), files("l.yaml", `
tables:
  - table: loads
    tenant: organizations/trenova-logistics
    rows: [{pro_number: 1, customer: c, email: e, weight: 1, picked_up_at: 1, state_id: !lookup us_states abbreviation=CA}]
`))
	err := applyErr(t, db, mustLoad(t, cfg))
	if want := "seed: l: seedfile: fixtures/l.yaml:4:89: !lookup: column us_states.id does not exist"; err.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", err, want)
	}
}
