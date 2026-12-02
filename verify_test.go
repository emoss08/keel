package keel_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/internal/testmodels/fleet"
	"github.com/emoss08/keel/internal/testmodels/fleet/fleetdb"
	"github.com/emoss08/keel/internal/testmodels/keeltables"
	"github.com/emoss08/keel/schema"
)

// TestVerifyGeneratedTables finds no drift between the test models and the test migrations; the
// PostGIS tests create the places and zones tables themselves.
func TestVerifyGeneratedTables(t *testing.T) {
	d := db(t)
	var tables []*schema.Table
	for _, tb := range keeltables.All() {
		if tb.Name != "places" && tb.Name != "zones" {
			tables = append(tables, tb)
		}
	}
	drifts, err := keel.Verify(context.Background(), d, tables)
	ok(t, err)
	for _, dr := range drifts {
		t.Errorf("drift: %s", dr)
	}
}

// verifyTable builds a hand-written table named name with the columns and relations given.
func verifyTable(name, model string, cols []schema.Column, rels ...schema.Relation) *schema.Table {
	t := &schema.Table{Name: name, Model: "app." + model, Columns: cols, Relations: rels}
	schema.Derive(t)
	return t
}

// TestVerifyReportsDrift checks tables built to differ from their models in every way Verify
// reports.
func TestVerifyReportsDrift(t *testing.T) {
	d := db(t)
	raw := make([]byte, 4)
	_, _ = rand.Read(raw)
	p := "vt_" + hex.EncodeToString(raw) + "_"
	ctx := context.Background()
	_, err := keel.Pool(d).Exec(ctx, fmt.Sprintf(`
CREATE DOMAIN %[1]sword AS text NOT NULL;
CREATE TABLE %[1]sx (
    id text NOT NULL,
    org text NOT NULL,
    small bigint NOT NULL,
    name integer NOT NULL,
    note text,
    label %[1]sword,
    total numeric GENERATED ALWAYS AS (1) STORED NOT NULL,
    doc text NOT NULL,
    words text NOT NULL,
    seq bigint GENERATED ALWAYS AS IDENTITY,
    tags text[] NOT NULL,
    PRIMARY KEY (id)
);
CREATE TABLE %[1]sy (id text NOT NULL, org text NOT NULL, PRIMARY KEY (id, org));
CREATE TABLE %[1]sxy (x_id text NOT NULL, y_id integer NOT NULL);
CREATE TABLE %[1]sz (id text PRIMARY KEY);
CREATE VIEW %[1]sv AS SELECT id, note FROM %[1]sx;`, p))
	ok(t, err)
	t.Cleanup(func() {
		_, _ = keel.Pool(d).Exec(context.Background(), fmt.Sprintf(`DROP VIEW %[1]sv; DROP TABLE %[1]sx, %[1]sy, %[1]sxy, %[1]sz;
			DROP DOMAIN %[1]sword`, p))
	})
	y := verifyTable(p+"y", "Y", []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK},
		{Name: "org", Field: "Org", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagTenant},
	})
	z := verifyTable(p+"z", "Z", []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK},
		{Name: "x_id", Field: "XID", Kind: schema.KindString},
	})
	x := verifyTable(p+"x", "X", []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK},
		{Name: "org", Field: "Org", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagTenant},
		{Name: "small", Field: "Small", Kind: schema.KindInt16},
		{Name: "name", Field: "Name", Kind: schema.KindString},
		{Name: "note", Field: "Note", Kind: schema.KindString},
		{Name: "label", Field: "Label", Kind: schema.KindString},
		{Name: "total", Field: "Total", Kind: schema.KindFloat64},
		{Name: "doc", Field: "Doc", Kind: schema.KindJSON, Flags: schema.FlagJSONB},
		{Name: "words", Field: "Words", Kind: schema.KindTSVector},
		{Name: "seq", Field: "Seq", Kind: schema.KindInt64},
		{Name: "tags", Field: "Tags", Kind: schema.KindStringArray},
		{Name: "gone", Field: "Gone", Kind: schema.KindInt32},
		{Name: "rank", Field: "Rank", Kind: schema.KindFloat64, Flags: schema.FlagComputed},
	},
		schema.Relation{Name: "Ys", Kind: schema.ManyToMany, Target: y, Local: []int32{0}, Remote: []int32{0},
			JoinTable: p + "xy", JoinLocal: []string{"x_id"}, JoinRemote: []string{"y_id"}},
		schema.Relation{Name: "Others", Kind: schema.ManyToMany, Target: y, Local: []int32{0}, Remote: []int32{0},
			JoinTable: p + "none", JoinLocal: []string{"x_id"}, JoinRemote: []string{"y_id"}},
		schema.Relation{Name: "Zs", Kind: schema.HasMany, Target: z, Local: []int32{0}, Remote: []int32{1}},
		schema.Relation{Name: "Lost", Kind: schema.BelongsTo, Local: []int32{0}, Remote: []int32{0}},
	)
	view := verifyTable(p+"v", "V", []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK},
		{Name: "note", Field: "Note", Kind: schema.KindString},
	})
	w := verifyTable(p+"w", "W", []schema.Column{{Name: "id", Field: "ID", Kind: schema.KindString}})
	drifts, err := keel.Verify(ctx, d, []*schema.Table{x, y, view, w, x})
	ok(t, err)
	var got []string
	for _, dr := range drifts {
		got = append(got, fmt.Sprintf("%s %s.%s %s", dr.Kind, strings.TrimPrefix(dr.Table, p), dr.Column, dr.Field))
		if dr.Detail == "" || dr.Fix == "" || !strings.Contains(dr.String(), dr.Fix) {
			t.Errorf("drift without a detail or fix: %#v", dr)
		}
	}
	want := []string{
		"type x.small X.Small",
		"type x.name X.Name",
		"nullable x.note X.Note",
		"generated x.total X.Total",
		"json x.doc X.Doc",
		"type x.words X.Words",
		"generated x.seq X.Seq",
		"missing_column x.gone X.Gone",
		"primary_key x. X",
		"type xy.y_id X.Ys",
		"join_table xy.org X.Ys",
		"join_table none. X.Others",
		"relation_key z.x_id X.Zs",
		"relation_key x. X.Lost",
		"missing_table w. W",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for _, dr := range drifts {
		if dr.Kind == keel.DriftMissingColumn && !strings.Contains(dr.Fix, `ADD COLUMN "gone" integer NOT NULL`) {
			t.Fatalf("missing column fix: %s", dr.Fix)
		}
		if dr.Kind == keel.DriftJoinTable && dr.Column == "" &&
			!strings.Contains(dr.Fix, `("x_id" text NOT NULL, "y_id" text NOT NULL, "org" text NOT NULL)`) {
			t.Fatalf("join table fix: %s", dr.Fix)
		}
	}
}

