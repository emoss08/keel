package seedfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"strconv"
	"strings"

	"github.com/emoss08/keel"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// effects are the compiled Config.Effects.
type effects struct {
	outbox *Outbox
	// emits reports whether any effect writes events.
	emits bool
	// rows are the per-row emitters, by table.
	rows map[string][]*emitter
	// tenant are the effects run once per tenant changed, and byTable their indexes by table.
	tenant  []tenantEffect
	byTable map[string][]int
}

// tenantEffect is an effect (configured at at) run once per tenant whose rows changed: a
// statement or an event.
type tenantEffect struct {
	at   pos
	sql  string
	emit *emitter
}

// emitter writes one Emit's events.
type emitter struct {
	at       pos
	typ      string
	onInsert bool
	onUpdate bool
	payload  template
	schema   *jsonschema.Schema
	contract []byte
}

// describe returns what decides em's events, for fingerprints: its type, actions, outbox,
// template and contract.
func (em *emitter) describe() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %t %t", em.typ, em.onInsert, em.onUpdate)
	for _, p := range em.payload {
		fmt.Fprintf(&b, "\x00%d %s %s", p.source, p.column, p.lit)
	}
	return b.String() + "\x00" + string(em.contract)
}

// compileEffects checks and compiles the configured effects. Every problem is reported.
func (l *loader) compileEffects() *effects {
	cfg := l.cfg
	fx := &effects{outbox: cfg.Outbox, rows: map[string][]*emitter{}, byTable: map[string][]int{}}
	addTenant := func(e Effect, te tenantEffect) {
		for _, t := range e.Tables {
			fx.byTable[t] = append(fx.byTable[t], len(fx.tenant))
		}
		fx.tenant = append(fx.tenant, te)
	}
	for i, e := range cfg.Effects {
		at := pos{file: "effects[" + strconv.Itoa(i) + "]"}
		if len(e.Tables) == 0 {
			l.ps.add(at, "the effect lists no tables")
		}
		for _, t := range e.Tables {
			if l.tables != nil && l.tables[t] == nil {
				l.ps.add(at, "unknown table %s", t)
			}
		}
		if e.PerTenant == "" && e.Emit == nil {
			l.ps.add(at, "the effect has neither perTenant nor emit")
		}
		if e.PerTenant != "" {
			l.checkTenantTables(at, "perTenant", e)
			addTenant(e, tenantEffect{at: at, sql: e.PerTenant})
		}
		if e.Emit == nil {
			continue
		}
		em, perTenant := l.compileEmit(at, e)
		fx.emits = fx.emits || em != nil
		switch {
		case em == nil:
		case perTenant:
			addTenant(e, tenantEffect{at: at, emit: em})
		default:
			for _, t := range e.Tables {
				fx.rows[t] = append(fx.rows[t], em)
			}
		}
	}
	return fx
}

// checkTenantTables refuses an effect run per tenant (what) on a table without every tenant
// column, whose rows could not name the tenant.
func (l *loader) checkTenantTables(at pos, what string, e Effect) {
	if len(l.cfg.Tenants.Columns) == 0 {
		l.ps.add(at, "%s needs the tenant columns (tenants.columns)", what)
		return
	}
	for _, t := range e.Tables {
		if info := l.tables[t]; info != nil {
			if _, missing := tenantSource(l.cfg.Tenants, t, info.has); missing != "" {
				l.ps.add(at, "%s: %s has no tenant column %s", what, t, missing)
			}
		}
	}
}

