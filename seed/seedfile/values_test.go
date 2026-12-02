package seedfile_test

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

func TestValues(t *testing.T) {
	db := newDB(t)
	t.Setenv("KEEL_SEEDFILE_TEST_EMAIL", "env@example.com")
	start := time.Now().Unix()
	s := mustLoad(t, config(t, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:], "values.yaml", `
tables:
  - table: users
    tenant: business_units/default
    rows:
      - key: a
        name: !now
        username: a
        email: !env KEEL_SEEDFILE_TEST_EMAIL
        born: !date 2026-03-01
        seen_at: !date 2026-03-01T10:30:00+02:00
      - key: b
        name: "007"
        username: !include data/name.yaml
        seen_at: !ago 1w2d
  - table: loads
    tenant: organizations/trenova-logistics
    rows:
      - pro_number: !seq pro 1000
        customer: !fake company
        email: !fake email
        weight: !fake int 10 20
        state_id: !lookup us_states abbreviation=TX
        picked_up_at: !ago 36h
      - pro_number: !seq pro 5
        customer: !json data/customer.json
        picked_up_at: !in 90m
  - table: roles
    tenant: organizations/trenova-logistics
    rows:
      - name: Tagged
        kind: Member
        tags: [one, 2, true]
        meta: {nested: {at: !date 2026-01-02}, list: [!ref business_units/default, null, 1.5e3]}
`, "data/name.yaml", "included\n", "data/customer.json", `"Acme \"Freight\""`)))
	apply(t, db, s, seed.Options{})
	end := time.Now().Unix()
	users := query(t, db, `SELECT username, name, email, born::text, seen_at AT TIME ZONE 'UTC' FROM users ORDER BY username`)
	if len(users) != 2 {
		t.Fatalf("users %v", users)
	}
	a := strings.Split(users[0], "|")
	if n, err := strconv.ParseInt(a[1], 10, 64); err == nil {
		t.Fatalf("!now in a text column is %q, want RFC 3339 text", a[1])
	} else if at, err := time.Parse(time.RFC3339Nano, a[1]); err != nil || at.Unix() < start || at.Unix() > end {
		t.Fatalf("!now in a text column is %q (%v, %d)", a[1], err, n)
	}
	equal(t, "user a", a[2:], []string{"env@example.com", "2026-03-01", "2026-03-01 08:30:00 +0000 UTC"})
	equal(t, "user b", query(t, db, `SELECT name, username, email IS NULL,
		abs(extract(epoch FROM seen_at) - extract(epoch FROM now() - interval '9 days')) < 60 FROM users WHERE username <> 'a'`),
		[]string{"007|included|true|true"})
	loads := query(t, db, `SELECT pro_number, customer, email, weight, state_id, picked_up_at FROM loads ORDER BY pro_number`)
	l0, l1 := strings.Split(loads[0], "|"), strings.Split(loads[1], "|")
	equal(t, "pro numbers", []string{l0[0], l1[0]}, []string{"1000", "1001"})
	if l0[1] == "" || !strings.Contains(l0[2], "@example.") || l0[3] < "10" || l0[3] > "20" || l0[4] != "2" {
		t.Fatalf("load 0 %v", l0)
	}
	picked, _ := strconv.ParseInt(l0[5], 10, 64)
	if d := start - 36*3600 - picked; d > 1 || d < -int64(end-start)-1 {
		t.Fatalf("!ago 36h in a bigint column is %d, want about %d", picked, start-36*3600)
	}
	if l1[1] != `Acme "Freight"` {
		t.Fatalf("!json customer %q", l1[1])
	}
	in, _ := strconv.ParseInt(l1[5], 10, 64)
	if d := in - (start + 90*60); d < -1 || d > end-start+1 {
		t.Fatalf("!in 90m is %d", in)
	}
	equal(t, "role", query(t, db, `SELECT tags::text, meta::text FROM roles`), []string{
		`{one,2,true}|{"list": ["` + keel.DerivedID("bu_", "business_units/default") +
			`", null, 1500], "nested": {"at": "2026-01-02"}}`})

}

