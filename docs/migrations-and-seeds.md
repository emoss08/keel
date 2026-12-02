# Migrations and seeds

Status: design, ready to build. This document describes the schema and data tooling keel ships, built so
an application's server binary carries none of it, and how Trenova moves onto it.

## The problem, measured in Trenova

- The production image builds one binary, `./cmd/cli`, and runs it as `trenova api`, `trenova worker` and
  `trenova db migrate` (deploy/Dockerfile.tms). `go list -deps ./cmd/cli` shows it links
  `postgres/migrations` (1,375 files, 6.9 MB of SQL embedded verbatim), `database/migrator`,
  `database/seeder`, `seeds/base`, `seeds/development`, `volumeseed` and `pkg/seedhelpers`. The server
  that answers requests carries every migration ever written and every development fixture.
- The image also copies `seeds/base/data` (1 MB of YAML) and `seeds/development/data` into `/app`, because
  seeds read their data files from disk at run time.
- Seeds re-run through three mechanisms: a version string bumped by hand, `Repeatable()` (three seeds
  re-run on every invocation because their data comes from code registries), and `--force`. A forgotten
  version bump ships stale reference data; a repeatable seed costs its full work on every deploy.
- Seed rollback is a subsystem of its own (`seed_rollbacks`, a persistent tracker of every created entity,
  `Down` on every seed, `seed-check`, `seed-clean`, `seed-sync`), used only to undo development data that a
  database reset removes faster.
- Every tenant-table migration must remember to end with `SELECT trenova_rls.reconcile();`.
- Test databases come from a template keyed by a fingerprint of the embedded migrations, built by
  Trenova's own harness (`testutil/seedtest`).

## Goals

1. The server binary links no migration, no seed and no seed data. It knows the schema version it needs,
   as one generated constant, and refuses to serve a database that is behind it.
2. One small database binary per application applies migrations and the reference data production needs,
   as a deploy step (Compose service, Kubernetes Job, Helm pre-upgrade hook).
3. Development fixtures live in a binary no image ever builds.
4. Reference data re-applies exactly when what it is made from changes: its files, its code, its
   version. Never on a schedule, never by hand.
5. Migrations are safe on a busy database: they never queue an exclusive lock behind a long query and
   stall every request, and a merge that reorders migrations fails CI instead of production.
6. A development or test database is ready in under a second, from a template.
7. An application wires all of it in about thirty lines.

## Shape

Three binaries, built from the application's code:

| Binary | Links | Ships | Runs |
|---|---|---|---|
| server (`trenova api`, `trenova worker`) | the app, `schema.Version` (one constant) | yes, image `trenova` | always |
| `trenova-db` (`cmd/db`) | migrations, reference seeds, their data | yes, image `trenova-db` | before each rollout |
| `trenova-devdb` (`cmd/devdb`) | everything `cmd/db` links, fixtures, volume data | never | by developers and CI |

keel provides the three building blocks: `keel/migrate` (migrations), `keel/seed` (seeds) and
`keel/keelcli` (the command line both database binaries are made of). The generic `keel` command keeps
`gen` and gains every `migrate` command for applications that have no seeds.

```
services/tms/
  schema/
    migrations/                 *.sql, embedded only by cmd/db
    version_gen.go              generated: Version, Fingerprint
  cmd/
    cli/                        api, worker and ops commands; no migrations, no seeds
    db/main.go                  keelcli.Main: migrations + reference seeds
    devdb/main.go               keelcli.Main: + fixtures + volume
  internal/seeds/
    reference/                  production data: states, hazmat, IFTA, roles, permission sync, …
    fixtures/                   development data: test organizations, workers, shipments, …
```

## keel/migrate

