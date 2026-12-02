package keelcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/emoss08/keel/schema"
)

// sampleItems is the sample's items table as a model would describe it, its id read as idKind and
// its state with flags stateFlags.
func sampleItems(idKind schema.Kind, stateFlags schema.ColFlag) *schema.Table {
	t := &schema.Table{Name: "items", Model: "sample.Item", Columns: []schema.Column{
		{Name: "id", Field: "ID", Kind: idKind, Flags: schema.FlagPK},
		{Name: "tenant_id", Field: "TenantID", Kind: schema.KindString},
		{Name: "name", Field: "Name", Kind: schema.KindString},
		{Name: "state", Field: "State", Kind: schema.KindString, Flags: stateFlags},
	}}
	schema.Derive(t)
	return t
}

func TestVerifyCommand(t *testing.T) {
	s := newSample(t)
	s.run(t, "migrate", "up", "-plain").expect(t, ExitOK)
	help := s.run(t, "help")
	if strings.Contains(help.stdout, "verify") {
		t.Fatalf("verify listed without Tables:\n%s", help.stdout)
	}

	tables := []*schema.Table{sampleItems(schema.KindInt32, schema.FlagNullable)}
	s.app.Tables = func() []*schema.Table { return tables }
	s.run(t, "help").expect(t, ExitOK, "verify", "compare the models with the database's tables")
	s.run(t, "verify", "-plain").expect(t, ExitOK, "No drift: 1 table checked.")

	tables = []*schema.Table{sampleItems(schema.KindInt16, 0)}
	s.run(t, "verify", "-plain").expect(t, ExitProblems,
		"type items.id (Item.ID)\n  a int16 field cannot hold the column's type int4\n  fix: change the column to smallint",
		"nullable items.state (Item.State)\n  the column is nullable",
		"2 drifts in 1 table.",
		"keelcli: verify found 2 drifts")

	var doc struct {
		Tables int
		Drifts []struct{ Kind, Table, Column, Field, Detail, Fix string }
	}
	out := s.run(t, "verify", "-json")
	if out.code != ExitProblems {
		t.Fatalf("exit %d:\n%s%s", out.code, out.stdout, out.stderr)
	}
	jsonDoc(t, out.stdout, &doc)
	if doc.Tables != 1 || len(doc.Drifts) != 2 || doc.Drifts[0].Kind != "type" || doc.Drifts[1].Column != "state" ||
		doc.Drifts[1].Fix == "" {
		t.Fatalf("json %+v", doc)
	}
}

// writeManifest writes the schema manifest of tables and returns its path.
func writeManifest(t *testing.T, tables ...*schema.Table) string {
	t.Helper()
	b, err := schema.NewManifest(tables).Encode()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "keel.schema.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestVerifyCommandFromAManifest(t *testing.T) {
	s := newSample(t)
	s.run(t, "migrate", "up", "-plain").expect(t, ExitOK)
	s.app.Manifest = writeManifest(t, sampleItems(schema.KindInt32, schema.FlagNullable))
	s.run(t, "help").expect(t, ExitOK, "verify", "compare the models with the database's tables")
	s.run(t, "verify", "-plain").expect(t, ExitOK, "No drift: 1 table checked.")

	drifted := sampleItems(schema.KindInt16, 0)
	s.app.Manifest = writeManifest(t, drifted)
	fromManifest := s.run(t, "verify", "-json")
	s.app.Tables = func() []*schema.Table { return []*schema.Table{drifted} }
	fromTables := s.run(t, "verify", "-json")
	if fromManifest.code != ExitProblems || fromManifest.stdout != fromTables.stdout {
		t.Fatalf("the manifest and the tables verify differently: exit %d\n%s\n%s", fromManifest.code,
			fromManifest.stdout, fromTables.stdout)
	}
	s.app.Tables = nil

	old := filepath.Join(t.TempDir(), "old.json")
	if err := os.WriteFile(old, []byte(`{"version": 1, "tables": []}`), 0o644); err != nil {
		t.Fatal(err)
	}
	s.app.Manifest = old
	s.run(t, "verify").expect(t, ExitFailure, "keelcli: verify: "+old+": schema: read manifest: version 1 was "+
		"written by an older keel gen; run keel gen -manifest again to write version 2")
	s.app.Manifest = filepath.Join(t.TempDir(), "none.json")
	s.run(t, "verify").expect(t, ExitFailure, "keelcli: verify: schema manifest (keel gen -manifest writes it): open ")
}
