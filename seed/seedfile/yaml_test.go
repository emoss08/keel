package seedfile_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
)

func TestYAMLConstructsLoad(t *testing.T) {
	db := newDB(t)
	cfg := config(t, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:], "plants.yaml", `
kind: ""
description: !!str Plants
perTenant: false
after: tenants
tables:
  - table: plants
    rows: !csv data/plants.csv
  - table: plants
    rows: !json data/plants.json
  - table: plants
    rows:
      - &base {code: A1, name: Anchored}
      - <<: *base
        code: A2
      - <<: [*base, {name: Listed, active: false}]
        code: A3
      - code: B1
        name: |
          Block
  - table: users
    rows: !csv data/users.csv
  - table: users
    tenant: business_units/default
    generate:
      count: 2
      row:
        key: !seq user
        tenant: business_units/default
        name: !fake name
        username: !fake email
`, "data/plants.csv", "\ufeffcode, name ,key\nC1,From CSV,c1\nC2,Two,c2\n",
		"data/users.csv", "key,name,username,email,tenant\nu1,U,u1,,business_units/default\n",
		"data/plants.json", "[\n  {\"code\": \"J1\", \"name\": \"From JSON\", \"active\": false},\n\n  {\"code\": \"J2\", \"name\": \"Two\"}\n]\n"))
	cfg.FixturesDir = ""
	s := mustLoad(t, cfg)
	apply(t, db, s, seed.Options{})
	equal(t, "plants", query(t, db, `SELECT code, coalesce(name, '-'), active FROM plants ORDER BY code`), []string{
		"A1|Anchored|true", "A2|Anchored|true", "A3|Anchored|false", "B1|Block\n|true", "C1|From CSV|true", "C2|Two|true",
		"J1|From JSON|false", "J2|Two|true",
	})
	if id, ok := s.Key("plants", "c1"); !ok || id != "C1" {
		t.Fatalf("Key(plants, c1) = %q, %v", id, ok)
	}
	bare := config(t, nil, files("p.yaml", "tables:\n  - table: plants\n    rows: [{key: p, code: P, name: P}]\n"))
	bare.Manifest = nil
	if id, ok := mustLoad(t, bare).Key("plants", "p"); ok {
		t.Fatalf("Key found %q without an id column", id)
	}
	equal(t, "an empty cell is NULL", query(t, db, `SELECT email IS NULL FROM users WHERE username = 'u1'`),
		[]string{"true"})
	equal(t, "generated users", query(t, db, `SELECT id FROM users WHERE username <> 'u1' ORDER BY id`),
		sortedBy(keel.DerivedID("usr_", "users/1"), keel.DerivedID("usr_", "users/2"),
			keel.DerivedID("usr_", "users/1"), keel.DerivedID("usr_", "users/2")))
}

