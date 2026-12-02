package seedfile

import (
	"encoding/json"
	"io/fs"

	"github.com/emoss08/keel/schema"
)

// Config says where a database's seed files are and what Load needs to resolve and check them.
type Config struct {
	// Database is this database's name, the one other databases' seed files write in
	// "!ref <database>:<table>/<key>".
	Database string
	// Seeds holds the reference and once seed files: every *.yaml file at its root is one seed.
	// Files in subdirectories are only read when a seed includes them. Nil for none.
	Seeds fs.FS
	// SeedsDir is the directory Seeds reads, as error messages name its files (relative to the
	// project). Empty names them by their path in Seeds.
	SeedsDir string
	// Fixtures holds the fixture seed files, laid out as Seeds. Nil for none.
	Fixtures fs.FS
	// FixturesDir is the directory Fixtures reads, as error messages name its files.
	FixturesDir string
	// Manifest describes the database's tables (keel gen -manifest). With it, keyed rows get
	// derived IDs, tenant and keel's own columns are filled, and every table, column, enum value
	// and reference is checked at Load. Nil checks only what the files say about themselves.
	Manifest *schema.Manifest
	// Tenants describes the database's tenant columns and the tables whose rows are tenants.
	Tenants Tenants
	// Outbox is the table emit effects write events to; nil for none.
	Outbox *Outbox
	// Effects are what every seed that writes one of their tables also does.
	Effects []Effect
	// Contracts holds the JSON Schema of every event an effect emits, as <event type>.json at its
	// root. Nil skips payload checks.
	Contracts fs.FS
	// Peers are the other databases' loaded sets, by database name, for cross-database refs.
	Peers map[string]*Set
}

// Tenants describes the tenants of a database.
type Tenants struct {
	// Columns are the tenant columns, in keel.Config.TenantColumns order: the order seed.Tenant
	// carries their values in, and the order effects bind them as $1, $2, ….
	Columns []string
	// Roots maps a table whose rows a seed may name as a tenant ("tenant:
	// organizations/trenova-logistics", "forEach: [...]") to the tenant columns such a row
	// fills: tenant column ← the named row's column (organizations: {organization_id: id,
	// business_unit_id: business_unit_id}).
	Roots map[string]map[string]string
}

// Outbox is the table emit effects write events to.
type Outbox struct {
	// Table is the outbox table.
	Table string
	// IDPrefix is the prefix of the event IDs written to IDColumn.
	IDPrefix string
	// IDColumn is the event ID column; empty for "id".
	IDColumn string
	// TypeColumn is the column the event type is written to.
	TypeColumn string
	// PayloadColumn is the jsonb column the payload is written to.
	PayloadColumn string
}

// Effect is what every seed that writes one of Tables also does, in the seed's transaction after
// its rows: PerTenant runs once per tenant whose rows the seed inserted, updated or deleted in
// those tables, with $1, $2, … bound to the tenant's Tenants.Columns values; Emit writes outbox
// events, one per row inserted or updated or one per tenant changed.
type Effect struct {
	// Tables are the tables the effect watches.
	Tables []string
	// PerTenant is a statement run once per tenant written; empty for none.
	PerTenant string
	// Emit is the event written; nil for none.
	Emit *Emit
}

// Emit is the outbox event an Effect writes.
type Emit struct {
	// Type is the event type, and the name of its contract (<Type>.json in Config.Contracts).
	Type string
	// Per is "row" (or empty): one event per row inserted or updated; or "tenant": one event per
	// tenant whose rows in the effect's tables the seed inserted, updated or deleted.
	Per string
	// On lists the actions that emit a per-row event: "insert", "update". Empty means both.
	On []string
	// Payload is the payload's template, a JSON object. A string value anywhere in it (in nested
	// objects and arrays too) that is exactly "$row.<column>" (the written row's column),
	// "$tenant.<column>" (a tenant column), "$event.id" (a new ULID with Outbox.IDPrefix),
	// "$event.type" or "$event.occurredAt" (the run's instant in Unix seconds) is replaced by
	// that value; every other value is written as it is. A per-tenant event may only use
	// $tenant and $event values. Top-level properties the contract fixes with const and the
	// template omits are filled from the contract.
	Payload json.RawMessage
}
