package project

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// seedProject is a project of two databases whose seeds refer across them.
const seedProject = `version: 1
databases:
  identity:
    url: postgres://localhost/identity
    environment: development
    migrations: [{name: identity, path: identity/migrations}]
    schema: identity/keel.schema.json
    seeds: identity/seeds
    fixtures: identity/fixtures
    outbox: {table: outbox_events, idPrefix: evt_, idColumn: event_id, type: type, payload: payload}
    effects:
      - tables: [organizations]
        emit: {type: org.changed, per: row, payload: {id: $row.id}}
  tms:
    url: postgres://localhost/tms
    environment: production
    migrations: [{name: tms, path: tms/migrations}]
    schema: tms/keel.schema.json
    seeds: tms/seeds
  bare:
    url: postgres://localhost/bare
    migrations: [{name: bare, path: bare/migrations}]
`

// manifest is a schema manifest of one table with derived IDs.
func manifest(table, prefix string, refs ...string) string {
	cols := `{"name": "id", "type": "text", "autoId": true}, {"name": "name", "type": "text"}`
	var references []string
	for _, r := range refs {
		col := strings.TrimSuffix(r, "s") + "_id"
		cols += `, {"name": "` + col + `", "type": "text"}`
		references = append(references, `{"columns": ["`+col+`"], "table": "`+r+`", "toColumns": ["id"]}`)
	}
	return `{"version": 1, "tables": [{"name": "` + table + `", "model": "m.M", "idPrefix": "` + prefix +
		`", "primaryKey": ["id"], "columns": [` + cols + `], "references": [` + strings.Join(references, ", ") + `]}]}`
}

// seedFiles are the files of seedProject.
func seedFiles() map[string]string {
	return map[string]string{
		FileName:                         seedProject,
		"identity/keel.schema.json":      manifest("organizations", "org_"),
		"identity/seeds/orgs.yaml":       "description: The organizations\ntables:\n  - table: organizations\n    rows:\n      - {key: acme, name: Acme}\n",
		"identity/fixtures/devorgs.yaml": "description: Development organizations\ntables:\n  - table: organizations\n    rows:\n      - {key: dev, name: Dev}\n",
		"tms/keel.schema.json":           manifest("shipments", "shp_", "organizations"),
		"tms/seeds/shipments.yaml":       "tables:\n  - table: shipments\n    rows:\n      - {key: first, name: First, organization_id: !ref identity:organizations/acme}\n",
	}
}

// seedLoad writes files and loads their project, closing it when the test ends.
func seedLoad(t *testing.T, files map[string]string) *Project {
	t.Helper()
	p, err := load(filepath.Join(write(t, files), FileName), env{}.lookup)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	return p
}

