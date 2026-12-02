package schema_test

import (
	"strings"
	"testing"

	"github.com/emoss08/keel/schema"
)

func manifestTables() []*schema.Table {
	users := &schema.Table{Name: "users", Model: "auth.User", IDPrefix: "usr_", Columns: []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagAutoID},
		{Name: "org_id", Field: "OrgID", Kind: schema.KindString, Flags: schema.FlagPK | schema.FlagTenant},
		{Name: "role", Field: "Role", Kind: schema.KindString, SQLType: "user_role",
			Enum: []schema.EnumValue{{Value: "admin"}, {Value: "user"}}},
		{Name: "score", Field: "Score", Kind: schema.KindOther},
		{Name: "full", Field: "Full", Kind: schema.KindString, Flags: schema.FlagComputed},
		{Name: "seen", Field: "Seen", Kind: schema.KindTime, Flags: schema.FlagReadOnly | schema.FlagNoSelect},
		{Name: "made", Field: "Made", Kind: schema.KindInt64, Flags: schema.FlagNullZero | schema.FlagDefault},
		{Name: "doc", Field: "Doc", Kind: schema.KindJSON, Flags: schema.FlagJSONB},
	}}
	creds := &schema.Table{Name: "credentials", Model: "auth.Credential", Columns: []schema.Column{
		{Name: "id", Field: "ID", Kind: schema.KindInt64, Flags: schema.FlagPK},
		{Name: "user_id", Field: "UserID", Kind: schema.KindString, Flags: schema.FlagNullable},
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
		{Name: "Peers", Kind: schema.ManyToMany, Target: users, Local: []int32{1}, Remote: []int32{0},
			JoinTable: "peers", JoinLocal: []string{"user_id"}, JoinRemote: []string{"peer_id"}},
		{Name: "Loose", Kind: schema.ManyToMany, Target: users, Local: []int32{1}, Remote: []int32{0}},
	}
	return []*schema.Table{users, creds}
}

func TestNewManifest(t *testing.T) {
	m := schema.NewManifest(manifestTables())
	b, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	want := `{"version":2,"tables":[` +
		`{"name":"credentials","model":"auth.Credential","primaryKey":["id"],"columns":[` +
		`{"name":"id","field":"ID","kind":"int64","type":"bigint"},` +
		`{"name":"user_id","field":"UserID","kind":"string","type":"text","nullable":true}],` +
		`"references":[{"columns":["user_id"],"table":"users","toColumns":["id"]}],` +
		`"joins":[{"field":"Peers","columns":["user_id"],"table":"users","toColumns":["id"],"joinTable":"peers",` +
		`"joinColumns":["user_id"],"joinToColumns":["peer_id"]}]},` +
		`{"name":"users","model":"auth.User","idPrefix":"usr_","primaryKey":["id","org_id"],"tenant":["org_id"],` +
		`"columns":[{"name":"id","field":"ID","kind":"string","type":"text","autoId":true},` +
		`{"name":"org_id","field":"OrgID","kind":"string","type":"text"},` +
		`{"name":"role","field":"Role","kind":"string","type":"user_role","declared":true,"enum":["admin","user"]},` +
		`{"name":"score","field":"Score"},` +
		`{"name":"full","field":"Full","kind":"string","type":"text","computed":true},` +
		`{"name":"seen","field":"Seen","kind":"time","type":"timestamptz","readOnly":true,"noSelect":true},` +
		`{"name":"made","field":"Made","kind":"int64","type":"bigint","nullable":true,"default":true},` +
		`{"name":"doc","field":"Doc","kind":"json","type":"jsonb","json":true}]}]}`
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
		{"body syntax", `{"version":2,"tables":{}}`, "schema: read manifest: json: cannot unmarshal object"},
		{"unknown field", `{"version":2,"tables":[],"extra":1}`, `unknown field "extra"`},
		{"trailing", `{"version":2,"tables":[]} {}`, "data after the manifest"},
		{"older", `{"version":1,"tables":[]}`,
			"schema: read manifest: version 1 was written by an older keel gen; run keel gen -manifest again to write version 2"},
		{"newer", `{"version":3,"tables":[],"more":true}`,
			"schema: read manifest: version 3 is newer than this keel reads (2); upgrade keel"},
		{"kind", `{"version":2,"tables":[{"name":"a","columns":[{"name":"x","kind":"money"}]}]}`,
			`table "a": column "x" has the unknown kind "money"`},
		{"join", `{"version":2,"tables":[{"name":"a","columns":[{"name":"x"}],"joins":[{"field":"Bs","columns":["y"],"table":"b"}]}]}`,
			`table "a": join column "y" is not a column` + "\n" + `table "a": join Bs through  is malformed`},
		{"reference target", `{"version":2,"tables":[{"name":"a","columns":[{"name":"x"}],` +
			`"references":[{"columns":["x"],"table":"a","toColumns":["y"]}],` +
			`"joins":[{"field":"As","columns":["x"],"table":"a","toColumns":["z"],"joinTable":"aa","joinColumns":["l"],"joinToColumns":["r"]}]}]}`,
			`table "a": reference column "y" is not a column of "a"` + "\n" + `table "a": join column "z" is not a column of "a"`},
		{"unnamed table", `{"version":2,"tables":[{"name":""}]}`, "a table has no name"},
		{"twice", `{"version":2,"tables":[{"name":"a","primaryKey":[]},{"name":"a","primaryKey":[]}]}`,
			`table "a" is listed twice`},
		{"unnamed column", `{"version":2,"tables":[{"name":"a","columns":[{"name":""}]}]}`,
			`table "a" has a column without a name`},
		{"column twice", `{"version":2,"tables":[{"name":"a","columns":[{"name":"x"},{"name":"x"}]}]}`,
			`table "a" lists column "x" twice`},
		{"pk", `{"version":2,"tables":[{"name":"a","primaryKey":["id"]}]}`,
			`table "a": primary key column "id" is not a column`},
		{"tenant", `{"version":2,"tables":[{"name":"a","tenant":["o"]}]}`,
			`table "a": tenant column "o" is not a column`},
		{"reference", `{"version":2,"tables":[{"name":"a","columns":[{"name":"x"}],"references":[{"columns":["x"],"table":"b","toColumns":[]}]}]}`,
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