func TestFakeIsDeterministic(t *testing.T) {
	src := `
tables:
  - table: loads
    tenant: organizations/trenova-logistics
    generate:
      count: 3
      row: {pro_number: !seq pro, customer: !fake name, email: !fake email, weight: !fake int 1 1000000}
`
	var runs [2][]string
	for i := range runs {
		db := newDB(t)
		s := mustLoad(t, config(t, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:], "f.yaml", src)))
		apply(t, db, s, seed.Options{})
		runs[i] = query(t, db, `SELECT id, pro_number, customer, email, weight FROM loads ORDER BY pro_number`)
	}
	equal(t, "second database", runs[1], runs[0])
	if len(runs[0]) != 3 || runs[0][0] == runs[0][1] {
		t.Fatalf("generated %v", runs[0])
	}
	if !strings.HasPrefix(runs[0][0], keel.DerivedID("lod_", "loads/f#0#0")+"|1|") {
		t.Fatalf("first generated row %s", runs[0][0])
	}
}

func TestRunTimeValueErrors(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"env", "tables:\n  - table: plants\n    rows: [{code: a, name: !env KEEL_SEEDFILE_UNSET_VARIABLE}]\n",
			"seed: f: seedfile: fixtures/f.yaml:3:28: environment variable KEEL_SEEDFILE_UNSET_VARIABLE is not set"},
		{"lookup", "tables:\n  - table: plants\n    rows: [{code: a, name: !lookup us_states abbreviation=ZZ}]\n",
			`seed: f: seedfile: fixtures/f.yaml:3:28: no us_states row has abbreviation = "ZZ"`},
		{"cast", "tables:\n  - table: loads\n    tenant: organizations/trenova-logistics\n" +
			"    rows: [{pro_number: twelve, customer: c}]\n",
			`seed: f: seedfile: fixtures/f.yaml:2:5: write loads: ERROR: invalid input syntax for type bigint: "twelve" (SQLSTATE 22P02)`},
		{"conflict", "tables:\n  - table: users\n    tenant: business_units/default\n" +
			"    rows: [{key: a, name: A, username: same}, {key: b, name: B, username: same}]\n",
			`seed: f: seedfile: fixtures/f.yaml:2:5: write users: keel: unique violation of uq_users_username on users`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := newDB(t)
			s := mustLoad(t, config(t, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:], "f.yaml", c.src)))
			if err := applyErr(t, db, s); err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
		})
	}
}

func TestLookupFindsOneRow(t *testing.T) {
	db := newDB(t)
	if _, err := keel.Exec(context.Background(), db, `CREATE TABLE codes (id int PRIMARY KEY, code text)`); err != nil {
		t.Fatal(err)
	}
	if _, err := keel.Exec(context.Background(), db, `INSERT INTO codes VALUES (1, 'x'), (2, 'x')`); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, nil, files("f.yaml", "tables:\n  - table: plants\n    rows: [{code: a, name: !lookup codes code=x}]\n"))
	cfg.Manifest = nil
	err := applyErr(t, db, mustLoad(t, cfg))
	if want := `seed: f: seedfile: fixtures/f.yaml:3:28: !lookup: more than one codes row has code = "x"`; err.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", err, want)
	}
}

func TestFakeIntRefusesARangeTooWide(t *testing.T) {
	got := loadErr(t, config(t, nil, files("tenants.yaml", tenantsSeed[len("kind: reference\n")+1:], "a.yaml", `
tables:
  - table: loads
    tenant: organizations/trenova-logistics
    rows: [{pro_number: !fake int 0 9223372036854775807, customer: A}]
`)))
	equal(t, "problems", got, []string{
		`seedfile: fixtures/a.yaml:4:25: !fake int takes <min> <max>, not "int 0 9223372036854775807"`})
}
