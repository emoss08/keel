package seedfile_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"iter"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/schema"
	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The tests share a template database holding the tables below; each test clones its own.
var (
	adminDSN  = envOr("KEEL_TEST_DSN", "postgres://keel:keel@localhost:55432/keel?sslmode=disable")
	tplName   string
	setupErr  error
	setupOnce sync.Once
)

var ddl = []string{
	`CREATE TYPE role_kind AS ENUM ('Administrator', 'Member')`,
	`CREATE DOMAIN us_state_code AS varchar(2) CHECK (VALUE ~ '^[A-Z]{2}$')`,
	`CREATE TABLE business_units (
    id varchar(100) PRIMARY KEY,
    name text NOT NULL,
    version bigint NOT NULL DEFAULT 0,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL
)`,
	`CREATE TABLE organizations (
    id varchar(100) PRIMARY KEY,
    business_unit_id varchar(100) NOT NULL REFERENCES business_units (id),
    name text NOT NULL,
    state us_state_code,
    settings json,
    version bigint NOT NULL DEFAULT 0,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL
)`,
	`CREATE TABLE users (
    id varchar(100) PRIMARY KEY,
    business_unit_id varchar(100) NOT NULL REFERENCES business_units (id),
    name text NOT NULL,
    username text NOT NULL,
    email text,
    born date,
    seen_at timestamptz,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    CONSTRAINT uq_users_username UNIQUE (business_unit_id, username)
)`,
	`CREATE TABLE user_credentials (
    id varchar(100) PRIMARY KEY,
    business_unit_id varchar(100) NOT NULL,
    user_id varchar(100) NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    password_hash text NOT NULL
)`,
	`CREATE TABLE roles (
    id varchar(100) NOT NULL,
    organization_id varchar(100) NOT NULL REFERENCES organizations (id),
    business_unit_id varchar(100) NOT NULL,
    name text NOT NULL,
    kind role_kind NOT NULL,
    tags text[],
    meta jsonb,
    version bigint NOT NULL DEFAULT 0,
    created_at bigint NOT NULL,
    updated_at bigint NOT NULL,
    PRIMARY KEY (id, organization_id, business_unit_id)
)`,
	`CREATE TABLE role_assignments (
    id varchar(100) NOT NULL,
    organization_id varchar(100) NOT NULL,
    business_unit_id varchar(100) NOT NULL,
    role_id varchar(100) NOT NULL,
    user_id varchar(100) NOT NULL REFERENCES users (id),
    PRIMARY KEY (id, organization_id, business_unit_id),
    FOREIGN KEY (role_id, organization_id, business_unit_id) REFERENCES roles (id, organization_id, business_unit_id)
        ON DELETE CASCADE
)`,
	`CREATE TABLE us_states (
    id serial PRIMARY KEY,
    abbreviation us_state_code NOT NULL UNIQUE,
    name text NOT NULL
)`,
	`INSERT INTO us_states (abbreviation, name) VALUES ('CA', 'California'), ('TX', 'Texas')`,
	`CREATE TABLE loads (
    id varchar(100) NOT NULL,
    organization_id varchar(100) NOT NULL,
    business_unit_id varchar(100) NOT NULL,
    pro_number bigint NOT NULL,
    customer text NOT NULL,
    email text,
    weight integer,
    state_id integer REFERENCES us_states (id),
    picked_up_at bigint,
    PRIMARY KEY (id, organization_id, business_unit_id)
)`,
	`CREATE TABLE plants (
    code text PRIMARY KEY,
    name text NOT NULL,
    active boolean NOT NULL DEFAULT true
)`,
	`CREATE TABLE devices (
    id uuid PRIMARY KEY,
    name text NOT NULL
)`,
	`CREATE TABLE docs (
    id text PRIMARY KEY,
    body json NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
)`,
	`CREATE TABLE notes (
    body text
)`,
	`CREATE TABLE outbox_events (
    id varchar(100) PRIMARY KEY,
    type text NOT NULL,
    payload jsonb NOT NULL
)`,
	`CREATE TABLE access_revisions (
    organization_id varchar(100) NOT NULL,
    business_unit_id varchar(100) NOT NULL,
    revision integer NOT NULL DEFAULT 0,
    PRIMARY KEY (organization_id, business_unit_id)
)`,
}

