package seedfile_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

func TestSecretsStayOutOfErrors(t *testing.T) {
	cases := []struct {
		name, row, secret, want string
	}{
		{"an environment value", `{name: A, username: a, born: !env KEEL_SEEDFILE_SECRET}`, "s3cret-not-a-date",
			"seed: users: seedfile: fixtures/users.yaml:2:5: write users (the values of born are not shown): " +
				`ERROR: invalid input syntax for type date: "[redacted]" (SQLSTATE 22007)`},
		{"a hash", `{name: A, username: a, born: !hash argon2id harbor-lantern}`, "$argon2id$",
			"seed: users: seedfile: fixtures/users.yaml:2:5: write users (the values of born are not shown): " +
				`ERROR: invalid input syntax for type date: "[redacted]" (SQLSTATE 22007)`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("KEEL_SEEDFILE_SECRET", "s3cret-not-a-date")
			db := newDB(t)
			s := mustLoad(t, config(t, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:],
				"users.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows: [`+c.row+`]
`)))
			apply(t, db, mustLoad(t, config(t, nil, files("tenants.yaml",
				tenantsSeed[len("kind: reference\n")+1:]))), seed.Options{})
			err := applyErr(t, db, s)
			if err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
			if code := keel.Code(err); code != "22007" {
				t.Fatalf("SQLSTATE %q", code)
			}
			equal(t, "the recorded failure", query(t, db,
				`SELECT strpos(error, $1) = 0 AND error <> '' FROM keel_seed_runs WHERE name = 'users'`, c.secret),
				[]string{"true"})
		})
	}
}

func TestContractFailuresHideValues(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed), nil)
	effectsConfig(&cfg)
	cfg.Effects = cfg.Effects[:1]
	cfg.Contracts = files("app.organization.changed.v1.json", strings.Replace(orgChanged,
		`"name": {"type": "string"}`, `"name": {"type": "string", "pattern": "^(sample|Trenova Transportation)$"}`, 1))
	cfg.Effects[0].Emit.Payload = json.RawMessage(orgPayload)
	err := applyErr(t, db, mustLoad(t, cfg))
	want := "seed: tenants: seedfile: seeds/tenants.yaml:10:10: organizations/trenova-logistics: event " +
		"app.organization.changed.v1 does not match its contract: jsonschema validation failed with " +
		"'keel-contract:///app.organization.changed.v1.json#'\n- at '/data/name': pattern"
	if err.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", err, want)
	}
}
