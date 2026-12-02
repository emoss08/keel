package project

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

// pos is a place in the project file: its line and column, and the key path that leads there.
type pos struct {
	line, col int
	key       string
}

// value is a string the file sets, before interpolation, with where it is set.
type value struct {
	pos
	text string
	set  bool
}

// problems collects the problems found in one file, each with its position.
type problems struct {
	file string
	errs []error
}

// add records a problem at p.
func (ps *problems) add(p pos, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	switch {
	case p.line > 0 && p.key != "":
		ps.errs = append(ps.errs, fmt.Errorf("project: %s:%d:%d: %s: %s", ps.file, p.line, p.col, p.key, msg))
	case p.line > 0:
		ps.errs = append(ps.errs, fmt.Errorf("project: %s:%d:%d: %s", ps.file, p.line, p.col, msg))
	default:
		ps.errs = append(ps.errs, fmt.Errorf("project: %s: %s", ps.file, msg))
	}
}

// err joins the problems, nil when there are none.
func (ps *problems) err() error { return errors.Join(ps.errs...) }

// decoder reads the project file's syntax tree into values, recording every problem rather than
// stopping at the first.
type decoder struct {
	*problems
	anchors map[string]ast.Node
}

// parse parses data into its root node. A syntax error is returned at its position.
func parse(file string, data []byte) (ast.Node, *decoder, error) {
	ps := &problems{file: file}
	f, err := parser.ParseBytes(data, 0, parser.AllowDuplicateMapKey())
	if err != nil {
		var ye yaml.Error
		if errors.As(err, &ye) && ye.GetToken() != nil {
			ps.add(at(ye.GetToken(), ""), "%s", ye.GetMessage())
		} else {
			ps.add(pos{}, "%v", err)
		}
		return nil, nil, ps.err()
	}
	d := &decoder{problems: ps, anchors: map[string]ast.Node{}}
	if len(f.Docs) != 1 || f.Docs[0].Body == nil {
		ps.add(pos{line: 1, col: 1}, "the file must hold one YAML document")
		return nil, nil, ps.err()
	}
	ast.Walk(anchorCollector(d.anchors), f.Docs[0].Body)
	return f.Docs[0].Body, d, nil
}

// anchorCollector records every anchor of the document by name.
type anchorCollector map[string]ast.Node

// Visit records n when it is an anchor and walks on.
func (a anchorCollector) Visit(n ast.Node) ast.Visitor {
	if an, ok := n.(*ast.AnchorNode); ok && an.Name != nil {
		a[an.Name.GetToken().Value] = an.Value
	}
	return a
}

// at is the position of tk.
func at(tk *token.Token, key string) pos {
	if tk == nil || tk.Position == nil {
		return pos{key: key}
	}
	return pos{line: tk.Position.Line, col: tk.Position.Column, key: key}
}

// posOf is the position of n.
func posOf(n ast.Node, key string) pos {
	if n == nil {
		return pos{key: key}
	}
	return at(n.GetToken(), key)
}

// unwrap follows anchors, aliases and tags to the node that holds the value.
func (d *decoder) unwrap(n ast.Node) ast.Node {
	for range 32 {
		switch x := n.(type) {
		case *ast.AnchorNode:
			n = x.Value
		case *ast.TagNode:
			n = x.Value
		case *ast.AliasNode:
			target, ok := d.anchors[x.Value.GetToken().Value]
			if !ok {
				return n
			}
			n = target
		default:
			return n
		}
	}
	return n
}

// field is one key of a mapping with its value.
type field struct {
	name string
	key  string
	node ast.Node
	pos  pos
}

// fields returns the keys of the mapping n, reporting n when it is not a mapping, and any key that
// is not in allowed or appears twice. A null node is an empty mapping.
func (d *decoder) fields(n ast.Node, key string, allowed ...string) []field {
	pairs, ok := d.pairs(n, key)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	out := make([]field, 0, len(pairs))
	for _, mv := range pairs {
		k := d.unwrap(mv.Key)
		if _, merge := k.(*ast.MergeKeyNode); merge {
			d.add(posOf(k, key), "merge keys (<<) are not supported")
			continue
		}
		name := k.GetToken().Value
		if s, ok := k.(*ast.StringNode); ok {
			name = s.Value
		}
		sub := join(key, name)
		switch {
		case allowed != nil && !slices.Contains(allowed, name):
			d.add(posOf(k, sub), "unknown key; use %s", strings.Join(allowed, ", "))
		case seen[name]:
			d.add(posOf(k, sub), "set twice")
		default:
			seen[name] = true
			out = append(out, field{name: name, key: sub, node: mv.Value, pos: posOf(k, sub)})
		}
	}
	return out
}

// pairs returns the entries of the mapping n.
func (d *decoder) pairs(n ast.Node, key string) ([]*ast.MappingValueNode, bool) {
	switch x := d.unwrap(n).(type) {
	case nil, *ast.NullNode:
		return nil, true
	case *ast.MappingNode:
		return x.Values, true
	case *ast.MappingValueNode:
		return []*ast.MappingValueNode{x}, true
	default:
		d.add(posOf(n, key), "must be a mapping")
		return nil, false
	}
}

// items returns the entries of the sequence n. A null node is an empty sequence.
func (d *decoder) items(n ast.Node, key string) []ast.Node {
	switch x := d.unwrap(n).(type) {
	case nil, *ast.NullNode:
		return nil
	case *ast.SequenceNode:
		return x.Values
	default:
		d.add(posOf(n, key), "must be a list")
		return nil
	}
}

// str reads a scalar as text: a quoted or plain string, or the text of a number or boolean.
func (d *decoder) str(f field) value {
	n := d.unwrap(f.node)
	v := value{pos: f.pos, set: true}
	switch x := n.(type) {
	case nil, *ast.NullNode:
		v.set = false
	case *ast.StringNode:
		v.text = x.Value
	case *ast.LiteralNode:
		v.text = x.Value.Value
	case *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode:
		v.text = x.GetToken().Value
	default:
		d.add(posOf(n, f.key), "must be a string")
		v.set = false
	}
	if n != nil {
		v.pos = posOf(n, f.key)
	}
	return v
}

// strs reads a list of strings.
func (d *decoder) strs(f field) []value {
	items := d.items(f.node, f.key)
	out := make([]value, 0, len(items))
	for i, it := range items {
		k := fmt.Sprintf("%s[%d]", f.key, i)
		v := d.str(field{key: k, node: it, pos: posOf(it, k)})
		if !v.set {
			if n := d.unwrap(it); n == nil || n.Type() == ast.NullType {
				d.add(posOf(it, k), "must be a string")
			}
			continue
		}
		out = append(out, v)
	}
	return out
}

// boolean reads true or false.
func (d *decoder) boolean(f field) bool {
	if b, ok := d.unwrap(f.node).(*ast.BoolNode); ok {
		return b.Value
	}
	d.add(posOf(f.node, f.key), "must be true or false")
	return false
}

// integer reads a whole number.
func (d *decoder) integer(f field) (int, bool) {
	if n, ok := d.unwrap(f.node).(*ast.IntegerNode); ok {
		if i, err := strconv.Atoi(n.GetToken().Value); err == nil {
			return i, true
		}
	}
	d.add(posOf(f.node, f.key), "must be a whole number")
	return 0, false
}

// join appends name to the key path.
func join(key, name string) string {
	if key == "" {
		return name
	}
	return key + "." + name
}
