# One prebuilt keel: the project file and data seeds

Status: plan. Replaces each application's database binaries (`cmd/<service>db`,
`cmd/<service>devdb`, their options packages and Trenova's `platform/postgres/dbcli`) with the
`keel` command, built once per keel version, reading a `keel.yaml` and seed files.

## Why

Today every service links its own database binary because seeds are Go functions: the binary
must contain them. That costs a `cmd/` pair, an options package and a wiring package per
service, a rebuild on every command after an edit, and a version bump in every module for every
keel change. Fixtures are Go that assembles rows by hand, so they read as code, not as the data
they are.

A database's seeds are data: rows, keys, references between rows and a few computed values. When
seeds are files, a prebuilt `keel` plans, checks and applies them with no application code. What
Go seeds gave for free (validation, events, cache invalidation, computed values, relationships) is
replaced by declared, checked equivalents below, each set-based so a run stays a few statements per
table.

## Shape

```
keel.yaml                                   every database of the repository
services/identity/internal/database/
  migrations/*.sql                          unchanged
  seeds/*.yaml                              reference and once-only data (ships)
  fixtures/*.yaml                           development data (never ships)
  keel.schema.json                          written by keel gen; data seeds and keel verify read it
```

`go tool keel` (pinned in the repository's `tools/go.mod`) runs it; Go caches the binary, so it is
built once per keel version. `keel -db identity up` replaces
`go run ./services/identity/cmd/identitydevdb up`; `keel up -all` runs every database.

## The project file

```yaml
version: 1
events:
  contracts: contracts/events              # JSON Schemas event payloads are checked against
databases:
  identity:
    url: postgres://${TRENOVA_DATABASE_MIGRATOR_USER}:${TRENOVA_DATABASE_MIGRATOR_PASSWORD}@${TRENOVA_DATABASE_HOST}:${TRENOVA_DATABASE_PORT}/${TRENOVA_DATABASE_NAME}?sslmode=${TRENOVA_DATABASE_SSLMODE:-require}
    envFile: dev/identity.env              # read when present; the process environment wins
    environment: ${TRENOVA_ENVIRONMENT}    # marks the database on every up; a mismatch refuses
    migrations:
      - {name: outbox, path: platform/outbox/migrations}
      - {name: identity, path: services/identity/internal/database/migrations}
    after: ["SELECT trenova_rls.reconcile()"]
    stamp: services/identity/internal/database/version_gen.go
    schema: services/identity/internal/database/keel.schema.json
    tenants:
      columns: [organization_id, business_unit_id]
      table: organizations                 # a tenant is a row of it: id is organization_id
      list: SELECT "id", "business_unit_id", "name" FROM "organizations" ORDER BY "id"
    seeds: services/identity/internal/database/seeds
    fixtures: services/identity/internal/database/fixtures
    logins:
      - {user: "${TRENOVA_DATABASE_USER}", password: "${TRENOVA_DATABASE_PASSWORD}", grant: trenova_tenant, revoke: trenova_system}
      - {user: "${TRENOVA_DATABASE_SYSTEM_USER}", password: "${TRENOVA_DATABASE_SYSTEM_PASSWORD}", grant: trenova_system, revoke: trenova_tenant}
    lint: {requireAfter: true, tenantPolicies: true, rerunSafeIndexes: true}
    outbox: {table: outbox_events, idPrefix: evt_, type: type, payload: payload}
    effects:                               # what every write to these tables must also do
      - tables: [roles, role_grants, role_parents, role_assignments, role_separation_rules]
        perTenant: SELECT trenova_access_touch($organization_id, $business_unit_id)
      - tables: [organizations]
        emit:
          type: identity.organization.changed.v1
          payload: {organizationId: $row.id, businessUnitId: $row.business_unit_id}
```

- `${NAME}` and `${NAME:-default}` read the environment; an unset name without a default is an
  error naming the key. Nothing else is interpolated.
- Every field of the old `keelcli.App` and Trenova's `dbcli.Options` has a key. `provision-roles`
  becomes `keel logins`. Trenova's three lint rules become keel's own rules, switched on here.
- `environment` replaces `-env`, so a deploy cannot forget to mark production.
- `effects` are declared once per database, not per seed: every seed that writes those tables
  obeys them, so no fixture can forget to bump the access revision or announce an organization.

## Seed files

One file is one seed. Its name is the file name; its fingerprint is the file's bytes and the files
it includes.

```yaml
# fixtures/development_administrator.yaml
kind: fixture                              # reference | once | fixture
description: A user who administers every development organization
tables:
  - table: users
    rows:
      - key: devadmin
        tenant: business_units/default
        name: Development Administrator
        username: devadmin
        email_address: admin@trenova.app
        timezone: America/Los_Angeles
        credentials:                       # child rows: user_credentials.user_id = this row
          via: user_credentials.user_id
          rows: [{password_hash: !hash argon2id harbor-lantern-2026}]
  - table: roles
    forEach: [organizations/trenova-logistics, organizations/trenova-transportation]
    rows:
      - key: administrator
        name: Administrator
        kind: Administrator
        assignments:
          via: role_assignments.role_id
          rows: [{user_id: !ref users/devadmin}]
  - table: organization_memberships
    forEach: [organizations/trenova-logistics, organizations/trenova-transportation]
    rows: [{user_id: !ref users/devadmin}]
```

### Relationships

| Need | How |
|---|---|
| a row another row names | `key: devadmin` on the row; its ID is derived from `<table>/<key>` with the table's ID prefix (`keel.DerivedID`, the algorithm of Trenova's `pulid.Derived`, at a fixed epoch), so it is known before anything runs |
| naming it | `!ref users/devadmin`, resolved in memory: no lookup, no round trip |
| order | inferred from refs: a seed runs after every seed whose keys it names, and the table blocks of one seed run in ref order. `after:` is only for an order no ref states. A cycle is reported with the refs that make it |
| tenant columns | `tenant: organizations/trenova-logistics` on a row, block or file fills every tenant column from that row's own seed data (its `business_unit_id` too), so a composite foreign key is never written by hand; a tenant column written explicitly is refused |
| parent and children | a nested block with `via: <child table>.<column>` writes child rows with the parent's ID and tenant |
| the same rows in many tenants | `forEach:` repeats a block per tenant ref; a row's key becomes `<key>@<tenant key>`, and `!ref roles/administrator@trenova-logistics` names one |
| a per-tenant seed's row | a `perTenant: true` seed writes its rows for every tenant, each ID derived from `<table>/<key>@<tenant column values joined with />`; a row of one tenant (`tenant:`, `forEach:`, a parent's) names its own tenant's row with `!ref roles/administrator`, and runs after the per-tenant seed |
| another database's rows | `!ref identity:organizations/trenova-logistics`: the same derived ID TMS's fixtures store, checked against identity's seed files; `up -all` orders databases by these refs |
| a row no seed declares | `!lookup us_states abbreviation=CA`, batched into one query per table and column per run |