// manifestJSON describes the tables as keel gen -manifest would.
const manifestJSON = `{"version": 2, "tables": [
 {"name": "business_units", "model": "t.BusinessUnit", "idPrefix": "bu_", "primaryKey": ["id"], "columns": [
  {"name": "id", "type": "text", "autoId": true}, {"name": "name", "type": "text"},
  {"name": "version", "type": "bigint", "version": true}, {"name": "created_at", "type": "bigint", "createdAt": true},
  {"name": "updated_at", "type": "bigint", "updatedAt": true}]},
 {"name": "organizations", "model": "t.Organization", "idPrefix": "org_", "primaryKey": ["id"], "tenant": ["business_unit_id"],
  "columns": [{"name": "id", "type": "text", "autoId": true}, {"name": "business_unit_id", "type": "text"},
  {"name": "name", "type": "text"}, {"name": "state", "type": "text"}, {"name": "settings", "type": "jsonb", "json": true},
  {"name": "version", "type": "bigint", "version": true}, {"name": "created_at", "type": "bigint", "createdAt": true},
  {"name": "updated_at", "type": "bigint", "updatedAt": true}, {"name": "member_count", "type": "bigint", "computed": true}],
  "references": [{"columns": ["business_unit_id"], "table": "business_units", "toColumns": ["id"]}]},
 {"name": "users", "model": "t.User", "idPrefix": "usr_", "primaryKey": ["id"], "tenant": ["business_unit_id"],
  "columns": [{"name": "id", "type": "text", "autoId": true}, {"name": "business_unit_id", "type": "text"},
  {"name": "name", "type": "text"}, {"name": "username", "type": "text"}, {"name": "email", "type": "text", "nullable": true},
  {"name": "born", "type": "timestamptz", "nullable": true}, {"name": "seen_at", "type": "timestamptz", "nullable": true},
  {"name": "created_at", "type": "bigint", "createdAt": true}, {"name": "updated_at", "type": "bigint", "updatedAt": true}]},
 {"name": "user_credentials", "model": "t.UserCredential", "idPrefix": "ucr_", "primaryKey": ["id"], "tenant": ["business_unit_id"],
  "columns": [{"name": "id", "type": "text", "autoId": true}, {"name": "business_unit_id", "type": "text"},
  {"name": "user_id", "type": "text"}, {"name": "password_hash", "type": "text"}],
  "references": [{"columns": ["user_id"], "table": "users", "toColumns": ["id"]}]},
 {"name": "roles", "model": "t.Role", "idPrefix": "rol_", "primaryKey": ["id", "organization_id", "business_unit_id"],
  "tenant": ["organization_id", "business_unit_id"],
  "columns": [{"name": "id", "type": "text", "autoId": true}, {"name": "organization_id", "type": "text"},
  {"name": "business_unit_id", "type": "text"}, {"name": "name", "type": "text"},
  {"name": "kind", "type": "text", "enum": ["Administrator", "Member"]}, {"name": "tags", "type": "text[]", "nullable": true},
  {"name": "meta", "type": "jsonb", "json": true, "nullable": true},
  {"name": "version", "type": "bigint", "version": true}, {"name": "created_at", "type": "bigint", "createdAt": true},
  {"name": "updated_at", "type": "bigint", "updatedAt": true}]},
 {"name": "role_assignments", "model": "t.RoleAssignment", "idPrefix": "ras_", "primaryKey": ["id", "organization_id", "business_unit_id"],
  "tenant": ["organization_id", "business_unit_id"],
  "columns": [{"name": "id", "type": "text", "autoId": true}, {"name": "organization_id", "type": "text"},
  {"name": "business_unit_id", "type": "text"}, {"name": "role_id", "type": "text"}, {"name": "user_id", "type": "text"}],
  "references": [{"columns": ["role_id"], "table": "roles", "toColumns": ["id"]},
   {"columns": ["user_id"], "table": "users", "toColumns": ["id"]}]},
 {"name": "us_states", "model": "t.State", "primaryKey": ["id"], "columns": [{"name": "id", "type": "integer"},
  {"name": "abbreviation", "type": "text"}, {"name": "name", "type": "text"}]},
 {"name": "loads", "model": "t.Load", "idPrefix": "lod_", "primaryKey": ["id", "organization_id", "business_unit_id"],
  "tenant": ["organization_id", "business_unit_id"],
  "columns": [{"name": "id", "type": "text", "autoId": true}, {"name": "organization_id", "type": "text"},
  {"name": "business_unit_id", "type": "text"}, {"name": "pro_number", "type": "bigint"}, {"name": "customer", "type": "text"},
  {"name": "email", "type": "text"}, {"name": "weight", "type": "integer"}, {"name": "state_id", "type": "integer"},
  {"name": "picked_up_at", "type": "bigint"}],
  "references": [{"columns": ["state_id"], "table": "us_states", "toColumns": ["id"]}]},
 {"name": "plants", "model": "t.Plant", "primaryKey": ["code"], "columns": [{"name": "code", "type": "text"},
  {"name": "name", "type": "text"}, {"name": "active", "type": "boolean"}]},
 {"name": "devices", "model": "t.Device", "primaryKey": ["id"], "columns": [
  {"name": "id", "type": "uuid", "autoId": true}, {"name": "name", "type": "text"}]},
 {"name": "docs", "model": "t.Doc", "idPrefix": "doc_", "primaryKey": ["id"], "columns": [
  {"name": "id", "type": "text", "autoId": true}, {"name": "body", "type": "json", "json": true},
  {"name": "updated_at", "type": "timestamptz", "updatedAt": true}]},
 {"name": "notes", "model": "t.Note", "primaryKey": [], "columns": [{"name": "body", "type": "text"}]},
 {"name": "outbox_events", "model": "t.Event", "primaryKey": ["id"], "columns": [{"name": "id", "type": "text"},
  {"name": "type", "type": "text"}, {"name": "payload", "type": "jsonb", "json": true}]},
 {"name": "access_revisions", "model": "t.AccessRevision", "primaryKey": ["organization_id", "business_unit_id"],
  "tenant": ["organization_id", "business_unit_id"],
  "columns": [{"name": "organization_id", "type": "text"}, {"name": "business_unit_id", "type": "text"},
  {"name": "revision", "type": "integer"}]}
]}`

