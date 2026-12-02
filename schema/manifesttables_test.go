package schema_test

import (
	"reflect"
	"testing"

	"github.com/emoss08/keel/schema"
)

func TestSchemaTablesDescribeTheManifest(t *testing.T) {
	b, err := schema.NewManifest(manifestTables()).Encode()
	if err != nil {
		t.Fatal(err)
	}
	m, err := schema.ReadManifest(b)
	if err != nil {
		t.Fatal(err)
	}
	tables := m.SchemaTables()
	if len(tables) != 2 || tables[0].Name != "credentials" || tables[1].Name != "users" {
		t.Fatalf("tables %v", tables)
	}
	creds, users := tables[0], tables[1]
	if users.Quoted != `"users"` || users.Model != "auth.User" || users.IDPrefix != "usr_" ||
		!reflect.DeepEqual(users.PK, []int32{0, 1}) || !reflect.DeepEqual(users.Tenant, []int32{1}) {
		t.Fatalf("users %+v", users)
	}
	type col struct {
		name, field, sqlType string
		kind                 schema.Kind
		flags                schema.ColFlag
		enum                 int
	}
	var got []col
	for _, c := range users.Columns {
		got = append(got, col{c.Name, c.Field, c.SQLType, c.Kind, c.Flags, len(c.Enum)})
	}
	want := []col{
		{"id", "ID", "", schema.KindString, schema.FlagPK | schema.FlagAutoID, 0},
		{"org_id", "OrgID", "", schema.KindString, schema.FlagPK | schema.FlagTenant, 0},
		{"role", "Role", "user_role", schema.KindString, 0, 2},
		{"score", "Score", "", schema.KindOther, 0, 0},
		{"full", "Full", "", schema.KindString, schema.FlagComputed, 0},
		{"seen", "Seen", "", schema.KindTime, schema.FlagReadOnly | schema.FlagNoSelect, 0},
		{"made", "Made", "", schema.KindInt64, schema.FlagNullable | schema.FlagDefault, 0},
		{"doc", "Doc", "", schema.KindJSON, schema.FlagJSONB, 0},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("columns\n%+v\nwant\n%+v", got, want)
	}
	if users.Columns[2].Enum[1].Value != "user" {
		t.Fatalf("enum %+v", users.Columns[2].Enum)
	}
	if len(users.Relations) != 0 || len(creds.Relations) != 2 {
		t.Fatalf("relations %+v %+v", users.Relations, creds.Relations)
	}
	ref, join := creds.Relations[0], creds.Relations[1]
	if ref.Kind != schema.BelongsTo || ref.Target != users || !reflect.DeepEqual(ref.Local, []int32{1}) ||
		!reflect.DeepEqual(ref.Remote, []int32{0}) {
		t.Fatalf("reference %+v", ref)
	}
	if join.Name != "Peers" || join.Kind != schema.ManyToMany || join.Target != users || join.JoinQuoted != `"peers"` ||
		!reflect.DeepEqual(join.JoinRemoteQ, []string{`"peer_id"`}) {
		t.Fatalf("join %+v", join)
	}
	j := creds.JoinTableOf(&join)
	if j == nil || j.Columns[0].Name != "user_id" || j.Columns[0].Kind != schema.KindString ||
		j.Columns[1].Kind != schema.KindString {
		t.Fatalf("join table %+v", j)
	}
}

func TestSchemaTablesTargetUnlistedTables(t *testing.T) {
	m := &schema.Manifest{Version: schema.ManifestVersion, Tables: []schema.ManifestTable{{
		Name: "notes", Columns: []schema.ManifestColumn{{Name: "org_id"}, {Name: "org_code"}, {Name: "bad"}},
		References: []schema.ManifestReference{
			{Columns: []string{"org_id"}, Table: "orgs", ToColumns: []string{"id"}},
			{Columns: []string{"org_code"}, Table: "orgs", ToColumns: []string{"code"}},
			{Columns: []string{"gone"}, Table: "orgs", ToColumns: []string{"id"}},
			{Columns: []string{"bad"}, Table: "notes", ToColumns: []string{"nothing"}},
		},
		Joins: []schema.ManifestJoin{{Field: "Tags", Columns: []string{"missing"}, Table: "tags",
			ToColumns: []string{"id"}, JoinTable: "note_tags", JoinColumns: []string{"note_id"},
			JoinToColumns: []string{"tag_id"}}},
	}}}
	tables := m.SchemaTables()
	if len(tables) != 1 || len(tables[0].Relations) != 2 {
		t.Fatalf("tables %+v", tables)
	}
	orgs := tables[0].Relations[0].Target
	if orgs != tables[0].Relations[1].Target || orgs.Quoted != `"orgs"` || len(orgs.Columns) != 2 ||
		orgs.Columns[1].Name != "code" || tables[0].Relations[1].Remote[0] != 1 {
		t.Fatalf("unlisted target %+v", orgs)
	}
}
