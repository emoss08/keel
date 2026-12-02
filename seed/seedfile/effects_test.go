package seedfile_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
	"github.com/emoss08/keel/seed/seedfile"
)

const orgChanged = `{
  "$schema": "https://json-schema.org/draft/2020-12/schema",
  "type": "object",
  "additionalProperties": false,
  "required": ["id", "type", "organizationId", "businessUnitId", "occurredAt", "invalidates", "data", "source"],
  "properties": {
    "id": {"type": "string"},
    "type": {"const": "app.organization.changed.v1"},
    "organizationId": {"type": "string", "pattern": "^org_"},
    "businessUnitId": {"type": "string", "maxLength": 40},
    "occurredAt": {"type": "integer"},
    "invalidates": {"const": [{"key": ["app", "organization"], "resource": "organization"}]},
    "data": {
      "type": "object",
      "additionalProperties": false,
      "required": ["audience", "userIds", "name"],
      "properties": {
        "audience": {"const": "organization"},
        "userIds": {"type": "array", "items": {"type": "string"}},
        "name": {"type": "string"}
      }
    },
    "source": {"type": "string"},
    "extra": true
  }
}`

const accessChanged = `{
  "type": "object",
  "additionalProperties": false,
  "required": ["id", "type", "organizationId", "data"],
  "properties": {
    "id": {"type": "string"},
    "type": {"const": "app.access.changed.v1"},
    "organizationId": {"type": "string", "maxLength": 40},
    "data": {
      "type": "object",
      "required": ["scope", "audience"],
      "properties": {
        "scope": {"type": "array", "items": {"type": "string"}, "minItems": 2},
        "audience": {"const": "organization"}
      }
    }
  }
}`

// orgPayload is the organization event's template: nested values and a const the contract fills.
const orgPayload = `{"id": "$event.id", "type": "$event.type", "organizationId": "$row.id",
  "businessUnitId": "$tenant.business_unit_id", "occurredAt": "$event.occurredAt",
  "data": {"audience": "organization", "userIds": [], "name": "$row.name"}, "source": "seed"}`

// effectsConfig configures an outbox, a per-row event on organizations, and a per-tenant event
// and statement on roles.
func effectsConfig(cfg *seedfile.Config) {
	cfg.Outbox = &seedfile.Outbox{Table: "outbox_events", IDPrefix: "evt_", TypeColumn: "type",
		PayloadColumn: "payload"}
	cfg.Contracts = files("app.organization.changed.v1.json", orgChanged, "app.access.changed.v1.json",
		accessChanged)
	cfg.Effects = []seedfile.Effect{
		{Tables: []string{"organizations"}, Emit: &seedfile.Emit{Type: "app.organization.changed.v1",
			Payload: json.RawMessage(orgPayload)}},
		{Tables: []string{"roles", "role_assignments"},
			PerTenant: `INSERT INTO access_revisions (organization_id, business_unit_id, revision)
			VALUES ($1, $2, 1) ON CONFLICT (organization_id, business_unit_id)
			DO UPDATE SET revision = access_revisions.revision + 1`,
			Emit: &seedfile.Emit{Type: "app.access.changed.v1", Per: "tenant", Payload: json.RawMessage(
				`{"id": "$event.id", "organizationId": "$tenant.organization_id", "data": {"scope":
				["$tenant.organization_id", "$tenant.business_unit_id"], "audience": "organization"}}`)}},
	}
}

const twoRoles = `
tables:
  - table: roles
    forEach: [organizations/trenova-logistics]
    rows:
      - {key: a, name: A, kind: Member}
      - {key: b, name: B, kind: Member}
`

