package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// env is a fixed environment for load.
type env map[string]string

// lookup reads e.
func (e env) lookup(name string) (string, bool) {
	v, ok := e[name]
	return v, ok
}

// write writes files under a new project directory and returns it.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// loadText writes body as the project file and loads it with e. Problems name the file by its
// base name, keel.yaml.
func loadText(t *testing.T, body string, e env) (*Project, error) {
	t.Helper()
	dir := write(t, map[string]string{FileName: body})
	p, err := load(filepath.Join(dir, FileName), e.lookup)
	return p, relative(dir, err)
}

// relative cuts dir out of err's message.
func relative(dir string, err error) error {
	if err == nil {
		return nil
	}
	return errors.New(strings.ReplaceAll(err.Error(), dir+string(filepath.Separator), ""))
}

// problemLines returns err's message, failing the test without one.
func problemLines(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("no error")
	}
	return err.Error()
}

// minimal is the smallest valid project file.
const minimal = `version: 1
databases:
  app:
    url: postgres://localhost/app
    migrations: [{name: app, path: migrations}]
`

func TestFind(t *testing.T) {
	dir := write(t, map[string]string{FileName: minimal, "a/b/c/.keep": ""})
	for _, from := range []string{dir, filepath.Join(dir, "a", "b", "c")} {
		got, err := Find(from)
		if err != nil || got != filepath.Join(dir, FileName) {
			t.Fatalf("Find(%s) = %q, %v", from, got, err)
		}
	}
	empty := t.TempDir()
	if err := os.Mkdir(filepath.Join(empty, FileName), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Find(empty); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a directory named keel.yaml was found: %v", err)
	}
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(filepath.Join(locked, "in"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(locked, 0o755) })
	if os.Geteuid() != 0 {
		if _, err := Find(filepath.Join(locked, "in")); err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("an unreadable directory: %v", err)
		}
	}
}

