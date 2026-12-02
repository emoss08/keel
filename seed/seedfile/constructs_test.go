package seedfile_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
)

const fixtureTenants = "tenants.yaml"

// fixtureTenantsSeed is tenantsSeed as a fixture.
var fixtureTenantsSeed = tenantsSeed[len("kind: reference\n")+1:]

func TestGenerators(t *testing.T) {
	src := `
tables:
  - table: plants
    rows:
      - {key: p1, code: P1, name: "quote \" back \\ cr \r tab \t bell \u0007 end"}
      - {key: p2, code: P2, name: Two}
  - table: plants
    generate:
      count: 4
      row:
        code: !seq g 10
        name: !pick plants/*
  - table: devices
    rows:
      - {key: d1, name: !fake firstName}
      - {key: d2, name: !fake lastName}
      - {name: !fake phone}
      - {name: !fake street}
      - {name: !fake city}
      - {name: !fake state}
      - {name: !fake postalCode}
      - {name: !fake word}
      - {name: !fake sentence}
      - {name: !pick plants/*}
      - {name: !ref plants/p1}
  - table: users
    tenant: business_units/default
    generate:
      count: 2
      row:
        name: !hash argon2id secret
        username: !seq user
        born: !date 2026-02-03
        seen_at: !ago 1.5d
`
	var runs [2][]string
	for i := range runs {
		db := newDB(t)
		s := mustLoad(t, config(t, nil, files(fixtureTenants, fixtureTenantsSeed, "g.yaml", src, "h.yaml", `
tables:
  - table: notes
    rows: [{body: !pick plants/*}, {body: !pick devices/*}]
`)))
		apply(t, db, s, seed.Options{})
		runs[i] = query(t, db, `SELECT 'plants', code, name FROM plants UNION ALL SELECT 'devices', id::text, name
			FROM devices UNION ALL SELECT 'users', id, name FROM users UNION ALL SELECT 'notes', '', body FROM notes
			ORDER BY 1, 2, 3`)
	}
	equal(t, "a second database", runs[1], runs[0])
	db := newDB(t)
	s := mustLoad(t, config(t, nil, files(fixtureTenants, fixtureTenantsSeed, "g.yaml", src)))
	apply(t, db, s, seed.Options{})
	equal(t, "escaped text", query(t, db, `SELECT name FROM plants WHERE code = 'P1'`),
		[]string{"quote \" back \\ cr \r tab \t bell \a end"})
	equal(t, "picked plants", query(t, db, `SELECT count(*) FROM plants WHERE code LIKE '1_'
		AND name IN ('P1', 'P2')`), []string{"4"})
	d1, ok := s.Key("devices", "d1")
	if !ok || len(d1) != 36 || d1[14] != '8' {
		t.Fatalf("a uuid column's derived ID is %q, want a UUIDv8", d1)
	}
	equal(t, "uuid ID", query(t, db, `SELECT count(*) FROM devices WHERE id = $1`, d1), []string{"1"})
	equal(t, "fake values", query(t, db, `SELECT count(*) FROM devices WHERE name <> ''`), []string{"11"})
	equal(t, "phone", query(t, db, `SELECT count(*) FROM devices WHERE name ~ '^\+1-555-[0-9]{3}-[0-9]{4}$'`),
		[]string{"1"})
	equal(t, "hashes differ per row", query(t, db, `SELECT count(DISTINCT name), bool_and(name LIKE '$argon2id$%')
		FROM users`), []string{"2|true"})
	equal(t, "dates", query(t, db, `SELECT DISTINCT born::date::text, abs(extract(epoch FROM now() - seen_at) - 129600)
		< 60 FROM users`), []string{"2026-02-03|true"})
}

func TestChunkBoundaries(t *testing.T) {
	for _, n := range []int{5000, 5001} {
		t.Run(strconv.Itoa(n), func(t *testing.T) {
			db := newDB(t)
			src := "kind: reference\ntables:\n  - table: plants\n    rows: !csv plants.csv\n"
			var csv strings.Builder
			csv.WriteString("code,name\n")
			for i := range n {
				csv.WriteString("P" + strconv.Itoa(i) + ",Plant " + strconv.Itoa(i) + "\n")
			}
			cfg := config(t, files("p.yaml", src, "plants.csv", csv.String()), nil)
			rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
			if r := result(t, rep, "p"); r.Inserted != int64(n) {
				t.Fatalf("inserted %+v", r)
			}
			rep = apply(t, db, mustLoad(t, cfg), seed.Options{Force: true})
			if r := result(t, rep, "p"); r.Inserted+r.Updated+r.Deleted != 0 {
				t.Fatalf("a second run changed %+v", r)
			}
			equal(t, "owned", query(t, db, `SELECT count(*) FROM keel_seed_rows`), []string{strconv.Itoa(n)})
			cfg.Seeds = files("p.yaml", "kind: reference\ntables:\n  - table: plants\n    rows: []\n")
			rep = apply(t, db, mustLoad(t, cfg), seed.Options{})
			if r := result(t, rep, "p"); r.Deleted != int64(n) {
				t.Fatalf("own with zero rows %+v", r)
			}
			equal(t, "plants", query(t, db, `SELECT count(*) FROM plants`), []string{"0"})
			faulty := faultyDB(t, "MERGE INTO", 0, -1)
			cfg.Seeds = files("p.yaml", src, "plants.csv", csv.String())
			if err := applyErr(t, faulty, mustLoad(t, cfg)); !strings.Contains(err.Error(), "write plants: timeout") {
				t.Fatal(err)
			}
		})
	}
}