// tenantColumns are the test database's tenant columns.
var tenantColumns = []string{"organization_id", "business_unit_id"}

// roots says which rows are tenants.
var roots = map[string]map[string]string{
	"organizations":  {"organization_id": "id", "business_unit_id": "business_unit_id"},
	"business_units": {"business_unit_id": "id"},
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func TestMain(m *testing.M) {
	code := m.Run()
	if tplName != "" {
		dropDatabase(tplName)
	}
	os.Exit(code)
}

func randomName(prefix string) string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func setup() error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return err
	}
	defer admin.Close(ctx)
	name := randomName("keel_seedfile_tpl_")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		return err
	}
	tplName = name
	conn, err := pgx.Connect(ctx, dsnFor(name))
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	for _, q := range ddl {
		if _, err := conn.Exec(ctx, q); err != nil {
			return fmt.Errorf("%s: %w", q, err)
		}
	}
	return nil
}

func dsnFor(name string) string {
	cfg, err := pgx.ParseConfig(adminDSN)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("postgres://%s:%s@%s:%d/%s?sslmode=disable", cfg.User, cfg.Password, cfg.Host, cfg.Port, name)
}

func dropDatabase(name string) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		return
	}
	defer admin.Close(ctx)
	_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
}

// newDB returns a keel.DB on a fresh clone of the template.
func newDB(t testing.TB) *keel.DB {
	t.Helper()
	return openDB(t, nil)
}

// faultyDB is newDB whose statements containing fragment fail after the first skip, the next
// times ones (every one when times is negative): they run under a cancelled context, so the real
// call fails against the real server.
func faultyDB(t testing.TB, fragment string, skip, times int64) *keel.DB {
	t.Helper()
	f := &fault{fragment: fragment}
	f.skip.Store(skip)
	f.left.Store(times)
	return openDB(t, f)
}

// fault fails statements, and batches with a statement, whose SQL contains fragment.
type fault struct {
	fragment string
	skip     atomic.Int64
	left     atomic.Int64
}

func (f *fault) fail(ctx context.Context, sql string) context.Context {
	if !strings.Contains(sql, f.fragment) || f.skip.Add(-1) >= 0 || f.left.Load() == 0 {
		return ctx
	}
	if f.left.Load() > 0 {
		f.left.Add(-1)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	return ctx
}

func (f *fault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	return f.fail(ctx, d.SQL)
}

func (*fault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *fault) TraceBatchStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceBatchStartData) context.Context {
	for _, q := range d.Batch.QueuedQueries {
		ctx = f.fail(ctx, q.SQL)
	}
	return ctx
}

func (*fault) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*fault) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// openDB creates a database from the template and opens it, traced by tracer when not nil.
func openDB(t testing.TB, tracer pgx.QueryTracer) *keel.DB {
	t.Helper()
	setupOnce.Do(func() { setupErr = setup() })
	if setupErr != nil {
		if os.Getenv("KEEL_TEST_REQUIRE") != "" {
			t.Fatalf("postgres: %v", setupErr)
		}
		t.Skipf("postgres unavailable: %v", setupErr)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close(ctx)
	name := randomName("keel_seedfile_test_")
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+tplName); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { dropDatabase(name) })
	pc, err := pgxpool.ParseConfig(dsnFor(name))
	if err != nil {
		t.Fatal(err)
	}
	pc.ConnConfig.Tracer = tracer
	db, err := keel.Open(ctx, keel.Config{Pool: pc, TenantColumns: tenantColumns})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// testManifest returns the manifest of the test tables.