func TestLoadMinimal(t *testing.T) {
	p, err := loadText(t, minimal, env{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.Names(), ","); got != "app" {
		t.Fatalf("names %s", got)
	}
	db, err := p.Database("app")
	if err != nil {
		t.Fatal(err)
	}
	u, err := db.URL()
	if err != nil || u != "postgres://localhost/app" {
		t.Fatalf("url %q %v", u, err)
	}
	if e, err := db.Environment(); err != nil || e != "" {
		t.Fatalf("environment %q %v", e, err)
	}
	if db.Migrations[0].Path != "migrations" || p.Abs("migrations") != filepath.Join(p.Dir, "migrations") || p.Abs("") != "" {
		t.Fatalf("migrations %+v", db.Migrations)
	}
	if _, err := p.Database("nope"); err == nil || !strings.Contains(err.Error(), `has no database "nope"; it has app`) {
		t.Fatalf("unknown database: %v", err)
	}
}

func TestLoadEveryKey(t *testing.T) {
	body := `version: 1
events:
  contracts: contracts/events
inventory: docs/seeds.md
databases:
  identity:
    url: postgres://${USER_NAME}:${PASSWORD}@${HOST:-localhost}/identity
    envFile: dev/identity.env
    environment: ${APP_ENV:-development}
    migrations:
      - {name: outbox, path: platform/outbox}
      - name: identity
        path: services/identity/migrations
        create: true
    after: ["SELECT app_rls.reconcile()"]
    ensure: [SELECT 1]
    lockTimeout: 7s
    retries: 4
    allowOutOfOrder: true
    migrationsSchema: meta
    stamp: services/identity/version_gen.go
    schema: services/identity/keel.schema.json
    dump: docker exec pg pg_dump -U keel -d {db}
    parallel: 3
    extensions: [pgcrypto, pg_trgm]
    tenants:
      columns: [organization_id, business_unit_id]
      roots:
        organizations: {organization_id: id, business_unit_id: business_unit_id}
        business_units: {business_unit_id: id}
      list: SELECT id, business_unit_id, name FROM organizations ORDER BY id
    seeds: services/identity/seeds
    fixtures: services/identity/fixtures
    logins:
      - {user: app, password: "${APP_PASSWORD}", grant: app_tenant, revoke: app_system}
      - {user: system, password: s3cret, grant: app_system}
    lint: {requireAfter: true, tenantPolicies: true, rerunSafeIndexes: true}
    outbox: {table: outbox_events, idPrefix: evt_, type: type, payload: payload}
    effects:
      - tables: [roles, role_grants]
        perTenant: SELECT app_access_touch($1, $2)
      - tables: [organizations]
        emit:
          type: identity.organization.changed.v1
          on: [insert]
          per: tenant
          payload:
            organizationId: $row.id
            source: ${HOST}
            meta: {tags: [a, 2, 1.5, true, ~], note: "$$x"}
  tms:
    url: postgres://localhost/tms
    migrations: [{name: tms, path: services/tms/migrations}]
    retries: 0
    lockTimeout: "0"
`
	dir := write(t, map[string]string{
		FileName:           body,
		"dev/identity.env": "export USER_NAME=migrator\nPASSWORD='pa=ss'\nAPP_PASSWORD=\"a\\\"b\"\n",
	})
	p, err := load(filepath.Join(dir, FileName), env{"HOST": "db.internal"}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	if p.Events.Contracts != "contracts/events" || p.Inventory != "docs/seeds.md" || strings.Join(p.Names(), ",") != "identity,tms" {
		t.Fatalf("project %+v %v", p.Events, p.Names())
	}
	db, err := p.Database("identity")
	if err != nil {
		t.Fatal(err)
	}
	u, err := db.URL()
	if err != nil || u != "postgres://migrator:pa=ss@db.internal/identity" {
		t.Fatalf("url %q %v", u, err)
	}
	e, err := db.Environment()
	if err != nil || e != "development" {
		t.Fatalf("environment %q %v", e, err)
	}
	checks := map[string][2]any{
		"envFile":    {db.EnvFile, "dev/identity.env"},
		"migrations": {len(db.Migrations), 2},
		"second":     {db.Migrations[1].Name + "=" + db.Migrations[1].Path, "identity=services/identity/migrations"},
		"create":     {db.CreateSource, "identity"},
		"after":      {strings.Join(db.After, ";"), "SELECT app_rls.reconcile()"},
		"ensure":     {strings.Join(db.Ensure, ";"), "SELECT 1"},
		"lock":       {db.LockTimeout.String(), "7s"},
		"retries":    {db.Retries, 4},
		"order":      {db.AllowOutOfOrder, true},
		"schema":     {db.MigrationsSchema, "meta"},
		"stamp":      {db.Stamp, "services/identity/version_gen.go"},
		"manifest":   {db.Schema, "services/identity/keel.schema.json"},
		"dump":       {strings.Join(db.Dump, "|"), "docker|exec|pg|pg_dump|-U|keel|-d|{db}"},
		"parallel":   {db.Parallel, 3},
		"extensions": {strings.Join(db.Extensions, ","), "pgcrypto,pg_trgm"},
		"columns":    {strings.Join(db.Tenants.Columns, ","), "organization_id,business_unit_id"},
		"root":       {db.Tenants.Roots["organizations"]["business_unit_id"], "business_unit_id"},
		"root2":      {len(db.Tenants.Roots["business_units"]), 1},
		"list":       {db.Tenants.List, "SELECT id, business_unit_id, name FROM organizations ORDER BY id"},
		"seeds":      {db.Seeds + "|" + db.Fixtures, "services/identity/seeds|services/identity/fixtures"},
		"lint":       {db.Lint, Lint{RequireAfter: true, TenantPolicies: true, RerunSafeIndexes: true}},
		"outbox":     {*db.Outbox, Outbox{Table: "outbox_events", IDPrefix: "evt_", IDColumn: "id", TypeColumn: "type", PayloadColumn: "payload"}},
		"effects":    {len(db.Effects), 2},
		"perTenant":  {db.Effects[0].PerTenant + " " + strings.Join(db.Effects[0].Tables, ","), "SELECT app_access_touch($1, $2) roles,role_grants"},
		"emit":       {db.Effects[1].Emit.Type + " " + strings.Join(db.Effects[1].Emit.On, ","), "identity.organization.changed.v1 insert"},
		"payload":    {string(db.Effects[1].Emit.Payload), `{"organizationId":"$row.id","source":"db.internal","meta":{"tags":["a",2,1.5,true,null],"note":"$x"}}`},
		"per":        {db.Effects[1].Emit.Per, "tenant"},
	}
	for name, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s: %v, want %v", name, c[0], c[1])
		}
	}
	logins, err := db.Logins()
	if err != nil {
		t.Fatal(err)
	}
	if len(logins) != 2 || logins[0] != (Login{User: "app", Password: `a"b`, Grant: "app_tenant", Revoke: "app_system"}) ||
		logins[1].String() != "system" {
		t.Fatalf("logins %+v", logins)
	}
	tms, err := p.Database("tms")
	if err != nil {
		t.Fatal(err)
	}
	if tms.Retries != -1 || tms.LockTimeout != -1 || tms.Outbox != nil || tms.Tenants.Roots != nil || tms.CreateSource != "tms" {
		t.Fatalf("tms %+v", tms)
	}
	if logins, err := tms.Logins(); err != nil || len(logins) != 0 {
		t.Fatalf("tms logins %v %v", logins, err)
	}
}

