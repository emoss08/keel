package seedfile_test

import (
	"testing"
	"testing/fstest"

	"github.com/emoss08/keel/seed/seedfile"
)

// loadCase is a set of seed files Load refuses, with the exact problems it reports.
type loadCase struct {
	name     string
	seeds    fstest.MapFS
	fixtures fstest.MapFS
	cfg      func(*seedfile.Config)
	want     []string
}

func TestLoadRefuses(t *testing.T) {
	tenants := "tenants.yaml"
	cases := []loadCase{
		{name: "syntax", seeds: files("a.yaml", "tables: [\n"),
			want: []string{"seedfile: seeds/a.yaml:1:9: sequence end token ']' not found"}},
		{name: "not a mapping", seeds: files("a.yaml", "- 1\n"),
			want: []string{"seedfile: seeds/a.yaml:1:1: a seed file is a mapping (kind, description, tables)"}},
		{name: "two documents", seeds: files("a.yaml", "a: 1\n---\nb: 2\n"),
			want: []string{"seedfile: seeds/a.yaml:1:1: the file must hold one YAML document"}},
		{name: "file keys", seeds: files("a.yaml", "kind: weekly\nfoo: 1\nperTenant: maybe\nafter: {x: 1}\n"),
			want: []string{
				`seedfile: seeds/a.yaml:1:7: unknown kind "weekly" (reference, once or fixture)`,
				`seedfile: seeds/a.yaml:2:1: unknown key "foo" (kind, description, after, perTenant, tenant, tables)`,
				`seedfile: seeds/a.yaml:3:12: perTenant takes true or false`,
				`seedfile: seeds/a.yaml:4:9: after takes a list`,
				`seedfile: seeds/a.yaml:1:1: the file has no tables`,
			}},
		{name: "kind and directory", seeds: files("a.yaml", "kind: fixture\ntables: []\n"),
			fixtures: files("b.yaml", "kind: once\ntables: []\n", "c.yaml", "kind: reference\ntables: []\n"),
			want: []string{
				"seedfile: seeds/a.yaml:1:7: a fixture belongs in the fixtures directory",
				"seedfile: fixtures/b.yaml:1:7: a once seed belongs in the seeds directory",
				"seedfile: fixtures/c.yaml:1:7: a reference seed belongs in the seeds directory",
			}},
		{name: "name twice", seeds: files("a.yaml", "tables: []\n"), fixtures: files("a.yaml", "tables: []\n"),
			want: []string{"seedfile: fixtures/a.yaml:1:1: seed a is already defined by seeds/a.yaml"}},
		{name: "blocks", seeds: files("a.yaml", `
tables:
  - rows: []
  - table: plants
  - table: plants
    rows: []
    generate: {count: 1, row: {}}
  - table: plants
    color: red
    rows: []
  - table: nope
    rows: []
  - table: plants
    sync: merge
    on: [code, colour]
    rows: []
  - 7
`),
			want: []string{
				"seedfile: seeds/a.yaml:2:5: the block has no table",
				"seedfile: seeds/a.yaml:3:5: the block has neither rows nor generate",
				"seedfile: seeds/a.yaml:4:5: a block has rows or generate, not both",
				`seedfile: seeds/a.yaml:8:5: unknown key "color" (table, sync, on, tenant, forEach, rows, generate)`,
				"seedfile: seeds/a.yaml:10:5: unknown table nope",
				`seedfile: seeds/a.yaml:13:11: unknown sync "merge" (insert, upsert or own)`,
				"seedfile: seeds/a.yaml:14:16: on: unknown column plants.colour",
				"seedfile: seeds/a.yaml:16:5: a table block is a mapping (table, rows, ...)",
			}},
		{name: "rows", seeds: files(tenants, tenantsSeed, "a.yaml", `
tables:
  - table: organizations
    tenant: business_units/default
    rows:
      - 7
      - {key: x, colour: red, member_count: 3, business_unit_id: b}
      - {key: "a/b", name: A}
`),
			want: []string{
				"seedfile: seeds/a.yaml:5:9: a row is a mapping of columns",
				"seedfile: seeds/a.yaml:6:18: unknown column organizations.colour",
				"seedfile: seeds/a.yaml:6:31: organizations.member_count is computed by queries and not stored",
				"seedfile: seeds/a.yaml:6:48: tenant column business_unit_id is filled from the row's tenant; it cannot be written",
				`seedfile: seeds/a.yaml:7:15: key "a/b" may not hold /, :, spaces or more than one @`,
			}},
		{name: "tenants", seeds: files(tenants, tenantsSeed, "a.yaml", `
tables:
  - table: roles
    rows:
      - {key: a, name: A, kind: Member}
      - {key: b, name: B, kind: Member, tenant: plants/x}
      - {key: c, name: C, kind: Member, tenant: "not a ref"}
      - {key: d, name: D, kind: Member, tenant: business_units/default}
  - table: roles
    tenant: organizations/trenova-logistics
    forEach: [organizations/trenova-logistics, organizations/trenova-logistics]
    rows: []
`),
			want: []string{
				"seedfile: seeds/a.yaml:4:10: roles is a tenant table: give the row a tenant (tenant: or forEach:)",
				"seedfile: seeds/a.yaml:5:49: plants is not a tenant table (tenants.roots)",
				`seedfile: seeds/a.yaml:6:49: "not a ref" is not a tenant ref ([database:]table/key)`,
				"seedfile: seeds/a.yaml:7:49: a business_units tenant does not fill roles.organization_id",
				"seedfile: seeds/a.yaml:9:13: a block has tenant or forEach, not both",
				"seedfile: seeds/a.yaml:10:48: forEach lists tenant key trenova-logistics twice",
			}},
		{name: "refs", seeds: files(tenants, tenantsSeed, "a.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows:
      - {key: u, name: U, username: u}
  - table: role_assignments
    tenant: organizations/trenova-logistics
    rows:
      - {role_id: !ref roles/missing, user_id: !ref users/u}
      - {role_id: !ref users/u, user_id: !ref "users"}
      - role_id: !ref other:roles/x
        user_id: !ref users/admin
`), fixtures: files("f.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows:
      - {key: admin, name: Admin, username: admin}
`),
			want: []string{
				`seedfile: seeds/a.yaml:10:41: !ref takes [database:]table/key, not "users"`,
				"seedfile: seeds/a.yaml:9:19: !ref roles/missing: no seed declares roles/missing",
				"seedfile: seeds/a.yaml:10:19: !ref users/u: role_assignments.role_id refers to roles, not users",
				"seedfile: seeds/a.yaml:11:18: !ref other:roles/x: unknown database other",
				"seedfile: seeds/a.yaml:12:18: !ref users/admin: a reference seed cannot name a fixture's row " +
					"(users/admin, declared at fixtures/f.yaml:5:10)",
			}},
		{name: "order", seeds: files("a.yaml", `
after: [b, nope, a]
tables:
  - table: plants
    rows: [{key: a, code: !ref plants/b, name: A}]
`, "b.yaml", `
tables:
  - table: plants
    rows: [{key: b, code: !ref plants/a, name: B}]
`, "c.yaml", `
tables:
  - table: business_units
    rows: [{key: x, name: !ref organizations/y}]
  - table: organizations
    tenant: business_units/x
    rows: [{key: y, name: !ref business_units/x}]
`),
			want: []string{
				"seedfile: seeds/a.yaml:4:13: the refs from plants/b go round in a cycle",
				"seedfile: seeds/a.yaml:1:12: after: unknown seed nope",
				"seedfile: seeds/a.yaml:1:18: after: a seed cannot run after itself",
				"seedfile: seeds/a.yaml:1:1: seeds a → b → a run after each other in a cycle: " +
					"!ref plants/b at seeds/a.yaml:4:27; !ref plants/a at seeds/b.yaml:3:27",
				"seedfile: seeds/c.yaml:1:1: table blocks name each other's rows in a cycle: " +
					"business_units at seeds/c.yaml:2:5, organizations at seeds/c.yaml:4:5",
			}},
		{name: "kinds", seeds: files("ref.yaml", `
after: [fix]
tables:
  - table: plants
    rows: [{code: p, name: !hash argon2id secret}]
`, "once.yaml", `
kind: once
perTenant: true
tables:
  - table: plants
    rows: [{code: q, name: !env PLANT}]
`), fixtures: files("fix.yaml", "tables: []\n"),
			want: []string{
				"seedfile: seeds/once.yaml:5:28: !env is only for fixtures",
				"seedfile: seeds/ref.yaml:4:28: !hash is only for fixtures",
				"seedfile: seeds/once.yaml:1:1: a once seed cannot be perTenant: a new tenant would run it again",
				"seedfile: seeds/ref.yaml:1:9: a reference seed cannot run after fixture fix (after fix)",
			}},
		{name: "tags", fixtures: files(tenants, tenantsSeed[len("kind: reference\n")+1:], "a.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows:
      - name: !now 5
        username: !ref
        email: !wat x
        born: !date yesterday
        seen_at: !ago soon
      - name: !in -2h
        username: !seq n x
        email: !seq n 1 2
      - name: !fake
        username: !fake nickname
        email: !fake int 5 1
      - name: !pick plants
        username: !lookup us_states
        email: !lookup nope a=b
      - name: !lookup us_states colour=red
        username: !hash md5 x
        email: !hash argon2id
      - name: !csv rows.csv
        username: !json missing.json
        email: [!pick nope/*]
  - table: roles
    tenant: organizations/trenova-logistics
    rows:
      - {name: A, kind: Owner}
`),
			want: []string{
				"seedfile: fixtures/a.yaml:5:15: !now takes no value",
				"seedfile: fixtures/a.yaml:6:19: !ref takes a value",
				`seedfile: fixtures/a.yaml:7:16: unknown tag !wat (!ref, !lookup, !hash, !now, !date, !ago, !in, !env, ` +
					`!csv, !json, !include, !seq, !fake, !pick)`,
				`seedfile: fixtures/a.yaml:8:15: !date takes an RFC 3339 time or YYYY-MM-DD, not "yesterday"`,
				`seedfile: fixtures/a.yaml:9:18: !ago takes a duration such as 90m, 36h, 7d or 2w, not "soon"`,
				`seedfile: fixtures/a.yaml:10:15: !in takes a duration such as 90m, 36h, 7d or 2w, not "-2h"`,
				`seedfile: fixtures/a.yaml:11:19: !seq n: start "x" is not an integer`,
				`seedfile: fixtures/a.yaml:12:16: !seq takes a name and an optional start, not "n 1 2"`,
				"seedfile: fixtures/a.yaml:13:15: !fake takes a value",
				`seedfile: fixtures/a.yaml:14:19: unknown !fake kind "nickname" (city, company, email, firstName, ` +
					`lastName, name, phone, postalCode, sentence, state, street, word, int <min> <max>)`,
				`seedfile: fixtures/a.yaml:15:16: !fake int takes <min> <max>, not "int 5 1"`,
				`seedfile: fixtures/a.yaml:16:15: !pick takes <table>/*, not "plants"`,
				`seedfile: fixtures/a.yaml:17:19: !lookup takes <table> <column>=<value>, not "us_states"`,
				"seedfile: fixtures/a.yaml:18:16: !lookup: unknown table nope",
				"seedfile: fixtures/a.yaml:19:15: !lookup: unknown column us_states.colour",
				`seedfile: fixtures/a.yaml:20:19: !hash supports argon2id, not "md5"`,
				"seedfile: fixtures/a.yaml:21:16: !hash argon2id takes the text to hash",
				"seedfile: fixtures/a.yaml:22:15: !csv gives a block's rows (rows: !csv <file>), not a value",
				"seedfile: fixtures/a.yaml:23:19: read fixtures/missing.json: file does not exist",
				`seedfile: fixtures/a.yaml:28:25: roles.kind: "Owner" is not one of Administrator, Member`,
				"seedfile: fixtures/a.yaml:24:17: !pick nope/*: no seed declares a nope row this seed may name",
			}},
		{name: "includes", seeds: files("sub/a.yaml", "x: 1\n"), fixtures: files("a.yaml", `
tables:
  - !include ../escape.yaml
  - !include /etc/passwd
  - !include sub\x.yaml
  - !include a.yaml
  - !include
  - table: plants
    rows: !csv ../x.csv
  - table: plants
    rows: !json "C:/x.json"
`, "loop.yaml", "tables: !include loop.yaml\n", "sub/a.yaml", "tables: !include ../a.yaml\n"),
			want: []string{
				`seedfile: fixtures/a.yaml:2:5: "../escape.yaml" is outside the seed file's directory`,
				`seedfile: fixtures/a.yaml:3:5: "/etc/passwd" is not a relative path`,
				`seedfile: fixtures/a.yaml:4:5: "sub\\x.yaml" uses backslashes; write paths with /`,
				"seedfile: fixtures/a.yaml:5:5: !include a.yaml: a file cannot include itself",
				"seedfile: fixtures/a.yaml:6:5: !include takes a path",
				`seedfile: fixtures/a.yaml:8:11: "../x.csv" is outside the seed file's directory`,
				`seedfile: fixtures/a.yaml:10:11: "C:/x.json" is not a relative path`,
				"seedfile: fixtures/loop.yaml:1:9: !include loop.yaml: a file cannot include itself",
			}},
		{name: "generate and children", seeds: files("ref.yaml", `
tables:
  - table: plants
    generate: {count: 2, row: {code: !seq p, name: x}}
`), fixtures: files("a.yaml", `
tables:
  - table: plants
    generate: {count: 0, row: {}}
  - table: plants
    generate: [1]
  - table: plants
    generate: {count: 2, size: 3}
  - table: plants
    generate: {count: 2, row: {code: x, kids: {via: plants.code, rows: []}}}
  - table: users
    tenant: business_units/default
    rows:
      - key: u
        name: U
        username: u
        creds: {via: user_credentials, rows: []}
        more: {via: user_credentials.nope, rows: []}
        again: {via: user_credentials.user_id, tenant: business_units/default, rows: [{user_id: x, tenant: business_units/default}]}
        gen: {via: user_credentials.user_id, generate: {count: 1, row: {}}}
        table: {via: user_credentials.user_id, table: x, rows: []}
`, tenants, tenantsSeed[len("kind: reference\n")+1:]),
			want: []string{
				"seedfile: seeds/ref.yaml:3:16: generate is only for fixtures",
				"seedfile: fixtures/a.yaml:3:23: count takes a positive integer",
				"seedfile: fixtures/a.yaml:5:15: generate is a mapping (count, row)",
				`seedfile: fixtures/a.yaml:7:26: unknown key "size" (count, row)`,
				"seedfile: fixtures/a.yaml:7:16: generate has no row mapping",
				"seedfile: fixtures/a.yaml:9:41: generated rows cannot have child rows",
				`seedfile: fixtures/a.yaml:16:22: via is <child table>.<column>, not "user_credentials"`,
				"seedfile: fixtures/a.yaml:17:21: unknown column user_credentials.nope",
				"seedfile: fixtures/a.yaml:18:17: child rows take their parent's tenant",
				"seedfile: fixtures/a.yaml:18:100: child rows take their parent's tenant",
				"seedfile: fixtures/a.yaml:18:88: user_credentials.user_id is filled with the parent row's ID",
				"seedfile: fixtures/a.yaml:19:57: child rows cannot be generated",
				"seedfile: fixtures/a.yaml:20:48: child rows name their table in via",
			}},
		{name: "keys", seeds: files(tenants, tenantsSeed, "a.yaml", `
perTenant: true
tenant: organizations/trenova-logistics
tables:
  - table: roles
    tenant: organizations/trenova-logistics
    rows:
      - {key: admin, name: A, kind: Member, tenant: organizations/trenova-logistics}
`, "b.yaml", `
tables:
  - table: role_assignments
    tenant: organizations/trenova-logistics
    rows:
      - {role_id: !ref roles/admin, user_id: !ref users/x}
  - table: users
    tenant: business_units/default
    rows:
      - {key: x, name: X, username: x}
      - {key: x, name: Y, username: y}
`),
			want: []string{
				"seedfile: seeds/a.yaml:2:9: a perTenant seed writes every tenant's rows; it cannot name a tenant",
				"seedfile: seeds/a.yaml:4:5: a perTenant seed writes every tenant's rows; its blocks cannot name tenants",
				"seedfile: seeds/a.yaml:7:45: a perTenant seed writes every tenant's rows; its rows cannot name a tenant",
				"seedfile: seeds/b.yaml:10:10: key users/x is already declared at seeds/b.yaml:9:10",
				"seedfile: seeds/b.yaml:5:19: !ref roles/admin: roles/admin is written for each tenant by a " +
					"perTenant seed; only perTenant seeds name it",
			}},
		{name: "file rows", fixtures: files("a.yaml", `
tables:
  - table: plants
    rows: !csv data/bad.csv
  - table: plants
    rows: !csv data/empty.csv
  - table: plants
    rows: !csv data/dup.csv
  - table: plants
    rows: !json data/bad.json
  - table: plants
    rows: !json data/notarray.json
`, "data/bad.csv", "code,name\nA,\"x\n", "data/empty.csv", "", "data/dup.csv", "code,code\n",
			"data/bad.json", "[\n  {\"code\": }\n]", "data/notarray.json", "\n\n{\"code\": 1}"),
			want: []string{
				"seedfile: fixtures/data/bad.csv:2:6: extraneous or missing \" in quoted-field",
				"seedfile: fixtures/data/empty.csv:1:1: the file has no header",
				"seedfile: fixtures/data/dup.csv:1:1: header column 2 is empty or repeated",
				"seedfile: fixtures/data/bad.json:2:1: invalid character '}' looking for beginning of value",
				"seedfile: fixtures/data/notarray.json:1:1: the file must be a JSON array of objects, one per row",
			}},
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

func TestFlowRefsWithADatabase(t *testing.T) {
	identityCfg := config(t, files("tenants.yaml", tenantsSeed, "root.yaml", rootUser), nil)
	identity := mustLoad(t, identityCfg)
	app := config(t, files("plants.yaml", "tables:\n  - table: plants\n    rows:\n"+
		"      - {code: P1, name: !ref identity:users/root, note: x}\n      - [!ref identity:users/root]\n"), nil)
	app.Manifest = nil
	app.Peers = map[string]*seedfile.Set{"identity": identity}
	equal(t, "problems", loadErr(t, app), []string{"seedfile: seeds/plants.yaml:5:9: a row is a mapping of columns"})
}