func TestVerifyChecksADeclaredSQLType(t *testing.T) {
	d := db(t)
	good := *fleetdb.ShipmentsSchema()
	good.Columns = slices.Clone(good.Columns)
	bad := good
	bad.Columns = slices.Clone(good.Columns)
	i := good.Column("status")
	bad.Columns[i].SQLType = "text"
	drifts := must(keel.Verify(context.Background(), d, []*schema.Table{&bad}))(t)
	var found bool
	for _, dr := range drifts {
		if dr.Kind == keel.DriftType && dr.Column == "status" && strings.Contains(dr.Detail, "sqltype=text") &&
			strings.Contains(dr.Fix, "sqltype=shipment_status") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no sqltype drift in %v", drifts)
	}
	bad.Columns[i].SQLType = "public.shipment_status"
	for _, dr := range must(keel.Verify(context.Background(), d, []*schema.Table{&bad}))(t) {
		if dr.Column == "status" {
			t.Fatalf("a schema-qualified name of the same type drifts: %s", dr)
		}
	}
}

func TestToExprCastsToTheDeclaredSQLType(t *testing.T) {
	d := db(t)
	w := seed(t, 2)
	s := fleetdb.Shipments
	n := must(s.Where(keel.True()).Update(w.ctx, d, s.Status.ToExpr(keel.DynFunc("initcap", "delivered"))))(t)
	if n == 0 {
		t.Fatal("updated nothing")
	}
	delivered := must(s.Where(s.Status.Eq(fleet.StatusDelivered)).Count(w.ctx, d))(t)
	eq(t, delivered, n)
}

// TestVerifyManifestOfGeneratedTables verifies the test models through their schema manifest, as
// keel verify does in project mode: encoded, read back and described as schema tables, they find
// no drift either.
func TestVerifyManifestOfGeneratedTables(t *testing.T) {
	d := db(t)
	var tables []*schema.Table
	for _, tb := range keeltables.All() {
		if tb.Name != "places" && tb.Name != "zones" {
			tables = append(tables, tb)
		}
	}
	b := must(schema.NewManifest(tables).Encode())(t)
	m := must(schema.ReadManifest(b))(t)
	described := m.SchemaTables()
	eq(t, len(described), len(tables))
	drifts := must(keel.Verify(context.Background(), d, described))(t)
	for _, dr := range drifts {
		t.Errorf("drift: %s", dr)
	}
}