func TestLoadYAMLFeatures(t *testing.T) {
	p, err := loadText(t, `version: 1
databases:
  app:
    url: !!str postgres://localhost/app
    migrations: &dirs
      - {name: app, path: migrations}
    after:
      - |
        SELECT 1
    ensure: [5, true, 1.5]
    extensions:
  copy:
    url: postgres://localhost/copy
    migrations: *dirs
`, env{})
	if err != nil {
		t.Fatal(err)
	}
	db, err := p.Database("copy")
	if err != nil || db.Migrations[0].Path != "migrations" {
		t.Fatalf("alias: %+v %v", db, err)
	}
	app, err := p.Database("app")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(app.Ensure, ","); got != "5,true,1.5" || app.After[0] != "SELECT 1\n" {
		t.Fatalf("scalars %q %q", got, app.After)
	}
}

func TestLoadProblems(t *testing.T) {
	cases := []struct {
		name string
		body string
		want string
	}{
		{"syntax", "version: 1\ndatabases: [\n", "project: keel.yaml:2:12: sequence end token ']' not found"},
		{"empty", "", "project: keel.yaml:1:1: the file must hold one YAML document"},
		{"two documents", minimal + "---\n" + minimal, "project: keel.yaml:1:1: the file must hold one YAML document"},
		{"not a mapping", "- a\n", "project: keel.yaml:1:1: must be a mapping"},
		{"nothing", "events: {}\n", "project: keel.yaml:1:1: version is required: start the file with version: 1\nproject: keel.yaml:1:1: databases is required and names at least one database"},
		{"version", "version: 2\ndatabases:\n", "project: keel.yaml:1:10: version: version 2 is not supported: this keel reads version 1\nproject: keel.yaml:1:1: databases is required and names at least one database"},
		{"version kind", "version: one\n" + minimal[len("version: 1\n"):], "project: keel.yaml:1:10: version: must be a whole number"},
		{"unknown and duplicate keys", "version: 1\nversion: 1\nextra: true\nevents: {contract: x}\n" + minimal[len("version: 1\n"):],
			"project: keel.yaml:2:1: version: set twice\nproject: keel.yaml:3:1: extra: unknown key; use version, events, inventory, databases\nproject: keel.yaml:4:10: events.contract: unknown key; use contracts"},
		{"merge key", "version: 1\nbase: &b {url: x}\n" + "databases:\n  app:\n    <<: *b\n    url: postgres://x\n    migrations: [{name: a, path: m}]\n",
			"project: keel.yaml:2:1: base: unknown key; use version, events, inventory, databases\nproject: keel.yaml:5:5: databases.app: merge keys (<<) are not supported"},
		{"create", "version: 1\ndatabases:\n  app:\n    url: x\n    migrations:\n      - {name: a, path: m, create: true}\n      - {name: b, path: n, create: true}\n      - {name: c, path: o, create: yes}\n",
			"project: keel.yaml:7:36: databases.app.migrations[1].create: source \"a\" is already where migrate create writes: mark one source\nproject: keel.yaml:8:36: databases.app.migrations[2].create: must be true or false"},
		{"inventory outside", "inventory: ../seeds.md\n" + minimal,
			"project: keel.yaml:1:12: inventory: \"../seeds.md\" must be a path inside the project directory: relative, without .."},
		{"database name", "version: 1\ndatabases:\n  1app:\n    url: x\n    migrations: [{name: a, path: m}]\n",
			"project: keel.yaml:3:3: databases.1app: a database name is a letter, then letters, digits, _ and -"},
		{"database required keys", "version: 1\ndatabases:\n  app:\n    lint: {tenantPolicies: true}\n    tenants: {list: SELECT 1}\n",
			"project: keel.yaml:3:3: databases.app: url is required\nproject: keel.yaml:3:3: databases.app: migrations is required and lists at least one {name, path}\nproject: keel.yaml:3:3: databases.app: lint.tenantPolicies needs tenants.columns\nproject: keel.yaml:3:3: databases.app: tenants.list needs tenants.columns"},
		{"kinds", `version: 1
databases:
  app:
    url: [x]
    migrations: {name: a}
    after: SELECT 1
    ensure: [{a: b}, ~]
    allowOutOfOrder: yes
    retries: 1.5
    parallel: 0
    lint: [requireAfter]
`, `project: keel.yaml:4:10: databases.app.url: must be a string
project: keel.yaml:5:17: databases.app.migrations: must be a list
project: keel.yaml:6:12: databases.app.after: must be a list
project: keel.yaml:7:14: databases.app.ensure[0]: must be a string
project: keel.yaml:7:22: databases.app.ensure[1]: must be a string
project: keel.yaml:8:22: databases.app.allowOutOfOrder: must be true or false
project: keel.yaml:9:14: databases.app.retries: must be a whole number
project: keel.yaml:10:15: databases.app.parallel: must be 1 or more
project: keel.yaml:11:11: databases.app.lint: must be a mapping
project: keel.yaml:3:3: databases.app: url is required
project: keel.yaml:3:3: databases.app: migrations is required and lists at least one {name, path}`},
		{"sources", `version: 1
databases:
  app:
    url: x
    migrations:
      - {path: a}
      - {name: "a b", path: b}
      - {name: c}
      - {name: d, path: d}
      - {name: d, path: e}
`, `project: keel.yaml:6:9: databases.app.migrations[0]: name is required
project: keel.yaml:7:16: databases.app.migrations[1].name: a source name has no =, / or space
project: keel.yaml:8:9: databases.app.migrations[2]: path is required
project: keel.yaml:10:16: databases.app.migrations[4].name: source "d" is listed twice`},
		{"logins outbox effects", `version: 1
databases:
  app:
    url: x
    migrations: [{name: a, path: m}]
    logins: [{grant: r}, {user: u, password: p, role: r}]
    outbox: {idPrefix: evt_}
    effects:
      - {perTenant: SELECT 1}
      - tables: [t]
      - tables: [t]
        emit: {on: [delete], per: day, payload: [a]}
      - tables: [t]
        emit: {type: x, payload: {a: .inf, b: !!binary aGk=, c: {a: 1, a: 2}}}
`, `project: keel.yaml:6:14: databases.app.logins[0]: user is required
project: keel.yaml:6:14: databases.app.logins[0]: password is required
project: keel.yaml:6:49: databases.app.logins[1].role: unknown key; use user, password, grant, revoke
project: keel.yaml:7:5: databases.app.outbox: table is required: the outbox's table, and its type and payload columns
project: keel.yaml:7:5: databases.app.outbox: type is required: the outbox's table, and its type and payload columns
project: keel.yaml:7:5: databases.app.outbox: payload is required: the outbox's table, and its type and payload columns
project: keel.yaml:9:9: databases.app.effects[0]: tables is required and lists at least one table
project: keel.yaml:10:15: databases.app.effects[1]: an effect has perTenant, emit or both
project: keel.yaml:12:21: databases.app.effects[2].emit.on[0]: "delete": an event is emitted on insert or update
project: keel.yaml:12:35: databases.app.effects[2].emit.per: "day": an event is emitted per row or per tenant
project: keel.yaml:12:49: databases.app.effects[2].emit.payload: must be a mapping: the event's JSON object
project: keel.yaml:12:9: databases.app.effects[2].emit: type is required: the event type
project: keel.yaml:14:38: databases.app.effects[3].emit.payload.a: must be a mapping, a list, a string, a number, true, false or null
project: keel.yaml:14:71: databases.app.effects[3].emit.payload.c.a: set twice`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := loadText(t, c.body, env{})
			if got := problemLines(t, err); got != c.want {
				t.Fatalf("got\n%s\nwant\n%s", got, c.want)
			}
		})
	}
	if _, err := Load(filepath.Join(t.TempDir(), FileName)); err == nil || !strings.HasPrefix(err.Error(), "project: open ") {
		t.Fatalf("missing file: %v", err)
	}
}

