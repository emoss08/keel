package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// checkProject extends the end-to-end project with a second database of two migration sources
// and a schema stamp, and with an inventory; it returns the directory.
func checkProject(t *testing.T, dsn string) string {
	t.Helper()
	dir := e2eProject(t, dsn)
	files := map[string]string{
		"mail/core/20260101000000_outbox.sql": "CREATE TABLE outbox (id text PRIMARY KEY);\n",
		"mail/sends/20260102000000_sends.sql": "CREATE TABLE sends (id text PRIMARY KEY);\n",
		"keel.yaml": readFile(t, filepath.Join(dir, "keel.yaml")) + `  mail:
    url: postgres://mailer:mail-secret@127.0.0.1:1/mail?connect_timeout=5
    migrations:
      - {name: core, path: mail/core}
      - {name: sends, path: mail/sends, create: true}
    stamp: mail/schema/version_gen.go
`,
	}
	for name, body := range files {
		write(t, filepath.Join(dir, filepath.FromSlash(name)), body)
	}
	write(t, filepath.Join(dir, "keel.yaml"), "inventory: docs/seeds.md\n"+readFile(t, filepath.Join(dir, "keel.yaml")))
	t.Chdir(dir)
	ok(t, "-db", "mail", "migrate", "stamp")
	if out := ok(t, "seed", "inventory"); out != "wrote "+filepath.Join(dir, "docs", "seeds.md")+"\n" {
		t.Fatalf("inventory to the project's path: %q", out)
	}
	return dir
}