func TestEffects(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed, "roles.yaml", twoRoles), nil)
	effectsConfig(&cfg)
	s := mustLoad(t, cfg)
	apply(t, db, s, seed.Options{})
	org := keel.DerivedID("org_", "organizations/trenova-logistics")
	org2 := keel.DerivedID("org_", "organizations/trenova-transportation")
	bu := keel.DerivedID("bu_", "business_units/default")
	orgEvents := `SELECT payload->>'id' = id AND id LIKE 'evt\_%' AND length(id) = 30,
		(payload->>'occurredAt')::bigint > 0, payload - 'id' - 'occurredAt'
		FROM outbox_events WHERE type = 'app.organization.changed.v1' ORDER BY payload->>'organizationId'`
	orgEvent := func(id, name string) string {
		return `true|true|map[businessUnitId:` + bu + ` data:map[audience:organization name:` + name +
			` userIds:[]] invalidates:[map[key:[app organization] resource:organization]] organizationId:` + id +
			` source:seed type:app.organization.changed.v1]`
	}
	equal(t, "organization events", query(t, db, orgEvents),
		sortedBy(org, org2, orgEvent(org, "Trenova Logistics"), orgEvent(org2, "Trenova Transportation")))
	accessEvents := `SELECT payload - 'id' FROM outbox_events WHERE type = 'app.access.changed.v1' ORDER BY id`
	accessEvent := `map[data:map[audience:organization scope:[` + org + ` ` + bu + `]] organizationId:` + org + ` type:app.access.changed.v1]`
	equal(t, "one access event for the tenant", query(t, db, accessEvents), []string{accessEvent})
	equal(t, "revisions", query(t, db, `SELECT organization_id, revision FROM access_revisions`),
		[]string{org + "|1"})

	apply(t, db, s, seed.Options{Force: true})
	equal(t, "unchanged rows emit nothing", query(t, db, `SELECT count(*) FROM outbox_events`), []string{"3"})
	equal(t, "unchanged rows touch no tenant", query(t, db, `SELECT revision FROM access_revisions`),
		[]string{"1"})

	cfg.Seeds = files("tenants.yaml", strings.Replace(tenantsSeed, "Trenova Logistics", "Trenova Freight", 1),
		"roles.yaml", strings.Replace(twoRoles, "      - {key: b, name: B, kind: Member}\n", "", 1))
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "an update emits", query(t, db, `SELECT payload->'data'->>'name' FROM outbox_events
		WHERE payload->>'organizationId' = $1 AND type = 'app.organization.changed.v1' ORDER BY id`, org),
		[]string{"Trenova Logistics", "Trenova Freight"})
	equal(t, "a delete emits for its tenant", query(t, db, accessEvents), []string{accessEvent, accessEvent})
	equal(t, "a delete touches its tenant", query(t, db, `SELECT revision FROM access_revisions`),
		[]string{"2"})
}

func TestEffectsOnActions(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed), nil)
	effectsConfig(&cfg)
	cfg.Effects = cfg.Effects[:1]
	cfg.Effects[0].Emit.On = []string{"update"}
	cfg.Contracts = nil
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "inserts do not emit", query(t, db, `SELECT count(*) FROM outbox_events`), []string{"0"})
	cfg.Seeds = files("tenants.yaml", strings.Replace(tenantsSeed, "Trenova Logistics", "Trenova Freight", 1))
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "updates emit", query(t, db, `SELECT payload->'data'->>'name' FROM outbox_events`),
		[]string{"Trenova Freight"})
}

func TestEffectsOfOneStatement(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", strings.Replace(tenantsSeed, ", state: CA", "", 1)), nil)
	effectsConfig(&cfg)
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	equal(t, "one event per row", query(t, db, `SELECT payload->'data'->>'name' FROM outbox_events ORDER BY 1`),
		[]string{"Trenova Logistics", "Trenova Transportation"})
}

