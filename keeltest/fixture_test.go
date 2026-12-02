package keeltest_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/internal/testmodels/ids"
	"github.com/emoss08/keel/keeltest"
	"github.com/emoss08/keel/migrate"
	"github.com/emoss08/keel/seed"
)

// adminDSN is the server the template tests build on.
func adminDSN() string {
	if dsn := os.Getenv("KEEL_TEST_DSN"); dsn != "" {
		return dsn
	}
	return "postgres://keel:keel@localhost:55432/keel?sslmode=disable"
}

// requirePostgres skips the test when Postgres is unreachable and KEEL_TEST_REQUIRE is not set.
func requirePostgres(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, adminDSN())
	if err != nil {
		if os.Getenv("KEEL_TEST_REQUIRE") != "" {
			t.Fatal(err)
		}
		t.Skipf("postgres unavailable: %v", err)
	}
	_ = conn.Close(ctx)
}

type tenantKey struct{}

type systemKey struct{}

// tenantCtx returns a context scoped to the tenant org, bu.
func tenantCtx(org, bu ids.ID) context.Context {
	return context.WithValue(context.Background(), tenantKey{}, []string{string(org), string(bu)})
}

// systemCtx returns ctx with a system scope.
func systemCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, systemKey{}, "keeltest")
}

// testConfig is the keel configuration of the test models.
func testConfig() keel.Config {
	return keel.Config{
		TenantColumns: []string{"organization_id", "business_unit_id"},
		Tenant: func(ctx context.Context) ([]string, bool) {
			v, ok := ctx.Value(tenantKey{}).([]string)
			return v, ok
		},
		System: func(ctx context.Context) (string, bool) {
			r, ok := ctx.Value(systemKey{}).(string)
			return r, ok
		},
	}
}

// token returns a random hex string, so a test's templates are its own, in this run and the next.
func token(t testing.TB) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// templateFixture builds template options over migrations of the test's own and drops every
// template built from them when the test ends.
type templateFixture struct {
	t     *testing.T
	files fstest.MapFS
	mu    sync.Mutex
	sets  []string
}

// newTemplateFixture returns a fixture whose first migration creates the plants table, with a
// token that makes its fingerprint unique.
func newTemplateFixture(t *testing.T) *templateFixture {
	t.Helper()
	requirePostgres(t)
	f := &templateFixture{t: t, files: fstest.MapFS{
		"20260101000000_plants.sql": {Data: []byte("-- " + token(t) +
			"\nCREATE TABLE plants (code text PRIMARY KEY, name text NOT NULL);\n")},
	}}
	t.Cleanup(f.dropTemplates)
	return f
}

// migrations returns the fixture's current migrations, remembering their fingerprint.
func (f *templateFixture) migrations() migrate.Set {
	set := migrate.Sources(migrate.Source{Name: "test", FS: f.files})
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, set.Fingerprint())
	return set
}

// options returns template options over the fixture's migrations and g.
func (f *templateFixture) options(g *seed.Registry) keeltest.TemplateOptions {
	return keeltest.TemplateOptions{
		Admin:       adminDSN(),
		Migrations:  f.migrations(),
		Config:      testConfig(),
		Seeds:       g,
		SeedOptions: seed.Options{System: systemCtx, Environment: seed.Test},
	}
}

// templates returns the templates built from the fixture's migrations.
func (f *templateFixture) templates(ctx context.Context) []migrate.TemplateInfo {
	f.t.Helper()
	all, err := migrate.Templates(ctx, adminDSN())
	if err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []migrate.TemplateInfo
	for _, tpl := range all {
		if slices.Contains(f.sets, tpl.Fingerprint) {
			out = append(out, tpl)
		}
	}
	return out
}

// dropTemplates drops the templates built from the fixture's migrations.
func (f *templateFixture) dropTemplates() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, tpl := range f.templates(ctx) {
		if err := migrate.DropTemplate(ctx, adminDSN(), tpl.Name); err != nil {
			f.t.Error(err)
		}
	}
}

// plantSeeds counts the runs of the seeds it registers.
type plantSeeds struct {
	mu   sync.Mutex
	runs map[string]int
}

// add registers a seed of kind that writes the plant code, counting its runs.
func (p *plantSeeds) add(g *seed.Registry, name string, kind seed.Kind, code, version string) *seed.Seed {
	return g.Add(seed.Seed{Name: name, Kind: kind, Version: version, Run: func(ctx context.Context, r *seed.Run) error {
		p.mu.Lock()
		if p.runs == nil {
			p.runs = map[string]int{}
		}
		p.runs[name]++
		p.mu.Unlock()
		_, err := keel.Exec(ctx, r.DB, "INSERT INTO plants (code, name) VALUES ($1, $2)", code, name)
		return err
	}})
}

// count returns how often the seed name ran.
func (p *plantSeeds) count(name string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.runs[name]
}

// plantCodes returns the codes of db's plants in order.
func plantCodes(t testing.TB, db *keel.DB) []string {
	t.Helper()
	var codes []string
	err := keel.Pool(db).QueryRow(context.Background(),
		"SELECT coalesce(array_agg(code ORDER BY code), '{}') FROM plants").Scan(&codes)
	if err != nil {
		t.Fatal(err)
	}
	return codes
}
