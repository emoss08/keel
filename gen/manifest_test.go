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
	Rank           int64       ~keel:"rank,readonly,noselect"~
	Score          *int64      ~keel:"score,default"~
	Notes          []*Note     ~keel:"many:account_id"~
}

type Note struct {
	keel.Table ~keel:"notes"~

	ID             string   ~keel:"id,pk"~
	OrganizationID string   ~keel:"organization_id,pk,tenant"~
	AccountID      string   ~keel:"account_id"~
	Account        *Account ~keel:"belongs:account_id"~
	Watchers       []*Account ~keel:"m2m:note_watchers.note_id.account_id"~
}
`

const manifestGolden = `{
  "version": 2,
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
          "field": "ID",
          "kind": "string",
          "type": "text",
          "autoId": true
        },
        {
          "name": "organization_id",
          "field": "OrganizationID",
          "kind": "string",
          "type": "text"
        },
        {
          "name": "status",
          "field": "Status",
          "kind": "string",
          "type": "text",
          "enum": [
            "Active",
            "Closed"
          ]
        },
        {
          "name": "meta",
          "field": "Meta",
          "kind": "json",
          "type": "jsonb",
          "json": true
        },
        {
          "name": "token",
          "field": "Token",
          "type": "uuid"
        },
        {
          "name": "code",
          "field": "Code",
          "kind": "string",
          "type": "citext",
          "declared": true
        },
        {
          "name": "seen",
          "field": "Seen",
          "kind": "time",
          "type": "timestamptz",
          "nullable": true
        },
        {
          "name": "version",
          "field": "Version",
          "kind": "int64",
          "type": "bigint",
          "version": true
        },
        {
          "name": "created_at",
          "field": "CreatedAt",
          "kind": "int64",
          "type": "bigint",
          "createdAt": true
        },
        {
          "name": "updated_at",
          "field": "UpdatedAt",
          "kind": "int64",
          "type": "bigint",
          "updatedAt": true
        },
        {
          "name": "rank",
          "field": "Rank",
          "kind": "int64",
          "type": "bigint",
          "readOnly": true,
          "noSelect": true
        },
        {
          "name": "score",
          "field": "Score",
          "kind": "int64",
          "type": "bigint",
          "nullable": true,
          "default": true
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
          "field": "ID",
          "kind": "string",
          "type": "text"
        },
        {
          "name": "organization_id",
          "field": "OrganizationID",
          "kind": "string",
          "type": "text"
        },
        {
          "name": "account_id",
          "field": "AccountID",
          "kind": "string",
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
      ],
      "joins": [
        {
          "field": "Watchers",
          "columns": [
            "id"
          ],
          "table": "accounts",
          "toColumns": [
            "id"
          ],
          "joinTable": "note_watchers",
          "joinColumns": [
            "note_id"
          ],
          "joinToColumns": [
            "account_id"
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
	if len(m.Tables) != 2 || m.Tables[1].References[0].Table != "accounts" || m.Tables[1].Joins[0].Field != "Watchers" {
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
