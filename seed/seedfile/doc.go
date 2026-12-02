// Package seedfile turns a database's seed files into keel/seed seeds: reference data, once-only
// data and development fixtures written as YAML rows instead of Go.
//
// Every *.yaml file at the root of Config.Seeds (kind reference or once) or Config.Fixtures (kind
// fixture) is one seed, named for the file. A file lists table blocks; a block lists rows, reads
// them from a CSV or JSON file, or generates them. Rows name each other by key (!ref
// table/key, or database:table/key for another database's set given in Config.Peers), name
// their tenant by a tenant root row (tenant: organizations/acme), and carry child rows in their
// parent's mapping (via: child_table.parent_column). Load parses every file, resolves every ref,
// orders the seeds and the blocks by what they name, and checks everything it can without a
// database against the schema manifest (keel gen -manifest); every problem is reported at its
// file:line:col, all at once. CheckCatalog checks the set against a live catalog without writing.
//
// A keyed row's ID is keel.DerivedID(prefix, "table/key"), so the same file gives the same IDs on
// every machine; a perTenant seed's row has one per tenant, derived from "table/key@" and the
// tenant's tenant column values joined with "/", which a row of one tenant (tenant:, forEach:)
// names with a plain !ref. A seed that writes a tenant root table declares
// seed.Seed.CreatesTenants, so the tenants it inserts get the perTenant seeds before the next
// seed starts. Writes are set based: one MERGE per block and 5,000 rows, fed by
// jsonb_to_recordset, that updates only the rows whose values differ (IS DISTINCT FROM), bumps
// the manifest's version and updated_at columns on them, and reports every inserted, updated
// and deleted row to the seed run. A block's sync mode decides what an existing row means:
// insert (the default for fixtures and once seeds) refuses it, upsert updates it, and own (the
// default for reference seeds) also deletes the rows the seed wrote before and no longer lists,
// children first, tracked in keel_seed_rows. Effects run in the same transaction: an outbox
// event per row inserted or updated (its payload checked against the event's JSON Schema) and a
// statement per tenant whose rows changed.
//
// The writer needs PostgreSQL 17 or later (MERGE ... RETURNING merge_action()).
package seedfile
