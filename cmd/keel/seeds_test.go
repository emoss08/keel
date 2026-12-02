package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// inventoryProject is a project whose databases need no server: one with a per-tenant seed, one
// without seeds.
const inventoryProject = `version: 1
databases:
  notes:
    url: ""
    migrations: [{name: notes, path: migrations}]
    schema: keel.schema.json
    tenants: {columns: [org_id]}
    seeds: seeds
  empty:
    url: ""
    migrations: [{name: empty, path: migrations}]
`

// inventoryManifest is notes' schema manifest: one tenant table.
const inventoryManifest = `{"version": 1, "tables": [{"name": "notes", "model": "m.Note", "idPrefix": "nte_",
  "primaryKey": ["id", "org_id"], "columns": [{"name": "id", "type": "text", "autoId": true},
  {"name": "org_id", "type": "text"}, {"name": "body", "type": "text"}]}]}`

func inventoryDir(t *testing.T, edit func(files map[string]string)) string {
	t.Helper()
	files := map[string]string{
		"keel.yaml":        inventoryProject,
		"keel.schema.json": inventoryManifest,
		"migrations/.keep": "",
		"seeds/notes.yaml": "perTenant: true\ndescription: Every tenant's | welcome\n  note\ntables:\n  - table: notes\n    rows: [{key: hi, body: Hi}]\n",
	}
	edit(files)
	dir := t.TempDir()
	for name, body := range files {
		write(t, filepath.Join(dir, name), body)
	}
	return dir
}

func TestSeedInventory(t *testing.T) {
	dir := inventoryDir(t, func(map[string]string) {})
	out := filepath.Join(dir, "docs", "seeds.md")
	ok(t, "-project", dir, "-db", "notes", "seed", "inventory", "-out", out)
	want := "# Seeds\n\nWritten by keel seed inventory from keel.yaml; do not edit.\n\n## notes\n\n" +
		"| Seed | Kind | Per tenant | Tables | Description |\n|---|---|---|---|---|\n" +
		"| notes | reference | yes | notes | Every tenant's \\| welcome note |\n\n## empty\n\nNo seed files.\n"
	if got := readFile(t, out); got != want {
		t.Fatalf("inventory:\n%s", got)
	}
	if got := ok(t, "-project", dir, "-db", "notes", "seed", "check", "-plain"); !strings.HasPrefix(got,
		"The 1 seed file of notes check out; the catalog was not checked: keelcli: no database configured: project: ") ||
		!strings.HasSuffix(got, "keel.yaml:4:10: databases.notes.url: the URL is empty\n") {
		t.Fatalf("seed check: %q", got)
	}
	for _, args := range [][]string{{"seed", "inventory", "-bogus"}, {"seed", "check", "-bogus"}} {
		if code, _, _ := cli(t, append([]string{"-project", dir, "-db", "notes"}, args...)...); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
}

func TestSeedInventoryProblems(t *testing.T) {
	dir := inventoryDir(t, func(files map[string]string) {
		files["keel.yaml"] = strings.Replace(inventoryProject, "  empty:\n    url: \"\"\n",
			"  empty:\n    url: \"\"\n    envFile: empty.env\n", 1)
		files["empty.env"] = "broken\n"
		files["seeds/notes.yaml"] = "tables: 5\n"
	})
	out := filepath.Join(dir, "seeds.md")
	code, _, errOut := cli(t, "-project", dir, "-db", "notes", "seed", "inventory", "-out", out)
	if code != 3 || !strings.Contains(errOut, "project: notes: seedfile: seeds/notes.yaml:1:") ||
		!strings.Contains(errOut, "empty.env:1: expected NAME=value") {
		t.Fatalf("exit %d\n%s", code, errOut)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("an inventory with problems was written: %v", err)
	}
}

func TestProjectDiscoveryInARemovedDirectory(t *testing.T) {
	gone := t.TempDir()
	t.Chdir(gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := cli(t, "migrate", "status"); code != 2 || !strings.HasPrefix(errOut, "keel: ") {
		t.Fatalf("exit %d %s", code, errOut)
	}
}
