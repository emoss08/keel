package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// projectDir writes a project file over two databases, each with one migration, and returns its
// directory.
func projectDir(t *testing.T, appDSN, otherDSN string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, filepath.Join(dir, "app", "migrations", "20260101000000_items.sql"), "CREATE TABLE items (id int PRIMARY KEY);")
	write(t, filepath.Join(dir, "other", "migrations", "20260101000000_notes.sql"), "CREATE TABLE notes (id int PRIMARY KEY);")
	write(t, filepath.Join(dir, "dev", "app.env"), "APP_DSN="+appDSN+"\n")
	write(t, filepath.Join(dir, "keel.yaml"), `version: 1
databases:
  app:
    url: ${APP_DSN}
    envFile: dev/app.env
    environment: development
    migrations: [{name: app, path: app/migrations}]
  other:
    url: `+otherDSN+`
    environment: test
    migrations: [{name: other, path: other/migrations}]
`)
	return dir
}

func TestProjectMode(t *testing.T) {
	appDSN, otherDSN := database(t), database(t)
	dir := projectDir(t, appDSN, otherDSN)
	t.Chdir(filepath.Join(dir, "app", "migrations"))

	code, _, errOut := cli(t, "migrate", "status")
	if code != 2 || !strings.Contains(errOut, "has several databases (app, other): name one with -db, or run every one with -all") {
		t.Fatalf("no database chosen: exit %d %s", code, errOut)
	}
	contains(t, "up", ok(t, "-db", "app", "up", "-plain"), "done: 1 migration applied")
	contains(t, "status", ok(t, "migrate", "status", "-db=other"), "1 pending")

	out := ok(t, "up", "-all", "-plain")
	if !strings.HasPrefix(out, "== app ==\n") || !strings.Contains(out, "\n== other ==\n") || !strings.Contains(out, "done: 1 migration applied") {
		t.Fatalf("up -all:\n%s", out)
	}
	out = ok(t, "migrate", "status", "-all", "-json")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || lines[0] != `{"database":"app"}` || lines[2] != `{"database":"other"}` {
		t.Fatalf("status -all -json:\n%s", out)
	}
	out = ok(t, "seed", "status", "-all", "-plain")
	if out != "== app ==\napp has no seeds to run.\n\n== other ==\nother has no seeds to run.\n" {
		t.Fatalf("seed status -all without seeds:\n%s", out)
	}
	if out := ok(t, "seed", "check", "-all", "-plain"); out != "== app ==\napp has no seed files.\n\n== other ==\nother has no seed files.\n" {
		t.Fatalf("seed check -all without seeds:\n%s", out)
	}
	if out := ok(t, "-db", "app", "seed", "check", "-json"); out != "{\"database\":\"app\",\"seeds\":0,\"catalog\":false}\n" {
		t.Fatalf("seed check -json:\n%s", out)
	}
	if code, _, errOut := cli(t, "-db", "app", "seed", "check", "x"); code != 2 || !strings.Contains(errOut, "seed check takes no arguments") {
		t.Fatalf("seed check x: exit %d %s", code, errOut)
	}
	inv := filepath.Join(t.TempDir(), "seeds.md")
	ok(t, "-db", "app", "seed", "inventory", "-out", inv)
	if got := readFile(t, inv); got != "# Seeds\n\nWritten by keel seed inventory from keel.yaml; do not edit.\n\n## app\n\nNo seed files.\n\n## other\n\nNo seed files.\n" {
		t.Fatalf("inventory:\n%s", got)
	}
	for _, args := range [][]string{{"seed", "inventory"}, {"seed", "inventory", "-out", inv, "x"}} {
		if code, _, _ := cli(t, append([]string{"-db", "app"}, args...)...); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
	if code, _, errOut := cli(t, "-db", "app", "seed", "inventory", "-out", filepath.Join(inv, "x.md")); code != 1 || !strings.Contains(errOut, "keel: mkdir ") {
		t.Fatalf("inventory under a file: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "-db", "app", "seed", "inventory", "-check", "-out", filepath.Join(t.TempDir(), "none.md")); code != 3 || !strings.Contains(errOut, "is missing; run keel seed inventory") {
		t.Fatalf("missing inventory: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "-db", "app", "seed", "inventory", "-check", "-out", filepath.Dir(inv)); code != 1 || !strings.Contains(errOut, "is a directory") {
		t.Fatalf("inventory is a directory: exit %d %s", code, errOut)
	}
	for _, db := range []string{appDSN, otherDSN} {
		var mark string
		conn, err := pgx.Connect(t.Context(), db)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.QueryRow(t.Context(), "SELECT value FROM keel_meta WHERE key = 'environment'").Scan(&mark); err != nil {
			t.Fatal(err)
		}
		conn.Close(t.Context())
		if want := map[string]string{appDSN: "development", otherDSN: "test"}[db]; mark != want {
			t.Fatalf("%s marked %q, want %q", db, mark, want)
		}
	}

	for _, c := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"-all", "-db", "app", "up"}, 2, "keel: -all runs every database; drop -db app"},
		{[]string{"-db", "nope", "up"}, 2, `has no database "nope"; it has app, other`},
		{[]string{"-db"}, 2, "keel: flag needs an argument: -db"},
		{[]string{"-project", filepath.Join(dir, "missing"), "up"}, 2, "keel: -project: "},
		{[]string{"-db", "app", "migrate", "lint", "-all"}, 0, ""},
	} {
		code, _, errOut := cli(t, c.args...)
		if code != c.code || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d %s", c.args, code, errOut)
		}
	}

	elsewhere := t.TempDir()
	t.Chdir(elsewhere)
	if code, _, errOut := cli(t, "-db", "app", "up"); code != 2 || !strings.Contains(errOut, "there is no keel.yaml here or above; pass -project") {
		t.Fatalf("-db without a project: exit %d %s", code, errOut)
	}
	contains(t, "-project dir", ok(t, "-project", dir, "-db", "other", "migrate", "status", "-plain"), "1 applied")
	contains(t, "-project file", ok(t, "-project="+filepath.Join(dir, "keel.yaml"), "-db", "app", "migrate", "status", "-plain"), "1 applied")
	help := ok(t, "-project", dir, "help")
	contains(t, "help", help, "Databases come from", "this is app.", "logins", "seed check", "seed inventory", "gen")

	broken := t.TempDir()
	write(t, filepath.Join(broken, "keel.yaml"), "version: 9\n")
	t.Chdir(broken)
	if code, _, errOut := cli(t, "migrate", "status"); code != 1 || !strings.Contains(errOut, "version 9 is not supported") {
		t.Fatalf("broken project: exit %d %s", code, errOut)
	}
	contains(t, "version in a broken project", ok(t, "version"), "keel ")
	contains(t, "skill print in a broken project", ok(t, "skill", "print"), "name: keel")
	contains(t, "flags turn discovery off", ok(t, "migrate", "status", "-dsn", otherDSN, "-dir", "other="+filepath.Join(dir, "other", "migrations")), "1 applied")
}

