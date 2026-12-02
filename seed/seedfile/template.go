package seedfile

import (
	"bytes"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// valueSource is where a part of a payload comes from.
type valueSource uint8

const (
	fromLiteral valueSource = iota
	fromColumn
	fromTenant
	fromEventID
	fromEventType
	fromOccurredAt
)

// part is a run of literal JSON or one substituted value of a payload template.
type part struct {
	source valueSource
	lit    []byte
	column string
}

// template is a compiled payload: literal JSON between the values each event fills in.
type template []part

// columns returns the columns the template reads, each once, sorted.
func (t template) columns() []string {
	var out []string
	for _, p := range t {
		if p.source == fromColumn && !slices.Contains(out, p.column) {
			out = append(out, p.column)
		}
	}
	slices.Sort(out)
	return out
}

// build returns the payload of an event: vals holds every column the template reads (the
// written row's) and tenant every tenant column, as JSON.
func (t template) build(vals, tenant map[string]json.RawMessage, id, typ string, occurredAt int64) []byte {
	var b []byte
	for _, p := range t {
		switch p.source {
		case fromLiteral:
			b = append(b, p.lit...)
		case fromColumn:
			b = append(b, vals[p.column]...)
		case fromTenant:
			b = append(b, tenant[p.column]...)
		case fromEventID:
			b = appendString(b, id)
		case fromEventType:
			b = appendString(b, typ)
		case fromOccurredAt:
			b = strconv.AppendInt(b, occurredAt, 10)
		}
	}
	return b
}

// templateCompiler compiles an Emit.Payload, reporting every problem at at.
type templateCompiler struct {
	l         *loader
	at        pos
	tables    []string
	perTenant bool
	out       template
}

// compile compiles raw, a JSON object, adding the contract's const properties it omits.
func (c *templateCompiler) compile(raw json.RawMessage, consts map[string]json.RawMessage) template {
	if len(bytes.TrimSpace(raw)) == 0 {
		raw = json.RawMessage("{}")
	}
	if line, col, bad := jsonInvalid(raw); bad {
		c.fail("payload is not valid JSON (line %d, column %d)", line, col)
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		c.fail("payload must be a JSON object")
		return nil
	}
	written, err := c.members(dec, "")
	if err != nil {
		c.fail("payload is not valid JSON: %v", err)
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(consts)) {
		if !slices.Contains(written, name) {
			if len(written) > 0 {
				c.lit([]byte{','})
			}
			written = append(written, name)
			c.lit(append(appendString(nil, name), ':'))
			c.lit(consts[name])
		}
	}
	c.lit([]byte{'}'})
	return c.out
}

// fail reports a problem with the payload.
func (c *templateCompiler) fail(format string, args ...any) {
	c.l.ps.add(c.at, format, args...)
}

// lit appends literal JSON.
func (c *templateCompiler) lit(b []byte) {
	if n := len(c.out); n > 0 && c.out[n-1].source == fromLiteral {
		c.out[n-1].lit = append(c.out[n-1].lit, b...)
		return
	}
	c.out = append(c.out, part{lit: slices.Clone(b)})
}

// members compiles the members of an object whose '{' dec has read, reading its '}' but leaving
// the caller to write it, and returns their names.
func (c *templateCompiler) members(dec *json.Decoder, path string) ([]string, error) {
	c.lit([]byte{'{'})
	var names []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name, _ := tok.(string)
		if len(names) > 0 {
			c.lit([]byte{','})
		}
		names = append(names, name)
		c.lit(append(appendString(nil, name), ':'))
		if err := c.value(dec, path+"/"+pointerEscaper.Replace(name)); err != nil {
			return nil, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return names, nil
}

// pointerEscaper escapes a JSON Pointer reference token.
var pointerEscaper = strings.NewReplacer("~", "~0", "/", "~1")

// value compiles the next value of dec, at path (a JSON Pointer).
func (c *templateCompiler) value(dec *json.Decoder, path string) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	switch v := tok.(type) {
	case json.Delim:
		if v == '{' {
			if _, err := c.members(dec, path); err != nil {
				return err
			}
			c.lit([]byte{'}'})
			return nil
		}
		c.lit([]byte{'['})
		for i := 0; dec.More(); i++ {
			if i > 0 {
				c.lit([]byte{','})
			}
			if err := c.value(dec, path+"/"+strconv.Itoa(i)); err != nil {
				return err
			}
		}
		if _, err := dec.Token(); err != nil {
			return err
		}
		c.lit([]byte{']'})
	case string:
		c.text(path, v)
	case json.Number:
		c.lit([]byte(v))
	case bool:
		c.lit(strconv.AppendBool(nil, v))
	default:
		c.lit([]byte("null"))
	}
	return nil
}

// text compiles a string: a $row, $tenant or $event value, or a literal.
func (c *templateCompiler) text(path, s string) {
	ref, ok := strings.CutPrefix(s, "$")
	scope, field, _ := strings.Cut(ref, ".")
	if !ok || (scope != "row" && scope != "tenant" && scope != "event") {
		c.lit(appendString(nil, s))
		return
	}
	switch {
	case scope == "event" && field == "id":
		c.out = append(c.out, part{source: fromEventID})
	case scope == "event" && field == "type":
		c.out = append(c.out, part{source: fromEventType})
	case scope == "event" && field == "occurredAt":
		c.out = append(c.out, part{source: fromOccurredAt})
	case scope == "row" && field != "" && c.perTenant:
		c.fail("payload %s: %q: an event per tenant has no row; use $tenant and $event values", path, s)
	case scope == "row" && field != "":
		for _, t := range c.tables {
			if info := c.l.tables[t]; info != nil && info.columns[field] == nil {
				c.fail("payload %s: %s has no column %s", path, t, field)
				return
			}
		}
		c.out = append(c.out, part{source: fromColumn, column: field})
	case scope == "tenant" && slices.Contains(c.l.cfg.Tenants.Columns, field):
		for _, t := range c.tables {
			if info := c.l.tables[t]; info != nil && !info.has(tenantColumn(c.l.cfg.Tenants, t, field)) {
				c.fail("payload %s: %s has no tenant column %s", path, t, field)
				return
			}
		}
		c.out = append(c.out, part{source: fromTenant, column: field})
	default:
		c.fail("payload %s: unknown value %q ($row.<column>, $tenant.<column>, $event.id, $event.type, "+
			"$event.occurredAt)", path, s)
	}
}