// compileEmit checks an emit effect against the outbox, the tables and its contract. perTenant
// reports an event written per tenant.
func (l *loader) compileEmit(at pos, e Effect) (em *emitter, perTenant bool) {
	ob := l.cfg.Outbox
	switch {
	case ob == nil:
		l.ps.add(at, "emit needs an outbox")
		return nil, false
	case ob.Table == "" || ob.TypeColumn == "" || ob.PayloadColumn == "":
		l.ps.add(at, "the outbox needs a table, a type column and a payload column")
		return nil, false
	case e.Emit.Type == "":
		l.ps.add(at, "emit has no type")
		return nil, false
	}
	problems := len(l.ps.errs)
	em = &emitter{typ: e.Emit.Type, onInsert: len(e.Emit.On) == 0, onUpdate: len(e.Emit.On) == 0}
	switch e.Emit.Per {
	case "", "row":
	case "tenant":
		perTenant = true
		l.checkTenantTables(at, "emit per tenant", e)
		if len(e.Emit.On) > 0 {
			l.ps.add(at, "emit per tenant: on applies to per-row events")
		}
	default:
		l.ps.add(at, "emit per %q: events are per row or per tenant", e.Emit.Per)
	}
	if !perTenant {
		for _, on := range e.Emit.On {
			switch on {
			case "insert":
				em.onInsert = true
			case "update":
				em.onUpdate = true
			default:
				l.ps.add(at, "emit on %q: only insert and update emit", on)
			}
		}
	}
	em.at = pos{file: at.file + " (" + em.typ + ")"}
	consts := l.contract(em)
	tc := templateCompiler{l: l, at: em.at, tables: e.Tables, perTenant: perTenant}
	em.payload = tc.compile(e.Emit.Payload, consts)
	if len(l.ps.errs) > problems {
		return nil, false
	}
	if em.schema != nil {
		for _, t := range e.Tables {
			if info := l.tables[t]; info != nil {
				l.checkSample(em, t, info)
			}
		}
	}
	return em, perTenant
}

// contract reads and compiles the event's JSON Schema from Config.Contracts, returning the const
// value of each top-level property it fixes.
func (l *loader) contract(em *emitter) map[string]json.RawMessage {
	at := em.at
	if l.cfg.Contracts == nil {
		return nil
	}
	file := em.typ + ".json"
	data, err := fs.ReadFile(l.cfg.Contracts, file)
	if err != nil {
		l.ps.add(at, "read contract %s: %v", file, unwrapPathError(err))
		return nil
	}
	c := jsonschema.NewCompiler()
	url := "keel-contract:///" + file
	c.UseLoader(contractLoader{url: url, data: data})
	if em.schema, err = c.Compile(url); err != nil {
		l.ps.add(at, "contract %s: %v", file, err)
		return nil
	}
	em.contract = data
	var top struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	consts := map[string]json.RawMessage{}
	if json.Unmarshal(data, &top) != nil {
		return consts
	}
	for name, raw := range top.Properties {
		var p struct {
			Const json.RawMessage `json:"const"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Const != nil {
			consts[name] = p.Const
		}
	}
	return consts
}

// contractLoader serves one contract, data at url, and refuses every other document it refers to:
// a contract is read from the contracts directory, never from the network or the disk around it.
type contractLoader struct {
	url  string
	data []byte
}

// Load implements jsonschema.URLLoader.
func (cl contractLoader) Load(url string) (any, error) {
	if url != cl.url {
		return nil, fmt.Errorf("contracts cannot refer to other documents (%s)", url)
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(cl.data))
}

// checkSample checks the payload a row of table would produce against the contract: every value
// a sample of its column's type, IDs derived with the table's prefix.
func (l *loader) checkSample(em *emitter, tbl string, info *table) {
	row := map[string]json.RawMessage{}
	for _, c := range info.m.Columns {
		row[c.Name] = sampleValue(info, c.Name, c.Type)
	}
	tenant := map[string]json.RawMessage{}
	for _, c := range l.cfg.Tenants.Columns {
		tenant[c] = row[tenantColumn(l.cfg.Tenants, tbl, c)]
	}
	if err := em.validate(em.payload.build(row, tenant, "evt_sample", em.typ, 0)); err != nil {
		l.ps.add(em.at, "a %s row's payload does not match the contract: %v", tbl, err)
	}
}

// sampleValue is a value of a column of type typ, for checking a payload's shape.
func sampleValue(info *table, col, typ string) json.RawMessage {
	t := strings.ToLower(typ)
	switch {
	case col == info.autoID:
		return appendString(nil, keel.DerivedID(info.m.IDPrefix, "sample"))
	case strings.HasSuffix(t, "[]"):
		return json.RawMessage(`[]`)
	case t == "jsonb" || t == "json":
		return json.RawMessage(`{}`)
	case t == "boolean" || t == "bool":
		return json.RawMessage(`false`)
	case strings.Contains(t, "int") || strings.HasPrefix(t, "numeric") || t == "real" ||
		t == "double precision" || strings.HasPrefix(t, "decimal"):
		return json.RawMessage(`0`)
	case strings.HasPrefix(t, "timestamp") || t == "date":
		return json.RawMessage(`"1970-01-01T00:00:00Z"`)
	}
	return json.RawMessage(`"sample"`)
}