func TestProjectEnvironmentMismatch(t *testing.T) {
	appDSN := database(t)
	dir := projectDir(t, appDSN, database(t))
	code, _, errOut := cli(t, "-project", dir, "-db", "app", "up", "-env", "production")
	if code != 2 || !strings.Contains(errOut, "up -env production: the application declares this database development") {
		t.Fatalf("-env contradicting the project file: exit %d %s", code, errOut)
	}
	ok(t, "up", "-dsn", appDSN, "-dir", filepath.Join(dir, "app", "migrations"), "-env", "production")
	code, _, errOut = cli(t, "-project", dir, "-db", "app", "up")
	if code == 0 || !strings.Contains(errOut, "production") {
		t.Fatalf("a database marked production took the development project: exit %d %s", code, errOut)
	}
}

func TestScan(t *testing.T) {
	for _, c := range []struct {
		args    []string
		command string
		all     bool
		rest    string
	}{
		{[]string{"-json", "seed", "plan", "-all", "--", "-all"}, "seed plan", true, "-json seed plan -- -all"},
		{[]string{"migrate", "lint", "-all"}, "migrate lint", false, "migrate lint -all"},
		{[]string{"-all=false", "up"}, "up", false, "up"},
		{[]string{"-dsn", "x", "up"}, "x", false, "-dsn x up"},
		{[]string{"--project", "p", "-db=a", "migrate", "-to", "1"}, "migrate", false, "migrate -to 1"},
		{nil, "", false, ""},
	} {
		inv, err := scan(c.args)
		if err != nil || inv.command != c.command || inv.all != c.all || strings.Join(inv.args, " ") != c.rest {
			t.Errorf("%v: %+v %v", c.args, inv, err)
		}
	}
}

