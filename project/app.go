package project

import (
	"context"
	"fmt"
	"iter"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/keelcli"
	"github.com/emoss08/keel/migrate"
	"github.com/emoss08/keel/seed"
)

// App builds the keelcli.App that runs keel's commands against db: MigrationsApp's, and the
// database's data seeds. The seeds directory is always loaded; the fixtures directory only when
// the database's environment is development or test. The caller sets Version, Revision,
// Description and Commands.
func App(p *Project, db *Database) (keelcli.App, error) {
	a, err := MigrationsApp(p, db)
	if err != nil {
		return keelcli.App{}, err
	}
	if db.Seeds != "" || db.Fixtures != "" && fixturesFor(a.Environment) {
		set, err := p.Seeds(db, fixturesFor(a.Environment))
		if err != nil {
			return keelcli.App{}, err
		}
		a.Seeds = set.Registry()
	}
	return a, nil
}

// MigrationsApp builds the keelcli.App for db without its data seeds: its connection, migrations,
// migrator options, lint rules, environment mark and tenants, all the migrate commands need, so
// they run while a seed file does not load, and its schema manifest, which verify compares with the
// database (read only when verify runs). The connection URL is read when a command first needs
// the database, so commands that need none (migrate create, migrate lint -all, migrate stamp) run
// without its variables.
func MigrationsApp(p *Project, db *Database) (keelcli.App, error) {
	env, err := db.Environment()
	if err != nil {
		return keelcli.App{}, err
	}
	a := keelcli.App{
		Name:         "keel",
		Config:       db.Config,
		Dirs:         p.dirs(db),
		CreateSource: db.CreateSource,
		Migrate: migrate.Options{
			Schema: db.MigrationsSchema, LockTimeout: db.LockTimeout, Retries: db.Retries,
			AllowOutOfOrder: db.AllowOutOfOrder, After: db.After, Ensure: db.Ensure,
		},
		Stamp:       p.Abs(db.Stamp),
		Manifest:    p.Abs(db.Schema),
		Dump:        db.Dump,
		Lint:        db.lintRules(),
		Parallel:    db.Parallel,
		Extensions:  db.Extensions,
		Environment: env,
	}
	a.Tenants = db.ListTenants()
	return a, nil
}

// ListTenants returns the lister of seed.Options.Tenants for the database: tenants.list, run
// whenever a seed needs the tenants. It is nil when the database declares no tenants.list, so a
// Go caller applying the project's seeds (a test) lists tenants exactly as keel up does.
func (db *Database) ListTenants() func(ctx context.Context, kdb *keel.DB) iter.Seq2[seed.Tenant, error] {
	if db.Tenants.List == "" {
		return nil
	}
	return tenantLister(db.Tenants.List, len(db.Tenants.Columns))
}

// fixturesFor reports whether a database marked env applies fixtures.
func fixturesFor(env seed.Env) bool { return env == seed.Development || env == seed.Test }

// Config returns the database's keel configuration: its URL, its tenant columns, and SkipEnums,
// since keel's own commands decode no enums. A URL whose variables are unset is no database to
// connect to: the error wraps keelcli.ErrNoDatabase, so commands that can work without one do.
func (db *Database) Config() (keel.Config, error) {
	u, err := db.URL()
	if err != nil {
		return keel.Config{}, fmt.Errorf("%w: %w", keelcli.ErrNoDatabase, err)
	}
	return keel.Config{DSN: u, TenantColumns: db.Tenants.Columns, SkipEnums: true}, nil
}

// lintRules returns the project lint rules the database switches on.
func (db *Database) lintRules() []migrate.LintRule {
	var out []migrate.LintRule
	if db.Lint.RequireAfter {
		out = append(out, migrate.RequireAfter(append(append([]string{}, db.After...), db.Ensure...)...))
	}
	if db.Lint.RerunSafeIndexes {
		out = append(out, migrate.RerunSafeIndexes())
	}
	if db.Lint.TenantPolicies {
		out = append(out, migrate.TenantPolicies(db.Tenants.Columns...))
	}
	return out
}

// tenantLister lists the tenants with the tenants.list query, whose columns are the n tenant
// columns in order, then a name. A tenant's key is its values joined with /.
func tenantLister(list string, n int) func(ctx context.Context, db *keel.DB) iter.Seq2[seed.Tenant, error] {
	return func(ctx context.Context, db *keel.DB) iter.Seq2[seed.Tenant, error] {
		return func(yield func(seed.Tenant, error) bool) {
			tenants, err := listTenants(ctx, db, list, n)
			if err != nil {
				yield(seed.Tenant{}, err)
				return
			}
			for _, t := range tenants {
				if !yield(t, nil) {
					return
				}
			}
		}
	}
}

// listTenants runs the tenants.list query and reads every row before any seed runs.
func listTenants(ctx context.Context, db *keel.DB, list string, n int) ([]seed.Tenant, error) {
	var out []seed.Tenant
	vals := make([]string, n+1)
	dest := make([]any, n+1)
	for i := range vals {
		dest[i] = &vals[i]
	}
	err := keel.QueryRows(ctx, db, func(row pgx.CollectableRow) error {
		if got := len(row.FieldDescriptions()); got != n+1 {
			return fmt.Errorf("it returns %d columns; want the %d tenant columns, then a name", got, n)
		}
		if err := row.Scan(dest...); err != nil {
			return err
		}
		values := append([]string(nil), vals[:n]...)
		out = append(out, seed.Tenant{Key: strings.Join(values, "/"), Name: vals[n], Values: values})
		return nil
	}, list)
	if err != nil {
		return nil, fmt.Errorf("project: list tenants: %w", err)
	}
	return out, nil
}
