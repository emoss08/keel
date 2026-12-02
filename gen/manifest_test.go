package gen

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/emoss08/keel/schema"
)

const manifestModels = `type Status string

const (
	StatusActive Status = "Active"
	StatusClosed Status = "Closed"
)

type Account struct {
	keel.Table ~keel:"accounts"~

	ID             string      ~keel:"id,pk,autoid:acc_"~
	OrganizationID string      ~keel:"organization_id,pk,tenant"~
	Status         Status      ~keel:"status"~
	Meta           []string    ~keel:"meta,jsonb"~
	Token          pgtype.UUID ~keel:"token"~
	Code           string      ~keel:"code,sqltype=citext"~
	Seen           *time.Time  ~keel:"seen"~
	Version        int64       ~keel:"version,version"~
	CreatedAt      int64       ~keel:"created_at,autocreate"~
	UpdatedAt      int64       ~keel:"updated_at,autoupdate"~
	Notes          []*Note     ~keel:"many:account_id"~
}

type Note struct {
	keel.Table ~keel:"notes"~

	ID             string   ~keel:"id,pk"~
	OrganizationID string   ~keel:"organization_id,pk,tenant"~
	AccountID      string   ~keel:"account_id"~
	Account        *Account ~keel:"belongs:account_id"~
}
`

const manifestGolden = `{
  "version": 1,
  "tables": [
    {
      "name": "accounts",
      "model": "models.Account",
      "idPrefix": "acc_",
      "primaryKey": [
        "id",
        "organization_id"
      ],
      "tenant": [
        "organization_id"
      ],
      "columns": [
        {
          "name": "id",
          "type": "text",
          "autoId": true
        },
        {
          "name": "organization_id",
          "type": "text"
        },
        {
          "name": "status",
          "type": "text",
          "enum": [
            "Active",
            "Closed"
          ]
        },
        {
          "name": "meta",
          "type": "jsonb",
          "json": true
        },
        {
          "name": "token",
          "type": "uuid"
        },
        {
          "name": "code",
          "type": "citext"
        },
        {
          "name": "seen",
          "type": "timestamptz",
          "nullable": true
        },
        {
          "name": "version",
          "type": "bigint",
          "version": true
        },
        {
          "name": "created_at",
          "type": "bigint",
          "createdAt": true
        },
        {
          "name": "updated_at",
          "type": "bigint",
          "updatedAt": true
        }
      ]
    },
    {
      "name": "notes",
      "model": "models.Note",
      "primaryKey": [
        "id",
        "organization_id"
      ],
      "tenant": [
        "organization_id"
      ],
      "columns": [
        {
          "name": "id",
          "type": "text"
        },
        {
          "name": "organization_id",
          "type": "text"
        },
        {
          "name": "account_id",
          "type": "text"
        }
      ],
      "references": [
        {
          "columns": [
            "account_id"
          ],
          "table": "accounts",
          "toColumns": [
            "id"
          ]
        }
      ]
    }
  ]
}
`

func TestGenerateManifest(t *testing.T) {
	dir := moduleFiles(t, manifestModels, nil)
	src := filepath.Join(dir, "models", "models.go")
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(string(b[:len("package models\n\nimport (\n")]) + "\t\"github.com/jackc/pgx/v5/pgtype\"\n" +
		string(b[len("package models\n\nimport (\n"):]))
	if err := os.WriteFile(src, b, 0o644); err != nil {
		t.Fatal(err)
	}
	files, err := Generate(Options{Dir: dir, Patterns: []string{"./..."}, Manifest: "db/keel.schema.json"})
	if err != nil {
		t.Fatal(err)
	}
	last := files[len(files)-1]
	if want := filepath.Join(dir, "db", "keel.schema.json"); last.Path != want {
		t.Fatalf("manifest path %s, want %s", last.Path, want)
	}
	if got := string(last.Content); got != manifestGolden {
		t.Fatalf("manifest:\n%s\nwant:\n%s", got, manifestGolden)
	}
	m, err := schema.ReadManifest(last.Content)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Tables) != 2 || m.Tables[1].References[0].Table != "accounts" {
		t.Fatalf("read back %+v", m)
	}
	if _, err := Write(files); err != nil {
		t.Fatal(err)
	}
	if stale := Stale(files); len(stale) != 0 {
		t.Fatalf("stale after write: %v", stale)
	}
	again, err := Generate(Options{Dir: dir, Patterns: []string{"./..."}, Manifest: filepath.Join(dir, "db",
		"keel.schema.json")})
	if err != nil {
		t.Fatal(err)
	}
	if stale := Stale(again); len(stale) != 0 {
		t.Fatalf("regenerating with an absolute path is stale: %v", stale)
	}
}
