package project

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// database loads body under dir with e and resolves the database app, with dir cut out of every
// problem.
func database(t *testing.T, dir, body string, e env) (*Database, error) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := load(filepath.Join(dir, FileName), e.lookup)
	if err != nil {
		t.Fatal(err)
	}
	db, err := p.Database("app")
	return db, relative(dir, err)
}

func TestInterpolation(t *testing.T) {
	e := env{"SET": "v", "EMPTY": ""}
	cases := []struct{ in, want, problem string }{
		{"plain", "plain", ""},
		{"${SET}/${SET:-d}", "v/v", ""},
		{"${EMPTY:-d}|${EMPTY}|${UNSET:-}|${UNSET:-a:-b}", "d|||a:-b", ""},
		{"$$1 $1 $ $${SET} end$", "$1 $1 $ ${SET} end$", ""},
		{"$$$$ body $$$$", "$$ body $$", ""},
		{"${UNSET}", "", "x: ${UNSET} is not set: set it, add it to the database's envFile, or give a default with ${UNSET:-default}"},
		{"${1A} ${A-B} ${}", "", "x: ${1A}: \"1A\" is not a variable name (letters, digits and _, not starting with a digit)"},
		{"ab${SET", "", "x: an unclosed ${ at character 3: close it with }, or write $$ for a literal $"},
		{"${SET:-${UNSET}}", "", "x: ${SET:-${UNSET}: a default is literal text, without ${"},
		{"${UNSET:-${SET}}", "", "x: ${UNSET:-${SET}: a default is literal text, without ${"},
	}
	for _, c := range cases {
		ps := &problems{file: "keel.yaml"}
		got, ok := interpolate(ps, value{pos: pos{line: 1, col: 2, key: "x"}, text: c.in, set: true}, e.lookup)
		if c.problem == "" {
			if !ok || got != c.want || ps.err() != nil {
				t.Errorf("%q: %q %v %v", c.in, got, ok, ps.err())
			}
			continue
		}
		if ok || !strings.HasPrefix(ps.err().Error(), "project: keel.yaml:1:2: "+c.problem) {
			t.Errorf("%q: %v", c.in, ps.err())
		}
	}
	ps := &problems{file: "keel.yaml"}
	if _, ok := interpolate(ps, value{text: "${1A} ${A-B} ${}", set: true}, e.lookup); ok || len(ps.errs) != 3 {
		t.Fatalf("every bad reference is reported: %v", ps.err())
	}
}

func TestEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.env")
	body := "\ufeff# comment\n\nexport A=1\nB = two words # comment\nC='single # kept $X'\nD=\"dq \\\"x\\\" \\n \\\\ \\t\" # c\nE=\nF=a#b\nG=x=y\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readEnvFile(path, "app.env")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"A": "1", "B": "two words", "C": "single # kept $X", "D": "dq \"x\" \n \\ \t", "E": "", "F": "a#b", "G": "x=y"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("read %v", got)
	}
	bad := "OK=1\nno equals\n1X=2\nQ='unclosed\nR=\"x\" y\nS=\"secret-value\nT='a' # fine\n"
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = readEnvFile(path, "app.env")
	wantErr := "project: app.env:2: expected NAME=value\nproject: app.env:3: expected NAME=value\nproject: app.env:4: Q: unclosed quote\nproject: app.env:5: R: text after the closing quote\nproject: app.env:6: S: unclosed quote"
	if err == nil || err.Error() != wantErr || got["OK"] != "1" || got["T"] != "a" {
		t.Fatalf("got %v\n%v", got, err)
	}
	if strings.Contains(err.Error(), "secret-value") {
		t.Fatal("a problem shows a value")
	}
	if got, err := readEnvFile(filepath.Join(dir, "missing.env"), "missing.env"); err != nil || got != nil {
		t.Fatalf("missing file: %v %v", got, err)
	}
	if _, err := readEnvFile(dir, "dir.env"); err == nil || !strings.HasPrefix(err.Error(), "project: read dir.env: ") {
		t.Fatalf("directory: %v", err)
	}
	long := "A=" + strings.Repeat("x", 2<<20) + "\n"
	if err := os.WriteFile(path, []byte(long), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readEnvFile(path, "app.env"); err == nil || !strings.Contains(err.Error(), "token too long") {
		t.Fatalf("long line: %v", err)
	}
}

