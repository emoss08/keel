package seedfile

import (
	"errors"
	"slices"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/ast"
	"github.com/goccy/go-yaml/lexer"
	"github.com/goccy/go-yaml/parser"
	"github.com/goccy/go-yaml/token"
)

// doc is one parsed YAML file: a seed file or a file it includes.
type doc struct {
	file    string
	path    string
	chain   []string
	aliases map[*ast.AliasNode]ast.Node
	src     *source
}

// node is a node of a doc's syntax tree, with the doc it belongs to. A dead node stands for a
// value that could not be read (an include that failed), already reported.
type node struct {
	n    ast.Node
	d    *doc
	dead bool
}

// entry is one key of a mapping.
type entry struct {
	key string
	at  pos
	val node
}

// parseYAML parses data, the YAML file named file, into its document's root node. A syntax error
// is returned at its position. data is lexed with a final line break: without one the lexer drops
// a tag that ends the file.
func parseYAML(file string, data []byte, src *source) (node, error) {
	d := &doc{file: file, aliases: map[*ast.AliasNode]ast.Node{}, src: src}
	f, err := parser.Parse(nullTags(joinTagged(lexer.Tokenize(string(data)+"\n"))), 0)
	if err != nil {
		msg, at := err.Error(), pos{file: file}
		var ye yaml.Error
		if errors.As(err, &ye) && ye.GetToken() != nil {
			msg, at = ye.GetMessage(), d.posOf(ye.GetToken())
		}
		return node{}, errorAt(at, "%s", msg)
	}
	if len(f.Docs) != 1 || f.Docs[0].Body == nil {
		return node{}, errorAt(pos{file: file, line: 1, col: 1}, "the file must hold one YAML document")
	}
	r := &resolver{d: d, anchors: map[string]ast.Node{}}
	ast.Walk(r, f.Docs[0].Body)
	r.checkMerges()
	if r.err != nil {
		return node{}, r.err
	}
	return node{n: f.Docs[0].Body, d: d}, nil
}

// nullTags gives every application tag written without a value (z: !now) an explicit null, which
// the parser otherwise reads as the tag of whatever follows: the next key, or a flow collection's
// next entry. Standard tags (!!str) are left alone.
func nullTags(in token.Tokens) token.Tokens {
	out := make(token.Tokens, 0, len(in))
	for i, tk := range in {
		tk.Next, tk.Prev = nil, nil
		out.Add(tk)
		if tk.Type != token.TagType || strings.HasPrefix(tk.Value, "!!") {
			continue
		}
		next := nextToken(in, i)
		if next == nil || next.Position.Line > tk.Position.Line || next.Type == token.CollectEntryType ||
			next.Type == token.MappingEndType || next.Type == token.SequenceEndType {
			p := *tk.Position
			p.Column += len(tk.Value)
			p.Offset += len(tk.Value)
			out.Add(token.New("null", "null", &p))
		}
	}
	return out
}

// joinTagged rejoins a tagged value the lexer splits at a colon inside a flow collection
// ({user_id: !ref identity:users/admin} lexes as "identity", ":", "users/admin"): a string, a
// colon and a string that touch, after an application tag, are one string.
func joinTagged(in token.Tokens) token.Tokens {
	in = slices.Clone(in)
	out := make(token.Tokens, 0, len(in))
	for i := 0; i < len(in); i++ {
		tk := in[i]
		out = append(out, tk)
		if tk.Type != token.TagType || strings.HasPrefix(tk.Value, "!!") || i+1 >= len(in) ||
			in[i+1].Type != token.StringType {
			continue
		}
		s := in[i+1]
		for i+3 < len(in) && touches(s, in[i+2]) && in[i+2].Type == token.MappingValueType &&
			touches(in[i+2], in[i+3]) && in[i+3].Type == token.StringType {
			s.Value += ":" + in[i+3].Value
			s.Origin = s.Value
			in = slices.Delete(in, i+2, i+4)
		}
	}
	return out
}

// touches reports whether b starts on a's line right where a ends.
func touches(a, b *token.Token) bool {
	return a.Position.Line == b.Position.Line && a.Position.Column+len(a.Value) == b.Position.Column
}

// nextToken returns the first token after in[i] that is not a comment, nil at the end.
func nextToken(in token.Tokens, i int) *token.Token {
	for _, tk := range in[i+1:] {
		if tk.Type != token.CommentType {
			return tk
		}
	}
	return nil
}

// resolver links every alias of a document to the node of the anchor it names: the latest
// anchor of that name finished before the alias, so an alias can never name a node it is part
// of. The first alias that names no such anchor is err.
type resolver struct {
	d       *doc
	anchors map[string]ast.Node
	merges  []*ast.MappingValueNode
	err     error
}

// fail records the first problem.
func (r *resolver) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

// checkMerges refuses a merge key (<<) whose value is not a mapping or a list of mappings.
func (r *resolver) checkMerges() {
	for _, m := range r.merges {
		for _, src := range mergeSources(node{n: m.Value, d: r.d}) {
			if _, ok := src.n.(*ast.MappingNode); !ok {
				r.fail(errorAt(r.d.posOf(m.Key.GetToken()), "<< merges a mapping or a list of mappings"))
			}
		}
	}
}

