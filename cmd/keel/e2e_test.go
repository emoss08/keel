package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// e2eManifest describes the end-to-end project's tables as keel gen -manifest would.
const e2eManifest = `{
  "version": 2,
  "tables": [
    {
      "name": "plants",
      "model": "plant.Plant",
      "idPrefix": "plt_",
      "primaryKey": ["id"],
      "columns": [
        {"name": "id", "field": "ID", "kind": "string", "type": "text", "autoId": true},
        {"name": "code", "field": "Code", "kind": "string", "type": "text"},
        {"name": "name", "field": "Name", "kind": "string", "type": "text"}
      ]
    },
    {
      "name": "workers",
      "model": "plant.Worker",
      "idPrefix": "wrk_",
      "primaryKey": ["id"],
      "columns": [
        {"name": "id", "field": "ID", "kind": "string", "type": "text", "autoId": true},
        {"name": "plant_id", "field": "PlantID", "kind": "string", "type": "text"},
        {"name": "name", "field": "Name", "kind": "string", "type": "text"}
      ],
      "references": [{"columns": ["plant_id"], "table": "plants", "toColumns": ["id"]}]
    }
  ]
}
`

// e2eProject writes a project of one database with a migration, a reference seed and a fixture,
// and returns its directory.
func e2eProject(t *testing.T, dsn string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"db/migrations/20260101000000_plants.sql": "CREATE TABLE plants (id text PRIMARY KEY, code text NOT NULL UNIQUE, name text NOT NULL);\n" +
			"CREATE TABLE workers (id text PRIMARY KEY, plant_id text NOT NULL REFERENCES plants (id), name text NOT NULL);\n",
		"db/keel.schema.json": e2eManifest,
		"db/seeds/plants.yaml": `description: The plants every environment has
tables:
  - table: plants
    rows:
      - {key: north, code: N, name: North}
      - {key: south, code: S, name: South}
`,
		"db/fixtures/workers.yaml": `description: Development workers
tables:
  - table: workers
    rows:
      - {key: ada, plant_id: !ref plants/north, name: Ada}
`,
		"keel.yaml": `version: 1
databases:
  plant:
    url: ${PLANT_DSN}
    environment: development
    migrations: [{name: plant, path: db/migrations}]
    schema: db/keel.schema.json
    seeds: db/seeds
    fixtures: db/fixtures
    logins: [{user: "${PLANT_APP_USER}", password: "${PLANT_APP_PASSWORD}"}]
    lint: {rerunSafeIndexes: true}
`,
	}
	for name, body := range files {
		write(t, filepath.Join(dir, filepath.FromSlash(name)), body)
	}
	t.Setenv("PLANT_DSN", dsn)
	return dir
}

func TestProjectEndToEnd(t *testing.T) {
	dsn := database(t)
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(t.Context())
	appUser := role(t, admin, "keel_plant_app_")
	t.Setenv("PLANT_APP_USER", appUser)
	t.Setenv("PLANT_APP_PASSWORD", "Plant-app-pass-1")
	dir := e2eProject(t, dsn)
	t.Chdir(dir)

	t.Setenv("PLANT_DSN", "")
	contains(t, "seed check without a database", ok(t, "seed", "check"),
		"The 2 seed files of plant check out; the catalog was not checked: ", "the URL is empty")
	t.Setenv("PLANT_DSN", dsn)
	if code, _, errOut := cli(t, "seed", "check"); code != 3 || !strings.Contains(errOut, "plants") {
		t.Fatalf("seed check before up: exit %d %s", code, errOut)
	}
	out := ok(t, "up", "-plain")
	contains(t, "up", out, "done: 1 migration applied", "plants", "workers")
	var names []string
	rows, err := admin.Query(t.Context(), "SELECT w.name || '@' || p.code FROM workers w JOIN plants p ON p.id = w.plant_id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if rows.Err() != nil || strings.Join(names, ",") != "Ada@N" {
		t.Fatalf("seeded workers %v %v", names, rows.Err())
	}

	var status struct {
		Seeds []struct{ Name, State string }
	}
	if err := json.Unmarshal([]byte(ok(t, "seed", "status", "-json")), &status); err != nil {
		t.Fatal(err)
	}
	if len(status.Seeds) != 2 {
		t.Fatalf("status %+v", status)
	}
	contains(t, "seed plan", ok(t, "seed", "plan", "-plain"), "0 seeds run.")
	contains(t, "seed check", ok(t, "seed", "check"), "The 2 seed files of plant check out, against the database's catalog too.")

	write(t, filepath.Join(dir, "db", "seeds", "plants.yaml"), `description: The plants every environment has
tables:
  - table: plants
    rows:
      - {key: north, code: N, name: North Plant}
      - {key: south, code: S, name: South}
      - {key: east, code: E, name: East}
`)
	contains(t, "seed plan -diff", ok(t, "seed", "plan", "-diff", "-plain"), "+ plants/east", "~ plants/north (name)")

	contains(t, "logins", ok(t, "logins"), "Provisioned "+appUser+".")
	if !canLogIn(t, dsn, appUser, "Plant-app-pass-1") {
		t.Fatal("the provisioned login cannot log in")
	}

	inv := filepath.Join(dir, "docs", "seeds.md")
	contains(t, "inventory", ok(t, "seed", "inventory", "-out", inv), "wrote "+inv)
	text := readFile(t, inv)
	for _, want := range []string{
		"## plant\n",
		"| Seed | Kind | Per tenant | Tables | Description |",
		"| plants | reference | no | plants | The plants every environment has |",
		"| workers | fixture | no | workers | Development workers |",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("inventory lacks %q:\n%s", want, text)
		}
	}
	contains(t, "inventory -check", ok(t, "seed", "inventory", "-out", inv, "-check"), "is up to date")
	if err := os.WriteFile(inv, []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := cli(t, "seed", "inventory", "-out", inv, "-check"); code != 3 || !strings.Contains(errOut, "is out of date") {
		t.Fatalf("stale inventory: exit %d %s", code, errOut)
	}

	write(t, filepath.Join(dir, "db", "fixtures", "workers.yaml"), "tables:\n  - table: workers\n    rows:\n      - {key: bob, plant_id: !ref plants/west, name: Bob}\n")
	code, _, errOut := cli(t, "seed", "check")
	if code != 3 || !strings.Contains(errOut, "plants/west") || !strings.Contains(errOut, "workers.yaml:4:") {
		t.Fatalf("an unknown ref: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "seed", "status"); code != 1 || !strings.Contains(errOut, "plants/west") {
		t.Fatalf("seed status with a broken fixture: exit %d %s", code, errOut)
	}
}