func testManifest(t testing.TB) *schema.Manifest {
	t.Helper()
	m, err := schema.ReadManifest([]byte(manifestJSON))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// files builds an FS of seed files from path, content pairs.
func files(pairs ...string) fstest.MapFS {
	fsys := fstest.MapFS{}
	for i := 0; i+1 < len(pairs); i += 2 {
		fsys[pairs[i]] = &fstest.MapFile{Data: []byte(strings.TrimLeft(pairs[i+1], "\n"))}
	}
	return fsys
}

// config returns a Config of the test database over seeds and fixtures.
func config(t testing.TB, seeds, fixtures fstest.MapFS) seedfile.Config {
	cfg := seedfile.Config{Database: "app", SeedsDir: "seeds", FixturesDir: "fixtures", Manifest: testManifest(t),
		Tenants: seedfile.Tenants{Columns: tenantColumns, Roots: roots}}
	if seeds != nil {
		cfg.Seeds = seeds
	}
	if fixtures != nil {
		cfg.Fixtures = fixtures
	}
	return cfg
}

// mustLoad loads cfg, failing the test on an error.
func mustLoad(t testing.TB, cfg seedfile.Config) *seedfile.Set {
	t.Helper()
	s, err := seedfile.Load(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// loadErr loads cfg and returns its error's lines, failing the test when it loads.
func loadErr(t testing.TB, cfg seedfile.Config) []string {
	t.Helper()
	_, err := seedfile.Load(cfg)
	if err == nil {
		t.Fatal("Load succeeded")
	}
	return strings.Split(err.Error(), "\n")
}

// tenantList lists the organizations as tenants, keyed by their IDs.
func tenantList(ctx context.Context, db *keel.DB) iter.Seq2[seed.Tenant, error] {
	return func(yield func(seed.Tenant, error) bool) {
		rows, err := keel.QueryAll(ctx, db, pgx.RowToStructByPos[struct{ ID, BU, Name string }],
			`SELECT id, business_unit_id, name FROM organizations ORDER BY id`)
		if err != nil {
			yield(seed.Tenant{}, err)
			return
		}
		for _, r := range rows {
			if !yield(seed.Tenant{Key: r.ID + "/" + r.BU, Name: r.Name, Values: []string{r.ID, r.BU}}, nil) {
				return
			}
		}
	}
}

// apply applies s's seeds to db as a development database.
func apply(t testing.TB, db *keel.DB, s *seedfile.Set, opts seed.Options) seed.Report {
	t.Helper()
	opts.Environment = seed.Development
	if opts.Tenants == nil {
		opts.Tenants = tenantList
	}
	rep, err := s.Registry().Apply(context.Background(), db, opts)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	return rep
}

// applyErr applies s's seeds and returns the error, failing the test when they apply.
func applyErr(t testing.TB, db *keel.DB, s *seedfile.Set) error {
	t.Helper()
	_, err := s.Registry().Apply(context.Background(), db, seed.Options{Environment: seed.Development,
		Tenants: tenantList})
	if err == nil {
		t.Fatal("apply succeeded")
	}
	return err
}

// query returns the rows q returns, each as its columns' text joined by "|".
func query(t testing.TB, db *keel.DB, q string, args ...any) []string {
	t.Helper()
	var out []string
	err := keel.QueryRows(context.Background(), db, func(row pgx.CollectableRow) error {
		vals, err := row.Values()
		if err != nil {
			return err
		}
		parts := make([]string, len(vals))
		for i, v := range vals {
			parts[i] = fmt.Sprint(v)
			if v == nil {
				parts[i] = "NULL"
			}
		}
		out = append(out, strings.Join(parts, "|"))
		return nil
	}, q, args...)
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return out
}

// result returns the report's result for the seed name.
func result(t testing.TB, rep seed.Report, name string) seed.Result {
	t.Helper()
	for _, r := range rep.Results {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no result for %s", name)
	return seed.Result{}
}

// equal fails the test when got differs from want.
func equal[T comparable](t testing.TB, what string, got, want []T) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s:\n got %d: %v\nwant %d: %v", what, len(got), got, len(want), want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("%s [%d]:\n got %v\nwant %v\n(all: %v)", what, i, got[i], want[i], got)
		}
	}
}