// TestVerifyReportsDefaultsEnumsAndForeignKeys checks the drifts of a default with no column
// default, an enum type whose labels differ from the Go constants, and foreign keys that refer
// elsewhere than their relations, and that relations without a foreign key or with one that agrees
// (tenant columns included) are no drift.
func TestVerifyReportsDefaultsEnumsAndForeignKeys(t *testing.T) {
	d := db(t)
	raw := make([]byte, 4)
	_, _ = rand.Read(raw)
	p := "vd_" + hex.EncodeToString(raw) + "_"
	ctx := context.Background()
	_, err := keel.Pool(d).Exec(ctx, fmt.Sprintf(`
CREATE TYPE %[1]smood AS ENUM ('calm', 'busy', 'gone');
CREATE TABLE %[1]sp (id text NOT NULL, org text NOT NULL, alt text NOT NULL UNIQUE, PRIMARY KEY (id, org),
    UNIQUE (alt, org));
CREATE TABLE %[1]sq (id text PRIMARY KEY);
CREATE TABLE %[1]sc (
    id text PRIMARY KEY,
    org text NOT NULL,
    p_id text NOT NULL,
    q_id text NOT NULL,
    r_id text NOT NULL,
    s_id text NOT NULL,
    mood %[1]smood NOT NULL,
    moods %[1]smood[] NOT NULL,
    made bigint,
    born bigint DEFAULT 0,
    FOREIGN KEY (p_id, org) REFERENCES %[1]sp (id, org),
    FOREIGN KEY (q_id) REFERENCES %[1]sp (alt),
    FOREIGN KEY (r_id, org) REFERENCES %[1]sp (alt, org)
);`, p))
	ok(t, err)
	t.Cleanup(func() {
		_, _ = keel.Pool(d).Exec(context.Background(), fmt.Sprintf(`DROP TABLE %[1]sc, %[1]sq, %[1]sp;
			DROP TYPE %[1]smood`, p))
	})
	moods := []schema.EnumValue{{Value: "calm"}, {Value: "busy"}, {Value: "sad"}}
	parent := verifyTable(p+"p", "P", []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK},
		{Name: "org", Field: "Org", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagTenant},
		{Name: "alt", Field: "Alt", Kind: schema.KindString},
	})
	other := verifyTable(p+"q", "Q", []schema.Column{{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK}})
	child := verifyTable(p+"c", "C", []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK},
		{Name: "org", Field: "Org", Kind: schema.KindString, Flags: schema.FlagTenant},
		{Name: "p_id", Field: "PID", Kind: schema.KindString},
		{Name: "q_id", Field: "QID", Kind: schema.KindString},
		{Name: "r_id", Field: "RID", Kind: schema.KindString},
		{Name: "s_id", Field: "SID", Kind: schema.KindString},
		{Name: "mood", Field: "Mood", Kind: schema.KindString, Enum: moods},
		{Name: "moods", Field: "Moods", Kind: schema.KindStringArray, Enum: moods[:2]},
		{Name: "made", Field: "Made", Kind: schema.KindInt64, Flags: schema.FlagNullable | schema.FlagDefault},
		{Name: "born", Field: "Born", Kind: schema.KindInt64, Flags: schema.FlagNullable | schema.FlagDefault},
	},
		schema.Relation{Name: "P", Kind: schema.BelongsTo, Target: parent, Local: []int32{2}, Remote: []int32{0}},
		schema.Relation{Name: "Q", Kind: schema.BelongsTo, Target: other, Local: []int32{3}, Remote: []int32{0}},
		schema.Relation{Name: "R", Kind: schema.BelongsTo, Target: parent, Local: []int32{4}, Remote: []int32{2}},
		schema.Relation{Name: "S", Kind: schema.BelongsTo, Target: other, Local: []int32{5}, Remote: []int32{0}},
	)
	parent.Relations = []schema.Relation{
		{Name: "Qs", Kind: schema.HasMany, Target: child, Local: []int32{0}, Remote: []int32{3}},
		{Name: "Cs", Kind: schema.HasMany, Target: child, Local: []int32{0}, Remote: []int32{2}},
	}
	schema.Derive(parent)
	drifts, err := keel.Verify(ctx, d, []*schema.Table{child, parent, other})
	ok(t, err)
	var got []string
	for _, dr := range drifts {
		got = append(got, fmt.Sprintf("%s %s.%s %s: %s; %s", dr.Kind, strings.TrimPrefix(dr.Table, p), dr.Column,
			dr.Field, strings.ReplaceAll(dr.Detail, p, ""), strings.ReplaceAll(dr.Fix, p, "")))
	}
	want := []string{
		"enum c.mood C.Mood: the enum type mood lacks sad; it has labels C.Mood's type does not declare: gone; " +
			"add them in a migration (ALTER TYPE mood ADD VALUE 'sad'), and declare them as constants of the field's type",
		"enum c.moods C.Moods: it has labels C.Moods's type does not declare: gone; declare them as constants of the field's type",
		`default c.made C.Made: the field is tagged default but the column has no default; give it one in a migration ` +
			`(ALTER TABLE "c" ALTER COLUMN "made" SET DEFAULT …), or drop the default option from C.Made`,
		`foreign_key c.q_id C.Q: the foreign key c_q_id_fkey on (q_id) refers to p (alt), but the relation joins q (id); ` +
			`point the foreign key at "q" ("id") in a migration, or fix C.Q's keel tag`,
		`foreign_key c.q_id P.Qs: the foreign key c_q_id_fkey on (q_id) refers to p (alt), but the relation joins p (id); ` +
			`point the foreign key at "p" ("id") in a migration, or fix P.Qs's keel tag`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