func TestEffectsRefuseAtApply(t *testing.T) {
	bu := keel.DerivedID("bu_", "business_units/default")
	org := keel.DerivedID("org_", "organizations/trenova-logistics")
	cases := []struct {
		name  string
		edit  func(*seedfile.Config)
		setup string
		want  string
	}{
		{"a row's event", func(cfg *seedfile.Config) {
			cfg.Effects[0].Emit.Payload = json.RawMessage(strings.Replace(orgPayload, `"seed"`, `"$row.state"`, 1))
		}, "", "seed: tenants: seedfile: seeds/tenants.yaml:11:10: organizations/trenova-transportation: event " +
			"app.organization.changed.v1 does not match its contract: jsonschema validation failed with " +
			"'keel-contract:///app.organization.changed.v1.json#'\n- at '/source': type"},
		{"a tenant's event", func(cfg *seedfile.Config) {
			cfg.Contracts = files("app.organization.changed.v1.json", orgChanged, "app.access.changed.v1.json",
				strings.Replace(accessChanged, `"maxLength": 40`, `"maxLength": 10`, 1))
		}, "", "seed: roles: seedfile: effects[1] (app.access.changed.v1): tenant " + org + "/" + bu +
			": event app.access.changed.v1 does not match its contract: jsonschema validation failed with " +
			"'keel-contract:///app.access.changed.v1.json#'\n- at '/organizationId': maxLength"},
		{"the perTenant statement", nil, `DROP TABLE access_revisions`,
			`seed: roles: seedfile: effects[1]: run perTenant: ERROR: relation "access_revisions" does not ` +
				`exist (SQLSTATE 42P01)`},
		{"the outbox", nil, `ALTER TABLE outbox_events DROP COLUMN payload`,
			`seed: tenants: seedfile: seeds/tenants.yaml:7:5: write events to outbox_events: ERROR: column "payload" of relation ` +
				`"outbox_events" does not exist (SQLSTATE 42703)`},
		{"the outbox for tenant events", func(cfg *seedfile.Config) { cfg.Effects = cfg.Effects[1:] },
			`ALTER TABLE outbox_events DROP COLUMN payload`,
			`seed: roles: seedfile: seeds/roles.yaml:1:1: write events to outbox_events: ERROR: column "payload" of ` +
				`relation "outbox_events" does not exist (SQLSTATE 42703)`},
		{"a tenant column", nil, `ALTER TABLE role_assignments DROP COLUMN business_unit_id CASCADE`,
			"seed: roles: seedfile: seeds/roles.yaml:2:5: role_assignments has no tenant column business_unit_id, " +
				"which its per-tenant effects need"},
		{"a row column", nil, `ALTER TABLE organizations DROP COLUMN name`,
			"seed: tenants: seedfile: seeds/tenants.yaml:7:5: organizations has no column name, which event " +
				"app.organization.changed.v1 reads"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			db := newDB(t)
			if c.setup != "" {
				if _, err := keel.Exec(context.Background(), db, c.setup); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config(t, files("tenants.yaml", tenantsSeed, "roles.yaml", `
tables:
  - table: role_assignments
    forEach: [organizations/trenova-logistics]
    rows: []
  - table: roles
    forEach: [organizations/trenova-logistics]
    rows: [{key: a, name: A, kind: Member}]
`), nil)
			effectsConfig(&cfg)
			if c.edit != nil {
				c.edit(&cfg)
			}
			if err := applyErr(t, db, mustLoad(t, cfg)); err.Error() != c.want {
				t.Fatalf("got\n%v\nwant\n%s", err, c.want)
			}
		})
	}
}

