package seedfile

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/schema"
	"github.com/emoss08/keel/seed"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// outboxChunk is the most events one outbox insert writes.
const outboxChunk = 5000

// validate checks a payload against the contract, describing a failure without the payload's
// values; without a contract every payload passes.
func (em *emitter) validate(payload []byte) error {
	if em.schema == nil {
		return nil
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(payload))
	if err != nil {
		return err
	}
	return contractError(em.schema.Validate(v))
}

// event is one outbox row; Tenant holds its tenant column values (nil for a row of a table
// without them).
type event struct {
	ID      string
	Type    string
	Payload []byte
	Tenant  []string
}

// emitRow adds the per-row events of b's table for a row (written at at) the run inserted or
// updated; row is the written row's columns and tenant its tenant column values.
func (w *writer) emitRow(b *block, at pos, action string, row map[string]json.RawMessage, tenant []string,
	label string) error {
	for _, em := range w.set.fx.rows[b.table] {
		if (action == seed.ActionInsert && !em.onInsert) || (action == seed.ActionUpdate && !em.onUpdate) {
			continue
		}
		if err := w.emit(em, row, tenant); err != nil {
			return fmt.Errorf("seedfile: %s: %s: event %s does not match its contract: %w", at, label, em.typ, err)
		}
	}
	return nil
}

// emit adds one event of em, its payload filled from vals (a written row's columns, nil for an
// event per tenant) and tenant (its tenant column values).
func (w *writer) emit(em *emitter, vals map[string]json.RawMessage, tenant []string) error {
	id := keel.NewULID(w.set.fx.outbox.IDPrefix)
	var tvals map[string]json.RawMessage
	if tenant != nil {
		tvals = make(map[string]json.RawMessage, len(tenant))
		for j, c := range w.set.cfg.Tenants.Columns {
			tvals[c] = appendString(nil, tenant[j])
		}
	}
	p := em.payload.build(vals, tvals, id, em.typ, w.ev.now.Unix())
	if err := em.validate(p); err != nil {
		return err
	}
	w.events = append(w.events, event{ID: id, Type: em.typ, Payload: p, Tenant: tenant})
	return nil
}

// touch records that the run changed tenant's rows (its tenant column values; nil for a row of a
// table without them) in table, for the effects run per tenant.
func (w *writer) touch(table string, tenant []string) {
	if tenant == nil {
		return
	}
	key := strings.Join(tenant, "\x00")
	for _, i := range w.set.fx.byTable[table] {
		w.touched[i][key] = tenant
	}
}

// emitTenants adds the per-tenant events, one per tenant each effect's tables changed for.
func (w *writer) emitTenants() error {
	for i, te := range w.set.fx.tenant {
		if te.emit == nil {
			continue
		}
		for _, key := range slices.Sorted(maps.Keys(w.touched[i])) {
			tenant := w.touched[i][key]
			if err := w.emit(te.emit, nil, tenant); err != nil {
				return fmt.Errorf("seedfile: %s: tenant %s: event %s does not match its contract: %w", te.emit.at,
					strings.Join(tenant, "/"), te.emit.typ, err)
			}
		}
	}
	return nil
}

// writeEvents writes the events added since the last call to the outbox, in chunks, so a large
// seed holds at most one statement's events; a failure is reported at at, what added them.
func (w *writer) writeEvents(ctx context.Context, at pos) error {
	if len(w.events) == 0 {
		return nil
	}
	q := w.outboxInsert()
	for chunk := range slices.Chunk(w.events, outboxChunk) {
		b := []byte{'['}
		for i, e := range chunk {
			if i > 0 {
				b = append(b, ',')
			}
			b = appendString(append(b, `{"id":`...), e.ID)
			b = appendString(append(b, `,"type":`...), e.Type)
			b = append(append(b, `,"payload":`...), e.Payload...)
			if w.outboxTenant {
				b = append(b, `,"tenant":[`...)
				for j, v := range e.Tenant {
					if j > 0 {
						b = append(b, ',')
					}
					b = appendString(b, v)
				}
				b = append(b, ']')
			}
			b = append(b, '}')
		}
		if _, err := keel.Exec(ctx, w.db, q, string(append(b, ']'))); err != nil {
			return fmt.Errorf("seedfile: %s: write events to %s: %w", at, w.set.fx.outbox.Table, err)
		}
	}
	w.events = w.events[:0]
	return nil
}

// outboxInsert returns the statement that writes the events in $1 (a JSON array of objects with
// id, type, payload and, when the outbox is scoped by tenant, the tenant's column values) to the
// outbox.
func (w *writer) outboxInsert() string {
	ob := w.set.fx.outbox
	cols := []string{schema.Quote(cmp.Or(ob.IDColumn, "id")), schema.Quote(ob.TypeColumn), schema.Quote(ob.PayloadColumn)}
	vals := []string{"e.id", "e.type", "e.payload"}
	if w.outboxTenant {
		for i, c := range w.set.cfg.Tenants.Columns {
			cols = append(cols, schema.Quote(c))
			vals = append(vals, "e.tenant["+strconv.Itoa(i+1)+"]")
		}
	}
	return "INSERT INTO " + schema.Quote(ob.Table) + " (" + strings.Join(cols, ", ") + ") SELECT " +
		strings.Join(vals, ", ") + " FROM jsonb_to_recordset($1::jsonb) AS e(id text, type text, payload jsonb, " +
		"tenant text[])"
}

// runPerTenant runs each per-tenant statement once for every tenant the run changed in its
// tables, one round trip per effect.
func (w *writer) runPerTenant(ctx context.Context) error {
	for i, te := range w.set.fx.tenant {
		if te.sql == "" || len(w.touched[i]) == 0 {
			continue
		}
		stmts := make([]keel.Statement, 0, len(w.touched[i]))
		for _, key := range slices.Sorted(maps.Keys(w.touched[i])) {
			tenant := w.touched[i][key]
			args := make([]any, len(tenant))
			for j, v := range tenant {
				args[j] = v
			}
			stmts = append(stmts, keel.Statement{SQL: te.sql, Args: args})
		}
		if _, err := keel.ExecBatch(ctx, w.db, stmts...); err != nil {
			return fmt.Errorf("seedfile: %s: run perTenant: %w", te.at, err)
		}
	}
	return nil
}
