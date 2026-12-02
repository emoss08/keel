package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// driftManifest describes tables the drift database's migration contradicts in every way verify
// reports: a missing table, a column of another type, a nullable column, an enum label, a missing
// column and tenant column, a default, a primary key and a foreign key.
const driftManifest = `{
  "version": 2,
  "tables": [
    {"name": "crews", "model": "plant.Crew", "primaryKey": ["id"],
     "columns": [{"name": "id", "field": "ID", "kind": "string", "type": "text"}]},
    {"name": "plants", "model": "plant.Plant", "primaryKey": ["id"], "columns": [
      {"name": "id", "field": "ID", "kind": "string", "type": "text", "autoId": true},
      {"name": "code", "field": "Code", "kind": "string", "type": "text"},
      {"name": "name", "field": "Name", "kind": "string", "type": "text"},
      {"name": "kind", "field": "Kind", "kind": "string", "type": "plant_kind", "declared": true,
       "enum": ["north", "south", "east"]},
      {"name": "region", "field": "Region", "kind": "string", "type": "text"}
    ]},
    {"name": "shifts", "model": "plant.Shift", "primaryKey": ["id"],
     "columns": [{"name": "id", "field": "ID", "kind": "string", "type": "text"}]},
    {"name": "workers", "model": "plant.Worker", "primaryKey": ["id"], "tenant": ["org_id"], "columns": [
      {"name": "id", "field": "ID", "kind": "string", "type": "text"},
      {"name": "org_id", "field": "OrgID", "kind": "string", "type": "text"},
      {"name": "plant_id", "field": "PlantID", "kind": "string", "type": "text"},
      {"name": "name", "field": "Name", "kind": "string", "type": "text"},
      {"name": "hired", "field": "Hired", "kind": "int64", "type": "bigint", "nullable": true, "default": true}
    ], "references": [{"columns": ["plant_id"], "table": "plants", "toColumns": ["id"]}]}
  ]
}
`

// driftMigration is the drift database's schema.
const driftMigration = `CREATE TYPE plant_kind AS ENUM ('north', 'south');
CREATE TABLE shifts (id text PRIMARY KEY);
CREATE TABLE plants (id text PRIMARY KEY, code integer NOT NULL, name text, kind plant_kind NOT NULL);
CREATE TABLE workers (id text NOT NULL, plant_id text NOT NULL REFERENCES shifts (id), name text NOT NULL, hired bigint);
`

// driftWants are the drifts of the drift database, as kind table.column.
var driftWants = []string{
	"missing_table crews.",
	"type plants.code",
	"nullable plants.name",
	"enum plants.kind",
	"missing_column plants.region",
	"missing_column workers.org_id",
	"default workers.hired",
	"primary_key workers.",
	"foreign_key workers.plant_id",
}

// verifyProject extends the end-to-end project with three databases after plant: bare, which has
// no schema manifest; drift, whose migration contradicts its manifest; and after, which -all never
// reaches. It returns the directory.
func verifyProject(t *testing.T, plantDSN, driftDSN string) string {
	t.Helper()
	dir := e2eProject(t, plantDSN)
	write(t, filepath.Join(dir, "drift", "migrations", "20260101000000_drift.sql"), driftMigration)
	write(t, filepath.Join(dir, "drift", "keel.schema.json"), driftManifest)
	write(t, filepath.Join(dir, "keel.yaml"), readFile(t, filepath.Join(dir, "keel.yaml"))+`  bare:
    url: postgres://bare:bare-secret@127.0.0.1:1/bare?connect_timeout=5
    migrations: [{name: bare, path: drift/migrations}]
  drift:
    url: ${DRIFT_DSN}
    migrations: [{name: drift, path: drift/migrations}]
    schema: drift/keel.schema.json
  after:
    url: postgres://after:after-secret@127.0.0.1:1/after?connect_timeout=5
    migrations: [{name: after, path: db/migrations}]
    schema: db/keel.schema.json
`)
	t.Setenv("DRIFT_DSN", driftDSN)
	t.Chdir(dir)
	return dir
}

// verifyDoc is keel verify's JSON document.
type verifyDoc struct {
	Tables int
	Drifts []struct{ Kind, Table, Column, Field, Detail, Fix string }
}

