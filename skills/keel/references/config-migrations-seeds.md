# Configuration, migrations, seeds and keelcli

## keel.Open

Open one `*keel.DB` per database at startup (safe for concurrent use), `defer db.Close()`, and call
`db.Ping(ctx)` to fail fast (the pool connects lazily).

```go
db, err := keel.Open(ctx, keel.Config{
    DSN:           os.Getenv("DATABASE_URL"),
    TenantColumns: []string{"organization_id", "business_unit_id"},
    Tenant: func(ctx context.Context) ([]string, bool) {
        sc, ok := ctx.Value(scopeKey{}).(scope)
        if !ok || sc.SystemReason != "" {
            return nil, false
        }
        return []string{string(sc.OrganizationID), string(sc.BusinessUnitID)}, true
    },
    System: func(ctx context.Context) (string, bool) {
        sc, ok := ctx.Value(scopeKey{}).(scope)
        return sc.SystemReason, ok && sc.SystemReason != ""
    },
    TenantSettings: []string{"app.organization_id", "app.business_unit_id"}, // RLS, pipelined: no extra round trip
    NewID:        newID,               // func(prefix string) string; required for autoid
    AfterConnect: numeric.Register,    // binary shopspring/decimal codec (keel/numeric)
    Tables:       keeltables.All(),    // readable constraint errors
    Observers:    []keel.Observer{tracing{}},
})
```