`seed check` refuses a ref to an undeclared key, a duplicate key, a reference seed naming a
fixture's row, a ref whose table does not match the column's foreign key target, and a ref to a
per-tenant seed's row from a row of no tenant, from a tenant root that is not one tenant (a business
unit), or from the seed that creates that tenant.

### Values

All computed in process, once per run, in the column's type from `keel.schema.json`.

| Tag | Value |
|---|---|
| `!hash argon2id <text>` | a PHC string; the salt is derived from the row's key, so the same file yields the same hash and `plan -diff` shows no change. Verifiers read the parameters from the hash, so nothing must match the application's |
| `!now`, `!date 2026-03-01`, `!ago 7d`, `!in 2h` | instants, epoch seconds for `bigint` columns |
| `!env NAME` | an environment value; refused in `reference` and `once` seeds |
| `!csv file`, `!json file`, `!include file` | rows or values from a file beside the seed; joins the fingerprint |
| `!seq name` | a per-run deterministic counter (pro numbers, codes) |
| `!fake kind` | deterministic fake data (name, company, address, phone, email, lat/lng) seeded from the seed's name and row, for fixtures and volume data |
| `!pick table/*` | a deterministic choice among declared keys of a table |

`generate: {count: 50000, row: {...}}` in a fixture block expands a row template with `!fake`,
`!pick` and `!seq`, streamed into `COPY`, which replaces Trenova's volume command for data a
template can describe.

## Keeping the domain's guarantees

| What Go seeds got by calling the domain | Data seeds |
|---|---|
| model validation | `seed check` (no database): unknown tables or columns, enum values outside the model's constants, missing `NOT NULL` columns without a default, refs. Domains and `CHECK`s refuse the rest at apply, reported at the file, line and column. `keeltest.Rows(t, db, table)` yields every seeded row as the generated row type, so a service test calls its own `Validate` on each |
| events other services consume | `effects.emit` writes outbox rows for every row written, payload mapped from columns and checked against the event's JSON Schema in `contracts` at `seed check` |
| cache and revision bumps | `effects.perTenant` runs once per tenant the seed wrote, after its rows, in the same transaction |
| computed data (a permission catalog) | a generator writes the seed file (`task gen`), so the data is still a reviewed file |
| password hashing | `!hash` |

## Kinds

| Kind | Runs | Re-runs |
|---|---|---|
| `reference` | everywhere, production included | when its file changes; `own` tables converge to the file |
| `once` | everywhere, production included | never: a backfill recorded like a migration |
| `fixture` | development and test databases only | never; `seed status` says when the file changed since it ran, and `reset` reapplies |

Per table, `sync: insert | upsert | own`: `insert` (fixture default) fails on a conflict, `upsert`
updates by `on:` columns, `own` (reference default) also deletes rows this seed wrote before and no
longer lists. Ownership is the seed's set of derived IDs, recorded in `keel_seed_rows`.