// drifts lists doc's drifts as kind table.column.
func (doc verifyDoc) drifts() []string {
	out := make([]string, 0, len(doc.Drifts))
	for _, d := range doc.Drifts {
		out = append(out, d.Kind+" "+d.Table+"."+d.Column)
	}
	return out
}

func TestProjectVerify(t *testing.T) {
	dir := verifyProject(t, database(t), database(t))
	code, out, errOut := cli(t, "-db", "plant", "verify", "-plain")
	if code != 3 || !strings.Contains(out, "missing_table plants (Plant)") || !strings.Contains(out, "2 drifts in 2 tables.") ||
		!strings.Contains(errOut, "keelcli: verify found 2 drifts") {
		t.Fatalf("verify before up: exit %d\n%s%s", code, out, errOut)
	}
	ok(t, "-db", "plant", "up")
	ok(t, "-db", "drift", "up")
	if out := ok(t, "-db", "plant", "verify", "-plain"); out != "No drift: 2 tables checked.\n" {
		t.Fatalf("a clean database:\n%s", out)
	}
	if out := ok(t, "-db", "plant", "verify", "-json"); out != `{"tables":2,"drifts":[]}`+"\n" {
		t.Fatalf("a clean database -json:\n%s", out)
	}

	code, out, errOut = cli(t, "-db", "drift", "verify", "-plain")
	if code != 3 {
		t.Fatalf("drift: exit %d\n%s%s", code, out, errOut)
	}
	contains(t, "verify", out+errOut,
		"missing_table crews (Crew)\n  the table does not exist\n",
		"type plants.code (Plant.Code)\n  a string field cannot hold the column's type int4\n  fix: change the column to text, or change Plant.Code's type\n",
		"nullable plants.name (Plant.Name)\n  the column is nullable but the string field cannot hold NULL\n",
		"enum plants.kind (Plant.Kind)\n  the enum type plant_kind lacks east\n  fix: add them in a migration (ALTER TYPE plant_kind ADD VALUE 'east')\n",
		"missing_column plants.region (Plant.Region)\n  the column does not exist\n",
		"missing_column workers.org_id (Worker.OrgID)\n  the tenant column does not exist\n",
		"default workers.hired (Worker.Hired)\n  the field is tagged default but the column has no default\n",
		"primary_key workers (Worker)\n  the model's pk columns are (id) but the table has no primary key\n",
		"foreign_key workers.plant_id (Worker)\n  the foreign key workers_plant_id_fkey on (plant_id) refers to shifts (id), but the relation joins plants (id)\n",
		"9 drifts in 4 tables.\n", "keelcli: verify found 9 drifts")

	code, out, _ = cli(t, "-db", "drift", "verify", "-json")
	var doc verifyDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil || code != 3 {
		t.Fatalf("verify -json: exit %d %v\n%s", code, err, out)
	}
	if got := doc.drifts(); doc.Tables != 4 || strings.Join(got, "\n") != strings.Join(driftWants, "\n") {
		t.Fatalf("verify -json drifts\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(driftWants, "\n"))
	}
	for _, d := range doc.Drifts {
		if d.Detail == "" || d.Fix == "" || d.Field == "" {
			t.Fatalf("a drift without a detail, fix or field: %+v", d)
		}
	}

	if code, _, errOut := cli(t, "-db", "bare", "verify"); code != 2 ||
		!strings.Contains(errOut, "keel: bare has no schema manifest to verify: set its schema in "+filepath.Join(dir, "keel.yaml")+
			" and run keel gen -manifest") {
		t.Fatalf("verify without a manifest: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "-db", "drift", "verify", "x"); code != 2 || !strings.Contains(errOut, "verify takes no arguments") {
		t.Fatalf("verify x: exit %d %s", code, errOut)
	}
}

func TestProjectVerifyAll(t *testing.T) {
	verifyProject(t, database(t), database(t))
	ok(t, "-db", "plant", "up")
	ok(t, "-db", "drift", "up")
	code, out, errOut := cli(t, "verify", "-all", "-plain")
	if code != 3 || !strings.HasPrefix(out, "== plant ==\nNo drift: 2 tables checked.\n\n== bare ==\nbare has no schema manifest to verify.\n\n== drift ==\n") ||
		!strings.HasSuffix(out, "9 drifts in 4 tables.\n") || strings.Contains(out, "== after ==") {
		t.Fatalf("verify -all stops at the database with drift: exit %d\n%s%s", code, out, errOut)
	}

	code, out, _ = cli(t, "verify", "-all", "-json")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 3 || len(lines) != 5 || lines[0] != `{"database":"plant"}` || lines[1] != `{"tables":2,"drifts":[]}` ||
		lines[2] != `{"database":"bare"}` || lines[3] != `{"database":"drift"}` {
		t.Fatalf("verify -all -json: exit %d\n%s", code, out)
	}
	var doc verifyDoc
	if err := json.Unmarshal([]byte(lines[4]), &doc); err != nil || len(doc.Drifts) != len(driftWants) {
		t.Fatalf("verify -all -json drift document: %v\n%s", err, lines[4])
	}

	if err := os.Remove(filepath.Join("drift", "keel.schema.json")); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut := cli(t, "verify", "-all", "-plain"); code != 1 || strings.Contains(out, "== after ==") ||
		!strings.Contains(errOut, "keelcli: verify: schema manifest (keel gen -manifest writes it): open ") {
		t.Fatalf("verify -all stops at a database that fails: exit %d\n%s%s", code, out, errOut)
	}
}

func TestProjectVerifyStaleManifest(t *testing.T) {
	dir := verifyProject(t, database(t), database(t))
	ok(t, "-db", "plant", "up")
	manifest := filepath.Join(dir, "db", "keel.schema.json")
	write(t, manifest, strings.Replace(e2eManifest, `"version": 2`, `"version": 1`, 1))
	code, out, errOut := cli(t, "-db", "plant", "verify")
	if code != 1 || out != "" || !strings.Contains(errOut, fmt.Sprintf("keelcli: verify: %s: schema: read manifest: "+
		"version 1 was written by an older keel gen; run keel gen -manifest again to write version 2", manifest)) {
		t.Fatalf("a manifest of an older keel gen: exit %d\n%s%s", code, out, errOut)
	}
	write(t, manifest, e2eManifest+"{")
	if code, _, errOut := cli(t, "-db", "plant", "verify"); code != 1 || !strings.Contains(errOut, "data after the manifest") {
		t.Fatalf("a broken manifest: exit %d %s", code, errOut)
	}
	if code, _, errOut := cli(t, "-db", "plant", "seed", "check"); code != 3 || !strings.Contains(errOut, "data after the manifest") {
		t.Fatalf("seed check reads the same manifest: exit %d %s", code, errOut)
	}
}

func TestCheckCatalogVerifies(t *testing.T) {
	verifyProject(t, database(t), database(t))
	ok(t, "-db", "plant", "up")
	ok(t, "-db", "drift", "up")
	out := ok(t, "-db", "plant", "check", "-catalog", "-plain")
	contains(t, "check -catalog", out, "No drift: 2 tables checked.", "check out, against the database's catalog too.")
	if out := ok(t, "-db", "plant", "check", "-plain"); strings.Contains(out, "drift") {
		t.Fatalf("check without -catalog verifies:\n%s", out)
	}
	if out := ok(t, "-db", "bare", "check", "-plain"); strings.Contains(out, "drift") {
		t.Fatalf("check of a database without a manifest verifies:\n%s", out)
	}
	code, out, errOut := cli(t, "-db", "drift", "check", "-catalog", "-plain")
	if code != 3 || !strings.Contains(out, "9 drifts in 4 tables.") ||
		!strings.Contains(errOut, "keel: check drift: verify found problems") {
		t.Fatalf("check -catalog with drift: exit %d\n%s%s", code, out, errOut)
	}
	code, out, _ = cli(t, "-db", "drift", "check", "-catalog", "-json")
	if code != 3 || !strings.Contains(out, `{"tables":4,"drifts":[{"kind":"missing_table","table":"crews"`) {
		t.Fatalf("check -catalog -json with drift: exit %d\n%s", code, out)
	}
}