// Visit implements ast.Visitor.
func (r *resolver) Visit(n ast.Node) ast.Visitor {
	switch n := n.(type) {
	case *ast.AnchorNode:
		ast.Walk(r, n.Value)
		r.anchors[n.Name.GetToken().Value] = n.Value
		return nil
	case *ast.AliasNode:
		name := n.Value.GetToken().Value
		target, ok := r.anchors[name]
		if !ok {
			r.fail(errorAt(r.d.posOf(n.Start), "alias *%s names no anchor before it", name))
		}
		r.d.aliases[n] = target
		return nil
	case *ast.MappingValueNode:
		if _, ok := n.Key.(*ast.MergeKeyNode); ok {
			r.merges = append(r.merges, n)
		}
	}
	return r
}

// posOf returns the position of tk in d.
func (d *doc) posOf(tk *token.Token) pos {
	return pos{file: d.file, line: tk.Position.Line, col: tk.Position.Column}
}

// at returns where x starts: a tag's tag, a mapping's first key.
func (x node) at() pos {
	switch n := x.n.(type) {
	case *ast.MappingNode:
		if len(n.Values) > 0 {
			return x.d.posOf(n.Values[0].Key.GetToken())
		}
		return x.d.posOf(n.Start)
	case *ast.TagNode:
		return x.d.posOf(n.Start)
	case *ast.AnchorNode:
		return x.d.posOf(n.Start)
	case *ast.SequenceNode:
		return x.d.posOf(n.Start)
	case nil:
		return pos{file: x.d.file}
	}
	return x.d.posOf(x.n.GetToken())
}

// plain returns x with anchors and aliases resolved.
func (x node) plain() node {
	for {
		switch n := x.n.(type) {
		case *ast.AnchorNode:
			x.n = n.Value
		case *ast.AliasNode:
			x.n = x.d.aliases[n]
		default:
			return x
		}
	}
}

// tag returns x's application tag (!ref) and its value node, or "" when x has none.
func (x node) tag() (string, node) {
	if t, ok := x.plain().n.(*ast.TagNode); ok && !strings.HasPrefix(t.Start.Value, "!!") {
		return t.Start.Value, node{n: t.Value, d: x.d}.plain()
	}
	return "", x
}

// untagged returns x without a standard tag (!!str) it may carry.
func (x node) untagged() node {
	x = x.plain()
	if t, ok := x.n.(*ast.TagNode); ok && strings.HasPrefix(t.Start.Value, "!!") {
		return node{n: t.Value, d: x.d}.plain()
	}
	return x
}

// isNull reports whether x is a null.
func (x node) isNull() bool {
	_, ok := x.untagged().n.(*ast.NullNode)
	return ok || x.n == nil
}

// mapping returns the entries of a mapping, with merge keys (<<: *base) expanded; keys the
// mapping writes itself win over merged ones. ok is false when x is not a mapping.
func (x node) mapping() (entries []entry, ok bool) {
	n, ok := x.untagged().n.(*ast.MappingNode)
	if !ok {
		return nil, false
	}
	values := n.Values
	own := map[string]bool{}
	for _, v := range values {
		if _, merge := v.Key.(*ast.MergeKeyNode); !merge {
			own[keyText(v.Key)] = true
		}
	}
	seen := map[string]bool{}
	for _, v := range values {
		val := node{n: v.Value, d: x.d}
		if _, merge := v.Key.(*ast.MergeKeyNode); merge {
			for _, src := range mergeSources(val) {
				merged, _ := src.mapping()
				for _, e := range merged {
					if !own[e.key] && !seen[e.key] {
						seen[e.key] = true
						entries = append(entries, e)
					}
				}
			}
			continue
		}
		entries = append(entries, entry{key: keyText(v.Key), at: x.d.posOf(v.Key.GetToken()), val: val})
	}
	return entries, true
}

// mergeSources returns the mappings a merge key names: one alias or a sequence of them.
func mergeSources(x node) []node {
	x = x.plain()
	if s, ok := x.n.(*ast.SequenceNode); ok {
		out := make([]node, 0, len(s.Values))
		for _, v := range s.Values {
			out = append(out, node{n: v, d: x.d}.plain())
		}
		return out
	}
	return []node{x}
}

// keyText returns a mapping key's text.
func keyText(k ast.MapKeyNode) string {
	if s, ok := k.(ast.ScalarNode); ok {
		if v, ok := s.GetValue().(string); ok {
			return v
		}
	}
	return k.GetToken().Value
}

// sequence returns the items of a sequence; ok is false when x is not one.
func (x node) sequence() ([]node, bool) {
	s, ok := x.untagged().n.(*ast.SequenceNode)
	if !ok {
		return nil, false
	}
	out := make([]node, len(s.Values))
	for i, v := range s.Values {
		out[i] = node{n: v, d: x.d}
	}
	return out, true
}

// scalar returns the text of a scalar; ok is false for a collection, a null or a tagged value.
func (x node) scalar() (string, bool) {
	switch n := x.untagged().n.(type) {
	case *ast.StringNode:
		return n.Value, true
	case *ast.LiteralNode:
		return n.Value.Value, true
	case *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode:
		return n.GetToken().Value, true
	}
	return "", false
}