func TestYAMLRefuses(t *testing.T) {
	cases := []loadCase{
		{name: "aliases and merges", fixtures: files("a.yaml", `
tables:
  - table: plants
    rows:
      - code: *nope
      - <<: 5
        code: x
`), want: []string{"seedfile: fixtures/a.yaml:4:15: alias *nope names no anchor before it"}},
		{name: "merge of a scalar", fixtures: files("a.yaml", "x: &s 5\ntables:\n  - <<: *s\n"),
			want: []string{"seedfile: fixtures/a.yaml:3:5: << merges a mapping or a list of mappings"}},
		{name: "values", fixtures: files("a.yaml", `
description: [1]
tables:
  - table: plants
    via: plants.code
    rows: []
  - table: roles
    forEach: [nope, organizations]
    rows: []
  - table: plants
    rows: !csv
  - table: plants
    generate: {row: {code: x}}
  - table: plants
    rows:
      - code: &a 1
        name: {x: 1}
      - {}
`), want: []string{
			"seedfile: fixtures/a.yaml:1:14: description takes a string",
			"seedfile: fixtures/a.yaml:4:5: via is only for child rows, nested under a row",
			`seedfile: fixtures/a.yaml:7:15: "nope" is not a tenant ref ([database:]table/key)`,
			`seedfile: fixtures/a.yaml:7:21: "organizations" is not a tenant ref ([database:]table/key)`,
			"seedfile: fixtures/a.yaml:10:11: the path is empty",
			"seedfile: fixtures/a.yaml:12:16: generate has no count",
		}},
		{name: "files", fixtures: fstest.MapFS{
			"dir.yaml/x": {Data: []byte("x")},
			"a.yaml": {Data: []byte("tables:\n  - !include sub\n  - table: plants\n    rows: !csv d.csv\n" +
				"  - table: plants\n    rows: !csv q.csv\n  - table: plants\n    rows: !json j1.json\n" +
				"  - table: plants\n    rows: !json j2.json\n  - table: plants\n    rows: !json j3.json\n" +
				"  - table: plants\n    rows: !json j4.json\n")},
			"link.yaml":   {Data: []byte("gone.yaml"), Mode: fs.ModeSymlink},
			"sub/x":       {Data: []byte("x")},
			"d.csv":       {Data: []byte("code,name\nA\n")},
			"q.csv":       {Data: []byte("\"code\n")},
			"j1.json":     {Data: []byte("[1]")},
			"j2.json":     {Data: []byte("[{\"code\": \"x\"}")},
			"j3.json":     {Data: []byte("[] []")},
			"j4.json":     {Data: []byte("[{\"code\": \"x\"},\n {\"code\": }]")},
			"j5.json":     {Data: []byte("[{\"code\": \"x\"}}")},
			"b.yaml":      {Data: []byte("tables:\n  - !include broken.yaml\n  - table: plants\n    rows: !json j5.json\n")},
			"broken.yaml": {Data: []byte("a: [\n")},
			"c.yaml": {Data: []byte("tables:\n  - table: roles\n    tenant: organizations/trenova-logistics\n" +
				"    rows:\n      - name: A\n        kind: Member\n        x: {via: role_assignments.role_id, rows: []}\n" +
				"      - name: B\n        kind: Member\n        x: {via: users.id, rows: []}\n" +
				"        y: {via: nope.id, rows: []}\n        1: one\n")},
			"d.yaml": {Data: []byte("tables: []\ndescription: !now")},
		}, want: []string{
			"seedfile: fixtures/a.yaml:2:5: read fixtures/sub: invalid argument",
			"seedfile: fixtures/d.csv:2:1: wrong number of fields",
			`seedfile: fixtures/q.csv:1:7: extraneous or missing " in quoted-field`,
			"seedfile: fixtures/j1.json:1:1: a row must be a JSON object, not number",
			"seedfile: fixtures/j2.json:1:1: unexpected end of JSON input",
			"seedfile: fixtures/j3.json:1:1: the file holds more than the array",
			"seedfile: fixtures/j4.json:2:1: invalid character '}' looking for beginning of value",
			"seedfile: fixtures/broken.yaml:1:4: sequence end token ']' not found",
			"seedfile: fixtures/j5.json:1:1: the array does not end: invalid character '}' after array element",
			"seedfile: fixtures/c.yaml:12:9: unknown column roles.1",
			"seedfile: fixtures/c.yaml:10:18: child rows under x go to role_assignments.role_id elsewhere in the block",
			"seedfile: fixtures/c.yaml:11:13: unknown table nope",
			"seedfile: fixtures/d.yaml:2:14: description takes a string",
			"seedfile: fixtures/link.yaml: file does not exist",
			"seedfile: fixtures/c.yaml:3:13: tenant organizations/trenova-logistics: no seed declares " +
				"organizations/trenova-logistics",
		}},
		{name: "directory", cfg: func(cfg *seedfile.Config) {
			cfg.Seeds = os.DirFS(filepath.Join(t.TempDir(), "missing"))
		}, want: []string{"seedfile: seeds: list the seed files: no such file or directory"}},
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