func TestCheck(t *testing.T) {
	dsn := database(t)
	dir := checkProject(t, dsn)
	t.Setenv("PLANT_DSN", "postgres://plant:plant-secret@127.0.0.1:1/plant?connect_timeout=5")
	code, out, errOut := cli(t, "check", "-plain")
	if code != 0 {
		t.Fatalf("a clean project: exit %d\n%s%s", code, out, errOut)
	}
	contains(t, "keel check", out, "== plant ==\n", "No lint findings.",
		"The 2 seed files of plant check out; the catalog was not checked: keel check reads it only with -catalog",
		"\n== mail ==\n", "mail/schema/version_gen.go matches the migrations (version 20260102000000)",
		filepath.Join(dir, "docs", "seeds.md")+" is up to date.")
	if strings.Count(out, "is up to date.") != 1 || strings.Contains(out+errOut, "secret") {
		t.Fatalf("the inventory is checked once and no URL is read:\n%s%s", out, errOut)
	}
	if out := ok(t, "-db", "plant", "check", "-plain"); strings.Contains(out, "==") || !strings.Contains(out, "is up to date.") {
		t.Fatalf("check -db:\n%s", out)
	}

	if out := ok(t, "seed", "inventory", "-json"); out != `{"path":"`+filepath.Join(dir, "docs", "seeds.md")+`","written":true}`+"\n" {
		t.Fatalf("seed inventory -json: %s", out)
	}
	if code, _, errOut := cli(t, "seed", "inventory", "-out", dir); code != 1 || !strings.Contains(errOut, "keel: open ") {
		t.Fatalf("an inventory over a directory: exit %d %s", code, errOut)
	}
	code, out, _ = cli(t, "check", "-json")
	if code != 0 {
		t.Fatalf("check -json: exit %d", code)
	}
	var docs []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		var doc map[string]any
		if err := json.Unmarshal([]byte(line), &doc); err != nil {
			t.Fatalf("not JSON lines: %q: %v", line, err)
		}
		docs = append(docs, doc)
	}
	if docs[0]["database"] != "plant" || docs[len(docs)-1]["current"] != true {
		t.Fatalf("check -json: %v", docs)
	}

	t.Setenv("PLANT_DSN", dsn)
	if code, _, errOut := cli(t, "-db", "plant", "check", "-catalog"); code != 3 || !strings.Contains(errOut, "keel: check plant: verify, seed check found problems") {
		t.Fatalf("-catalog before up: exit %d %s", code, errOut)
	}
	ok(t, "-db", "plant", "up")
	contains(t, "check -catalog", ok(t, "-db", "plant", "check", "-catalog", "-plain"), "No drift: 2 tables checked.",
		"check out, against the database's catalog too.")
	contains(t, "a database without seeds opens nothing for -catalog", ok(t, "-db", "mail", "check", "-catalog"), "mail has no seed files.")
	t.Setenv("PLANT_DSN", "postgres://plant:plant-secret@127.0.0.1:1/plant?connect_timeout=5")
	if code, _, errOut := cli(t, "-db", "plant", "check", "-catalog"); code != 1 || !strings.Contains(errOut, "keel: check plant: verify, seed check failed") ||
		strings.Contains(errOut, "plant-secret") {
		t.Fatalf("-catalog with an unreachable database: exit %d %s", code, errOut)
	}

	if err := os.Remove(filepath.Join(dir, "docs", "seeds.md")); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := cli(t, "-db", "mail", "check"); code != 3 || !strings.Contains(errOut, "seeds.md is missing") {
		t.Fatalf("a missing inventory: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "-db", "plant", "seed", "check"); code != 0 {
		t.Fatalf("seed check skips the catalog of a database it cannot reach: exit %d %s", code, errOut)
	}
	for _, args := range [][]string{{"check", "x"}, {"check", "-bogus"}, {"-db", "nope", "check"}} {
		if code, _, _ := cli(t, args...); code != 2 {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
	t.Chdir(t.TempDir())
	if code, _, errOut := cli(t, "check"); code != 2 || !strings.Contains(errOut, "keel: check runs against a project file") {
		t.Fatalf("check without a project: exit %d %s", code, errOut)
	}
}

func TestCheckProblems(t *testing.T) {
	dir := checkProject(t, "")
	write(t, filepath.Join(dir, "db/migrations/20260102000000_serial.sql"), "ALTER TABLE plants ADD COLUMN region text NOT NULL;\n")
	write(t, filepath.Join(dir, "mail/core/20260103000000_more.sql"), "CREATE TABLE more (id text PRIMARY KEY);\n")
	write(t, filepath.Join(dir, "db/fixtures/workers.yaml"), "tables:\n  - table: workers\n    rows:\n      - {key: ada, plant_id: !ref plants/west, name: Ada}\n")
	code, out, errOut := cli(t, "check", "-plain")
	if code != 3 {
		t.Fatalf("exit %d\n%s%s", code, out, errOut)
	}
	contains(t, "problems", out+errOut, "== mail ==", "ADD COLUMN region NOT NULL without a DEFAULT", "plants/west", "is stale",
		"keel: check plant: migrate lint, seed check found problems",
		"keel: check mail: migrate stamp, seed inventory found problems")

	write(t, filepath.Join(dir, "keel.yaml"), strings.Replace(readFile(t, filepath.Join(dir, "keel.yaml")),
		"environment: development", "environment: moon", 1))
	code, out, errOut = cli(t, "check", "-plain")
	if code != 1 || !strings.Contains(errOut, "keel: check plant: migrations failed") ||
		!strings.Contains(out, "== mail ==") {
		t.Fatalf("a failure beats problems and the next database still runs: exit %d\n%s%s", code, out, errOut)
	}
	if err := os.RemoveAll(filepath.Join(dir, "mail", "core")); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := cli(t, "-db", "mail", "check"); code != 1 || !strings.Contains(errOut, "keel: check mail: migrate lint, migrate stamp failed") {
		t.Fatalf("a missing migration directory: exit %d %s", code, errOut)
	}
}

func TestProjectMigrateCreate(t *testing.T) {
	dir := checkProject(t, "")
	contains(t, "create: true", ok(t, "-db", "mail", "migrate", "create", "-plain", "add_bounces"), filepath.Join(dir, "mail", "sends"))
	contains(t, "-source", ok(t, "-db", "mail", "migrate", "create", "-plain", "-source", "core", "add_queue"), filepath.Join(dir, "mail", "core"))
	contains(t, "the only source", ok(t, "-db", "plant", "migrate", "create", "-plain", "add_shifts"), filepath.Join(dir, "db", "migrations"))
	write(t, filepath.Join(dir, "keel.yaml"), strings.Replace(readFile(t, filepath.Join(dir, "keel.yaml")), ", create: true", "", 1))
	if code, _, errOut := cli(t, "-db", "mail", "migrate", "create", "add_x"); code != 2 ||
		!strings.Contains(errOut, "the migrations have several sources (core, sends): name one with -source") {
		t.Fatalf("no marked source: exit %d %s", code, errOut)
	}
}

func TestCheckRunsEveryDatabase(t *testing.T) {
	dir := checkProject(t, "")
	write(t, filepath.Join(dir, "keel.yaml"), strings.Replace(readFile(t, filepath.Join(dir, "keel.yaml")),
		"stamp: mail/schema/version_gen.go", "stamp: ../version_gen.go", 1))
	write(t, filepath.Join(dir, "db/migrations/20260102000000_serial.sql"), "ALTER TABLE plants ADD COLUMN region text NOT NULL;\n")
	code, out, errOut := cli(t, "check", "-plain")
	if code != 1 || !strings.Contains(errOut, `"../version_gen.go" must be a path inside the project directory`) ||
		!strings.Contains(out+errOut, "ADD COLUMN region NOT NULL without a DEFAULT") {
		t.Fatalf("a database that does not resolve stops keel check: exit %d\n%s%s", code, out, errOut)
	}
	write(t, filepath.Join(dir, "keel.yaml"), strings.Replace(readFile(t, filepath.Join(dir, "keel.yaml")),
		"  mail:", "  aaa:\n    url: x\n    migrations: [{name: a, path: ../nowhere}]\n  mail:", 1))
	code, out, errOut = cli(t, "check", "-plain")
	if code != 1 || !strings.Contains(out, "== mail ==") || !strings.Contains(out+errOut, "ADD COLUMN region NOT NULL without a DEFAULT") {
		t.Fatalf("the databases after one that does not resolve are not checked: exit %d\n%s%s", code, out, errOut)
	}
}
