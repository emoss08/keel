package schema_test

import (
	"strings"
	"testing"

	"github.com/emoss08/keel/schema"
)

func manifestTables() []*schema.Table {
	users := &schema.Table{Name: "users", Model: "auth.User", IDPrefix: "usr_", Columns: []schema.Column{
		{Name: "id", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagAutoID},
		{Name: "org_id", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagTenant},
		{Name: "role", Kind: schema.KindString, Enum: []schema.EnumValue{{Value: "admin"}, {Value: "user"}}},
		{Name: "score", Kind: schema.KindOther},
		{Name: "full", Kind: schema.KindString, Flags: schema.FlagComputed},
	}}
	creds := &schema.Table{Name: "credentials", Model: "auth.Credential", Columns: []schema.Column{
		{Name: "id", Kind: schema.KindInt64, Flags: schema.FlagPK},
		{Name: "user_id", Kind: schema.KindString, Flags: schema.FlagNullable},
	}}
	schema.Derive(users)
	schema.Derive(creds)
	users.Relations = []schema.Relation{
		{Name: "Credentials", Kind: schema.HasMany, Target: creds, Local: []int32{0}, Remote: []int32{1}},
		{Name: "Broken", Kind: schema.BelongsTo, Target: creds, Local: []int32{0}},
		{Name: "Nothing", Kind: schema.BelongsTo},
	}
	creds.Relations = []schema.Relation{
		{Name: "User", Kind: schema.BelongsTo, Target: users, Local: []int32{1}, Remote: []int32{0}},
		{Name: "Peers", Kind: schema.ManyToMany, Target: users, Local: []int32{1}, Remote: []int32{0}},
	}
	return []*schema.Table{users, creds}
}

func TestNewManifest(t *testing.T) {
	m := schema.NewManifest(manifestTables())
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":1,"tables":[` +
		`{"name":"credentials","model":"auth.Credential","primaryKey":["id"],"columns":[` +
		`{"name":"id","type":"bigint"},{"name":"user_id","type":"text","nullable":true}],` +
		`"references":[{"columns":["user_id"],"table":"users","toColumns":["id"]}]},` +
		`{"name":"users","model":"auth.User","idPrefix":"usr_","primaryKey":["id","org_id"],"tenant":["org_id"],` +
		`"columns":[{"name":"id","type":"text","autoId":true},{"name":"org_id","type":"text"},` +
		`{"name":"role","type":"text","enum":["admin","user"]},{"name":"score"},` +
		`{"name":"full","type":"text","computed":true}]}]}`
	if got := strings.Join(strings.Fields(string(b)), ""); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if !strings.HasSuffix(string(b), "}\n") {
		t.Fatal("no trailing newline")
	}
	back, err := schema.ReadManifest(b)
	if err != nil {
		t.Fatal(err)
	}
	again, err := back.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(b) {
		t.Fatalf("round trip changed the manifest:\n%s", again)
	}
}

func TestNewManifestEmptyKey(t *testing.T) {
	m := schema.NewManifest([]*schema.Table{{Name: "log", Columns: []schema.Column{{Name: "at"}}}})
	if m.Tables[0].PrimaryKey == nil || len(m.Tables[0].PrimaryKey) != 0 {
		t.Fatalf("primary key %#v, want an empty list", m.Tables[0].PrimaryKey)
	}
}

func TestReadManifestErrors(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"syntax", `{`, "schema: read manifest: unexpected EOF"},
		{"unknown field", `{"version":1,"tables":[],"extra":1}`, `unknown field "extra"`},
		{"trailing", `{"version":1,"tables":[]} {}`, "data after the manifest"},
		{"version", `{"version":2,"tables":[]}`, "version 2 is not supported (want 1)"},
		{"unnamed table", `{"version":1,"tables":[{"name":""}]}`, "a table has no name"},
		{"twice", `{"version":1,"tables":[{"name":"a","primaryKey":[]},{"name":"a","primaryKey":[]}]}`,
			`table "a" is listed twice`},
		{"unnamed column", `{"version":1,"tables":[{"name":"a","columns":[{"name":""}]}]}`,
			`table "a" has a column without a name`},
		{"column twice", `{"version":1,"tables":[{"name":"a","columns":[{"name":"x"},{"name":"x"}]}]}`,
			`table "a" lists column "x" twice`},
		{"pk", `{"version":1,"tables":[{"name":"a","primaryKey":["id"]}]}`,
			`table "a": primary key column "id" is not a column`},
		{"tenant", `{"version":1,"tables":[{"name":"a","tenant":["o"]}]}`,
			`table "a": tenant column "o" is not a column`},
		{"reference", `{"version":1,"tables":[{"name":"a","columns":[{"name":"x"}],"references":[{"columns":["x"],"table":"b","toColumns":[]}]}]}`,
			`table "a": reference [x] → b[] is malformed`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := schema.ReadManifest([]byte(c.src))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}