// role is a unique role name for one test, dropped when it ends.
func role(t *testing.T, admin *pgx.Conn, prefix string) string {
	t.Helper()
	b := make([]byte, 4)
	rand.Read(b)
	name := prefix + hex.EncodeToString(b)
	t.Cleanup(func() {
		ctx := context.Background()
		a, err := pgx.Connect(ctx, adminDSN())
		if err == nil {
			a.Exec(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{name}.Sanitize())
			a.Close(ctx)
		}
	})
	return name
}

// loginDSN is dsn with user and password replaced.
func loginDSN(t *testing.T, dsn, user, password string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(user, password)
	return u.String()
}

// canLogIn reports whether user logs in with password.
func canLogIn(t *testing.T, dsn, user, password string) bool {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), loginDSN(t, dsn, user, password))
	if err != nil {
		return false
	}
	conn.Close(t.Context())
	return true
}

func TestLogins(t *testing.T) {
	dsn := database(t)
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	tenantRole, systemRole := role(t, admin, "keel_tenant_"), role(t, admin, "keel_system_")
	for _, r := range []string{tenantRole, systemRole} {
		if _, err := admin.Exec(t.Context(), "CREATE ROLE "+pgx.Identifier{r}.Sanitize()+" NOLOGIN"); err != nil {
			t.Fatal(err)
		}
	}
	app, system := role(t, admin, "keel_app_"), role(t, admin, "keel_sys_")
	if _, err := admin.Exec(t.Context(), "CREATE ROLE "+pgx.Identifier{app}.Sanitize()+" LOGIN SUPERUSER CREATEDB CREATEROLE REPLICATION BYPASSRLS"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "migrations", "20260101000000_a.sql"), "SELECT 1;")
	write(t, filepath.Join(dir, "keel.yaml"), `version: 1
databases:
  app:
    url: `+dsn+`
    migrations: [{name: a, path: migrations}]
    logins:
      - {user: "${APP_USER}", password: "${APP_PASSWORD}", grant: "${GRANT_APP}", revoke: "${GRANT_SYSTEM}"}
      - {user: "${SYSTEM_USER}", password: "${SYSTEM_PASSWORD}", grant: "${GRANT_SYSTEM}", revoke: "${GRANT_APP}"}
`)
	setLogins := func(appUser, appPassword, systemUser, systemPassword string) {
		t.Setenv("APP_USER", appUser)
		t.Setenv("APP_PASSWORD", appPassword)
		t.Setenv("SYSTEM_USER", systemUser)
		t.Setenv("SYSTEM_PASSWORD", systemPassword)
		t.Setenv("GRANT_APP", tenantRole)
		t.Setenv("GRANT_SYSTEM", systemRole)
	}
	member := func(login, r string) bool {
		var ok bool
		if err := admin.QueryRow(t.Context(), "SELECT pg_has_role($1, $2, 'MEMBER')", login, r).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	privileged := func(login string) bool {
		var ok bool
		if err := admin.QueryRow(t.Context(), "SELECT rolsuper OR rolcreatedb OR rolcreaterole OR rolreplication OR rolbypassrls FROM pg_roles WHERE rolname = $1", login).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}

	setLogins(app, "Tenant-pass-1", system, "System-pass-1")
	out := ok(t, "-project", dir, "logins")
	if out != "Provisioned "+app+" (member of "+tenantRole+", not of "+systemRole+").\nProvisioned "+system+" (member of "+systemRole+", not of "+tenantRole+").\n" {
		t.Fatalf("logins:\n%s", out)
	}
	if strings.Contains(out, "pass-1") {
		t.Fatal("the output shows a password")
	}
	if !canLogIn(t, dsn, app, "Tenant-pass-1") || !canLogIn(t, dsn, system, "System-pass-1") {
		t.Fatal("a provisioned login cannot log in")
	}
	if privileged(app) || !member(app, tenantRole) || member(app, systemRole) || !member(system, systemRole) {
		t.Fatal("roles or privileges are wrong")
	}
	var stored string
	if err := admin.QueryRow(t.Context(), "SELECT rolpassword FROM pg_authid WHERE rolname = $1", app).Scan(&stored); err == nil &&
		!strings.HasPrefix(stored, "SCRAM-SHA-256$4096:") {
		t.Fatalf("stored %q", stored)
	}

	setLogins(system, "Rotated-1", app, "Rotated-2")
	var doc struct {
		Database string
		Logins   []struct{ User, Grant, Revoke string }
	}
	if err := json.Unmarshal([]byte(ok(t, "-project", dir, "logins", "-json")), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Database != "app" || len(doc.Logins) != 2 || doc.Logins[0].User != system || doc.Logins[0].Grant != tenantRole {
		t.Fatalf("json %+v", doc)
	}
	if !canLogIn(t, dsn, system, "Rotated-1") || canLogIn(t, dsn, system, "System-pass-1") || !canLogIn(t, dsn, app, "Rotated-2") {
		t.Fatal("rotated passwords")
	}
	if member(app, tenantRole) || !member(app, systemRole) || member(system, systemRole) {
		t.Fatal("a login keeps a role it no longer plays")
	}

	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	setLogins(u.User.Username(), "x", system, "y")
	if code, _, errOut := cli(t, "-project", dir, "logins"); code == 0 || !strings.Contains(errOut, "is the migrator, the URL's user: a login plays one role") {
		t.Fatalf("shared login: exit %d %s", code, errOut)
	}
	setLogins(app, "p", system, "q")
	t.Setenv("GRANT_APP", "keel_no_such_role")
	if code, _, errOut := cli(t, "-project", dir, "logins"); code != 1 || !strings.Contains(errOut, "keel: logins: provision "+app) {
		t.Fatalf("missing role: exit %d %s", code, errOut)
	}
	if !canLogIn(t, dsn, system, "Rotated-1") {
		t.Fatal("a failed run changed a login: provisioning is one transaction")
	}
	weak := role(t, admin, "keel_weak_")
	if _, err := admin.Exec(t.Context(), "CREATE ROLE "+pgx.Identifier{weak}.Sanitize()+" LOGIN PASSWORD 'weak-pass'"); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "keel.yaml"), strings.Replace(readFile(t, filepath.Join(dir, "keel.yaml")), "url: "+dsn, "url: "+loginDSN(t, dsn, weak, "weak-pass"), 1))
	setLogins(app, "p", system, "q")
	if code, _, errOut := cli(t, "-project", dir, "logins"); code != 1 || !strings.Contains(errOut, "keel: logins: provision "+app) || strings.Contains(errOut, "weak-pass") {
		t.Fatalf("migrator without CREATEROLE: exit %d %s", code, errOut)
	}
	write(t, filepath.Join(dir, "keel.yaml"), "version: 1\ndatabases:\n  app:\n    url: postgres://keel:unreachable-pass@127.0.0.1:1/x?connect_timeout=5\n"+
		"    migrations: [{name: a, path: migrations}]\n    logins: [{user: someone, password: p}]\n")
	if code, _, errOut := cli(t, "-project", dir, "logins"); code != 1 || !strings.Contains(errOut, "127.0.0.1") || strings.Contains(errOut, "unreachable-pass") {
		t.Fatalf("unreachable database: exit %d %s", code, errOut)
	}
	write(t, filepath.Join(dir, "keel.yaml"), "version: 1\ndatabases:\n  app:\n    url: "+dsn+"\n    migrations: [{name: a, path: migrations}]\n")
	if code, _, errOut := cli(t, "-project", dir, "logins"); code != 2 || !strings.Contains(errOut, "app has no logins") {
		t.Fatalf("no logins: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "-project", dir, "logins", "extra"); code != 2 || !strings.Contains(errOut, "takes no arguments") {
		t.Fatalf("arguments: exit %d %s", code, errOut)
	}
	contains(t, "logins -h", ok(t, "-project", dir, "logins", "-h"), "Usage: keel logins")
}