## Performance

- **An unchanged run is one query.** Fingerprints are file hashes compared with `keel_seeds` in one
  read; nothing is parsed further.
- **One statement per table.** Rows go into a temporary staging table with binary `COPY`, then one
  `MERGE ... WHEN NOT MATCHED BY SOURCE` (Postgres 17+) with `RETURNING merge_action()` inserts,
  updates and deletes, and reports the counts `history` and `-diff` show. `plan -diff` runs the same
  `MERGE` in a transaction it rolls back.
- **Tenants set-based.** A per-tenant seed does not run one transaction per tenant: staging rows are
  crossed with a batch of pending tenants (500 per transaction) in the same one statement per table,
  and `keel_seed_tenants` is written for the batch at once. Thousands of tenants are seconds, not a
  deploy-blocking loop; `up -tenants=defer` still hands them to a worker.
- **No reflection.** Encoding uses the column types in `keel.schema.json` straight into pgx's binary
  format.
- **Lookups and effects batched**: one query per looked-up table, one `effects.perTenant` call per
  tenant written, one `COPY` of outbox rows per seed.

## Tracking what ran

- `keel_seed_runs`: a row per seed (and per tenant batch) per run with run id, keel version, the
  repository revision when available, environment, fingerprint, inserted, updated and deleted rows,
  duration, outcome and error. `keel_seeds` stays the current state.
- `keel seed history [name]`, `keel seed plan -diff` (the row changes before they happen) and
  `keel seed inventory` (a Markdown table of every database's seeds, checked in, `-check` in CI).

## Tenants created at run time

The service embeds `seeds/` and calls `seed.ApplyTenant(ctx, db, files, tenant)` in the transaction
that creates the organization: the same files, the same statements, for one tenant. The per-tenant
rows' IDs come from the tenant's column values, so they match what `up` would write and what a
fixture's ref names, whatever key the service gives the tenant.

## Tenants created by seeds

A seed that writes a tenant root table (`tenants.roots`) creates tenants. When it inserts a root
row, `up` lists the tenants again and gives the new ones every per-tenant seed already applied, in
the same batches as any tenant, before the next seed starts; `plan` shows those per-tenant seeds as
`tenants added`. On a fresh development database one `up` applies a per-tenant reference seed
(`administrator_role.yaml`: each organization's Administrator role), the fixture that creates the
organizations, and the fixture that assigns the development user to each organization's
`!ref roles/administrator`. With `-tenants=defer` the creating seed runs and marks the per-tenant
seeds (`keel_meta`), and they and the seeds after them wait for `seed apply -tenants-only` or the
next `up`.

## Tests

Implemented. `keeltest.Database(t, ctx, opts)` (and `keeltest.Clone`, which returns the DSN) builds
one template per database and seed plan (migrations, reference and once seeds, and fixtures with
`Fixtures`) through `migrate.Template`, keyed by the migrations' fingerprint and every applied seed's
fingerprint (`seed.Registry.Fingerprints`), and clones it per test, dropping the clone when the test
ends. Concurrent first use builds once (an advisory lock), later runs reuse it, and a changed
migration or seed builds a new one. It takes any `seed.Registry`, so a `seedfile.Set`'s
`Registry()` plugs in without keeltest importing the project code. `keeltest.Idempotent` applies
the reference seeds twice and asserts the second run changes nothing. `keeltest.Rows(t, ctx, db,
table)` reads every row of a generated table as its row type, in primary key order, for domain
validation.

## Go seeds

`seed.Registry` and Go seeds stay in the library; the prebuilt command runs only data seeds.
Trenova uses data seeds only.

## Order of work

1. `project`: parse and validate `keel.yaml` (interpolation, env files); `keel -db`/`-all` for every
   migrate command; Trenova's lint rules and `provision-roles` move into keel (`lint`, `keel logins`).
2. `keel gen` writes `keel.schema.json` (tables, columns and types, nullability and defaults, enums,
   ID prefixes, tenant columns, foreign keys); `keel.DerivedID`.
3. Data seeds: file format with positions, refs, tenants, children, `forEach`, value tags,
   `seed check`, the staged `MERGE` writer, `insert`/`upsert`/`own`, `once`, fixture drift.
4. `effects` (outbox emit with contract checks, per-tenant statements), `keel_seed_runs`,
   `history`, `plan -diff`, `inventory`.
5. Set-based tenants, `seed.ApplyTenant`, deferred tenants, `keeltest` (templates, `Idempotent`,
   `Rows`), `generate` with `!fake`/`!pick`/`!seq`.
6. Trenova: `keel.yaml`, identity's fixtures as files, delete `cmd/identitydb`, `cmd/identitydevdb`,
   `databasecli` and `platform/postgres/dbcli`, point `task db` and `dev-setup` at `go tool keel`,
   and the deploy image at the prebuilt binary plus `seeds/`.
