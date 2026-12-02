package keeltest_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/keeltest"
	"github.com/emoss08/keel/seed"
)

// clone runs Clone with a recording TB, in a goroutine of its own so a failure ends only it.
func clone(t *testing.T, o keeltest.TemplateOptions) (string, *recordingTB) {
	t.Helper()
	r := &recordingTB{TB: t}
	var dsn string
	done := make(chan struct{})
	go func() {
		defer close(done)
		dsn = keeltest.Clone(r, t.Context(), o)
	}()
	<-done
	return dsn, r
}

func TestTemplateIsBuiltOnceAndReused(t *testing.T) {
	f := newTemplateFixture(t)
	var p plantSeeds
	g := seed.NewRegistry()
	p.add(g, "plants", seed.Reference, "P1", "")
	p.add(g, "demo", seed.Fixture, "D1", "")
	o := f.options(g)

	for _, name := range []string{"first", "second"} {
		t.Run(name, func(t *testing.T) {
			db := keeltest.Database(t, t.Context(), o)
			if got := plantCodes(t, db); !slices.Equal(got, []string{"P1"}) {
				t.Fatalf("plants %v, want the reference seed's P1 alone", got)
			}
		})
	}
	if p.count("plants") != 1 || p.count("demo") != 0 {
		t.Fatalf("plants ran %d times, demo %d: want one build without fixtures", p.count("plants"), p.count("demo"))
	}
	if n := len(f.templates(t.Context())); n != 1 {
		t.Fatalf("%d templates, want 1", n)
	}

	o.Fixtures = true
	db := keeltest.Database(t, t.Context(), o)
	if got := plantCodes(t, db); !slices.Equal(got, []string{"D1", "P1"}) {
		t.Fatalf("plants %v, want the fixture's D1 and P1", got)
	}
	if p.count("plants") != 2 || p.count("demo") != 1 {
		t.Fatalf("plants ran %d times, demo %d: want a second template with fixtures", p.count("plants"),
			p.count("demo"))
	}
	var seeded string
	if err := keel.Pool(db).QueryRow(t.Context(), "SELECT value FROM keel_meta WHERE key = 'environment'").
		Scan(&seeded); err != nil || seeded != string(seed.Test) {
		t.Fatalf("environment %q, %v", seeded, err)
	}
}

func TestClonesAreIsolated(t *testing.T) {
	f := newTemplateFixture(t)
	o := f.options(nil)
	a := keeltest.Database(t, t.Context(), o)
	b := keeltest.Database(t, t.Context(), o)
	if _, err := keel.Exec(t.Context(), a, "INSERT INTO plants (code, name) VALUES ('A1', 'only in a')"); err != nil {
		t.Fatal(err)
	}
	if got := plantCodes(t, a); !slices.Equal(got, []string{"A1"}) {
		t.Fatalf("a's plants %v", got)
	}
	if got := plantCodes(t, b); len(got) != 0 {
		t.Fatalf("b sees a's write: %v", got)
	}
	if got := plantCodes(t, keeltest.Database(t, t.Context(), o)); len(got) != 0 {
		t.Fatalf("a later clone sees a's write: %v", got)
	}
}

func TestTemplateIsRebuiltWhenASeedFingerprintChanges(t *testing.T) {
	f := newTemplateFixture(t)
	var p plantSeeds
	registry := func(version string) *seed.Registry {
		g := seed.NewRegistry()
		p.add(g, "plants", seed.Reference, "P"+version, version)
		return g
	}
	if got := plantCodes(t, keeltest.Database(t, t.Context(), f.options(registry("1")))); !slices.Equal(got, []string{"P1"}) {
		t.Fatalf("plants %v", got)
	}
	if got := plantCodes(t, keeltest.Database(t, t.Context(), f.options(registry("2")))); !slices.Equal(got, []string{"P2"}) {
		t.Fatalf("plants %v: the stale template was reused", got)
	}
	keeltest.Clone(t, t.Context(), f.options(registry("1")))
	if p.count("plants") != 2 {
		t.Fatalf("plants ran %d times, want once per fingerprint", p.count("plants"))
	}

	fsys := fstest.MapFS{"plants.csv": {Data: []byte("P1\n")}}
	inputs := seed.NewRegistry()
	inputs.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Inputs: seed.Files(fsys, "plants.csv"),
		Run: func(ctx context.Context, r *seed.Run) error {
			code, err := firstLine(fsys, "plants.csv")
			if err != nil {
				return err
			}
			_, err = keel.Exec(ctx, r.DB, "INSERT INTO plants (code, name) VALUES ($1, 'from file')", code)
			return err
		}})
	if got := plantCodes(t, keeltest.Database(t, t.Context(), f.options(inputs))); !slices.Equal(got, []string{"P1"}) {
		t.Fatalf("plants %v", got)
	}
	fsys["plants.csv"] = &fstest.MapFile{Data: []byte("P7\n")}
	if got := plantCodes(t, keeltest.Database(t, t.Context(), f.options(inputs))); !slices.Equal(got, []string{"P7"}) {
		t.Fatalf("plants %v: the template ignored an edited input", got)
	}
	if n := len(f.templates(t.Context())); n != 4 {
		t.Fatalf("%d templates, want one per distinct seed plan", n)
	}
}

