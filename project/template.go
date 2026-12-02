package project

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/goccy/go-yaml/ast"
)

// template is a YAML value kept until its database is resolved, then written as JSON with its
// string scalars interpolated: an emit payload.
type template struct {
	pos   pos
	kind  templateKind
	str   value       // a string
	lit   string      // the JSON text of a number, boolean or null
	keys  []string    // an object's keys, in file order
	items []*template // an object's values or an array's items
}

// templateKind is the JSON kind of a template.
type templateKind uint8

// The template kinds.
const (
	templateLiteral templateKind = iota
	templateString
	templateObject
	templateArray
)

// decodeTemplate reads any YAML value: mappings (string keys, each once), sequences and scalars.
func (d *decoder) decodeTemplate(n ast.Node, key string) *template {
	t := &template{pos: posOf(n, key)}
	switch x := d.unwrap(n).(type) {
	case nil, *ast.NullNode:
		t.lit = "null"
	case *ast.MappingNode, *ast.MappingValueNode:
		t.kind = templateObject
		for _, f := range d.fields(n, key) {
			t.keys = append(t.keys, f.name)
			t.items = append(t.items, d.decodeTemplate(f.node, f.key))
		}
	case *ast.SequenceNode:
		t.kind = templateArray
		for i, it := range x.Values {
			t.items = append(t.items, d.decodeTemplate(it, key+"["+strconv.Itoa(i)+"]"))
		}
	case *ast.StringNode, *ast.LiteralNode:
		t.kind = templateString
		t.str = d.str(field{key: key, node: n, pos: t.pos})
	case *ast.BoolNode:
		t.lit = strconv.FormatBool(x.Value)
	case *ast.IntegerNode:
		t.lit = fmt.Sprint(x.Value)
	case *ast.FloatNode:
		t.lit = strconv.FormatFloat(x.Value, 'g', -1, 64)
	default:
		d.add(t.pos, "must be a mapping, a list, a string, a number, true, false or null")
		t.lit = "null"
	}
	return t
}

// render writes the template as JSON, interpolating its strings from env.
func (t *template) render(ps *problems, env lookup) json.RawMessage {
	var b bytes.Buffer
	t.write(&b, ps, env)
	return b.Bytes()
}

// write appends the template's JSON to b.
func (t *template) write(b *bytes.Buffer, ps *problems, env lookup) {
	switch t.kind {
	case templateLiteral:
		b.WriteString(t.lit)
	case templateString:
		s, _ := interpolate(ps, t.str, env)
		writeJSONString(b, s)
	case templateObject:
		b.WriteByte('{')
		for i, k := range t.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, k)
			b.WriteByte(':')
			t.items[i].write(b, ps, env)
		}
		b.WriteByte('}')
	case templateArray:
		b.WriteByte('[')
		for i, it := range t.items {
			if i > 0 {
				b.WriteByte(',')
			}
			it.write(b, ps, env)
		}
		b.WriteByte(']')
	}
}

// writeJSONString appends s as a JSON string.
func writeJSONString(b *bytes.Buffer, s string) {
	q, _ := json.Marshal(s)
	b.Write(q)
}