| Field | Purpose |
|---|---|
| `DSN` / `Pool` | connection string, or a parsed `*pgxpool.Config` to size the pool |
| `TenantColumns`, `Tenant`, `System` | tenancy (see the transactions reference) |
| `TenantSettings` | transaction-local settings holding the tenant's values, one per tenant column, for RLS policies; set with BEGIN, no extra round trip |
| `OnBegin` | statements at the start of every transaction; makes every terminal run in an implicit tx. It should only read its context; prefer `TenantSettings` for tenant RLS |
| `NewID`, `Now` | key generator, clock |
| `Observers`, `ObserveArgs` | statement observers; bound values (dev only) |
| `AfterConnect`, `LoadTypes`, `SkipEnums` | codecs, domains/composites; enums are registered automatically |
| `JSON` | `*keel.JSONCodec` (default the standard library's encoding/json) |
| `PlanCache`, `StatementCacheCapacity` | `PlanCacheAuto` (default), `PlanCacheCustom`, `PlanCacheOff` (old PgBouncer) |
| `Replicas`, `MaxReplicaLag` | read replicas |
| `DataVersions`, `Cache` | change counters and the result cache |
| `LoadStrategy`, `ReadIsolation`, `AwaitReadCommit`, `DeadlineTimeouts` | load and transaction behaviour |
| `TenantConcurrency`, `SlowWaits`, `MaxWait` | multi-tenant protection |
| `Tables` | generated tables for constraint error resolution |

- PgBouncer transaction mode: 1.21+ with `max_prepared_statements`, else `PlanCacheOff`; add
  `plan_cache_mode` to `ignore_startup_parameters`; run migrations and seeds against Postgres directly.
- `keel.Pool(db)` gives the `*pgxpool.Pool` for `LISTEN`/foreign `COPY` only; it bypasses scopes,
  interceptors and hooks.
- Types: decimals via `keel/numeric`; PostGIS via `keel/postgis` (`AfterConnect: postgis.Register`,
  `*postgis.Point` fields, `z.Center.DWithin(postgis.Pt(lon, lat), 2000)`); pgvector via
  `pgxvec.RegisterTypes` + `keel/vector` (`vector.CosineDistance`, `vector.EFSearch(100)` as a
  `Read` option). Chain several registrations in one `AfterConnect` func.
- `jsonb` with big integers in `map[string]any`: tag `jsonnumber`.

## Migrations (keel/migrate)

keel never generates migrations from structs. Write SQL.

- Files: `migrations/<14-digit UTC version>_<name>.sql` (create with `keel migrate create <name>`),
  repeatable `R_<name>.sql` (views, functions, grants; `CREATE OR REPLACE`). No down migrations: fix
  forward. Never edit an applied migration (`migrate.ErrChanged`).
- Directives at the top: `--keel:notx` (with `--keel:split` between statements) for
  `CREATE INDEX CONCURRENTLY` etc.; `--keel:lock_timeout 2s`; `--keel:statement_timeout 1m`;
  `--keel:no_retry`; `--keel:lint_ignore rule`.
- Each migration runs with a 5s lock timeout and is retried on contention.
- On tenant tables: lead every index with the tenant columns; build indexes on existing tables
  `CONCURRENTLY` in a notx file with `IF NOT EXISTS`; add `NOT NULL` columns with a `DEFAULT`.
  `keel migrate lint` flags these.

```sql
--keel:notx
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_shipments_status
    ON shipments (organization_id, business_unit_id, status);
--keel:split
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_moves_shipment
    ON moves (organization_id, business_unit_id, shipment_id, sequence);
```

```sh
keel migrate create add_shipment_holds          # -kind notx | repeatable
keel migrate plan                                # what up would do
keel up                                          # apply (the deploy step)
keel migrate status | history | check | lint
keel migrate stamp -out schema/version_gen.go    # server links Version; -check in CI
```

From Go: `m, err := migrate.Open(ctx, dsn, migrate.Sources(migrate.Source{Name: "core", FS: dir}), migrate.Options{After: []string{...}})`,
then `m.Up(ctx, migrate.UpOptions{})`. Go migrations: `migrate.Func{Version, Name, Up: func(ctx, tx pgx.Tx) error}`.
At server start: `migrate.RequireWait(ctx, keel.Pool(db), schema.Version, time.Second)` (apply
migrations from a deploy step, not from the server). Tests: `migrate.Template(ctx, migrate.TemplateOptions{...})`.

## Seeds (keel/seed)

```go
var Seeds = seed.NewRegistry()

var Plants = Seeds.Add(seed.Seed{
    Name:   "plants",
    Kind:   seed.Reference,                 // seed.Fixture for dev/test data (refused on production)
    Inputs: seed.Files(data, "data/plants.yaml"),
    Run: func(ctx context.Context, r *seed.Run) error {
        plants, err := seed.YAML[[]*fleet.Plant](r, "data/plants.yaml")
        if err != nil {
            return err
        }
        p := fleetdb.Plants
        _, err = p.Upsert(ctx, r.DB, plants, keel.OnConflict(p.Code)) // idempotent
        r.Count(int64(len(plants)))
        return err
    },
})
```

- Reference seeds re-run when their fingerprint (name, `Version`, input files, `Fingerprint()`)
  changes: write them as idempotent upserts / `CreateOrSkip`. Fixtures run once.
- `PerTenant: true` runs once per tenant under that tenant's scope (needs `Options.Tenants`).
- `After: []*seed.Seed{Plants}` orders seeds. Readers (`seed.YAML`, `JSON`, `CSV`, `CSVEach`) only
  read declared `Inputs`. `r.Rand()` is deterministic.
- Apply: `Seeds.Apply(ctx, db, seed.Options{Environment: seed.Production, System: withSystem, Tenants: tenants.All})`.
- `seed.Once` is a backfill that runs once everywhere (never again, even forced); a fixture or once
  seed changed since it ran shows as `drifted` in `seed status`.
- Report changes with `r.Changed(inserted, updated, deleted)` and `r.Change(seed.Change{...})`:
  `keel_seed_runs` (`seed history`), `seed plan -diff` (a rolled back run, `Options.Rollback`) and
  `keeltest.Idempotent` read them.
- Many tenants: `RunTenants func(ctx, r, []seed.Tenant) error` on a `PerTenant` seed writes a batch
  (`Options.TenantBatch`, default 500; `Tenant.Values` holds the tenant column values) in one
  transaction. `up -tenants=defer` (`SkipTenants`) leaves per-tenant work for a worker's
  `seed apply -tenants-only` (`OnlyTenants`).
- A tenant created at run time: `seed.ApplyTenant(ctx, db, registry, tenant, opts)` in the
  creating transaction; `seed.ErrNotReady` until the seeds were applied once.
- A seed that creates tenants: `CreatesTenants: true` and `r.TenantsCreated()` when it inserted
  any. `Apply` then gives the new tenants every applied `PerTenant` seed before the next seed
  starts; plans show them as `seed.TenantsAdded`, and tenants a run defers stay marked in
  `keel_meta` until a later run applies them.

### Data seeds (keel/seed/seedfile)

Seeds as YAML: every `*.yaml` at the root of the seeds directory (reference, once) or the fixtures
directory (fixture) is one seed. `seedfile.Load(cfg)` reports every problem at file:line:col;
`set.CheckCatalog(ctx, db)` checks a live catalog without writing; `set.Registry()` is a
`seed.Registry`. Full format: guide.md "Data seeds".

```yaml
kind: reference
tables:
  - table: organizations
    tenant: business_units/default      # tenant root row; tenant columns are never written
    rows:
      - key: acme                       # ID = keel.DerivedID("org_", "organizations/acme")
        name: Acme
        state_id: !lookup us_states abbreviation=CA
  - table: roles
    forEach: [organizations/acme]
    rows:
      - key: admin
        name: Admin
        members:                        # child rows; role_assignments.role_id = this row's ID
          via: role_assignments.role_id
          rows: [{user_id: !ref users/admin}]
```

- Tags: `!ref [db:]table/key`, `!lookup`, `!now`/`!date`/`!ago`/`!in` (typed by column),
  `!include`, `!csv`/`!json` (paths stay inside the seed's directory), `!seq`, `!fake`, `!pick`,
  and fixtures-only `!hash argon2id` and `!env`.
- `sync`: `own` (reference default: deletes rows it no longer lists), `upsert`, `insert` (default
  otherwise). `perTenant: true` writes the rows for every tenant; a row's ID there is
  `DerivedID(prefix, "<table>/<key>@<tenant column values joined with />")`.
- A row of one tenant (`tenant:`, `forEach:`, its parent's) may `!ref roles/administrator` of a
  perTenant seed: it gets that tenant's row. Refused from a row of no tenant, from a
  `business_units` tenant (not one tenant of perTenant seeds) and from the seed that creates the
  tenant. A seed writing a tenant root table creates tenants, so a fixture creating organizations
  and a later fixture assigning to their per-tenant roles apply in one `up`.
- Needs PostgreSQL 17+.

## keelcli

An application's database binary is one `keelcli.App`:

```go
func main() {
    keelcli.Main(keelcli.App{
        Name:       "app-db",
        Config:     dbconfig.FromEnv, // func() (keel.Config, error)
        Migrations: migrate.Sources(migrate.Source{Name: "core", FS: schema.Migrations}),
        Seeds:      reference.Seeds,
        Tenants:    tenants.All,
        System:     sysctx.With,
        Tables:     keeltables.All, // enables `verify`
    })
}
```

It provides `up`, `migrate …`, `seed …`, `template`, `reset`, `doctor`, `verify`, `plans` and an
interactive console. Destructive commands need `-yes` (and `-yes-production` on production).

### The project file (prebuilt `keel`)

A repository can skip the binary: a `keel.yaml` at its root describes every database, and the
prebuilt `keel` runs it (`go tool keel`). Paths are relative to the file; strings read the
environment as `${NAME}` / `${NAME:-default}` (`$$` is a literal `$`).

```yaml
version: 1
inventory: docs/seeds.md                    # keel seed inventory writes it; keel check compares it
databases:
  app:
    url: postgres://${DB_USER}:${DB_PASSWORD}@${DB_HOST:-localhost}/app
    envFile: dev/app.env                    # read when present; the process environment wins
    environment: ${APP_ENV:-development}    # up marks the database; a mismatch refuses
    migrations: [{name: app, path: migrations, create: true}]   # create: where migrate create writes
    after: ["SELECT app_rls.reconcile()"]
    schema: keel.schema.json                # keel gen -manifest writes it; data seeds and keel verify read it
    tenants: {columns: [organization_id], list: SELECT id, name FROM organizations ORDER BY id}
    seeds: seeds                            # reference and once seed files
    fixtures: fixtures                      # development and test only
    logins: [{user: "${APP_USER}", password: "${APP_PASSWORD}", grant: app_tenant}]
    lint: {requireAfter: true, tenantPolicies: true, rerunSafeIndexes: true}
```

```sh
keel -db app up                    # -db may be left out when the file has one database
keel up -all                       # every database in file order (also migrate status, seed status/plan/check, verify)
keel -db app logins                # login roles with SCRAM verifiers, grants and revokes
keel seed check -all               # seed files, and the catalog of each reachable database
keel seed inventory                # to the file's inventory
keel -db app verify                # the live catalog against the schema manifest; exit 3 on drift
keel check                         # CI: lint, stamp, seed files and inventory of every database; no URL read
keel check -catalog                # and verify, and the seed files against each database's catalog
```

`keel verify` runs `keel.Verify` over the manifest's tables (`Manifest.SchemaTables`), so it
reports what a `keel.Verify` test does over `keeltables.All()`: missing tables and columns, types
and declared `sqltype`s, nullability, `default` fields without a column default, enum labels,
primary keys, join tables, relation keys and foreign keys that point elsewhere. A manifest from an
older `keel gen` is refused (exit 1) until `keel gen -manifest` writes it again.