func TestSeeds(t *testing.T) {
	p := seedLoad(t, seedFiles())
	identity, err := p.Database("identity")
	if err != nil {
		t.Fatal(err)
	}
	set, err := p.Seeds(identity, true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, s := range set.Seeds() {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	if strings.Join(names, ",") != "devorgs,orgs" {
		t.Fatalf("seeds %v", names)
	}
	set, err = p.Seeds(identity, false)
	if err != nil || len(set.Seeds()) != 1 {
		t.Fatalf("without fixtures: %v", err)
	}
	tms, err := p.Database("tms")
	if err != nil {
		t.Fatal(err)
	}
	set, err = p.Seeds(tms, false)
	if err != nil {
		t.Fatalf("a cross-database ref: %v", err)
	}
	acme, ok := set.Key("shipments", "first")
	if !ok || !strings.HasPrefix(acme, "shp_") {
		t.Fatalf("key %q %v", acme, ok)
	}

	a, err := App(p, identity)
	if err != nil || a.Seeds == nil || len(a.Seeds.Seeds()) != 2 {
		t.Fatalf("development app: %v", err)
	}
	a, err = App(p, tms)
	if err != nil || a.Seeds == nil || len(a.Seeds.Seeds()) != 1 {
		t.Fatalf("production app: %v", err)
	}
	bare, err := p.Database("bare")
	if err != nil {
		t.Fatal(err)
	}
	if a, err := App(p, bare); err != nil || a.Seeds != nil {
		t.Fatalf("a database without seeds: %v", err)
	}
}

func TestSeedsProblems(t *testing.T) {
	cases := []struct {
		name  string
		edit  func(files map[string]string)
		db    string
		wants []string
	}{
		{"missing seeds directory", func(f map[string]string) { delete(f, "identity/seeds/orgs.yaml") }, "identity",
			[]string{"project: identity: seeds directory: open ", "identity/seeds: no such file or directory"}},
		{"seeds is a file", func(f map[string]string) {
			delete(f, "identity/seeds/orgs.yaml")
			f["identity/seeds"] = "x"
		}, "identity", []string{"project: identity: seeds directory identity/seeds is not a directory"}},
		{"missing manifest", func(f map[string]string) { delete(f, "identity/keel.schema.json") }, "identity",
			[]string{"project: identity: schema manifest (keel gen -manifest identity/keel.schema.json writes it): open "}},
		{"bad manifest", func(f map[string]string) { f["identity/keel.schema.json"] = "{" }, "identity",
			[]string{"project: identity: identity/keel.schema.json: "}},
		{"broken peer", func(f map[string]string) { f["identity/keel.schema.json"] = "{" }, "tms",
			[]string{"project: identity: identity/keel.schema.json: "}},
		{"bad seed file", func(f map[string]string) { f["identity/seeds/orgs.yaml"] = "tables: 5\n" }, "identity",
			[]string{"project: identity: ", "orgs.yaml:1:"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			files := seedFiles()
			c.edit(files)
			p := seedLoad(t, files)
			db, err := p.Database(c.db)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Seeds(db, true)
			if err == nil {
				t.Fatal("no error")
			}
			for _, want := range c.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("%v lacks %q", err, want)
				}
			}
			if _, err := App(p, db); err == nil {
				t.Fatal("App loaded broken seeds")
			}
		})
	}
	files := seedFiles()
	files[FileName] = strings.Replace(seedProject, "url: postgres://localhost/tms", "url: postgres://localhost/tms\n    envFile: tms.env", 1)
	files["tms.env"] = "broken\n"
	p := seedLoad(t, files)
	identity, err := p.Database("identity")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Seeds(identity, true); err != nil {
		t.Fatalf("a database that does not need the broken one: %v", err)
	}
	files[FileName] = strings.Replace(seedProject, "url: postgres://localhost/identity", "url: postgres://localhost/identity\n    envFile: identity.env", 1)
	files["identity.env"] = "broken\n"
	delete(files, "tms.env")
	p = seedLoad(t, files)
	tms, err := p.Database("tms")
	if err != nil {
		t.Fatal(err)
	}
	_, err = p.Seeds(tms, false)
	if err == nil || !strings.Contains(err.Error(), "unknown database identity") || !strings.Contains(err.Error(), "identity.env:1: expected NAME=value") {
		t.Fatalf("a peer that does not resolve: %v", err)
	}
}

func TestSeedsCloseReleasesTheTrees(t *testing.T) {
	p := seedLoad(t, seedFiles())
	identity, err := p.Database("identity")
	if err != nil {
		t.Fatal(err)
	}
	set, err := p.Seeds(identity, false)
	if err != nil {
		t.Fatal(err)
	}
	in := set.Registry().Seeds()[0].Inputs[0]
	if _, err := fs.ReadFile(in.FS, in.Path); err != nil {
		t.Fatalf("an input before Close: %v", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ReadFile(in.FS, in.Path); err == nil {
		t.Fatal("an input read after Close")
	}
	if err := p.Close(); err != nil {
		t.Fatalf("a second Close: %v", err)
	}
}
