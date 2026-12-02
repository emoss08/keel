package seedfile_test

import (
	"context"
	"testing"

	"github.com/emoss08/keel/seed"
)

const faultFixture = `
tables:
  - table: plants
    rows:
      - {code: P1, name: !lookup us_states abbreviation=CA}
`

func TestDatabaseFailures(t *testing.T) {
	cases := []struct{ name, fragment, seeds, fixtures, want string }{
		{"catalog", "format_type(a.atttypid", "", faultFixture,
			"seed: f: seedfile: read the catalog: timeout: context already done: context canceled"},
		{"lookup", "= ANY($1::text[]::", "", faultFixture,
			"seed: f: seedfile: fixtures/f.yaml:4:26: !lookup us_states: timeout: context already done: context canceled"},
		{"write", "MERGE INTO", "", faultFixture,
			"seed: f: seedfile: fixtures/f.yaml:2:5: write plants: timeout: context already done: context canceled"},
		{"owned tables", "array_agg(DISTINCT k.k", faultFixture[1:], "",
			"seed: f: seedfile: seeds/f.yaml:1:1: read the tables the seed owned rows of: timeout: context already done: context canceled"},
		{"own", "gone AS (DELETE", faultFixture[1:], "",
			"seed: f: seedfile: seeds/f.yaml:2:5: delete the plants rows the seed no longer lists: timeout: context already done: context canceled"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := faultyDB(t, c.fragment, 0, -1)
			var seeds, fixtures = files("f.yaml", c.seeds), files("f.yaml", c.fixtures)
			if c.seeds == "" {
				seeds = nil
			} else {
				fixtures = nil
			}
			_, err := mustLoad(t, config(t, seeds, fixtures)).Registry().Apply(context.Background(), db,
				seed.Options{Environment: seed.Development})
			if err == nil || err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
		})
	}
}

func TestCheckCatalogDatabaseFailures(t *testing.T) {
	cases := []struct {
		name, fragment string
		times          int64
		want           string
	}{
		{"catalog", "format_type(a.atttypid", -1, "seedfile: read the catalog: timeout: context already done: context canceled"},
		{"lookup", "= ANY($1::text[]::", -1, "seedfile: fixtures/f.yaml:4:26: !lookup us_states: timeout: context already done: context canceled"},
		{"values together", "SELECT count(*) FROM jsonb_to_recordset", 1,
			"seedfile: fixtures/f.yaml:2:5: plants: timeout: context already done: context canceled"},
		{"statement", "MERGE INTO", -1, "seedfile: fixtures/f.yaml:2:5: the plants statement does not prepare: " +
			"timeout: context already done: context canceled"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := faultyDB(t, c.fragment, 0, c.times)
			err := mustLoad(t, config(t, nil, files("f.yaml", faultFixture))).CheckCatalog(context.Background(), db)
			if err == nil || err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
		})
	}
}