func TestEnvFilePrecedence(t *testing.T) {
	dir := write(t, map[string]string{"dev/app.env": "HOST=file-host\nNAME=file-name\nEMPTY_IN_PROCESS=file\n"})
	body := `version: 1
databases:
  app:
    envFile: ${ENV_DIR:-dev}/app.env
    url: postgres://${HOST}/${NAME}?x=${EMPTY_IN_PROCESS}
    migrations: [{name: a, path: m}]
`
	db, err := database(t, dir, body, env{"HOST": "process-host", "EMPTY_IN_PROCESS": ""})
	if err != nil {
		t.Fatal(err)
	}
	if u, err := db.URL(); err != nil || u != "postgres://process-host/file-name?x=" {
		t.Fatalf("url %q %v", u, err)
	}
	if db.EnvFile != "dev/app.env" {
		t.Fatalf("env file %q", db.EnvFile)
	}
	db, err = database(t, dir, body, env{"ENV_DIR": "elsewhere", "HOST": "h", "NAME": "n", "EMPTY_IN_PROCESS": "e"})
	if err != nil {
		t.Fatalf("a missing env file reads as empty: %v", err)
	}
	if u, _ := db.URL(); u != "postgres://h/n?x=e" {
		t.Fatalf("url %q", u)
	}
	if err := os.WriteFile(filepath.Join(dir, "dev", "app.env"), []byte("broken\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := database(t, dir, body, env{}); err == nil || err.Error() != "project: dev/app.env:1: expected NAME=value" {
		t.Fatalf("broken env file: %v", err)
	}
	for _, bad := range []string{"${UNSET}/x.env", "../x.env"} {
		_, err := database(t, dir, strings.Replace(body, "${ENV_DIR:-dev}/app.env", bad, 1), env{})
		if err == nil {
			t.Fatalf("%s: no error", bad)
		}
	}
}

func TestLazyValues(t *testing.T) {
	dir := t.TempDir()
	body := `version: 1
databases:
  app:
    url: postgres://${DB_USER}:${DB_PASSWORD}@localhost/app
    environment: ${APP_ENV}
    migrations: [{name: a, path: m}]
    logins: [{user: "${APP_USER}", password: "${APP_PASSWORD}"}]
`
	db, err := database(t, dir, body, env{"APP_ENV": "test"})
	if err != nil {
		t.Fatalf("resolving the database needs the URL's variables: %v", err)
	}
	if e, err := db.Environment(); err != nil || e != "test" {
		t.Fatalf("the environment needs the URL's variables: %q %v", e, err)
	}
	_, err = db.URL()
	want := "project: " + filepath.Join(dir, FileName) + ":4:10: databases.app.url: ${DB_USER} is not set"
	if err == nil || !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "${DB_PASSWORD} is not set") {
		t.Fatalf("url: %v", err)
	}
	if _, again := db.URL(); again == nil || again.Error() != err.Error() {
		t.Fatalf("second read: %v", again)
	}
	if _, err := db.Config(); err == nil || !strings.Contains(err.Error(), "${DB_USER} is not set") {
		t.Fatalf("config: %v", err)
	}
	if _, err := db.Logins(); err == nil || !strings.Contains(err.Error(), "${DB_USER} is not set") {
		t.Fatalf("logins without a URL: %v", err)
	}

	db, err = database(t, dir, body, env{"APP_ENV": "moon", "DB_USER": "m", "DB_PASSWORD": "p"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Environment(); err == nil || !strings.HasSuffix(err.Error(), `databases.app.environment: "moon" is not an environment: use production, staging, development or test`) {
		t.Fatalf("environment: %v", err)
	}
	if _, err := db.Logins(); err == nil || !strings.Contains(err.Error(), "${APP_USER} is not set") || strings.Contains(err.Error(), "${DB_USER}") {
		t.Fatalf("logins: %v", err)
	}
	db, err = database(t, dir, strings.Replace(body, "${APP_ENV}", "${APP_ENV:-}", 1), env{"DB_USER": "", "DB_PASSWORD": ""})
	if err != nil {
		t.Fatal(err)
	}
	if e, err := db.Environment(); err != nil || e != "" {
		t.Fatalf("an empty environment marks nothing: %q %v", e, err)
	}
	db, err = database(t, dir, strings.Replace(body, "postgres://${DB_USER}:${DB_PASSWORD}@localhost/app", "${EMPTY}", 1), env{"EMPTY": ""})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.URL(); err == nil || !strings.HasSuffix(err.Error(), "databases.app.url: the URL is empty") {
		t.Fatalf("empty url: %v", err)
	}
}

func TestLogins(t *testing.T) {
	dir := t.TempDir()
	body := `version: 1
databases:
  app:
    url: postgres://Migrator:pw@localhost/app
    migrations: [{name: a, path: m}]
    logins:
      - {user: app, password: "${APP_PASSWORD}", grant: r, revoke: r}
      - {user: APP, password: hunter2-secret}
      - {user: migrator, password: x}
      - {user: "${EMPTY}", password: x}
      - {user: other, password: "${EMPTY}"}
`
	db, err := database(t, dir, body, env{"APP_PASSWORD": "hunter2-secret", "EMPTY": ""})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Logins()
	want := strings.Join([]string{
		"project: keel.yaml:7:57: databases.app.logins[0].grant: app both grants and revokes r",
		"project: keel.yaml:8:16: databases.app.logins[1].user: APP is also the login at line 7: a login plays one role",
		"project: keel.yaml:9:16: databases.app.logins[2].user: migrator is the migrator, the URL's user: a login plays one role",
		"project: keel.yaml:10:16: databases.app.logins[3].user: the user is empty",
		"project: keel.yaml:11:33: databases.app.logins[4].password: the password of other is empty",
	}, "\n")
	if got := relative(dir, err); got == nil || got.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", got, want)
	}
	if strings.Contains(err.Error(), "hunter2") {
		t.Fatal("a problem shows a password")
	}
	db, err = database(t, dir, strings.Replace(body, "postgres://Migrator:pw@localhost/app", "postgres://%zz", 1), env{"APP_PASSWORD": "p", "EMPTY": ""})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Logins(); err == nil || !strings.Contains(err.Error(), "databases.app.url: the URL is not a connection string") {
		t.Fatalf("bad url: %v", err)
	}
	db, err = database(t, dir, `version: 1
databases:
  app:
    url: host=localhost user=owner dbname=app
    migrations: [{name: a, path: m}]
    logins: [{user: Owner, password: p}]
`, env{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Logins(); err == nil || !strings.Contains(err.Error(), "Owner is the migrator") {
		t.Fatalf("keyword DSN: %v", err)
	}
}

func TestResolveProblems(t *testing.T) {
	dir := write(t, map[string]string{"inside/.keep": ""})
	outside := t.TempDir()
	for _, link := range [][2]string{{"out", outside}, {"in", filepath.Join(dir, "inside")}} {
		if err := os.Symlink(link[1], filepath.Join(dir, link[0])); err != nil {
			t.Fatal(err)
		}
	}
	body := `version: 1
events: {contracts: /abs}
databases:
  app:
    url: x
    migrations:
      - {name: a, path: ../up}
      - {name: b, path: out}
      - {name: c, path: out/missing/deeper}
      - {name: d, path: in/ok}
      - {name: e, path: "${UNSET}"}
      - {name: f, path: ""}
    lockTimeout: soon
    tenants:
      columns: [organization_id, organization_id]
      roots: {orgs: {business_unit_id: id}}
    effects: [{tables: [t], emit: {type: x}}]
  ok:
    url: x
    migrations: [{name: a, path: in}]
    lockTimeout: -1s
`
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := load(filepath.Join(dir, FileName), env{}.lookup)
	if got := relative(dir, err); got == nil || got.Error() != `project: keel.yaml:2:21: events.contracts: "/abs" must be a path inside the project directory: relative, without ..` {
		t.Fatalf("contracts: %v", got)
	}
	body = strings.Replace(body, "/abs", ".", 1)
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := load(filepath.Join(dir, FileName), env{}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Database("app")
	real, _ := filepath.EvalSymlinks(outside)
	want := strings.Join([]string{
		`project: keel.yaml:7:25: databases.app.migrations[0].path: "../up" must be a path inside the project directory: relative, without ..`,
		`project: keel.yaml:8:25: databases.app.migrations[1].path: "out" links to ` + real + `, outside the project directory`,
		`project: keel.yaml:9:25: databases.app.migrations[2].path: "out/missing/deeper" links to ` + filepath.Join(real, "missing", "deeper") + `, outside the project directory`,
		`project: keel.yaml:11:25: databases.app.migrations[4].path: ${UNSET} is not set: set it, add it to the database's envFile, or give a default with ${UNSET:-default}`,
		`project: keel.yaml:12:25: databases.app.migrations[5].path: "" must be a path inside the project directory: relative, without ..`,
		`project: keel.yaml:13:18: databases.app.lockTimeout: "soon" is not a duration such as 5s or 1m30s (0 for none)`,
		`project: keel.yaml:15:34: databases.app.tenants.columns[1]: tenant column "organization_id" is listed twice`,
		`project: keel.yaml:16:22: databases.app.tenants.roots.orgs.business_unit_id: "business_unit_id" is not one of tenants.columns`,
		`project: keel.yaml:17:29: databases.app.effects[0].emit: an effect that emits events needs the database's outbox`,
	}, "\n")
	if got := relative(dir, err); got == nil || got.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", got, want)
	}
	if _, err := p.Database("ok"); err == nil || !strings.Contains(err.Error(), `"-1s" is not a duration`) {
		t.Fatalf("negative duration: %v", err)
	}
}

func TestResolveDanglingLinks(t *testing.T) {
	dir := write(t, map[string]string{"gen/.keep": "", "m/.keep": ""})
	outside := t.TempDir()
	for _, link := range [][2]string{
		{"gen/version_gen.go", filepath.Join(outside, "version_gen.go")},
		{"seeds", filepath.Join(outside, "seeds")},
		{"gen/later.go", "../m/later.go"},
		{"loop", "loop"},
	} {
		if err := os.Symlink(link[1], filepath.Join(dir, filepath.FromSlash(link[0]))); err != nil {
			t.Fatal(err)
		}
	}
	_, err := database(t, dir, `version: 1
databases:
  app:
    url: x
    migrations: [{name: a, path: m}]
    stamp: gen/version_gen.go
    seeds: seeds/reference
    schema: gen/later.go
    fixtures: loop/fixtures
`, env{})
	got := problemLines(t, err)
	for _, want := range []string{
		`databases.app.stamp: "gen/version_gen.go" links to ` + filepath.Join(outside, "version_gen.go") + `, outside the project directory`,
		`databases.app.seeds: "seeds/reference" links to ` + filepath.Join(outside, "seeds", "reference") + `, outside the project directory`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("a dangling link out of the project is not refused: %s\nwant %s", got, want)
		}
	}
	if strings.Contains(got, "schema") || strings.Contains(got, "fixtures") {
		t.Errorf("a link that stays inside, or loops, is refused: %s", got)
	}
}

func TestLoginsPlayNoGrantedRole(t *testing.T) {
	dir := t.TempDir()
	db, err := database(t, dir, `version: 1
databases:
  app:
    url: postgres://migrator:pw@localhost/app
    migrations: [{name: a, path: m}]
    logins:
      - {user: app_tenant, password: a, grant: app_system, revoke: App_Tenant}
      - {user: App_System, password: b, grant: app_tenant}
      - {user: reader, password: c, grant: readers}
`, env{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Logins()
	want := strings.Join([]string{
		"project: keel.yaml:7:16: databases.app.logins[0].user: app_tenant is also the role the login at line 7 revokes: a login is not a group role",
		"project: keel.yaml:7:16: databases.app.logins[0].user: app_tenant is also the role the login at line 8 grants: a login is not a group role",
		"project: keel.yaml:8:16: databases.app.logins[1].user: App_System is also the role the login at line 7 grants: a login is not a group role",
	}, "\n")
	if got := relative(dir, err); got == nil || got.Error() != want {
		t.Fatalf("got\n%v\nwant\n%s", got, want)
	}
}

func TestSecretsNeverFormatted(t *testing.T) {
	dir := t.TempDir()
	db, err := database(t, dir, `version: 1
databases:
  app:
    url: postgres://migrator:url-secret@localhost/app
    migrations: [{name: a, path: m}]
    logins: [{user: app, password: login-secret, grant: r}]
`, env{})
	if err != nil {
		t.Fatal(err)
	}
	logins, err := db.Logins()
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q"} {
		for what, v := range map[string]any{"login": logins[0], "logins": logins, "*login": &logins[0], "database": db} {
			if got := fmt.Sprintf(verb, v); strings.Contains(got, "secret") {
				t.Errorf("%s of a %s shows a secret: %s", verb, what, got)
			}
		}
	}
	if got := fmt.Sprintf("%+v", logins[0]); !strings.Contains(got, "app") || !strings.Contains(got, "r") {
		t.Errorf("%%+v of a login hides what it is: %s", got)
	}
}