func TestEffectsLoadRefuses(t *testing.T) {
	seeds := files("tenants.yaml", tenantsSeed)
	emit := func(per, payload string, on ...string) func(*seedfile.Config) {
		return func(cfg *seedfile.Config) {
			effectsConfig(cfg)
			cfg.Effects = []seedfile.Effect{{Tables: []string{"organizations"}, Emit: &seedfile.Emit{
				Type: "app.organization.changed.v1", Per: per, On: on, Payload: json.RawMessage(payload)}}}
		}
	}
	contract := func(schema string) func(*seedfile.Config) {
		return func(cfg *seedfile.Config) {
			emit("", "")(cfg)
			cfg.Contracts = files("app.organization.changed.v1.json", schema)
		}
	}
	const at = "seedfile: effects[0] (app.organization.changed.v1): "
	cases := []loadCase{
		{name: "effects", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			cfg.Effects = []seedfile.Effect{
				{},
				{Tables: []string{"nope"}, PerTenant: "SELECT 1"},
				{Tables: []string{"users"}, PerTenant: "SELECT 1"},
				{Tables: []string{"roles"}, Emit: &seedfile.Emit{Type: "x"}},
			}
		}, want: []string{
			"seedfile: effects[0]: the effect lists no tables",
			"seedfile: effects[0]: the effect has neither perTenant nor emit",
			"seedfile: effects[1]: unknown table nope",
			"seedfile: effects[2]: perTenant: users has no tenant column organization_id",
			"seedfile: effects[3]: emit needs an outbox",
		}},
		{name: "no tenant columns", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			emit("tenant", `{}`)(cfg)
			cfg.Tenants.Columns = nil
			cfg.Effects = append(cfg.Effects, seedfile.Effect{Tables: []string{"roles"}, PerTenant: "SELECT 1"})
		}, want: []string{
			"seedfile: effects[0]: emit per tenant needs the tenant columns (tenants.columns)",
			"seedfile: effects[1]: perTenant needs the tenant columns (tenants.columns)",
		}},
		{name: "outbox", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			emit("", "{}")(cfg)
			cfg.Outbox.PayloadColumn = ""
			cfg.Effects = append(cfg.Effects, seedfile.Effect{Tables: []string{"roles"}, Emit: &seedfile.Emit{}})
		}, want: []string{
			"seedfile: effects[0]: the outbox needs a table, a type column and a payload column",
			"seedfile: effects[1]: the outbox needs a table, a type column and a payload column",
		}},
		{name: "no type", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			emit("", "{}")(cfg)
			cfg.Effects[0].Emit.Type = ""
		}, want: []string{"seedfile: effects[0]: emit has no type"}},
		{name: "per tenant without the tenant", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			emit("tenant", `{"businessUnitId": "$tenant.business_unit_id"}`)(cfg)
			cfg.Effects[0].Tables = []string{"users"}
			cfg.Contracts = nil
		}, want: []string{"seedfile: effects[0]: emit per tenant: users has no tenant column organization_id"}},
		{name: "per and on", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			emit("tenant", `{"organizationId": "$row.id"}`, "insert")(cfg)
			cfg.Effects = append(cfg.Effects,
				seedfile.Effect{Tables: []string{"organizations"}, Emit: &seedfile.Emit{Type: "x", Per: "batch"}},
				seedfile.Effect{Tables: []string{"organizations"}, Emit: &seedfile.Emit{Type: "x", On: []string{"delete"}}})
			cfg.Contracts = nil
		}, want: []string{
			"seedfile: effects[0]: emit per tenant: on applies to per-row events",
			at + `payload /organizationId: "$row.id": an event per tenant has no row; use $tenant and $event values`,
			`seedfile: effects[1]: emit per "batch": events are per row or per tenant`,
			`seedfile: effects[2]: emit on "delete": only insert and update emit`,
		}},
		{name: "templates", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			effectsConfig(cfg)
			cfg.Contracts = nil
			for _, p := range []string{`[1]`, `{"a": 1`, `{"a": 1} {}`, `{"a": [1}`, `{"a": {"b": 1]}`, `nope`,
				`{"a": }`, `{"a": [1`,
				`{"a": ["$row.nope", {"b~/c": "$tenant.nope"}], "c": "$event.when", "d": "$row", "e": "$other.x",
				"f": "$tenant.organization_id", "g": [true, false, null, 1.5, "$plain"]}`} {
				cfg.Effects = append(cfg.Effects, seedfile.Effect{Tables: []string{"business_units"},
					Emit: &seedfile.Emit{Type: "t", Payload: json.RawMessage(p)}})
			}
			cfg.Effects = cfg.Effects[2:]
		}, want: []string{
			"seedfile: effects[0] (t): payload must be a JSON object",
			"seedfile: effects[1] (t): payload is not valid JSON (line 1, column 7)",
			"seedfile: effects[2] (t): payload is not valid JSON (line 1, column 10)",
			"seedfile: effects[3] (t): payload is not valid JSON (line 1, column 9)",
			"seedfile: effects[4] (t): payload is not valid JSON (line 1, column 14)",
			"seedfile: effects[5] (t): payload is not valid JSON (line 1, column 2)",
			"seedfile: effects[6] (t): payload is not valid JSON (line 1, column 7)",
			"seedfile: effects[7] (t): payload is not valid JSON (line 1, column 8)",
			"seedfile: effects[8] (t): payload /a/0: business_units has no column nope",
			`seedfile: effects[8] (t): payload /a/1/b~0~1c: unknown value "$tenant.nope" ($row.<column>, ` +
				`$tenant.<column>, $event.id, $event.type, $event.occurredAt)`,
			`seedfile: effects[8] (t): payload /c: unknown value "$event.when" ($row.<column>, $tenant.<column>, ` +
				`$event.id, $event.type, $event.occurredAt)`,
			`seedfile: effects[8] (t): payload /d: unknown value "$row" ($row.<column>, $tenant.<column>, ` +
				`$event.id, $event.type, $event.occurredAt)`,
			"seedfile: effects[8] (t): payload /f: business_units has no tenant column organization_id",
		}},
		{name: "contracts", seeds: seeds, cfg: func(cfg *seedfile.Config) {
			effectsConfig(cfg)
			cfg.Contracts = files("bad.json", "{", "ref.json", `{"$ref": "https://example.com/x.json"}`,
				"invalid.json", `{"type": 5}`)
			for _, typ := range []string{"missing", "bad", "ref", "invalid"} {
				cfg.Effects = append(cfg.Effects, seedfile.Effect{Tables: []string{"business_units"},
					Emit: &seedfile.Emit{Type: typ}})
			}
			cfg.Effects = cfg.Effects[2:]
		}, want: []string{
			"seedfile: effects[0] (missing): read contract missing.json: file does not exist",
			`seedfile: effects[1] (bad): contract bad.json: failing loading "keel-contract:///bad.json": unexpected EOF`,
			"seedfile: effects[2] (ref): contract ref.json: failing loading \"https://example.com/x.json\": " +
				"contracts cannot refer to other documents (https://example.com/x.json)",
			`seedfile: effects[3] (invalid): contract invalid.json: "keel-contract:///invalid.json#" is not valid ` +
				"against metaschema: jsonschema validation failed with 'https://json-schema.org/draft/2020-12/schema#'",
			"- at '': 'allOf' failed",
			"  - at '/type': 'anyOf' failed",
			"    - at '/type': value must be one of 'array', 'boolean', 'integer', 'null', 'number', 'object', 'string'",
			"    - at '/type': got number, want array",
		}},
		{name: "samples", seeds: seeds, cfg: emit("", `{"id": "$event.id", "organizationId": "$row.name",
			"businessUnitId": "x", "occurredAt": "$event.occurredAt", "source": "s",
			"data": {"audience": "organization", "userIds": [], "name": "n"}}`), want: []string{
			at + "a organizations row's payload does not match the contract: jsonschema validation failed with " +
				"'keel-contract:///app.organization.changed.v1.json#'",
			"- at '/organizationId': pattern",
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := config(t, c.seeds, c.fixtures)
			c.cfg(&cfg)
			equal(t, "problems", loadErr(t, cfg), c.want)
		})
	}
	for _, schema := range []string{"true", `{"properties": {"source": true}}`} {
		cfg := config(t, seeds, nil)
		contract(schema)(&cfg)
		mustLoad(t, cfg)
	}
}