> **Status: built** (`migrate`, and `keel migrate` through keelcli; usage in
> [guide.md](guide.md#migrations)). Everything below is implemented and tested against Postgres 18,
> with these deviations and additions:
>
> - **Bookkeeping.** `keel_migrations` also stores `kind` (versioned, repeatable, go, baseline). Its
>   key is `(version, name)` with a unique index on non-empty versions; repeatable rows have an
>   empty version.
> - **Baselines.** A database with no history runs a baseline; one whose newest applied version is
>   at or past the baseline's records it without running (replacing the row of the squashed
>   migration that had the same version; older rows stay in `history` and are not reported
>   missing); one whose history ends before it is `ErrBaselineGap`. "Contains every squashed
>   version" cannot be checked once the squashed files are deleted, and out-of-order protection makes
>   the newest version a sound proxy. A migration older than a baseline in the sources is an error.
>   `Require` also passes for a version covered by an applied baseline, so a server built before a
>   squash runs against a database built from it.
> - **Squash** verifies the baseline by applying it to a second scratch database and comparing the
>   two dumps, turns pg_dump's `SET` lines into `SET LOCAL` (dropping its timeouts, `row_security`
>   and empty `search_path`, which would leak into the run's session or `After`), and drops
>   extension comments and `\restrict`-style meta-commands. With several `-dir` sources it squashes
>   all of them into the first.
> - **After** also runs, in a transaction of its own, when a run fails after applying some
>   migrations, so `reconcile()` is never skipped for what did apply.
> - **`-to`** runs repeatable migrations only when no versioned migration remains pending.
> - **`check`** compares with the base branch's migrations (`-base-dir`) rather than a single base
>   version, so it also reports files changed or deleted on the branch.
> - **Template** returns `(dsn, drop, err)`; `Key` always joins the name
>   (`keel_tpl_<16 hex of sha256(fingerprint + key)>`); a failed build leaves nothing behind, since
>   it builds under a temporary name. `RequireWait` takes the polling interval.
> - **Additions:** `--keel:lint_ignore`; `Event.SQL` (the statement of a `Statement` or `After`
>   event), `Err` on `Retry` and `Duration` on `LockAcquired`; `Migration.File`; `Plan` and `Status`
>   flags for marks, gaps and out-of-order migrations; lint also flags `VACUUM`, a notx statement
>   sharing a split part, `SET NOT NULL` and `UNIQUE`/`PRIMARY KEY` constraints built under the
>   table lock.
> - `Require` finds `keel_migrations` through the search path; a server using `Options.Schema` puts
>   that schema on its search path.

### Files

A migration is one file, `<version>_<name>.sql`, with the version a UTC timestamp (`20261023143000`).
Directives at the top of the file replace file-name suffixes:

```sql
--keel:notx
--keel:lock_timeout 2s
CREATE INDEX CONCURRENTLY shipments_status_idx ON shipments (organization_id, status);
--keel:split
CREATE INDEX CONCURRENTLY stops_move_idx ON stops (move_id);
```

| Directive | Effect |
|---|---|
| `--keel:notx` | runs outside a transaction, statement by statement, split at `--keel:split` lines |
| `--keel:lock_timeout <d>` | overrides the default lock timeout for this migration |
| `--keel:statement_timeout <d>` | sets a statement timeout (none by default) |
| `--keel:no_retry` | does not retry on lock timeout |

There are no down migrations. Production only moves forward. A bad migration is fixed by the next one,
and a development database is rebuilt from its template in under a second, which is faster and more
reliable than a down file nobody runs until the day it is wrong. Trenova's 690 down files are deleted.

### Sources

An application's migrations can come from several file systems, merged into one version line:

```go
migrate.Sources(
    migrate.Source{Name: "core", FS: schema.Migrations},
    migrate.Source{Name: "cloud", FS: cloudschema.Migrations},
)
```

A version that appears in two sources is an error. This replaces Trenova's edition merging
(`migrator.PostgresMigrations`, `edition.PostgresMigrations`).

### Applying

`Up` takes the migration advisory lock (polling `pg_try_advisory_lock`, as today), then applies each
pending migration in its own transaction together with its bookkeeping row. Each transactional migration
runs with `SET LOCAL lock_timeout = '5s'` unless it says otherwise. When it fails with `lock_not_available`
(55P03) it is retried with backoff, up to five times. A migration that needs an `ACCESS EXCLUSIVE` lock
therefore never waits behind a long report query while every request queues behind it, which is the
classic way a migration takes an application down.

`Options.After` lists statements run once, in the last migration's transaction, after any run that
applied something:

```go
migrate.Options{After: []string{"SELECT trenova_rls.reconcile()"}}
```

Trenova's rule that every tenant-table migration ends with `reconcile()` becomes automatic, so it can't
be forgotten.

`Options.Ensure` lists statements run at the end of every run that leaves no migration pending, whether
or not it applied anything, in a transaction of their own after the migrations and their `After`
statements, still under the migration lock:

```go
migrate.Options{Ensure: []string{"SELECT trenova_rls.mark_leakproof_operators()"}}
```

They are for state a database can lose outside migrations, which a run that applies nothing would
otherwise never put back: an attribute on a `pg_catalog` function that neither `pg_dump` nor
`pg_upgrade` carries, a grant someone revoked by hand. Each must be idempotent, since it runs on every
deploy. A run that fails skips them, and so does `up -to` while migrations remain pending, since they
may need objects those migrations create. A failing statement fails the run, as `ensure "<sql>": …`.
`Plan` lists them even for an up-to-date database, and `-ensure statement` (repeatable) sets them on the `keel` command.

**Ordering.** A pending migration whose version is lower than the newest applied one is an error, unless
`Options.AllowOutOfOrder` is set. That catches the branch that merged with an older timestamp, before
production does. `keel migrate check` reports it in CI against the target database's history, or against
the newest version on the base branch.

**Bookkeeping.** `keel_migrations` stores `version`, `name`, `source`, `checksum`, `applied_at` and
`duration_ms`. A changed applied file is `ErrChanged`, as today.

### Everything else a migrator needs

| Feature | How |
|---|---|
| Plan and dry run | `Plan` returns what `Up` would do (pending, baseline marks, After and Ensure statements); `up -dry-run` prints the SQL |
| Target | `up -to <version>` stops after that version |
| Repeatable migrations | `R_<name>.sql` files (functions, views, RLS policy helpers, grants) re-run after the versioned ones whenever their checksum changes, in name order |
| Go migrations | `migrate.Func{Version, Name, Up func(ctx, pgx.Tx) error}` for data changes SQL cannot express, ordered with the SQL files |
| Progress events | `Options.Observer` receives lock wait, lock acquired, migration start, statement (notx), retry, migration end, After, Ensure, run end; the CLI and TUI render from them |
| Who is blocking | on lock waits and 55P03 retries the event names the blocking backends from `pg_locks`/`pg_stat_activity`: pid, application, state, age, query |
| Baseline an existing database | `migrate baseline <version>` records every migration up to version as applied without running it |
| Repair | `migrate repair <version>` accepts the current checksum of an applied file after a comment-only edit, with the old and new checksums in the output |
| History | `migrate history` lists applied migrations with source, duration and time |
| Bookkeeping schema | `Options.Schema` puts `keel_migrations` in a schema other than `public` |
| Machine output | every command takes `-json` |

### Squash

`keel migrate squash` applies every migration to a scratch database, dumps the schema with
`pg_dump --schema-only --no-owner --no-privileges`, and replaces the migrations up to and including the
newest with one baseline file, `<version>_baseline.sql`, marked `--keel:baseline`. On a database whose
history already contains every squashed version, the baseline is recorded as applied without running.
A fresh database runs it as one file.

Trenova has not launched, so its 1,375 migrations become one baseline now. Fresh databases, CI and test
templates get faster, and `schema/migrations` starts clean. Later, squash runs whenever history grows
long, up to the oldest version every live database has applied.

### The server's view: Version and Require

`keel migrate stamp` writes a tiny generated file:

```go
// Code generated by keel migrate stamp. DO NOT EDIT.
package schema

const (
    Version     = "20261023143000"
    Fingerprint = "9f2c41d0…"
)
```

The server links this file and nothing else from the schema. At startup:

```go
if err := migrate.Require(ctx, pool, schema.Version); err != nil {
    return err // migrate.ErrBehind: the database has not applied Version yet
}
```

`Require` reads one row from `keel_migrations`. A database ahead of the server passes, which is what a
rolling deploy needs (expand the schema, then roll the servers). `RequireWait` polls until the database
catches up, for a server that starts alongside its database job. `keel migrate stamp -check` fails CI when
the stamp does not match the migrations, like `keel gen -check`.

### Templates

```go
dsn, err := migrate.Template(ctx, migrate.TemplateOptions{
    Admin:   adminDSN,
    Sources: sources,
    Prepare: func(ctx context.Context, dsn string) error { return seeds.Run(ctx, dsn, …) },
})
```

`Template` builds `keel_tpl_<fingerprint>` once, under an advisory lock so parallel test packages build it
once between them. The fingerprint covers the migrations and, when `Prepare` is set, a key the caller
supplies (the seed fingerprints). Each call then returns a fresh database made with
`CREATE DATABASE … TEMPLATE keel_tpl_… STRATEGY FILE_COPY`; on Postgres 18 with
`file_copy_method = clone` on a copy-on-write file system, that is a reflink copy in milliseconds.
`keel migrate templates prune` drops templates whose fingerprint is no longer current. This replaces
Trenova's `seedtest` template harness and makes `db reset` instant.

### Lint

`keel migrate lint` checks pending migrations with built-in rules, and the application can add its own:

| Rule | Flags |
|---|---|
| `index-concurrently` | `CREATE INDEX` without `CONCURRENTLY` on a table that existed before the migration |
| `not-null-default` | `ADD COLUMN … NOT NULL` without a default on an existing table |
| `notx-mixed` | `CONCURRENTLY` or `ALTER TYPE … ADD VALUE` in a transactional migration |
| `lock-heavy` | `ALTER TABLE … SET DATA TYPE`, `VALIDATE` without a prior `NOT VALID` |
| `table-rewrite` | `ADD COLUMN` that fills every existing row: serial, identity, stored generated or a volatile default |

```go
migrate.LintRule{Name: "tenant-rls", Check: func(m migrate.Migration) []migrate.Finding { … }}
```

## keel/seed

Status: built, in package `seed` ([guide](guide.md#seeds)). Where the build differs from or adds to
the design below:

- The environment type is `seed.Env`, because `seed.Environment(ctx, db)` is the function that reads
  the mark; `seed.ParseEnv` reads a flag. `Apply` with `Options.Environment` marks an unmarked
  database, so `cmd/db up -env production` records the mark on its first run.
- A run that would apply a fixture to a production database fails with `seed.ErrRefused` before
  anything runs, rather than skipping the fixtures: a fixtures binary pointed at production is a
  mistake to stop, not to work around.
- `seed.Key[T]` is a generic string type with no methods, so `seed.Key[T]("dev-org")` is a
  conversion. Values do not outlive one `Apply`; a seed that can run without the seed that puts a
  value reads it with `seed.Get` and loads it when absent.
- `Seed.Inputs` is `[]seed.Input`, built by `seed.Files`; a path may be a glob. Readers are
  `seed.YAML` (`github.com/goccy/go-yaml`: maintained, no dependencies, errors with line and
  source, duplicate keys rejected), `seed.JSON` (the application's `keel.Config.JSON`), `seed.CSV`
  and the streaming `seed.CSVEach`, plus `Run.Open`, `Run.ReadFile` and `Run.Inputs`.
- Seeds start as soon as the seeds they run `After` finish, not depth by depth, and `Parallel`
  bounds the transactions in flight, seeds and tenants together, so a `PerTenant` seed at
  `Parallel 8` never runs 64 transactions. Concurrency is opt-in (default 1).
- A failing seed stops the run from starting more; the others report `seed.ErrAborted`. A panic in
  `Run` is an error that rolls back.
- Events carry two fields beyond the contract: `Plan` on `Planned`, and `Holder` (pid, application,
  state, query) on `LockWait`. `RunEnd` is always the last event, including for a registry that
  fails validation.
- A seed's fingerprint does not include the fingerprints of the seeds it runs after: a seed whose
  output depends on another's data names that dependency in its own `Fingerprint`.
- The root package gained `keel.Exec`, which runs one raw statement in the transaction on the
  context, for the bookkeeping writes, and `DB.JSON`, which returns the configured JSON codec.
- `Status` lists seeds the database records but the registry no longer has as `seed.Removed`,
  including a `PerTenant` seed whose only trace is the tenants of an unfinished run; `Prune`
  deletes both (their `keel_seeds`, `keel_seed_tenants` and `keel_seed_rows` rows; their history
  stays).
- A third kind, `seed.Once`, is a backfill recorded like a migration: it runs once in every
  environment, production included, and never again, not even with `Force`. A fixture or once seed
  whose fingerprint changed since it ran is `seed.Drifted` in `Status` (and `PlanItem.Drifted` in a
  plan), with the changed inputs and every change named in `Detail`; it does not run. `Validate`
  refuses a `PerTenant` once seed (a re-run for a new tenant could apply it twice to shared data)
  and a once or reference seed after a fixture.
- `Seed.Fingerprint` returns `(string, error)`; an error (or a panic) fails `Validate`, `Plan`,
  `Status`, `Apply` and `ApplyTenant`, naming the seed.
- A `PerTenant` seed may set `RunTenants` instead of `Run`: it receives up to `Options.TenantBatch`
  (default 500) pending tenants at once, each with its tenant column values in `Tenant.Values`, in
  one transaction under the System scope, and their `keel_seed_tenants` rows are written in that
  transaction. A failed batch rolls back alone; the batches before it stay applied, and the next
  run resumes at the failed one.
- `Options.SkipTenants` (`up -tenants=defer`) leaves the pending tenants of `PerTenant` seeds for
  later: those seeds, and every seed that runs after one, are `seed.Deferred` and stay pending in
  `Status`. `Options.OnlyTenants` (`seed apply -tenants-only`) runs only `PerTenant` seeds, deferring
  the rest, so a worker drains what a deploy deferred.
- `Run.Changed(inserted, updated, deleted)` reports what a seed changed (and adds it to `Rows`),
  and `Run.Change` records each changed row (table, action, key, changed columns) for the report,
  keeping the first `Options.ChangeLimit` (default 200) per seed. `Result` carries the counts,
  `Changes` and `ChangesTruncated`; `SeedEnd` and `TenantEnd` events carry the counts.
- `Options.Rollback` runs every planned seed in its transaction and rolls it back: the report says
  what a run would change, and nothing is recorded (no `keel_seeds`, `keel_seed_tenants`, history or
  environment mark). On a database never seeded the bookkeeping tables are created inside each
  rolled back transaction, so a seed that reads them runs as it would for real. Each seed is
  measured against the database as it stands, without the rolled back changes of the seeds before
  it. `seed plan -diff` is this run.
- Every run of a seed is a row of `keel_seed_runs` (run ID, kind, tenant count, fingerprint,
  environment, `Options.Revision`, `Options.Version`, start, duration, rows, inserted, updated,
  deleted, outcome and error): written in the seed's own transaction when it applies, and in a
  transaction of its own when it fails, so failures are kept. A `RunTenants` seed writes one row per
  batch. `seed.History(ctx, db, seed.HistoryRequest{Name, Limit})` reads them newest first
  (`Report.RunID` names a run's rows); `seed history` prints them.
- A seed that inserts tenants declares `Seed.CreatesTenants` and calls `Run.TenantsCreated()`;
  once it commits, `Apply` lists the tenants again and applies every `PerTenant` seed the run
  includes that is applied (in this run or an earlier one) to the new tenants, in its usual
  transactions, before any later seed starts. Plans show those seeds as `seed.TenantsAdded`. The
  creator's transaction marks every `PerTenant` seed in `keel_meta` (`new_tenants/<seed>`), so
  tenants a run leaves pending (`SkipTenants`, `Only`, a failure) are `TenantsAdded` in the next
  plan; a `Rollback` run previews the `RunTenants` seeds for the new tenants inside the creator's
  transaction ([guide](guide.md#tenants-created-during-a-run)).
- `seed.ApplyTenant(ctx, db, registry, tenant, opts)` applies every `PerTenant` reference seed for
  one tenant, for an application that creates tenants at run time: in the transaction on `ctx` when
  there is one (so the tenant and its seeded rows commit together), else in one transaction per
  seed. It takes no seed lock, writes each seed's `keel_seed_tenants` row at its current fingerprint
  (so the next `Apply` does not repeat it), skips seeds already applied for the tenant, checks the
  environment mark like `Apply`, and returns `seed.ErrNotReady` on a database whose seeds were never
  applied.
- `keeltest.Idempotent(t, ctx, db, registry, opts)` applies the seeds, applies every reference seed
  again forced and rolled back, and fails naming each seed whose second run reported a change
  through `Run.Changed`, with the rows it listed.

### Three kinds of seed

| Kind | What | Where it runs | Re-runs when |
|---|---|---|---|
| `seed.Reference` | data production needs: states, hazmat references, IFTA jurisdictions, roles, permission sync, document template starters, system agent definitions | `cmd/db` on every deploy, `cmd/devdb`, tests | its fingerprint changes |
| `seed.Once` | a backfill recorded like a migration | everywhere, production included | never; `seed status` says `drifted` when it changed since it ran |
| `seed.Fixture` | development data: test organizations, workers, shipments, … | `cmd/devdb`, tests | never: reset the database; `seed status` says `drifted` when it changed since it ran |

A database records its environment in `keel_meta` the first time `cmd/db` runs (`-env production`).
Fixtures refuse to run against a database marked production, whatever binary runs them.

### Declaring a seed

```go
package reference

//go:embed data
var data embed.FS

var Seeds = seed.NewRegistry()

var USStates = Seeds.Add(seed.Seed{
    Name:   "us_states",
    Kind:   seed.Reference,
    Inputs: seed.Files(data, "data/us_states.yaml"),
    Run: func(ctx context.Context, r *seed.Run) error {
        states, err := seed.YAML[[]statedb.Row](r, "data/us_states.yaml")
        if err != nil {
            return err
        }
        _, err = statedb.States.Upsert(ctx, r.DB, states, keel.OnConflict(statedb.States.Abbreviation))
        return err
    },
})

var PermissionSync = Seeds.Add(seed.Seed{
    Name:        "organization_role_permissions",
    Kind:        seed.Reference,
    After:       []*seed.Seed{OrganizationRoles},
    PerTenant:   true,
    Fingerprint: permission.Registry.Fingerprint,
    Run: func(ctx context.Context, r *seed.Run) error {
        return rolesync.Sync(ctx, r.DB) // ctx carries r.Tenant's scope
    },
})
```

| Field | Meaning |
|---|---|
| `Name` | stable identity, the key in `keel_seeds` |
| `Kind` | `seed.Reference`, `seed.Once` or `seed.Fixture` |
| `After` | seeds that must have run first; the registry rejects cycles and unknown seeds when built |
| `Inputs` | embedded files hashed into the fingerprint and readable through `seed.YAML`, `seed.JSON`, `seed.CSV` |
| `Fingerprint` | a function whose result joins the fingerprint, for data built from code (registries, starters) |
| `Version` | a string that joins the fingerprint, for a change to `Run` itself |
| `PerTenant` | `Run` runs once per tenant, with that tenant's scope on the context |
| `Run` | the work: idempotent upserts for reference data, plain creates for fixtures |
| `RunTenants` | instead of `Run` on a `PerTenant` seed: the work for a batch of tenants in one transaction under the System scope |

### Running

```go
report, err := reference.Seeds.Apply(ctx, db, seed.Options{
    Tenants:     tenants.All, // func(ctx, *keel.DB) iter.Seq2[seed.Tenant, error]
    Parallel:    8,
    Environment: seed.Production,
})
```

- **Plan.** Every seed's fingerprint is `sha256(name, version, input files, Fingerprint())`. A reference
  seed runs when its fingerprint differs from the one stored in `keel_seeds`; a fixture runs when it has
  no row. `Repeatable` and hand-bumped versions are gone, and an unchanged seed costs one hash and one
  read.
- **Order.** Seeds run in `After` order. Independent seeds at the same depth run concurrently, up to
  `Parallel`.
- **Atomicity.** A seed runs in one `keel.Write` with a system scope, and its `keel_seeds` row is written
  in the same transaction, so it either applies and is recorded, or leaves no trace.
- **Tenants.** A `PerTenant` seed runs one transaction per tenant, with the tenant's scope on the context
  so keel fills tenant columns and row-level security applies. Up to `Parallel` tenants run at once, and
  progress is recorded per tenant in `keel_seed_tenants`, so a run that fails at tenant 4,000 of 9,000
  resumes there. Tenants the application creates get their data from `seed.ApplyTenant` in the
  transaction that creates them, tenants a seed creates from `Apply` right after that seed (it
  declares `CreatesTenants`); the per-tenant seed reconciles existing ones when its fingerprint
  changes.
- **Locking.** A run holds the seed advisory lock, so two deploys never seed at once.
- **Data.** Reference data is embedded in `cmd/db`, so the Dockerfile copies no data directory. Large
  sets read as CSV stream straight into `Copy`.
- **Values between seeds.** Typed keys replace `SeedContext.Set`/`Get` and their `any` values:

  ```go
  var DevOrg = seed.Key[*tenant.Organization]("dev-org")

  seed.Put(r, DevOrg, org)         // in TestOrganizations
  org := seed.Must(r, DevOrg)      // in a seed that runs After it
  ```

- **Reporting.** `seed.Options.Observer` receives each seed's start, end, rows and duration; the CLI
  prints them as a table.

### Everything else a seeder needs

| Feature | How |
|---|---|
| Plan and dry run | `Plan` returns each seed with why it will run (new, input changed, version changed, code fingerprint changed, forced) or why not |
| Change explanation | `keel_seeds` stores per-input hashes, so status names the file or fingerprint that changed |
| Deterministic data | `r.Rand()` is a PCG generator seeded from the seed's name and fingerprint: fixtures and volume data are the same on every machine |
| Timeouts | `Seed.Timeout` bounds one seed (per tenant for PerTenant seeds) |
| Progress events | `Options.Observer` receives plan, lock wait, seed start, tenant progress (n of N), rows, seed end, run end |
| Rows | `r.Count(n)` adds to the rows the report shows; `Copy`, `CreateMany` and `Upsert` results feed it |
| Changes | `r.Changed(inserted, updated, deleted)` and `r.Change(...)` report what a seed changed; `keel_seed_runs` keeps the counts, `seed plan -diff` lists the rows |
| History | `keel_seed_runs`, read by `seed.History` and `seed history [name]`, keeps every run with its outcome and error |
| Machine output | every command takes `-json` |

There is no rollback of applied data (`Options.Rollback` only previews a run). Reference data is idempotent and forward-only, like migrations; fixtures go away
with a database reset, which takes under a second from a template. That deletes Trenova's rollback
tracker, persistent entity tracker, `seed_rollbacks`, `Down` methods and the `seed-check`, `seed-clean`,
`seed-sync` and `seed-rollback` commands. `keel_seeds` rows of seeds no longer registered show in
`seed status`, and `seed prune` deletes them.

### Data seeds

Status: built, in package `seed/seedfile` ([guide](guide.md#data-seeds-keelseedseedfile), plan in
[project-and-data-seeds.md](project-and-data-seeds.md)). Seed files are data, so a prebuilt `keel`
applies them with no application code: `seedfile.Load` turns a database's seeds and fixtures
directories into one `seed.Seed` per file (`Set.Registry`), each with its files as `Inputs` and a
`Fingerprint` over what else decides what it writes (the manifest's description of its tables, the
tenant settings, its tables' effects and contracts, and the values its refs take from other files
and databases). Where the build differs from or adds to the plan:

- `Config` carries `SeedsDir` and `FixturesDir` beside the two `fs.FS`, only so messages name files
  as the project does (`services/identity/seeds/tenants.yaml:4:9`).
- `Info.Kind` is the kind's name (`reference`, `once`, `fixture`) rather than `seed.Kind`, so
  inventory and JSON output need no conversion.
- Outbox event IDs come from `keel.NewULID(prefix)`, the time-ordered sibling of `keel.DerivedID`.
- An `own` block's ownership entry is its match key (`on:` columns, else the primary key), and
  deletes run before writes, child tables first, so a row that moves from one key to another under
  a unique constraint does not collide with itself. Tables a seed no longer writes at all are
  reconciled too.
- A perTenant seed's row ID is derived from `<table>/<key>@` and the tenant's tenant column values
  joined with `/`, never from `seed.Tenant.Key`, so a row of one tenant (`tenant:`, `forEach:`, a
  parent's) can `!ref` it: the ref resolves to that tenant's row, statically, from the tenant root
  row's columns. A seed writing a tenant root table is `CreatesTenants`, so the tenants it inserts
  get the perTenant seeds before a later seed refers to their rows.
- Generated rows (`generate:`) cannot be named by `!ref`: they have no keys. `!pick` names keyed
  rows only.
- A `!lookup` returns the column the manifest's reference points at, else the looked-up table's
  primary key from the catalog.
- `!env` is read when the seed runs, not at Load, so `seed check` passes on a machine without the
  variable; `CheckCatalog` casts only values known at Load.
- The writer uses `MERGE ... RETURNING merge_action()`, so it needs PostgreSQL 17 or later; the
  catalog read refuses an older server with that message.

Confinement is by path: `!include`, `!csv` and `!json` resolve against the seed file's directory
through the `fs.FS` given, refusing `..`, absolute paths and backslashes. A symlink inside the
directory is followed by `os.DirFS`; give `os.DirFS` over a directory you control, or an
`(*os.Root).FS()`, when the tree is not trusted.

## keel/keelcli

> **Status: built** (`keelcli`, `keelcli/internal/adapt`, and the `keel` command; usage in
> [keelcli/README.md](../keelcli/README.md)). The `App` below works as written, tested end to end
> against Postgres 18 with a sample application. Deviations and additions:
>
> - **App.** Besides the fields shown, `App` takes `Dirs` (the sources' directories, for `migrate
>   create` and `migrate squash`; with no `Migrations` the set is read from them on every call),
>   `Stamp`, `Dump`, `Lint`, `System` and `Parallel` (the seed options), `Extensions`, and
>   `Flags`/`Setup` for application-wide flags. `Engines` replaces any engine with another
>   implementation of keelcli's ports (`migrateport`, `seedport`, `factsport`); the tests and the
>   demo pass package `fake`. `Env.DB` hands application commands the database.
> - **Lazy database.** `Config` is called the first time a command needs the database, so `help`,
>   `migrate create`, `migrate stamp`, `migrate lint` and `migrate check -base-dir` work without one.
>   A `Config` with nothing to connect to returns an error wrapping `keelcli.ErrNoDatabase`.
> - **Admin DSN.** Templates, `reset` and `squash` connect to the server's `postgres` database with
>   the application's credentials; `-admin` or `KEEL_ADMIN_DSN` overrides it.
> - **Templates.** A template's key is the binary's name, plus the fingerprint of the reference
>   seeds it carries; `template` and `template prune` see only the binary's own templates. (The
>   template name stays `keel_tpl_<hash>`, which `migrate` derives from the key;
>   `TemplateOptions.Prefix` names the copies, `keel_<name>_…`.) `migrate.DropTemplate` was added
>   so pruning drops exactly the templates it chose. `reset` builds the template when needed and
>   keeps the database's environment mark.
> - **The generic command.** `keel` is a keelcli binary with `gen` as its own command and the
>   migration flags (`-dsn`, `-dir`, `-schema`, `-lock-timeout`, `-retries`,
>   `-allow-out-of-order`, `-after`) as global flags. `migrate/migratecli` is gone: keelcli's plain
>   and JSON output replace it. `migrate templates [prune]` became `template [build|prune]`,
>   `create -notx`/`-repeatable` became `create -kind notx|repeatable`, `stamp -package` is
>   derived from the stamp file's directory, `squash -dump`/`-to`/`-admin` and `check -base-dir`
>   stay, and checks that find problems exit 3 instead of 1.
> - **Events.** keelcli's ports number migrations and seeds from 1 over what the run executes,
>   report the attempt that failed on a retry, the migrations or seeds applied on `RunEnd`, and a
>   zero wait when a lock was free; the adapters translate keel/migrate's and keel/seed's events
>   to that, and report each `After` statement once it finished.
> - **The project file.** With a `keel.yaml` the prebuilt `keel` runs every database of a
>   repository with no application binary: package `project` reads the file and `project.App`
>   builds the `App` per database (below). `App.Environment` replaces `-env` on every `up`, and
>   `App.Revision` is recorded with every seed run.
> - **Seed changes and history.** `seedport` gained `Differ` (`seed plan -diff`, a rolled back
>   run) and `Historian` (`seed history`); events, the plain lines, `-json` and the live view carry
>   each seed's inserted, updated and deleted rows (`3 rows (+2 ~1 -0)`), and `seed status` shows a
>   fixture or once seed changed since it ran as `drifted`.
> - **Console.** Tabs without an engine behind them (Seeds without seeds, Doctor without a
>   database) are left out, so `keel` alone opens a console of migrations, templates, lint and
>   doctor.

`keelcli` turns an application's migrations and seeds into a command line. Every command works two ways:
plain, scriptable output when stdout is not a terminal or `-json`/`-plain` is given (CI, Kubernetes
Jobs, Compose), and an interactive interface built on Bubble Tea v2, Bubbles, Lip Gloss and Huh when it
is a terminal. The TUI dependencies live only in `keelcli`; a server that imports `keel` or
`keel/migrate` never links them.

```go
// services/tms/cmd/db/main.go
func main() {
    keelcli.Main(keelcli.App{
        Name:       "trenova-db",
        Config:     dbconfig.FromEnv, // func() (keel.Config, error)
        Migrations: migrate.Sources(migrate.Source{Name: "core", FS: schema.Migrations}),
        Migrate:    migrate.Options{After: []string{"SELECT trenova_rls.reconcile()"}},
        Seeds:      reference.Seeds,
        Tenants:    tenants.All,
    })
}
```

```go
// services/tms/cmd/devdb/main.go
func main() {
    keelcli.Main(keelcli.App{
        Name:       "trenova-devdb",
        Config:     dbconfig.FromEnv,
        Migrations: migrate.Sources(migrate.Source{Name: "core", FS: schema.Migrations}),
        Migrate:    migrate.Options{After: []string{"SELECT trenova_rls.reconcile()"}},
        Seeds:      seed.Merge(reference.Seeds, fixtures.Seeds),
        Tenants:    tenants.All,
        Commands:   []keelcli.Command{volume.Command},
    })
}
```

### Commands

| Command | Does |
|---|---|
| (none, in a terminal) | opens the console, below |
| `up [-to v] [-dry-run] [-tenants apply\|defer]` | migrate, then apply seeds: the one deploy step; `-tenants=defer` leaves per-tenant seeds' tenants for `seed apply -tenants-only` |
| `migrate up / plan / status / history / create / squash / stamp / check / lint / baseline / repair` | migrations |
| `seed apply [names…] [-tenants-only] / plan [-diff] / status / history [name] [-limit n] / prune` | seeds; `plan -diff` runs the seeds that would run, rolls each back and lists the rows they would insert (`+`), update (`~`, with the columns) and delete (`-`); `history` lists recorded runs, newest first |
| `reset` | development only: recreate the database from the current template, building it first when needed |
| `template [build / prune]` | templates |
| `doctor` | connectivity, server version, `plan_cache_mode`, extensions, lock holders, template state, environment mark |
| `verify` | compare the models with the database through `keel.Verify` (exit 3 on drift): an application binary's generated tables (`App.Tables`), or in project mode the database's schema manifest (`schema:`), which the prebuilt `keel` reads instead of the Go tables it cannot link |
| `check`, `logins`, `seed check`, `seed inventory` | with a project file: every offline check for CI, provision login roles, check seed files, write the seed inventory ([keelcli/README.md](../keelcli/README.md#the-generic-keel-command)) |

Destructive commands (`reset`, `prune`, `repair`, `baseline`, `squash`) confirm with a Huh prompt that
names the database and its environment mark, and refuse against a production-marked database unless
`-yes-production` is given. `create` without a name asks for one and for transactional or notx.

### The project file: keel.yaml

The prebuilt `keel` reads a `keel.yaml` at the root of the repository (found from the working
directory upward, or named with `-project`) and runs each command against one of its databases
(`-db name`; a file with one database needs none) or, for `up`, `migrate status`, `seed status`,
`seed plan`, `seed check` and `verify`, against every one in file order with `-all`, each
database's output headed by its name (a `{"database": name}` line with `-json`), stopping at the
first that fails or finds problems (`verify -all` passes over a database without `schema`).
`-dsn` or `-dir` without `-project` turns the file off, and `gen`, `skill`, `analytics` and
`version` never read it. `keel check` is the one command CI needs: every database's offline checks
in file order (`migrate lint -all`, `migrate stamp -check` when `stamp` is set, `seed check`, and
`seed inventory -check` once when `inventory` is set), all run and reported, exit 3 on problems and
1 when a check could not run. It reads no URL, so CI needs no database secrets; `keel check
-catalog` also runs `keel verify` for each database with `schema` set and checks the seed files
against each database's catalog.

`keel verify` compares the live catalog with the database's schema manifest, the same comparison
an application's `keel.Verify` test makes over its generated tables (`Manifest.SchemaTables`
feeds it): every table and column the manifest records must exist (tenant columns included), with
a type the field's Go kind holds and the `sqltype` it declares, nullable only where the field
holds NULL, a default where the field is tagged `default`, the enum labels of the field's Go
constants, the primary key's columns, no `GENERATED` column under a field keel writes, join tables
with their key and tenant columns, the references' key columns and target tables, and no foreign
key on a reference's columns that points elsewhere. Each difference is a drift with a fix, in plain
lines or `-json` (`{"tables": n, "drifts": [...]}`); it exits 3 on drift and 1 when the manifest
cannot be read, such as one written by an older `keel gen`, which names `keel gen -manifest` to
write it again.

```yaml
version: 1                                   # required; the only version
events:
  contracts: contracts/events                # <event type>.json JSON Schemas emit payloads are checked against
inventory: docs/seeds.md                     # keel seed inventory's default -out; keel check compares it
databases:                                   # required; a name is a letter, then letters, digits, _ and -
  identity:
    url: postgres://${DB_USER}:${DB_PASSWORD}@${DB_HOST:-localhost}:5432/identity   # required
    envFile: dev/identity.env                # dotenv read when present; the process environment wins
    environment: ${APP_ENV:-development}     # production | staging | development | test: up marks it, a mismatch refuses
    migrations:                              # required: the sources, in order
      - {name: outbox, path: platform/outbox/migrations}
      - {name: identity, path: services/identity/migrations, create: true}   # migrate create writes here
    after: ["SELECT app_rls.reconcile()"]    # migrate.Options.After
    ensure: ["SELECT app_rls.ensure()"]      # migrate.Options.Ensure
    lockTimeout: 5s                          # "0" for none; default migrate.DefaultLockTimeout
    retries: 3                               # 0 for none; default migrate.DefaultRetries
    allowOutOfOrder: false
    migrationsSchema: public                 # the schema of keel_migrations
    stamp: services/identity/version_gen.go  # migrate stamp's file
    schema: services/identity/keel.schema.json   # keel gen -manifest's file, which data seeds and keel verify read
    dump: docker exec pg pg_dump -U app -d {db}  # migrate squash's pg_dump, split on spaces
    parallel: 4                              # seed transactions in flight
    extensions: [pg_trgm, pgcrypto]          # doctor requires them
    tenants:
      columns: [organization_id, business_unit_id]      # keel.Config.TenantColumns
      roots:                                 # a row of this table names a tenant: tenant column <- its column
        organizations: {organization_id: id, business_unit_id: business_unit_id}
      list: SELECT id, business_unit_id, name FROM organizations ORDER BY id   # tenant columns, then a name
    seeds: services/identity/seeds           # reference and once seed files: every environment
    fixtures: services/identity/fixtures     # fixture files: development and test only
    logins:                                  # keel logins
      - {user: "${APP_USER}", password: "${APP_PASSWORD}", grant: app_tenant, revoke: app_system}
    lint: {requireAfter: true, tenantPolicies: true, rerunSafeIndexes: true}
    outbox: {table: outbox_events, idPrefix: evt_, idColumn: id, type: type, payload: payload}
    effects:                                 # what every seed writing these tables also does
      - tables: [roles, role_grants]
        perTenant: SELECT app_access_touch($1, $2)        # once per tenant written; $n are the tenant columns
      - tables: [organizations]
        emit:
          type: identity.organization.changed.v1
          on: [insert, update]               # default both
          per: row                           # row (default): an event per row written; tenant: one per tenant written
          payload:                           # any mapping: the event's JSON object, ${...} read in strings
            organizationId: $row.id          # "$row.<column>", "$tenant.<column>", "$event.id|type|occurredAt" at any depth
            source: {system: identity, region: "${REGION:-us}"}
```

- **`migrate create`** without `-source` writes into the source marked `create: true` (at most one
  per database), or the only source; with several and none marked it refuses and names them.
- **Paths** are relative to the file's directory and may not leave it, by `..`, an absolute path or
  a symbolic link in any part of the path that exists.
- **Interpolation.** String values read the environment: `${NAME}`, or `${NAME:-default}` when
  NAME is unset or empty; `$$` is a literal `$`, and a `$` before anything else stays (`$1`). An
  unset NAME without a default is a problem naming the key and its line. Values are interpolated
  per database when it is used, and its `url`, `environment` and `logins` only when a command
  needs them, so `keel -db identity` never needs another database's variables and `migrate lint`
  or `seed check` never need the connection's secrets.
- **The env file** is `KEY=VALUE` lines, with an optional `export`, `#` comment lines, single
  quotes (kept as written) or double quotes (`\n`, `\t`, `\"`, `\\`), and a ` #` comment after an
  unquoted value. A missing file reads as empty; a malformed line is a problem naming its line,
  never its value.
- **Problems.** Every problem of the file is reported at once, each as `file:line:col: key: what`:
  unknown and repeated keys, values of the wrong kind, missing required keys, bad paths, durations,
  environments, tenant columns listed twice or roots naming other columns, an emit without an
  outbox, and for `logins` two logins (or a login and the URL's user) sharing a name.
- **Lint.** `requireAfter` flags a migration statement that repeats one of `after` or `ensure`
  (`migrate.RequireAfter`), `rerunSafeIndexes` a notx migration's `CREATE INDEX CONCURRENTLY`
  without `IF NOT EXISTS` or `DROP INDEX CONCURRENTLY` without `IF EXISTS`
  (`migrate.RerunSafeIndexes`), and `tenantPolicies` a `CREATE TABLE` without every tenant column
  and without a `CREATE POLICY` on it in the same migration (`migrate.TenantPolicies`).
  `--keel:lint_ignore after-automatic|notx-idempotent|tenant-rls` skips them in one migration.

### Live output

In a terminal, `up`, `migrate up` and `seed apply` render a live view instead of log lines: one row per
migration or seed with a spinner, elapsed time, retries and rows, a progress bar for per-tenant seeds
(tenant 4,213 of 9,000), and a panel that appears while waiting on a lock showing the blocking backend's
pid, application, age and query. The run ends with a summary table. Without a terminal the same events
print as one line each, or as JSON lines with `-json`.

### The console

`trenova-devdb` (or any keelcli binary) with no arguments in a terminal opens a full-screen console:

```
┌ trenova-devdb ─ postgres://localhost:5432/trenova ─ development ─ v20261023143000 ───────────────┐
│ Migrations  Seeds  Templates  Lint  Doctor                                                       │
├──────────────────────────────────────────────────────────────────────────────────────────────────┤
│ ✓ 20261023143000 baseline              core   applied 2026-10-23 14:31   1.8s                    │
│ ✓ 20261024091500 shipment_holds        core   applied 2026-10-24 09:16   42ms                    │
│ • 20261025110000 edi_partner_index     core   pending  notx                                      │
│ ! 20261025120000 rate_tables           core   changed  checksum differs                          │
├──────────────────────────────────────────────────────────────────────────────────────────────────┤
│ --keel:notx                                                                                      │
│ CREATE INDEX CONCURRENTLY edi_partner_idx ON edi_partners (organization_id, scac);               │
├──────────────────────────────────────────────────────────────────────────────────────────────────┤
│ u apply  p plan  c create  / filter  enter view SQL  r refresh  ? help  q quit                   │
└──────────────────────────────────────────────────────────────────────────────────────────────────┘
```

- **Migrations**: every migration with its state (applied, pending, changed, repeatable stale), source,
  directives and duration; a preview pane with the SQL highlighted; apply all or up to the selected one
  with the live view; create a migration from a form.
- **Seeds**: the seed graph as an indented tree in dependency order, each seed's kind, state and the
  reason it would run; per-tenant progress; apply the selection (with its dependencies) or force it.
- **Templates**: current and stale templates with size and age; build, prune, reset the database from a
  template.
- **Lint**: findings for pending migrations, grouped by rule, jumping to the line in the preview.
- **Doctor**: the doctor checks, refreshed live, with the current lock holders and long-running
  queries.

The console uses the same engine calls as the commands; it adds no behaviour of its own, so everything
it does is also scriptable.

## Deploying

Compose (selfhost), replacing the `until trenova db migrate` loop:

```yaml
trenova-db:
  image: ghcr.io/emoss08/trenova-db:${TRENOVA_VERSION}
  command: ["up", "-env", "production"]
  restart: on-failure
api:
  image: ghcr.io/emoss08/trenova:${TRENOVA_VERSION}
  depends_on:
    trenova-db: { condition: service_completed_successfully }
```

With a project file the deploy step needs no application binary: an image holding the prebuilt
`keel`, the `keel.yaml`, the migrations, the seeds and the schema manifest runs
`keel -db identity up` (or `keel up -all`), with `environment: production` in the file, or read
from the deployment's variables, so no deploy can forget to mark production. Run `keel -db identity
logins` once per credential change, as the migrator, to set the application's login roles.

Kubernetes: `trenova-db up` as a Job (a Helm pre-upgrade hook), with servers using `RequireWait` so a pod
that starts first waits instead of crash-looping.

## Moving Trenova onto it

One change, as with the rest of keel:

1. Squash `postgres/migrations` into `schema/migrations/<version>_baseline.sql`; delete every down file;
   generate `schema/version_gen.go`.
2. Split `seeds/base` into `internal/seeds/reference` (states, hazmat, IFTA, roles, permission sync,
   template starters, system agent definitions, GL accounts and system accounts as per-tenant
   reconcilers over `tenantbootstrap`) and `seeds/development` into `internal/seeds/fixtures`. Convert
   each to a `seed.Seed`, replacing `SeedContext` lookups with typed keys and `bun.Tx` with keel.
3. Add `cmd/db` and `cmd/devdb`; remove `db migrate`, `db seed*`, `db create-seed` and `db bootstrap`
   from `cmd/cli`, which keeps its ops commands (repairs, encryption, redis, desk).
4. Delete `database/migrator`, `database/seeder`, `seeds/register_gen.go` and its generator,
   `pkg/seedhelpers`, `postgres/migrations` and `testutil/seedtest`'s template code, which becomes
   `migrate.Template`.
5. Dockerfile: build `cmd/cli` into `trenova` without the data `COPY` lines; add a `trenova-db` target.
   Selfhost compose gains the `trenova-db` service.
6. Taskfile: `db-migrate`, `db-seed`, `db-reset`, `db-seed-volume` call `trenova-devdb`; the `db-seed-*`
   housekeeping tasks go.
7. Server startup calls `migrate.RequireWait(ctx, pool, schema.Version)`.
8. Docs: `generated-artifacts.md` and the backend migration pattern file describe the new layout, the
   automatic `reconcile()` and the stamp check; `AGENTS.md`'s commands table points at the new tasks.

## Decisions and trade-offs

- **Separate binaries, not build tags.** A build tag keeps one main package but every tool (gopls, lint,
  tests) must run twice to see both builds, and a missing tag silently ships the wrong binary. Separate
  `main` packages are explicit, and `go list -deps ./cmd/cli` proves the server is clean.
- **No down migrations.** They double the files, are rarely tested, and are never run in production.
  Templates make development resets faster than a down run. The cost is losing "undo the last migration"
  during development; `reset` replaces it.
- **No seed rollback.** Same reasoning: forward-only reference data, disposable fixtures.
- **Fingerprints, not versions.** Re-running when inputs change removes both failure modes: stale data
  from a forgotten bump, and wasted work from always-on seeds. The cost is that a change inside `Run`
  that changes its output needs `Version` bumped; code-derived data declares its `Fingerprint` so that
  case is rare.
- **pg_dump for squash.** Writing a schema dumper is a project of its own and would be wrong in corner
  cases pg_dump already handles. `squash` is a development command, so needing `pg_dump` (or the
  Postgres container) there is acceptable.
- **The server checks the version, it does not migrate.** Migrating from the server races between
  replicas and couples request serving to DDL. One job per deploy, with the server waiting on a version
  check, keeps both simple.
