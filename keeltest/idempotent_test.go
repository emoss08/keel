package keeltest_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/keeltest"
	"github.com/emoss08/keel/seed"
)

// newDB returns a keel.DB on a fresh database with a plants table. It skips when Postgres is
// unreachable and KEEL_TEST_REQUIRE is not set.
func newDB(t *testing.T) *keel.DB {
	t.Helper()
	ctx := context.Background()
	admin := os.Getenv("KEEL_TEST_DSN")
	if admin == "" {
		admin = "postgres://keel:keel@localhost:55432/keel?sslmode=disable"
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		if os.Getenv("KEEL_TEST_REQUIRE") != "" {
			t.Fatal(err)
		}
		t.Skipf("postgres unavailable: %v", err)
	}
	defer conn.Close(ctx)
	b := make([]byte, 5)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	name := "keeltest_" + hex.EncodeToString(b)
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c, err := pgx.Connect(context.Background(), admin); err == nil {
			_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
			_ = c.Close(context.Background())
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	db, err := keel.Open(ctx, keel.Config{DSN: u.String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if _, err := keel.Exec(ctx, db, "CREATE TABLE plants (code text PRIMARY KEY, name text NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	return db
}

// recordingTB records what a test helper reports; Fatalf ends the goroutine as testing.T's does.
type recordingTB struct {
	testing.TB
	mu     sync.Mutex
	errors []string
	fatal  string
}

func (r *recordingTB) Helper() {}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *recordingTB) Fatalf(format string, args ...any) {
	r.mu.Lock()
	r.fatal = fmt.Sprintf(format, args...)
	r.mu.Unlock()
	runtime.Goexit()
}

// check runs Idempotent with a recording TB and returns it.
func check(t *testing.T, db *keel.DB, g *seed.Registry, opts seed.Options) *recordingTB {
	t.Helper()
	r := &recordingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		keeltest.Idempotent(r, context.Background(), db, g, opts)
	}()
	<-done
	return r
}

// upsert writes the plants named by codes, reporting only rows it inserted or changed.
func upsert(name string, codes ...string) func(context.Context, *seed.Run) error {
	return func(ctx context.Context, r *seed.Run) error {
		return keel.QueryRows(ctx, r.DB, func(row pgx.CollectableRow) error {
			var code string
			var inserted bool
			if err := row.Scan(&code, &inserted); err != nil {
				return err
			}
			if inserted {
				r.Changed(1, 0, 0)
				r.Change(seed.Change{Table: "plants", Action: seed.ActionInsert, Key: "plants/" + code})
			} else {
				r.Changed(0, 1, 0)
				r.Change(seed.Change{Table: "plants", Action: seed.ActionUpdate, Key: "plants/" + code,
					Columns: []string{"name"}})
			}
			return nil
		}, `INSERT INTO plants (code, name) SELECT c, $1 FROM unnest($2::text[]) AS c
ON CONFLICT (code) DO UPDATE SET name = EXCLUDED.name WHERE plants.name IS DISTINCT FROM EXCLUDED.name
RETURNING code, xmax = 0`, name, codes)
	}
}

func TestIdempotentPassesSeedsThatConverge(t *testing.T) {
	db := newDB(t)
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Run: upsert("Plant", "P1", "P2")})
	g.Add(seed.Seed{Name: "demo", Kind: seed.Fixture, Run: func(ctx context.Context, r *seed.Run) error {
		r.Changed(1, 0, 0)
		return nil
	}})
	r := check(t, db, g, seed.Options{})
	if r.fatal != "" || len(r.errors) > 0 {
		t.Fatalf("fatal %q, errors %q", r.fatal, r.errors)
	}
	var runs int
	if err := keel.Pool(db).QueryRow(context.Background(), "SELECT count(*) FROM keel_seed_runs").Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if runs != 2 {
		t.Fatalf("%d runs recorded, want the first run's 2", runs)
	}

	fixtures := seed.NewRegistry()
	fixtures.Add(seed.Seed{Name: "only_fixtures", Kind: seed.Fixture, Run: func(context.Context, *seed.Run) error {
		return nil
	}})
	if r := check(t, db, fixtures, seed.Options{}); r.fatal != "" || len(r.errors) > 0 {
		t.Fatalf("fatal %q, errors %q", r.fatal, r.errors)
	}
}

func TestIdempotentNamesSeedsThatChangeRowsAgain(t *testing.T) {
	db := newDB(t)
	calls := 0
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "steady", Kind: seed.Reference, Run: upsert("Steady", "S1")})
	g.Add(seed.Seed{Name: "renames", Kind: seed.Reference, Run: func(ctx context.Context, r *seed.Run) error {
		calls++
		return upsert(fmt.Sprintf("Plant %d", calls), "P1", "P2")(ctx, r)
	}})
	g.Add(seed.Seed{Name: "excluded", Kind: seed.Reference, Run: func(ctx context.Context, r *seed.Run) error {
		r.Changed(1, 0, 0)
		return nil
	}})
	r := check(t, db, g, seed.Options{Only: []string{"steady", "renames"}, ChangeLimit: 1})
	if r.fatal != "" {
		t.Fatal(r.fatal)
	}
	want := "keeltest: reference seeds changed rows when applied again:\n" +
		"  renames: inserted 0, updated 2, deleted 0\n" +
		"    update plants/P1 (name)\n" +
		"    …"
	if len(r.errors) != 1 || r.errors[0] != want {
		t.Fatalf("errors %q, want %q", r.errors, want)
	}
	var name string
	if err := keel.Pool(db).QueryRow(context.Background(), "SELECT name FROM plants WHERE code = 'P1'").Scan(&name); err != nil {
		t.Fatal(err)
	}
	if name != "Plant 1" {
		t.Fatalf("P1 is %q: the second run was not rolled back", name)
	}
}

func TestIdempotentFailsWhenARunFails(t *testing.T) {
	db := newDB(t)
	fail := errors.New("the seed is broken")
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "broken", Kind: seed.Reference, Run: func(context.Context, *seed.Run) error {
		return fail
	}})
	r := check(t, db, g, seed.Options{})
	if r.fatal != "keeltest: apply the seeds: seed: broken: the seed is broken" {
		t.Fatalf("fatal %q", r.fatal)
	}

	runs := 0
	g2 := seed.NewRegistry()
	g2.Add(seed.Seed{Name: "second_fails", Kind: seed.Reference, Run: func(context.Context, *seed.Run) error {
		runs++
		if runs == 2 {
			return fail
		}
		return nil
	}})
	r = check(t, db, g2, seed.Options{})
	if !strings.HasPrefix(r.fatal, "keeltest: apply the reference seeds again: seed: second_fails: the seed is broken") {
		t.Fatalf("fatal %q", r.fatal)
	}
}