// readFile returns the file's text.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestScramVerifier(t *testing.T) {
	a, err := scramVerifier("secret")
	if err != nil {
		t.Fatal(err)
	}
	b, err := scramVerifier("secret")
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(a, "$")
	if a == b || len(parts) != 3 || parts[0] != "SCRAM-SHA-256" || !strings.HasPrefix(parts[1], "4096:") || strings.Contains(a, "secret") {
		t.Fatalf("verifiers %q %q", a, b)
	}
}

func TestRevision(t *testing.T) {
	if got := revision(t.Context(), t.TempDir()); got != "" {
		t.Fatalf("outside a repository: %q", got)
	}
	dir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"-c", "user.name=keel", "-c", "user.email=keel@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git: %v %s", err, out)
		}
	}
	if got := revision(t.Context(), dir); len(got) != 40 {
		t.Fatalf("revision %q", got)
	}
}

// failingWriter fails every write.
type failingWriter struct{}

// Write fails.
func (failingWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

func TestHeader(t *testing.T) {
	var b strings.Builder
	for i, asJSON := range []bool{false, false, true} {
		if err := header(&b, "db", i, asJSON); err != nil {
			t.Fatal(err)
		}
	}
	if b.String() != "== db ==\n\n== db ==\n{\"database\":\"db\"}\n" {
		t.Fatalf("headers %q", b.String())
	}
	if err := header(failingWriter{}, "db", 0, false); err == nil || !strings.HasPrefix(err.Error(), "keel: write: ") {
		t.Fatalf("failing writer: %v", err)
	}
	dir := projectDir(t, database(t), database(t))
	var errOut strings.Builder
	if code := run(t.Context(), []string{"-project", dir, "up", "-all"}, strings.NewReader(""), failingWriter{}, &errOut); code != 1 ||
		!strings.Contains(errOut.String(), "keel: write: ") {
		t.Fatalf("up -all into a closed stdout: exit %d %s", code, errOut.String())
	}
}

func TestProjectDatabaseErrors(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "keel.yaml"), `version: 1
databases:
  app:
    url: postgres://localhost/app
    environment: ${APP_ENV}
    migrations: [{name: a, path: m}]
  paths:
    url: postgres://localhost/app
    migrations: [{name: a, path: ../outside}]
`)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"-db", "app", "migrate", "status"}, "${APP_ENV} is not set"},
		{[]string{"-db", "paths", "migrate", "status"}, `"../outside" must be a path inside the project directory`},
		{[]string{"-db", "paths", "logins"}, `"../outside" must be a path inside the project directory`},
	} {
		code, _, errOut := cli(t, append([]string{"-project", dir}, c.args...)...)
		if code != 1 || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d %s", c.args, code, errOut)
		}
	}
}