func TestPerTenantWithoutTenants(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("roles.yaml", "perTenant: true\ntables:\n  - table: roles\n    rows: [{key: a, name: A, kind: Member}]\n"), nil)
	rep := apply(t, db, mustLoad(t, cfg), seed.Options{})
	if r := result(t, rep, "roles"); r.Tenants != 0 || r.Inserted != 0 {
		t.Fatalf("roles %+v", r)
	}
}

func TestInsertRefusesAnExistingRow(t *testing.T) {
	db := newDB(t)
	cfg := config(t, nil, files("p.yaml", "tables:\n  - table: plants\n    rows: [{code: P1, name: One}]\n"))
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	cfg.Fixtures = files("p.yaml", "tables:\n  - table: plants\n    rows: [{code: P1, name: Uno}]\n")
	_, err := mustLoad(t, cfg).Registry().Apply(context.Background(), db, seed.Options{Environment: seed.Development,
		Force: true})
	if want := "seed: p: seedfile: fixtures/p.yaml:3:13: plants/p#0.0 already exists in plants (sync: insert; " +
		"use upsert or own to update it)"; err.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", err, want)
	}
}

func TestRunTimeRefusals(t *testing.T) {
	cases := []struct {
		name, src string
		edit      func(*seedfile.Config)
		want      string
	}{
		{"a generated key", "tables:\n  - table: plants\n    generate: {count: 1, row: {key: !env KEEL_SEEDFILE_NOPE, code: x, name: y}}\n",
			nil, "seed: f: seedfile: fixtures/f.yaml:3:37: environment variable KEEL_SEEDFILE_NOPE is not set"},
		{"an array", "tables:\n  - table: roles\n    tenant: organizations/trenova-logistics\n    rows:\n" +
			"      - {name: A, kind: Member, tags: [!env KEEL_SEEDFILE_NOPE]}\n",
			nil, "seed: f: seedfile: fixtures/f.yaml:5:40: environment variable KEEL_SEEDFILE_NOPE is not set"},
		{"an object", "tables:\n  - table: roles\n    tenant: organizations/trenova-logistics\n    rows:\n" +
			"      - {name: A, kind: Member, meta: {a: !env KEEL_SEEDFILE_NOPE}}\n",
			nil, "seed: f: seedfile: fixtures/f.yaml:5:43: environment variable KEEL_SEEDFILE_NOPE is not set"},
		{"an own key", "tables:\n  - table: plants\n    sync: own\n    rows: [{code: !env KEEL_SEEDFILE_NOPE, name: y}]\n",
			nil, "seed: f: seedfile: fixtures/f.yaml:4:19: environment variable KEEL_SEEDFILE_NOPE is not set"},
		{"a lookup table", "tables:\n  - table: plants\n    rows: [{code: a, name: !lookup codes code=x}]\n",
			noManifest,
			"seed: f: seedfile: fixtures/f.yaml:3:28: !lookup: table codes does not exist"},
		{"a lookup column", "tables:\n  - table: plants\n    rows: [{code: a, name: !lookup us_states nope=x}]\n",
			noManifest,
			"seed: f: seedfile: fixtures/f.yaml:3:28: !lookup: column us_states.nope does not exist"},
		{"a lookup without a key", "tables:\n  - table: plants\n    rows: [{code: a, name: !lookup notes body=x}]\n",
			nil, "seed: f: seedfile: fixtures/f.yaml:3:28: !lookup: notes has no one-column primary key to return"},
		{"on", "tables:\n  - table: plants\n    sync: upsert\n    on: [colour]\n    rows: [{code: a, name: b, colour: c}]\n",
			noManifest,
			"seed: f: seedfile: fixtures/f.yaml:4:9: on: column plants.colour does not exist"},
		{"no key", "tables:\n  - table: notes\n    sync: upsert\n    rows: [{body: b}]\n", nil,
			"seed: f: seedfile: fixtures/f.yaml:2:5: notes has no primary key: name the columns rows match on with on:"},
		{"a key not written", "tables:\n  - table: us_states\n    sync: upsert\n    rows: [{name: Nowhere}]\n",
			noManifest,
			"seed: f: seedfile: fixtures/f.yaml:4:13: the row does not write id, which us_states rows are matched on"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := newDB(t)
			cfg := config(t, nil, files(fixtureTenants, fixtureTenantsSeed, "f.yaml", c.src))
			if c.edit != nil {
				c.edit(&cfg)
				cfg.Fixtures = files("f.yaml", c.src)
			}
			if err := applyErr(t, db, mustLoad(t, cfg)); err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
		})
	}
}

// noManifest drops the manifest, so only the catalog checks the files.
func noManifest(cfg *seedfile.Config) { cfg.Manifest = nil }