func TestEffectsOnInsertOnly(t *testing.T) {
	db := newDB(t)
	cfg := config(t, files("tenants.yaml", tenantsSeed, "users.yaml", rootUser), files("plants.yaml",
		"tables:\n  - table: plants\n    rows: [{code: P1, name: One}]\n"))
	effectsConfig(&cfg)
	cfg.Contracts = files("t.json", `{"type": "object", "required": ["active", "seen"]}`)
	cfg.Effects = []seedfile.Effect{
		{Tables: []string{"plants"}, Emit: &seedfile.Emit{Type: "t", On: []string{"insert"},
			Payload: json.RawMessage(`{"active": "$row.active", "seen": "$event.occurredAt"}`)}},
		{Tables: []string{"users"}, Emit: &seedfile.Emit{Type: "t", Per: "tenant",
			Payload: json.RawMessage(`{"active": true, "seen": "$tenant.organization_id"}`)}},
	}
	cfg.Tenants.Columns = []string{"business_unit_id"}
	cfg.Tenants.Roots = map[string]map[string]string{"business_units": {"business_unit_id": "id"},
		"organizations": {"business_unit_id": "business_unit_id"}}
	cfg.Effects[1].Emit.Payload = json.RawMessage(`{"active": true, "seen": "$tenant.business_unit_id"}`)
	s := mustLoad(t, cfg)
	if err := s.CheckCatalog(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	apply(t, db, s, seed.Options{})
	equal(t, "events", query(t, db, `SELECT type, payload->>'active', payload->>'seen' ~ '^[0-9]+$'
		FROM outbox_events ORDER BY 3`),
		[]string{"t|true|false", "t|true|true"})
}

// tenantOutbox is an outbox scoped by tenant, as an application whose outbox has row-level
// security keeps it.
const tenantOutbox = `CREATE TABLE tenant_outbox (
    id varchar(100) PRIMARY KEY,
    organization_id varchar(100) NOT NULL,
    business_unit_id varchar(100) NOT NULL,
    type text NOT NULL,
    payload jsonb NOT NULL
)`

func TestEffectsFillTheOutboxTenant(t *testing.T) {
	db := newDB(t)
	if _, err := keel.Exec(t.Context(), db, tenantOutbox); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, files("tenants.yaml", tenantsSeed, "roles.yaml", twoRoles), nil)
	effectsConfig(&cfg)
	cfg.Outbox.Table = "tenant_outbox"
	cfg.Contracts = files("app.organization.changed.v1.json", orgChanged, "app.access.changed.v1.json",
		accessChanged, "app.tenant.created.v1.json", `{"type": "object"}`)
	cfg.Effects = append(cfg.Effects, seedfile.Effect{Tables: []string{"organizations"},
		Emit: &seedfile.Emit{Type: "app.tenant.created.v1", Per: "tenant",
			Payload: json.RawMessage(`{"organizationId": "$tenant.organization_id"}`)}})
	apply(t, db, mustLoad(t, cfg), seed.Options{})
	org := keel.DerivedID("org_", "organizations/trenova-logistics")
	org2 := keel.DerivedID("org_", "organizations/trenova-transportation")
	bu := keel.DerivedID("bu_", "business_units/default")
	equal(t, "every event carries its tenant", query(t, db, `SELECT type, organization_id, business_unit_id,
		coalesce(payload->>'organizationId', '') = organization_id FROM tenant_outbox ORDER BY type, organization_id`),
		[]string{
			"app.access.changed.v1|" + org + "|" + bu + "|true",
			"app.organization.changed.v1|" + min(org, org2) + "|" + bu + "|true",
			"app.organization.changed.v1|" + max(org, org2) + "|" + bu + "|true",
			"app.tenant.created.v1|" + min(org, org2) + "|" + bu + "|true",
			"app.tenant.created.v1|" + max(org, org2) + "|" + bu + "|true",
		})
}

func TestEffectsRefuseRowEventsWithoutTheOutboxTenant(t *testing.T) {
	db := newDB(t)
	if _, err := keel.Exec(t.Context(), db, tenantOutbox); err != nil {
		t.Fatal(err)
	}
	cfg := config(t, files("tenants.yaml", tenantsSeed), nil)
	effectsConfig(&cfg)
	cfg.Outbox.Table = "tenant_outbox"
	cfg.Contracts = nil
	cfg.Effects = []seedfile.Effect{{Tables: []string{"business_units"},
		Emit: &seedfile.Emit{Type: "app.unit.changed.v1", Payload: json.RawMessage(`{"id": "$row.id"}`)}}}
	err := applyErr(t, db, mustLoad(t, cfg))
	want := "business_units has no tenant column organization_id, which the events its rows emit need: " +
		"the outbox tenant_outbox is scoped by tenant"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want it to contain %q", err, want)
	}
	equal(t, "nothing written", query(t, db, `SELECT count(*) FROM tenant_outbox`), []string{"0"})
}