// firstLine reads the file name in fsys, trimmed.
func firstLine(fsys fstest.MapFS, name string) (string, error) {
	file, ok := fsys[name]
	if !ok {
		return "", errors.New("missing " + name)
	}
	return strings.TrimSpace(string(file.Data)), nil
}

func TestTemplateIsRebuiltWhenAMigrationChanges(t *testing.T) {
	f := newTemplateFixture(t)
	var p plantSeeds
	g := seed.NewRegistry()
	p.add(g, "plants", seed.Reference, "P1", "")
	keeltest.Clone(t, t.Context(), f.options(g))

	f.files["20260102000000_depots.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE depots (code text PRIMARY KEY);\n")}
	db := keeltest.Database(t, t.Context(), f.options(g))
	if _, err := keel.Exec(t.Context(), db, "INSERT INTO depots (code) VALUES ('D1')"); err != nil {
		t.Fatalf("the new migration did not reach the clone: %v", err)
	}
	if got := plantCodes(t, db); !slices.Equal(got, []string{"P1"}) {
		t.Fatalf("plants %v", got)
	}
	if p.count("plants") != 2 {
		t.Fatalf("plants ran %d times, want a build per migration set", p.count("plants"))
	}
}

func TestConcurrentFirstUseBuildsOnce(t *testing.T) {
	f := newTemplateFixture(t)
	var p plantSeeds
	g := seed.NewRegistry()
	p.add(g, "plants", seed.Reference, "P1", "")
	o := f.options(g)

	const n = 8
	dsns := make([]string, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			dsn, r := clone(t, o)
			if r.fatal != "" || len(r.errors) > 0 {
				t.Errorf("clone %d: fatal %q, errors %q", i, r.fatal, r.errors)
			}
			dsns[i] = dsn
		})
	}
	wg.Wait()
	if p.count("plants") != 1 {
		t.Fatalf("plants ran %d times, want one build", p.count("plants"))
	}
	slices.Sort(dsns)
	if len(slices.Compact(dsns)) != n {
		t.Fatalf("clones share a database: %v", dsns)
	}
	if got := len(f.templates(t.Context())); got != 1 {
		t.Fatalf("%d templates, want 1", got)
	}
}

func TestCloneFailsWhenTheTemplateCannotBeBuilt(t *testing.T) {
	f := newTemplateFixture(t)

	invalid := seed.NewRegistry()
	invalid.Add(seed.Seed{Name: "kindless", Run: func(context.Context, *seed.Run) error { return nil }})
	if _, r := clone(t, f.options(invalid)); !strings.HasPrefix(r.fatal, "keeltest: template: seed:") {
		t.Fatalf("fatal %q", r.fatal)
	}

	failing := seed.NewRegistry()
	failing.Add(seed.Seed{Name: "broken", Kind: seed.Reference, Run: func(context.Context, *seed.Run) error {
		return errors.New("the seed is broken")
	}})
	if _, r := clone(t, f.options(failing)); !strings.Contains(r.fatal, "prepare: seed: broken: the seed is broken") {
		t.Fatalf("fatal %q", r.fatal)
	}
	unopenable := f.options(failing)
	unopenable.Config.ReadIsolation = 99
	if _, r := clone(t, unopenable); !strings.Contains(r.fatal, "prepare: keel: Config.ReadIsolation 99") {
		t.Fatalf("fatal %q", r.fatal)
	}
	if n := len(f.templates(t.Context())); n != 0 {
		t.Fatalf("%d templates left by failed builds", n)
	}

	bad := f.options(nil)
	bad.Config.ReadIsolation = 99
	r := &recordingTB{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		keeltest.Database(r, t.Context(), bad)
	}()
	<-done
	if !strings.HasPrefix(r.fatal, "keeltest: open the clone: keel: Config.ReadIsolation 99") {
		t.Fatalf("fatal %q", r.fatal)
	}

	broken := f.options(nil)
	broken.Admin = "postgres://keel@127.0.0.1:1/keel?sslmode=disable&connect_timeout=1"
	if _, r := clone(t, broken); !strings.HasPrefix(r.fatal, "keeltest: template: migrate: template: connect:") {
		t.Fatalf("fatal %q", r.fatal)
	}
}

func TestDatabaseOpensAPoolConfigOnTheClone(t *testing.T) {
	f := newTemplateFixture(t)
	var p plantSeeds
	g := seed.NewRegistry()
	p.add(g, "plants", seed.Reference, "P1", "")
	o := f.options(g)
	pool, err := pgxpool.ParseConfig(adminDSN())
	if err != nil {
		t.Fatal(err)
	}
	pool.MaxConns = 3
	o.Config.Pool = pool
	o.Config.Replicas = []keel.ReplicaConfig{{DSN: adminDSN()}}
	db := keeltest.Database(t, t.Context(), o)
	if got := plantCodes(t, db); !slices.Equal(got, []string{"P1"}) {
		t.Fatalf("plants %v: the DB is not on the seeded clone", got)
	}
	if got := keel.Pool(db).Config().MaxConns; got != 3 {
		t.Fatalf("MaxConns %d, want the pool config's 3", got)
	}
	if pool.ConnConfig.Database == "" || strings.HasPrefix(pool.ConnConfig.Database, "keeltest_") {
		t.Fatalf("the caller's pool config was changed: %q", pool.ConnConfig.Database)
	}
}
