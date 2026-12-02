package project

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/keelcli"
	"github.com/emoss08/keel/migrate"
	"github.com/emoss08/keel/seed"
)

// adminDSN is the test server's DSN.
func adminDSN() string {
	if v := os.Getenv("KEEL_TEST_DSN"); v != "" {
		return v
	}
	return "postgres://keel:keel@localhost:55432/keel?sslmode=disable"
}

// testDatabase creates an empty database for one test and returns its DSN.
func testDatabase(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, adminDSN())
	if err != nil {
		if os.Getenv("KEEL_TEST_REQUIRE") != "" {
			t.Fatal(err)
		}
		t.Skipf("postgres unavailable: %v", err)
	}
	defer admin.Close(ctx)
	b := make([]byte, 5)
	rand.Read(b)
	name := "keel_project_" + hex.EncodeToString(b)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		a, err := pgx.Connect(context.Background(), adminDSN())
		if err == nil {
			a.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			a.Close(context.Background())
		}
	})
	u, err := url.Parse(adminDSN())
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func TestApp(t *testing.T) {
	dsn := testDatabase(t)
	dir := write(t, map[string]string{
		"migrations/20260101000000_orgs.sql": "CREATE TABLE orgs (id text NOT NULL, business_unit_id text NOT NULL, name text NOT NULL, PRIMARY KEY (id, business_unit_id));\n" +
			"INSERT INTO orgs VALUES ('o2', 'b1', 'Two'), ('o1', 'b1', 'One');\nSELECT 1;",
		FileName: `version: 1
databases:
  app:
    url: ${DSN}
    environment: ${ENV:-staging}
    migrations: [{name: core, path: migrations}]
    after: ["SELECT 1"]
    ensure: ["SELECT 2"]
    lockTimeout: 3s
    retries: 2
    migrationsSchema: meta
    stamp: gen/version_gen.go
    dump: pg_dump -x
    parallel: 2
    extensions: [plpgsql]
    tenants:
      columns: [organization_id, business_unit_id]
      list: SELECT id, business_unit_id, name FROM orgs ORDER BY id
    lint: {requireAfter: true, rerunSafeIndexes: true, tenantPolicies: true}
`,
	})
	p, err := load(filepath.Join(dir, FileName), env{"DSN": dsn}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	db, err := p.Database("app")
	if err != nil {
		t.Fatal(err)
	}
	a, err := App(p, db)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := a.Config()
	if err != nil || cfg.DSN != dsn || !slices.Equal(cfg.TenantColumns, []string{"organization_id", "business_unit_id"}) || !cfg.SkipEnums {
		t.Fatalf("config %+v %v", cfg, err)
	}
	wantOpts := migrate.Options{Schema: "meta", LockTimeout: 3e9, Retries: 2, After: []string{"SELECT 1"}, Ensure: []string{"SELECT 2"}}
	if a.Name != "keel" || a.Environment != seed.Staging || a.Parallel != 2 || a.Seeds != nil ||
		a.Stamp != filepath.Join(p.Dir, "gen", "version_gen.go") || strings.Join(a.Dump, " ") != "pg_dump -x" ||
		!slices.Equal(a.Extensions, []string{"plpgsql"}) || a.Migrate.Schema != wantOpts.Schema ||
		a.Migrate.LockTimeout != wantOpts.LockTimeout || a.Migrate.Retries != 2 || a.Migrate.AllowOutOfOrder ||
		!slices.Equal(a.Migrate.After, wantOpts.After) || !slices.Equal(a.Migrate.Ensure, wantOpts.Ensure) {
		t.Fatalf("app %+v", a)
	}
	if len(a.Dirs) != 1 || a.Dirs[0] != (migrate.Dir{Name: "core", Path: filepath.Join(p.Dir, "migrations")}) {
		t.Fatalf("dirs %+v", a.Dirs)
	}
	var rules []string
	for _, r := range a.Lint {
		rules = append(rules, r.Name)
	}
	if got := strings.Join(rules, ","); got != "after-automatic,notx-idempotent,tenant-rls" {
		t.Fatalf("lint rules %s", got)
	}
	ms, err := migrate.Sources(migrate.Source{Name: "core", FS: os.DirFS(a.Dirs[0].Path)}).Migrations()
	if err != nil {
		t.Fatal(err)
	}
	findings := migrate.Lint(ms, a.Lint...)
	if len(findings) != 2 || findings[0].Rule != "tenant-rls" || findings[1].Rule != "after-automatic" {
		t.Fatalf("findings %+v", findings)
	}

	var out, errOut bytes.Buffer
	if code := a.Run(t.Context(), []string{"up", "-plain"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("up: exit %d\n%s%s", code, out.String(), errOut.String())
	}
	kdb, err := keel.Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer kdb.Close()
	if mark, err := seed.Environment(t.Context(), kdb); err != nil || mark != seed.Staging {
		t.Fatalf("up marked %q %v", mark, err)
	}
	var tenants []seed.Tenant
	for tn, err := range a.Tenants(t.Context(), kdb) {
		if err != nil {
			t.Fatal(err)
		}
		tenants = append(tenants, tn)
	}
	if len(tenants) != 2 || tenants[0].Key != "o1/b1" || tenants[0].Name != "One" ||
		!slices.Equal(tenants[1].Values, []string{"o2", "b1"}) || tenants[1].Key != "o2/b1" {
		t.Fatalf("tenants %+v", tenants)
	}
	for range a.Tenants(t.Context(), kdb) {
		break
	}
	var listed []string
	for tn, err := range db.ListTenants()(t.Context(), kdb) {
		if err != nil {
			t.Fatal(err)
		}
		listed = append(listed, tn.Key)
	}
	if !slices.Equal(listed, []string{"o1/b1", "o2/b1"}) {
		t.Fatalf("ListTenants %v", listed)
	}
	if (&Database{}).ListTenants() != nil {
		t.Fatal("a database without tenants.list has a lister")
	}
	for _, c := range []struct{ list, want string }{
		{"SELECT id, name FROM orgs", "project: list tenants: it returns 2 columns; want the 2 tenant columns, then a name"},
		{"SELECT id, NULL::text, name FROM orgs", "project: list tenants: can't scan into dest[1]"},
		{"SELECT nope FROM orgs", `project: list tenants: ERROR: column "nope" does not exist`},
	} {
		for _, err := range tenantLister(c.list, 2)(t.Context(), kdb) {
			if err == nil || !strings.HasPrefix(err.Error(), c.want) {
				t.Fatalf("%s: %v", c.list, err)
			}
		}
	}

	bad, err := load(filepath.Join(dir, FileName), env{"DSN": dsn, "ENV": "moon"}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	badDB, err := bad.Database("app")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := App(bad, badDB); err == nil || !strings.Contains(err.Error(), `"moon" is not an environment`) {
		t.Fatalf("bad environment: %v", err)
	}
	unset, err := load(filepath.Join(dir, FileName), env{}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	unsetDB, err := unset.Database("app")
	if err != nil {
		t.Fatal(err)
	}
	a, err = App(unset, unsetDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Config(); !errors.Is(err, keelcli.ErrNoDatabase) || !strings.Contains(err.Error(), "${DSN} is not set") {
		t.Fatalf("unset url: %v", err)
	}
	out.Reset()
	errOut.Reset()
	if code := a.Run(t.Context(), []string{"migrate", "lint", "-plain"}, strings.NewReader(""), &out, &errOut); code != keelcli.ExitProblems ||
		!strings.Contains(out.String(), "tenant-rls") {
		t.Fatalf("lint without a database: exit %d\n%s%s", code, out.String(), errOut.String())
	}
}