func TestEmitPayload(t *testing.T) {
	p, err := loadText(t, minimal+`    outbox: {table: o, type: t, payload: p}
    effects:
      - tables: [a]
        emit:
          type: x
          payload:
            only:
              - 1
              - -2
              - 18446744073709551615
              - 0.5
              - "${MISSING:-d}"
              - |
                text
      - tables: [b]
        emit: {type: y}
`, env{})
	if err != nil {
		t.Fatal(err)
	}
	db, err := p.Database("app")
	if err != nil {
		t.Fatal(err)
	}
	if got := string(db.Effects[0].Emit.Payload); got != `{"only":[1,-2,18446744073709551615,0.5,"d","text\n"]}` {
		t.Fatalf("payload %s", got)
	}
	if db.Effects[1].Emit.Payload != nil || db.Effects[1].Emit.Per != "" {
		t.Fatalf("no payload: %+v", db.Effects[1].Emit)
	}
	p, err = loadText(t, minimal+`    outbox: {table: o, type: t, payload: p}
    effects: [{tables: [a], emit: {type: x, payload: {a: "${UNSET}"}}}]
`, env{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Database("app"); err == nil || !strings.HasSuffix(err.Error(), "databases.app.effects[0].emit.payload.a: ${UNSET} is not set: set it, add it to the database's envFile, or give a default with ${UNSET:-default}") {
		t.Fatalf("unset variable in a payload: %v", err)
	}
}

func TestRemovedDirectories(t *testing.T) {
	dir := write(t, map[string]string{FileName: minimal})
	p, err := load(filepath.Join(dir, FileName), env{}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if db, err := p.Database("app"); err != nil || db.Migrations[0].Path != "migrations" {
		t.Fatalf("a removed project directory: %v", err)
	}
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if _, err := Find("."); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatalf("Find in a removed directory: %v", err)
	}
	if _, err := Load(FileName); err == nil || !strings.HasPrefix(err.Error(), "project: ") {
		t.Fatalf("Load in a removed directory: %v", err)
	}
}

func TestDuration(t *testing.T) {
	ps := &problems{file: FileName}
	for in, want := range map[string]time.Duration{"0": -1, "0s": -1, "1m30s": 90 * time.Second} {
		if got := duration(ps, value{}, in); got != want {
			t.Errorf("%s: %v", in, got)
		}
	}
	if ps.err() != nil {
		t.Fatal(ps.err())
	}
}

func TestCreateSourceUnmarked(t *testing.T) {
	p, err := loadText(t, "version: 1\ndatabases:\n  app:\n    url: x\n    migrations: [{name: a, path: m}, {name: b, path: n}]\n", env{})
	if err != nil {
		t.Fatal(err)
	}
	db, err := p.Database("app")
	if err != nil || db.CreateSource != "" {
		t.Fatalf("several sources, none marked: %q %v", db.CreateSource, err)
	}
	a, err := App(p, db)
	if err != nil || a.CreateSource != "" {
		t.Fatalf("app %q %v", a.CreateSource, err)
	}
}
