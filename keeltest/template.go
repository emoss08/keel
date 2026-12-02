package keeltest

import (
	"context"
	"testing"
	"time"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/migrate"
	"github.com/emoss08/keel/seed"
)

// clonePrefix starts the name of every database Clone returns.
const clonePrefix = "keeltest_"

// dropTimeout bounds dropping a clone when its test ends, after the test's context has ended.
const dropTimeout = 30 * time.Second

// TemplateOptions describe the database a test gets from Clone or Database: the migrations and
// seed plan of a template database, and how to open it.
type TemplateOptions struct {
	// Admin is a DSN for any database on the server, used to create and drop databases; its role
	// needs CREATEDB.
	Admin string
	// Migrations are the migrations the template applies.
	Migrations migrate.Set
	// MigrateOptions configure the migrations, such as Schema or After.
	MigrateOptions migrate.Options
	// Config opens the template to seed it, and the clone Database returns. Its DSN is replaced
	// by the database's own, and so is the database of its Pool when one is set; Replicas are
	// dropped, since they serve another database.
	Config keel.Config
	// Seeds are the seeds the template applies after the migrations: a seedfile.Set's Registry,
	// or any seed.Registry. Nil applies none.
	Seeds *seed.Registry
	// Fixtures applies the Fixture seeds too. Without it the template holds what production
	// holds: the Reference and Once seeds.
	Fixtures bool
	// SeedOptions configure the seed run: System, Tenants, Environment and the like. Only, Force,
	// DryRun and Rollback are set by the template.
	SeedOptions seed.Options
}

// Clone returns the DSN of a new database for the test, copied from a template database built
// from o's migrations and seeds, and drops it when the test ends. It fails the test when the
// template cannot be built or copied.
//
// The template is built by migrate.Template: once on the server, under an advisory lock, so
// concurrent tests in one process or many build it once and every later call, in this run or the
// next, only copies it, which takes milliseconds. Its identity is the migrations' fingerprint,
// the fingerprint of every seed it applies (seed.Registry.Fingerprints) and the seed environment,
// so editing a migration or a seed's inputs, Version or Fingerprint builds a new template rather
// than reusing a stale one. A change those fingerprints do not cover (a Run function changed
// without a new Version, a different Tenants function) is not seen. Superseded templates stay on
// the server until dropped: their migrate.TemplateInfo.Key starts with "keeltest:", and
// migrate.DropTemplate drops one.
func Clone(t testing.TB, ctx context.Context, o TemplateOptions) string {
	t.Helper()
	key, only, err := o.key()
	if err != nil {
		t.Fatalf("keeltest: template: %v", err)
	}
	to := migrate.TemplateOptions{
		Admin:   o.Admin,
		Sources: o.Migrations,
		Options: o.MigrateOptions,
		Key:     key,
		Prefix:  clonePrefix,
	}
	if len(only) > 0 {
		to.Prepare = o.prepare(only)
	}
	dsn, drop, err := migrate.Template(ctx, to)
	if err != nil {
		t.Fatalf("keeltest: template: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), dropTimeout)
		defer cancel()
		if err := drop(ctx); err != nil {
			t.Errorf("keeltest: %v", err)
		}
	})
	return dsn
}

// Database returns a keel.DB, opened with o.Config, on a new database Clone copies from o's
// template. The DB is closed and the database dropped when the test ends.
func Database(t testing.TB, ctx context.Context, o TemplateOptions) *keel.DB {
	t.Helper()
	dsn := Clone(t, ctx, o)
	db, err := o.open(ctx, dsn)
	if err != nil {
		t.Fatalf("keeltest: open the clone: %v", err)
	}
	t.Cleanup(db.Close)
	return db
}

// prepare applies the seeds named in only to a template being built.
func (o TemplateOptions) prepare(only []string) func(ctx context.Context, dsn string) error {
	return func(ctx context.Context, dsn string) error {
		db, err := o.open(ctx, dsn)
		if err != nil {
			return err
		}
		defer db.Close()
		so := o.SeedOptions
		so.Only, so.Force, so.DryRun, so.Rollback = only, false, false, false
		_, err = o.Seeds.Apply(ctx, db, so)
		return err
	}
}
