# keelcli

`keelcli` turns an application's migrations and seeds into the command line its database binaries
are made of: `trenova-db`, the deploy job that migrates and applies reference data, and
`trenova-devdb`, the developer tool that adds fixtures. It is the third building block of
[migrations and seeds](../docs/migrations-and-seeds.md), next to `keel/migrate` and `keel/seed`.

Every command works two ways:

- **In a terminal** it is interactive: runs draw a live view, destructive commands ask before they
  act, and the binary with no command opens a full-screen console.
- **Anywhere else** (CI, a Kubernetes Job, Compose, a pipe), or with `-plain`, it prints one line per
  event and plain tables; with `-json` it prints JSON lines for events and one JSON document per
  result.

The terminal interface is built on [Bubble Tea v2](https://charm.land/bubbletea), Bubbles, Lip
Gloss and [Huh](https://charm.land/huh). Those dependencies live only in `keelcli`: a server that
imports `keel` or `keel/migrate` never links them.

Try it without a database:

```sh
go run ./keelcli/cmd/demo            # the console
go run ./keelcli/cmd/demo up         # the deploy step's live view
go run ./keelcli/cmd/demo up -plain  # the same run as log lines
KEEL_DEMO=fail-seed go run ./keelcli/cmd/demo up
```

`KEEL_DEMO_SPEED` scales the simulated time (`0` is instant) and `KEEL_DEMO` takes comma-separated
scenario switches: `drift`, `fail-migration`, `fail-seed`, `production`, `no-lock-wait`.

## Wiring an application

An application describes its database in a `keelcli.App` and calls `Main`; keelcli builds the
engines over `keel/migrate` and `keel/seed` and opens the database the first time a command needs
it, so `help`, `migrate create` and `migrate stamp` work without one:

```go
// services/tms/cmd/db/main.go
func main() {
	keelcli.Main(keelcli.App{
		Name:       "trenova-db",
		Version:    buildinfo.Version,
		Config:     dbconfig.FromEnv, // func() (keel.Config, error)
		Migrations: migrate.Sources(migrate.Source{Name: "core", FS: schema.Migrations}),
		Migrate:    migrate.Options{After: []string{"SELECT trenova_rls.reconcile()"}},
		Seeds:      reference.Seeds,  // *seed.Registry; nil for none
		Tenants:    tenants.All,      // func(ctx, *keel.DB) iter.Seq2[seed.Tenant, error]
		System:     sysctx.With,      // func(ctx) ctx: the system scope seeds run under
		Extensions: []string{"pg_trgm", "btree_gin", "pgcrypto"},
	})
}
```

`trenova-devdb` is the same with `seed.Merge(reference.Seeds, fixtures.Seeds)`, the source
directories for the commands that write files, and its own commands:

```go
// services/tms/cmd/devdb/main.go
keelcli.Main(keelcli.App{
	Name:       "trenova-devdb",
	Config:     dbconfig.FromEnv,
	Migrations: migrate.Sources(migrate.Source{Name: "core", FS: schema.Migrations}),
	Migrate:    migrate.Options{After: []string{"SELECT trenova_rls.reconcile()"}},
	Dirs:       []migrate.Dir{{Name: "core", Path: "schema/migrations"}}, // create, squash
	Stamp:      "schema/version_gen.go",                                 // stamp; the default
	Dump:       []string{"docker", "exec", "trenova-db-1", "pg_dump", "-U", "trenova", "-d", "{db}"},
	Lint:       []migrate.LintRule{tenantRLS},
	Seeds:      seed.Merge(reference.Seeds, fixtures.Seeds),
	Tenants:    tenants.All,
	System:     sysctx.With,
	Parallel:   8,
	Commands:   []keelcli.Command{volume.Command},
})
```

| Field | Is |
|---|---|
| `Name`, `Description`, `Version` | the binary in help and `version`; `Name` is also the `application_name` of its connections, so a lock holder shows who it is |
| `Config` | the database configuration, called on first use |
| `Migrations` | the migrations; when it is the zero `Set` they are read from `Dirs`, again on every call |
| `Migrate` | the migrator's options: `After`, `LockTimeout`, `Retries`, `Schema`, `AllowOutOfOrder` |
| `Dirs` | the sources' directories on disk: `migrate create` writes into `-source name`, else `CreateSource`, else the only one (with several and neither it refuses, naming them), and `migrate squash` rewrites them |
| `CreateSource` | the source `migrate create` writes into without `-source` |
| `Stamp` | the schema version file `migrate stamp` writes, default `schema/version_gen.go`; its package is the one the Go files beside it declare, or the directory's name |
| `Dump` | the pg_dump command `migrate squash` runs, default `pg_dump`; `{db}` and `{dsn}` name the scratch database, so `docker exec <container> pg_dump -U <user> -d {db}` uses the server's own pg_dump, which must match its major version |
| `Lint` | the application's lint rules, run after the built-in ones |
| `Seeds`, `Tenants`, `System`, `Parallel` | the seeds and the `seed.Options` every run uses; without `Seeds` there are no seed commands and the console has no Seeds tab |
| `Environment` | the environment `up` marks the database with and refuses another mark against; `up -env` may only repeat it (another value is a usage error naming both), empty marks nothing. When it is production, destructive commands refuse the database as production whatever its mark says |
| `Revision` | the repository revision recorded with every seed run (`keel_seed_runs`), beside `Version` |
| `Extensions` | the extensions `doctor` requires |
| `Tables` | the application's generated tables (`keeltables.All`), which `verify` compares with the database |
| `Manifest` | the path of a schema manifest (`keel gen -manifest`), whose tables `verify` compares when `Tables` is nil (the prebuilt `keel` sets it from `schema:` in `keel.yaml`); without `Tables` or `Manifest` there is no `verify` |
| `Commands` | the application's own commands; a two-word name (`seed check`) joins the group its first word names, and an application command needs no migrations |
| `Flags`, `Setup` | global flags of the application and the hook that finishes the `App` from them once the command line is parsed (the `keel` command uses them for `-dsn` and `-dir`) |
| `Engines` | replaces any engine keelcli would build, as the tests and the demo do with package `fake` |

Templates and `reset` connect to the server's `postgres` database with the application's
credentials; `-admin dsn` on those commands, or `KEEL_ADMIN_DSN`, names another (a role with
CREATEDB). A template belongs to the application whose name starts its key, so `template` lists
and `template prune` drops only the application's own templates, never another application's or
those a test harness built with keys of its own.

An application command gets the same streams, output mode, guard and database:

```go
var Command = keelcli.Command{
	Name:    "volume",
	Usage:   "[-orgs n]",
	Summary: "seed volume data for load tests",
	Run: func(ctx context.Context, env *keelcli.Env, args []string) error {
		fs := env.FlagSet("volume") // the global flags work after the command name too
		orgs := fs.Int("orgs", 10, "organizations to create")
		if err := env.Parse(fs, args); err != nil {
			return err
		}
		if err := env.Confirm(ctx, "seed volume data", "Seed volume data into this database?"); err != nil {
			return err
		}
		db, err := env.DB(ctx) // opened on first use, closed when the command returns
		if err != nil {
			return err
		}
		return Seed(ctx, db, *orgs)
	},
}
```

An application command returns `keelcli.Usagef(...)` for a usage error (exit 2) and an error that
wraps `keelcli.ErrProblems` when a check found problems (exit 3); `Env.Confirm` applies the same
production guard and prompt as the built-in destructive commands. A `Config` that has no connection
to offer returns an error wrapping `keelcli.ErrNoDatabase`, which commands that can work without one
honour (`migrate lint` then lints every migration). `Env.Run(ctx, app, args...)` runs a command
line of another `App` on the command's streams with its output flags and returns the exit code, so a
command that checks several things runs keelcli's own (`keel check` runs `migrate lint -all` and
`migrate stamp -check` this way). An error whose message starts with `keelcli:` or the App's name
is printed as it is; any other gets a `keelcli:` prefix.

`App.Run(ctx, args, stdin, stdout, stderr)` returns the exit code instead of exiting, for tests and
embedding. `Main` cancels the running command on SIGINT or SIGTERM, so a Kubernetes Job that is
stopped mid-run lets the engine roll back the current migration and reports what was left undone; a
second signal kills the process.

### The generic `keel` command

`keel` is a keelcli binary too: every command but `gen`, `skill` and `analytics` is keelcli's. It
runs two ways.

**With a project file.** When the working directory or a directory above it holds a `keel.yaml`
(or `-project path` names one, or its directory), every command runs against a database of that
file: `keel -db identity up`. `project.App` builds the `App` from the database's section: the
connection (`url`, read when a command first needs it, so `migrate create` and `migrate lint` work
without its variables), the migration sources, `after`/`ensure`, the migrator options, the stamp
file, the dump command, the lint rules the file switches on, the environment `up` marks the
database with, the tenants (`tenants.list`), the schema manifest `verify` compares
(`schema`) and the data seeds (package `seed/seedfile`: the `seeds` directory always, the
`fixtures` directory only when the environment is development or test). The seed history records keel's version and the project's `git rev-parse HEAD`.

```sh
keel -db identity up                     # migrate, then apply seeds; marks the database with environment
keel up -all                             # every database in file order, each headed "== name ==", stopping at the first failure
keel migrate status -all -json           # a {"database": name} line before each database's documents
keel -db identity migrate create add_holds
keel -db identity logins                 # create or update the login roles, passwords as SCRAM verifiers
keel seed check -all                     # the seed files, and each reachable database's catalog
keel seed inventory                      # a Markdown table of every database's seeds, to keel.yaml's inventory
keel -db identity verify                 # the live catalog against the schema manifest, as keel.Verify; exit 3 on drift
keel verify -all -json                   # every database with a schema manifest
keel check                               # CI: every offline check of every database; no URL is read
keel check -catalog                      # and verify, and the seed files against each database's catalog
```

`-db name` chooses the database; a file with one database needs none, and `help` and the
console take the first when none is named. `-all` runs `up`,
`migrate status`, `seed status`, `seed plan`, `seed check` and `verify` against every database in
file order and stops at the first that fails or finds problems (`migrate lint -all` keeps its own
meaning; `verify -all` passes over a database without `schema`, which `-db` refuses as a usage
error). `migrate create`
writes into the source marked `create: true`, or the only one; `seed inventory` covers every
database and needs no `-db`. `gen`, `skill`,
`analytics` and `version` never read the project, so `keel gen -manifest` runs while a stale
manifest keeps the seeds from loading. The file's format is in
[docs/migrations-and-seeds.md](../docs/migrations-and-seeds.md#the-project-file-keelyaml).

The project's own commands:

| Command | Does |
|---|---|
| `logins` | creates each `logins` role of the database, or brings an existing one back to a plain login (no SUPERUSER, CREATEDB, CREATEROLE, REPLICATION or BYPASSRLS) with the new password, then grants `grant` and revokes `revoke`, all in one transaction. The password is sent as a SCRAM-SHA-256 verifier computed by keel, so it never reaches the server or its logs. Two logins, or a login and the URL's user, may not share a name. Run it as the migrator with CREATEROLE; it is safe to run again |
| `seed check` | loads the seed and fixture files as `up` would, against the schema manifest, and checks them against the database's catalog when it is reachable (saying why it was not otherwise); exits 3 on problems |
| `seed inventory [-out path] [-check]` | writes a Markdown section per database with a row per seed (reference, once and fixture): name, kind, per tenant, tables, description, to `-out` or the file's `inventory`. `-check` exits 3 when the file differs |
| `check [-catalog]` | for CI, every database in file order (each headed like `-all`) or `-db`'s: `migrate lint -all`, `migrate stamp -check` when `stamp` is set, `seed check` without opening the database, and once per run `seed inventory -check` when `inventory` is set. Every check runs and reports; exits 1 when one could not run, else 3 when one found problems. It reads no URL, so CI needs no database secrets; `-catalog` also runs `verify` when `schema` is set and checks the seed files against each database's catalog, and a database it cannot reach is a failure |

**Without a project file**, or with `-dsn` or `-dir` given, `keel` runs over the migrations its
flags name, for applications without seeds; it has no `verify`, which needs a project's schema
manifest or an application's own binary with `Tables`. `keel` with no arguments in a terminal opens the
console with migrations, templates, lint and doctor:

```sh
export KEEL_DSN=postgres://app:secret@localhost:5432/app
keel migrate create add_holds -dir core=migrations
keel up -dir core=migrations -after "SELECT reconcile()"
keel migrate check -base-dir core=../main/migrations   # in CI, without a database
keel                                                    # the console
```

Its global flags are `-dsn` (default `$KEEL_DSN`), `-dir [name=]path` (repeatable, default
`migrations`), `-schema`, `-lock-timeout` (`0` for none), `-retries` (`0` for none),
`-allow-out-of-order`, `-after statement` and `-ensure statement` (both repeatable), before or after the command, next to
keelcli's own.

### The ports

The commands, the live views and the console reach the database only through three ports, which
`internal/adapt` implements over the real engines and package `fake` over in-memory state. Each
port is split by use, so a command depends only on what it calls (`migrateport.Runner` for a run,
`migrateport.Repairer` for `baseline` and `repair`, and so on); `Engine` and `Facts` join them.

```go
type migrateport.Engine interface {
	Status(ctx) ([]Status, error)                      // Reader
	History(ctx) ([]Record, error)
	Plan(ctx, PlanOptions) (Plan, error)               // Planner
	Up(ctx, UpOptions, Observer) error                 // Runner
	Create(ctx, CreateRequest) (Created, error)        // Author
	Squash(ctx, SquashOptions) (Squashed, error)
	Stamp(ctx, StampOptions) (Stamp, error)
	Check(ctx, CheckOptions) ([]Problem, error)        // Checker
	Lint(ctx, LintOptions) ([]Finding, error)
	Baseline(ctx, version) (Baselined, error)          // Repairer
	Repair(ctx, version) (Repaired, error)
	Templates(ctx) ([]Template, error)                 // Templater
	BuildTemplate(ctx) (Template, error)
	PruneTemplates(ctx) ([]Template, error)
	Reset(ctx) (Reset, error)
}

type seedport.Engine interface {
	Graph() []Seed                                     // Grapher
	Status(ctx) ([]Status, error)                      // Reader
	Plan(ctx, PlanOptions) ([]PlanItem, error)         // Planner
	Apply(ctx, ApplyOptions, Observer) error           // Applier
	Diff(ctx, PlanOptions) ([]Result, error)           // Differ: a rolled back run
	History(ctx, name, limit) ([]HistoryEntry, error)  // Historian
	Prune(ctx) ([]Status, error)                       // Pruner
	Environment(ctx) (Environment, error)              // Environments
	MarkEnvironment(ctx, Environment) error
}

type factsport.Facts interface {
	Connection(ctx) (Connection, error)                // Connector
	Settings(ctx, names...) ([]Setting, error)         // Inspector
	Extensions(ctx) ([]Extension, error)
	Activity(ctx, longer) (Activity, error)            // Monitor
	Environment(ctx) (seedport.Environment, error)     // EnvironmentReader
}
```

The event types are the views' contract, and the engines do not emit them as they are, so the
adapters translate (each rule is tested in `internal/adapt`):

| Port semantics | keel/migrate and keel/seed emit |
|---|---|
| `Index` counts from 1 over the migrations the run executes | from 0, counting baselines it marks |
| migration `RunEnd.Total` is the migrations applied | the size of the plan |
| `Retry.Attempt` is the attempt that failed | the attempt about to run |
| `LockWait.Attempt` numbers the reports | no attempt |
| `LockAcquired.Duration` is zero when the lock was free | the time spent taking it |
| `After` reports a statement once it finished, with its duration | before each statement, with its SQL |
| `Retry` with a nil `Migration` retries the After statements | the same |
| one `Planned` per seed, numbered from 1 | one event holding the plan |
| `TenantStart`/`TenantEnd` carry the seed's rows, inserted, updated and deleted rows and tenants applied so far | the tenant's (or batch's) own counts, failures counted as done |
| seed `RunEnd.Total` is the seeds applied | unset |

A seed run reports waiting for its lock before its plan, since it plans once it holds the lock.

## Commands

Global flags go before or after the command: `-json`, `-plain`, `-no-color` (`NO_COLOR` works too),
`-yes` (answer confirmations), `-yes-production` (allow destructive commands on a production
database), and the application's own. A command's flags may follow its arguments too
(`migrate create add_holds -kind notx`).

| Command | Does |
|---|---|
| (none) | opens the console in a terminal; prints help and exits 2 otherwise |
| `up [-to version] [-dry-run] [-env name] [-tenants apply\|defer]` | migrate, then apply seeds: the deploy step. `-env` (production, staging, development or test; default `App.Environment`, which it may not contradict) marks an unmarked database and refuses one marked otherwise, also on a dry run, which marks nothing; `-to` stops after a version and skips seeds; `-dry-run` prints the plan with its SQL and the seed plan; `-tenants=defer` leaves the tenants of per-tenant seeds (and the seeds after them) pending for `seed apply -tenants-only`, so a deploy over thousands of tenants hands them to a worker |
| `migrate up [-to version] [-dry-run]` | apply pending migrations |
| `migrate plan [-to version]` | what `migrate up` would do |
| `migrate status` | every migration with its state: applied, pending, changed, repeatable-due, missing |
| `migrate history` | applied migrations with source, time and duration |
| `migrate create [-kind tx\|notx\|repeatable] [-source name] [name]` | write a migration file; in a terminal without a name, asks for the name and kind |
| `migrate squash [-to version] [-dump command] [-admin dsn]` | replace applied migrations with one baseline (confirms) |
| `migrate stamp [-check] [-out path]` | write the schema version file; `-check` exits 3 when it is stale |
| `migrate check [-base-dir [name=]path]...` | ordering and checksum problems against the database, or the base branch's directories without one; exits 3 when there are any |
| `migrate lint [-all]` | lint pending migrations, or all of them (also without a database); exits 3 on an error finding |
| `migrate baseline <version>` | record migrations up to version as applied (confirms) |
| `migrate repair <version>` | accept the current checksum of a changed migration (confirms) |
| `seed apply [-force] [-dry-run] [-tenants-only] [names...]` | apply seeds that changed, or the named ones with their dependencies; `-tenants-only` applies only per-tenant seeds, draining what `up -tenants=defer` left |
| `seed plan [-force] [-diff] [names...]` | which seeds would run and why; `-diff` runs them, rolls each back and lists what each would change (below) |
| `seed status` | seeds with state (applied, due, partial, drifted, orphaned), reason, rows and tenants; a fixture or once seed changed since it ran is `drifted` and does not run again |
| `seed history [-limit n] [name]` | recorded seed runs, newest first (default 50): start, outcome, duration, `+inserted ~updated -deleted`, tenants, revision and the error of a failed run |
| `seed prune` | delete records of seeds no longer registered (confirms) |
| `reset [-admin dsn]` | recreate the database from the current template, building it first, keeping the environment mark (confirms; never on production) |
| `template` / `template build` / `template prune` | list, build (migrations and reference seeds), or drop the application's stale templates (prune confirms); each takes `-admin` |
| `doctor` | connection, server, `plan_cache_mode`, extensions, migrations, templates, environment, lock holders and long queries; exits 3 when a check fails |
| `verify` | compare the models (`App.Tables`, or `App.Manifest`'s tables) with the database through `keel.Verify`: missing tables and columns (tenant columns included), primary keys, nullability, generated columns, types and declared sqltypes, defaults, enum labels, constraint names, join tables, relation keys and foreign keys, each with a fix; exits 3 on drift, 1 when the manifest cannot be read (an older version names `keel gen -manifest`) |
| `plans -shapes file [-seq-scan-rows n] [-max-cost c] [-sort-limit]` | the plan guard: `EXPLAIN (GENERIC_PLAN, VERBOSE, FORMAT JSON)` (PostgreSQL 16) of every statement shape in the file `keel.RecordShapesFile` wrote (`-` reads stdin), on one connection of its own outside transactions; flags sequential scans of relations whose `reltuples` exceed `-seq-scan-rows` (default 10000, `-1` flags every one), plans whose total cost exceeds `-max-cost` (default 0, no limit) and, with `-sort-limit`, a `Sort` under a `Limit` over a relation above the same `-seq-scan-rows` threshold; a shape EXPLAIN cannot plan is listed with its error and does not fail the run; exits 3 on any finding. Present whenever the App has a `Config` |
| `version` | the binary's name and version |
| `help [command]` | help for a command |

`seed plan -diff` prints a block per seed that would run, then a summary; nothing is recorded:

```
hazmat_references  reference  input changed (data/hazmat.yaml)
  17 inserted, 2 updated, 1 deleted
  + hazmat_references/UN3549
  ~ hazmat_references/UN1203 (packing_group, erg_guide)
  - hazmat_references/NA9037
  … 17 more
organization_role_permissions  reference · tenants  code changed
  40 inserted, 20 updated, 0 deleted · 20 tenants

2 seeds run, 2 with changes (+57 ~22 -1).
```

A seed lists the rows it reports through `Run.Change` (the first 200), and counts the rest through
`Run.Changed`; a seed that reports neither shows `no changes`. With `-json` each seed carries its
reason, counts, `changes` and `changes_truncated`. A seed that fails is listed with its error and
the command exits 1.

Exit codes: `0` ok, `1` failure, `2` usage error or refusal (a missing flag would lift it), `3` a
check found problems.

### Confirmation and production

Destructive commands name the database and its environment mark and ask:

```
┃ Drop 2 stale templates?
┃ Database: trenova on localhost:5432
┃ Environment: development
┃ Templates: keel_tpl_51ab07e3, keel_tpl_c7d2e9aa
┃
┃            Yes, proceed     Cancel

←/→ toggle • enter submit • y Yes, proceed • n Cancel
```

A database marked production is refused unless `-yes-production` is given; `reset` refuses it
whatever the flags say. `-yes` skips the prompt. Without a terminal, a command that would ask is a
usage error, never a hang:

```
$ trenova-db template prune < /dev/null
keelcli: prune templates needs confirmation and there is no terminal to ask on: pass -yes
$ KEEL_DEMO=production trenova-devdb reset -yes -yes-production
keelcli: refusing to reset the database: trenova on localhost:5432 is marked production, where it never runs
```

## Live view

`up`, `migrate up` and `seed apply` in a terminal, 80 columns wide. While another deploy holds the
migration lock:

```
Migrations                                                            0/4 · 1.1s
  ·  20261025110000  edi_partner_index       core · notx · lock_timeout 2s
  ·  20261025120000  rate_tables             core
  ·  20261026080000  backfill_rate_currency  core · go
  ·  R               tenant_rls_helpers      core · repeatable

╭──────────────────────────────────────────────────────────────────────────────╮
│ ⧗ Waiting for the migration lock · attempt 2 · 1.1s                          │
│   PID  APPLICATION                AGE  QUERY                                 │
│ 51203  trenova-db (deploy 418)  41.7s  SELECT pg_advisory_lock(737263183645… │
╰──────────────────────────────────────────────────────────────────────────────╯

ctrl+c cancel
```

A migration whose lock timed out behind a report query, retrying:

```
Migrations                                                            1/4 · 8.3s
  ✓  20261025110000  edi_partner_index       2 statements              4s
  ⠋  20261025120000  rate_tables             lock timeout · retry 1  2.2s
  ·  20261026080000  backfill_rate_currency
  ·  R               tenant_rls_helpers
  migration lock acquired after 2.1s

╭──────────────────────────────────────────────────────────────────────────────╮
│ ⧗ rate_tables waits on a lock · lock timeout · retry 1 · 2.2s                │
│   PID  APPLICATION      AGE  QUERY                                           │
│ 48121  report-runner  4m13s  SELECT s.pro_number, sum(m.distance) FROM ship… │
│ 48377  trenova-api    39.2s  UPDATE shipments SET status = $1 WHERE id = $2  │
╰──────────────────────────────────────────────────────────────────────────────╯
```

A per-tenant seed:

```
Seeds                                                                 2/7 · 3.4s
  ✓  hazmat_references              reference            3,121 rows        1.4s
  ✓  organization_roles             reference            24 rows          310ms
  ⠸  organization_role_permissions  reference · tenants  39,576 rows       1.3s
    ━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━ 1,649 / 9,000 tenants
  ·  document_template_starters     reference            version changed
  ·  test_organizations             fixture              new
  ·  workers                        fixture              new
  ·  shipments                      fixture              new
  – 3 up to date: us_states, ifta_jurisdictions, system_agent_definitions
  seed lock acquired after 400ms
```

The end of a run that failed at a tenant:

```
Seeds                                                                 2/7 · 5.4s
  ✓  hazmat_references    reference            3,121 rows                   1.4s
  ✓  organization_roles   reference            24 rows                     310ms
  ✗  organization_role_…  reference · tenants  failed at tenant org_04231   3.3s
      tenant org_04231: ERROR: duplicate key value violates unique constraint
      "role_permissions_role_id_resource_key" (SQLSTATE 23505)
  ⊘  document_template_…  reference            not run
  ⊘  test_organizations   fixture              not run
  ⊘  workers              fixture              not run
  ⊘  shipments            fixture              not run
  – 3 up to date: us_states, ifta_jurisdictions, system_agent_definitions

Summary
  ✓  Migrations  4 migrations applied  11.9s
  ✗  Seeds       failed after 2 seeds   5.4s
  tenant org_04231: ERROR: duplicate key value violates unique constraint
  "role_permissions_role_id_resource_key" (SQLSTATE 23505)

Left undone
  seeds: document_template_starters, test_organizations, workers, shipments
```

Ctrl+C cancels the run's context; the view waits for the engine to stop the current step, then
lists what was left undone (a second Ctrl+C quits at once):

```
Migrations                                                            0/4 · 4.4s
  ⊘  20261025110000  edi_partner_index       cancelled               2.3s
  ⊘  20261025120000  rate_tables             not run
  ⊘  20261026080000  backfill_rate_currency  not run
  ⊘  R               tenant_rls_helpers      not run

Summary
  ⊘  Migrations  cancelled after 0 migrations  4.4s
  ⊘  Seeds       not started

Left undone
  migrations: 20261025110000_edi_partner_index, 20261025120000_rate_tables,
  20261026080000_backfill_rate_currency, R_tenant_rls_helpers
  seeds: not started
```

Without a terminal the same run prints one line per event, per-tenant progress once per tenth:

```
lock    waiting for the migration lock (attempt 1)
          blocked by pid 51203 trenova-db (deploy 418), active for 41s, advisory: SELECT pg_advisory_lock(7372631836457123681)
lock    migration lock acquired after 2.1s
migrate [1/4] 20261025110000_edi_partner_index  core · notx · lock_timeout 2s
migrate [1/4] 20261025110000_edi_partner_index  statement 1/2
migrate [2/4] 20261025120000_rate_tables  lock timeout, retry 1: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)
          blocked by pid 48121 report-runner, active for 4m13s, AccessShareLock: SELECT s.pro_number, sum(m.distance) FROM …
seed    [3/7] organization_role_permissions  tenants 900/9,000
seed    [3/7] organization_role_permissions  216,000 rows (+18,000 ~9,000 -0) in 7.0s
seed    done: 7 seeds applied in 13.2s
```

A seed that reports what it changed (`Run.Changed`) shows `+inserted ~updated -deleted` after its
rows, in the plain lines, in `-json` events (`inserted`, `updated`, `deleted`) and in the live
view.

## Console

`trenova-devdb` with no arguments in a terminal. The header shows the binary, the environment mark,
the schema version (the newest recorded migration), the redacted DSN and the server. Captures at
100×32 with the `drift` scenario:

**Migrations**: state glyphs, source, directives, the SQL highlighted below; `u` applies all, `U`
applies up to the selection, `p` shows the plan, `c` creates from a form, `x` repairs a changed
checksum, `/` filters.

```
 trenova-devdb  development · v20261024150000 · postgres://trenova:***@localhost:5432/trenova?sslmo…
 1 Migrations (4)   2 Seeds (7)   3 Templates   4 Lint (3)   5 Doctor (!)
────────────────────────────────────────────────────────────────────────────────────────────────────
     VERSION         NAME                    SOURCE  STATE           APPLIED           DETAIL
  ?  20261020100000  legacy_fuel_codes       core    missing         2026-10-19 00:00  no file…
  ✓  20261023143000  baseline                core    applied         2026-10-20 14:31  baseline
  ✓  20261024091500  shipment_holds          core    applied         2026-10-21 09:16
▌ !  20261024150000  driver_qualifications   cloud   changed         2026-10-21 15:02  checksu…
  •  20261025110000  edi_partner_index       core    pending                           notx · …
  •  20261025120000  rate_tables             core    pending
  •  20261026080000  backfill_rate_currency  core    pending                           go
  ↻  R               tenant_rls_helpers      core    repeatable-due  2026-10-21 09:16  checksu…

────────────────────────────────────────────────────────────────────────────────────────────────────
20261024150000_driver_qualifications · cloud · changed · recorded c23c2dbdc2ff, file f20badfef869
1 │CREATE TABLE driver_qualifications (
2 │    id text PRIMARY KEY,
3 │    organization_id text NOT NULL,
4 │    worker_id text NOT NULL,
5 │    kind text NOT NULL,
6 │    expires_on date NOT NULL
7 │);
────────────────────────────────────────────────────────────────────────────────────────────────────

u apply all • U apply to selected • p plan • c create • x repair checksum • enter view SQL …
```

**Seeds**: the dependency graph as a tree, with kind, state and the reason each would run; `space`
selects, `a` applies the selection with its dependencies (or everything due), `f` forces, `p` plans.

```
          SEED                              STATE     REASON                               ROWS
  [ ]  ✓  us_states                         applied   up to date                             56
  [ ]  ✓  └─ ifta_jurisdictions             applied   up to date                             68
  [ ]  •  hazmat_references                 due       input changed (data/hazmat.yaml)    3,104
  [ ]  •  organization_roles                due       new
▌ [ ]  •  ├─ organization_role_permissions  due       code changed                      211,000
  [ ]  •  ├─ document_template_starters     due       version changed                        12
  [ ]  •  └─ test_organizations             due       new
  [ ]  •     └─ workers                     due       new
  [ ]  •        └─ shipments                due       new
  [ ]  ✓  system_agent_definitions          applied   up to date                              9
       ?  legacy_rate_codes                 orphaned  excluded                              412
────────────────────────────────────────────────────────────────────────────────────────────────────
organization_role_permissions · reference · tenants · due
Permission sync for every role
after organization_roles
reason: code changed
applied 2026-10-22 21:51 in 7s · 211,000 rows
tenants recorded: 9,000
```

**Templates**: `b` builds the current template, `x` prunes stale ones, `R` resets the database.

```
     TEMPLATE           STATE     SIZE  AGE  CREATED
▌ ✓  keel_tpl_9f2c41d0  current  48 MB   2h  2026-10-23 21:51
  –  keel_tpl_51ab07e3  stale    46 MB   3d  2026-10-20 23:51
  –  keel_tpl_c7d2e9aa  stale    45 MB  19d  2026-10-04 23:51

Each test and reset copies the current template, so a fresh database takes milliseconds;
stale templates belong to migrations that have since changed.
```

**Lint**: findings grouped by rule; `enter` opens the migration with the line marked.

```
tenant-rls
▌ ! warning 20261025120000_rate_tables:1  tenant table: reconcile() enables row-level security afte…
not-null-default
  ✗ error   20261025120000_rate_tables:9  ADD COLUMN … NOT NULL without a default fails on a table …
index-concurrently
  ✗ error   20261025120000_rate_tables:10  CREATE INDEX on existing table shipments without CONCURR…
```

**Doctor**: the doctor checks, refreshed every three seconds while the tab is open.

```
   CHECK            RESULT  DETAIL
✓  connection       pass    localhost:5432/trenova as trenova in <1ms
✓  server           pass    PostgreSQL 18.1
✓  plan_cache_mode  pass    auto: generic plans when they are no worse (keel's default)
✓  template copy    pass    file_copy_method = clone: templates copy by reflink
✓  extensions       pass    plpgsql, pg_trgm, btree_gin, pgcrypto, pg_stat_statements
✗  migrations       fail    2 changed or missing (migrate check) · 4 pending (up)
i  templates        info    keel_tpl_9f2c41d0, 48 MB, 2h old · 2 stale (template prune)
✓  environment      pass    development
!  locks            warn    2 backends hold locks others wait for; a migration would queue behind t…
!  long queries     warn    1 query running longer than 1m

Lock holders
  PID  APPLICATION      AGE  QUERY
48121  report-runner  4m15s  SELECT s.pro_number, sum(m.distance) FROM shipments s JOIN moves m ON …
48377  trenova-api    41.1s  UPDATE shipments SET status = $1 WHERE id = $2

checked 23:51:49 · refreshes every 3s
```

Everywhere: `tab`/`shift+tab` or `1`–`5` switch tabs, `↑`/`↓` or `j`/`k` move, `r` refreshes, `?`
shows every key, the mouse wheel scrolls, `q` quits. Applying runs the live view inside the console;
Ctrl+C cancels it and `enter` returns. The console calls the same ports as the commands and confirms
destructive actions with the same guard, so everything it does is also scriptable.

## Design notes

- **Command parsing** is the standard `flag` package with a small router. It matches keel's own
  `keel gen` flags (`-to`, `-dry-run`), has no dependency, and every command's flag set also binds
  the global flags, so `trenova-db -json migrate status` and `trenova-db migrate status -json` both
  work. A framework such as Cobra would add a dependency tree and GNU-style flags for no feature this
  needs.
- **SQL highlighting** is a small lexer (`internal/ui/sqlview`): migration SQL needs only keywords,
  strings, dollar quotes, numbers and comments; the colours must come from keelcli's theme; and
  `--keel:` directives get their own colour, which a general highlighter does not know. Chroma would
  link over 200 lexers into every database binary for that.
- **One theme** (`internal/ui/theme`) defines every colour for dark and light backgrounds; views
  restyle when Bubble Tea reports the background, and Huh forms take their styles from it.
- **Engine calls run off the UI goroutine.** A run's events cross a channel and reach the model in
  batches, so a seed over 100,000 tenants costs one render per batch, not per tenant.
- **Plain output is complete and stable**: no colour, no truncation, deterministic durations from the
  engine, golden-tested in `testdata/`.