func TestLoginsNormalizePassword(t *testing.T) {
	dsn := database(t)
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	app := role(t, admin, "keel_app_")
	dir := t.TempDir()
	write(t, filepath.Join(dir, "migrations", "20260101000000_a.sql"), "SELECT 1;")
	write(t, filepath.Join(dir, "keel.yaml"), "version: 1\ndatabases:\n  app:\n    url: "+dsn+
		"\n    migrations: [{name: a, path: migrations}]\n    logins: [{user: \"${APP_USER}\", password: \"${APP_PASSWORD}\"}]\n")
	t.Setenv("APP_USER", app)
	for _, password := range []string{"harbor lantern", "café-2026"} {
		t.Setenv("APP_PASSWORD", password)
		ok(t, "-project", dir, "logins")
		if !canLogIn(t, dsn, app, password) {
			t.Errorf("%q: the login cannot log in with its password, which clients SASLprep", password)
		}
	}
}

func TestLoginsRefuseAGroupRoleBeforeConnecting(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "migrations", "20260101000000_a.sql"), "SELECT 1;")
	write(t, filepath.Join(dir, "keel.yaml"), "version: 1\ndatabases:\n  app:\n    url: postgres://keel:pw@127.0.0.1:1/x?connect_timeout=5\n"+
		"    migrations: [{name: a, path: migrations}]\n"+
		"    logins:\n      - {user: app_tenant, password: a, grant: app_system}\n      - {user: app_system, password: b, grant: app_tenant}\n")
	code, _, errOut := cli(t, "-project", dir, "logins")
	if code != 1 || !strings.Contains(errOut, "keel.yaml:7:16: databases.app.logins[0].user: app_tenant is also the role the login at line 8 grants") ||
		strings.Contains(errOut, "127.0.0.1") {
		t.Fatalf("exit %d %s", code, errOut)
	}
}
