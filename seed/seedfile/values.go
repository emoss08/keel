package seedfile

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/emoss08/keel/seed"
	"github.com/goccy/go-yaml/ast"
)

// compiler turns a row's values into expressions.
type compiler struct {
	l    *loader
	f    *seedFile
	r    *row
	col  string
	path string
	gen  *genState
}

// genState collects the counters a generated row's template uses, so each use can step by the
// number of uses per row.
type genState struct {
	seqs map[string][]*seqExpr
}

// value compiles the value x of the compiler's column (or of a part of it).
func (c *compiler) value(x node) expr {
	x = c.l.include(x)
	if tag, arg := x.tag(); tag != "" {
		return c.tagged(x.at(), tag, arg)
	}
	top := c.col
	c.col = ""
	defer func() { c.col = top }()
	path := c.path
	defer func() { c.path = path }()
	if entries, ok := x.mapping(); ok {
		o := &objectExpr{keys: make([][]byte, 0, len(entries)), vals: make([]expr, 0, len(entries))}
		for _, e := range entries {
			c.path = path + "." + e.key
			o.keys = append(o.keys, append(appendString(nil, e.key), ':'))
			o.vals = append(o.vals, c.value(e.val))
		}
		return o
	}
	if items, ok := x.sequence(); ok {
		a := make(arrayExpr, 0, len(items))
		for i, it := range items {
			c.path = path + "[" + strconv.Itoa(i) + "]"
			a = append(a, c.value(it))
		}
		return a
	}
	lit := c.scalar(x)
	if top != "" && c.r.block.info != nil {
		c.checkEnum(x.at(), top, lit)
	}
	return lit
}

// scalar encodes a YAML scalar as JSON.
func (c *compiler) scalar(x node) litExpr {
	switch n := x.untagged().n.(type) {
	case nil, *ast.NullNode:
		return jsonNull
	case *ast.BoolNode:
		return litExpr(strconv.FormatBool(n.Value))
	case *ast.IntegerNode:
		switch v := n.Value.(type) {
		case int64:
			return litExpr(strconv.FormatInt(v, 10))
		case uint64:
			return litExpr(strconv.FormatUint(v, 10))
		}
	case *ast.FloatNode:
		if t := n.GetToken().Value; json.Valid([]byte(t)) {
			return litExpr(t)
		}
		return litExpr(strconv.FormatFloat(n.Value, 'g', -1, 64))
	case *ast.StringNode:
		return stringLit(n.Value)
	case *ast.LiteralNode:
		return stringLit(n.Value.Value)
	}
	c.l.ps.add(x.at(), "%s cannot be written to a column", strings.TrimSpace(x.untagged().n.String()))
	return jsonNull
}

// checkEnum refuses a literal outside the column's enum values.
func (c *compiler) checkEnum(at pos, col string, lit litExpr) {
	mc := c.r.block.info.columns[col]
	if mc == nil || len(mc.Enum) == 0 || bytes.Equal(lit, jsonNull) {
		return
	}
	if v := jsonText(lit); !slices.Contains(mc.Enum, v) {
		c.l.ps.add(at, "%s.%s: %q is not one of %s", c.r.block.table, col, v, strings.Join(mc.Enum, ", "))
	}
}

// fixtureOnly lists the tags reference and once seeds may not use: their values differ between
// machines (an environment variable) or are secrets no shipped seed should carry (a password).
var fixtureOnly = map[string]bool{"!hash": true, "!env": true}

// tagged compiles a tagged value.
func (c *compiler) tagged(at pos, tag string, x node) expr {
	if fixtureOnly[tag] && c.f.kind != seed.Fixture {
		c.l.ps.add(at, "%s is only for fixtures", tag)
		return jsonNull
	}
	arg, ok := x.scalar()
	arg = strings.TrimSpace(arg)
	switch tag {
	case "!now":
		if !x.isNull() {
			c.l.ps.add(at, "!now takes no value")
		}
		return &timeExpr{run: true}
	}
	if !ok || arg == "" {
		c.l.ps.add(at, "%s takes a value", tag)
		return jsonNull
	}
	switch tag {
	case "!ref":
		return c.ref(at, arg)
	case "!lookup":
		return c.lookup(at, arg)
	case "!hash":
		return c.hash(at, arg)
	case "!date":
		e, ok := parseDate(arg)
		if !ok {
			c.l.ps.add(at, "!date takes an RFC 3339 time or YYYY-MM-DD, not %q", arg)
			return jsonNull
		}
		return e
	case "!ago", "!in":
		d, ok := parseDuration(arg)
		if !ok {
			c.l.ps.add(at, "%s takes a duration such as 90m, 36h, 7d or 2w, not %q", tag, arg)
			return jsonNull
		}
		if tag == "!ago" {
			d = -d
		}
		return &timeExpr{run: true, offset: d}
	case "!env":
		return &envExpr{at: at, name: arg}
	case "!json":
		return c.jsonFile(at, x, arg)
	case "!csv":
		c.l.ps.add(at, "!csv gives a block's rows (rows: !csv <file>), not a value")
		return jsonNull
	case "!seq":
		return c.seq(at, arg)
	case "!fake":
		return c.fake(at, arg)
	case "!pick":
		return c.pick(at, arg)
	}
	c.l.ps.add(at, "unknown tag %s (!ref, !lookup, !hash, !now, !date, !ago, !in, !env, !csv, !json, "+
		"!include, !seq, !fake, !pick)", tag)
	return jsonNull
}

// ref compiles !ref [database:]table/key, linked once every file is parsed.
func (c *compiler) ref(at pos, arg string) expr {
	k, ok := parseKeyRef(arg)
	if !ok {
		c.l.ps.add(at, "!ref takes [database:]table/key, not %q", arg)
		return jsonNull
	}
	e := &refExpr{at: at}
	c.l.refs = append(c.l.refs, &pendingRef{e: e, ref: k, from: c.r, fromCol: c.col, iter: c.r.iter,
		what: "!ref " + arg})
	return e
}

// lookup compiles !lookup table column=value.
func (c *compiler) lookup(at pos, arg string) expr {
	tbl, cond, _ := strings.Cut(arg, " ")
	col, val, ok := strings.Cut(strings.TrimSpace(cond), "=")
	col = strings.TrimSpace(col)
	if !ok || tbl == "" || col == "" {
		c.l.ps.add(at, "!lookup takes <table> <column>=<value>, not %q", arg)
		return jsonNull
	}
	var target *table
	if c.l.tables != nil {
		if target = c.l.tables[tbl]; target == nil {
			c.l.ps.add(at, "!lookup: unknown table %s", tbl)
			return jsonNull
		}
		if target.columns[col] == nil {
			c.l.ps.add(at, "!lookup: unknown column %s.%s", tbl, col)
			return jsonNull
		}
	}
	key := lookupKey{table: tbl, match: col, result: refColumn(c.r.block.info, c.col, tbl, target)}
	val = strings.TrimSpace(val)
	if c.f.lookups[key] == nil {
		c.f.lookups[key] = map[string]pos{}
	}
	if _, ok := c.f.lookups[key][val]; !ok {
		c.f.lookups[key][val] = at
	}
	return &lookupExpr{at: at, key: key, value: val}
}

// hash compiles !hash argon2id <text>.
func (c *compiler) hash(at pos, arg string) expr {
	alg, text, _ := strings.Cut(arg, " ")
	text = strings.TrimSpace(text)
	switch {
	case alg != "argon2id":
		c.l.ps.add(at, "!hash supports argon2id, not %q", alg)
		return jsonNull
	case text == "":
		c.l.ps.add(at, "!hash argon2id takes the text to hash")
		return jsonNull
	}
	return newHashExpr(c.f.name, c.r.ident+"."+c.path, text, c.gen != nil)
}

// jsonFile compiles !json <file>: the file's JSON as the value.
func (c *compiler) jsonFile(at pos, x node, rel string) expr {
	_, data, err := x.d.src.read(at, x.d.path, rel)
	if err != nil {
		c.l.ps.addErr(err)
		return jsonNull
	}
	if line, col, bad := jsonInvalid(data); bad {
		c.l.ps.add(at, "%s is not valid JSON (line %d, column %d)", rel, line, col)
		return jsonNull
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, data); err != nil {
		c.l.ps.add(at, "%s is not valid JSON", rel)
		return jsonNull
	}
	return litExpr(buf.Bytes())
}

// seq compiles !seq <name> [start]: the counter's next value; start (default 1) sets where it
// begins when the seed first uses it.
func (c *compiler) seq(at pos, arg string) expr {
	fields := strings.Fields(arg)
	start := int64(1)
	if len(fields) > 2 {
		c.l.ps.add(at, "!seq takes a name and an optional start, not %q", arg)
		return jsonNull
	}
	if len(fields) == 2 {
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			c.l.ps.add(at, "!seq %s: start %q is not an integer", fields[0], fields[1])
			return jsonNull
		}
		start = n
	}
	cur, ok := c.f.seq[fields[0]]
	if !ok {
		cur = start
	}
	c.f.seq[fields[0]] = cur + 1
	e := &seqExpr{start: cur}
	if c.gen != nil {
		c.gen.seqs[fields[0]] = append(c.gen.seqs[fields[0]], e)
	}
	return e
}

// fake compiles !fake <kind> or !fake int <min> <max>.
func (c *compiler) fake(at pos, arg string) expr {
	fields := strings.Fields(arg)
	e := &fakeExpr{seed: c.f.name + "\x00" + c.r.ident + "\x00" + c.path, generated: c.gen != nil}
	if fields[0] == "int" {
		var err1, err2 error
		if len(fields) == 3 {
			e.min, err1 = strconv.ParseInt(fields[1], 10, 64)
			e.max, err2 = strconv.ParseInt(fields[2], 10, 64)
		}
		if len(fields) != 3 || err1 != nil || err2 != nil || e.min > e.max || e.max-e.min+1 <= 0 {
			c.l.ps.add(at, "!fake int takes <min> <max>, not %q", arg)
			return jsonNull
		}
		e.isInt = true
		return e
	}
	kind, ok := fakeKinds[fields[0]]
	if !ok || len(fields) != 1 {
		names := make([]string, 0, len(fakeKinds)+1)
		for k := range fakeKinds {
			names = append(names, k)
		}
		slices.Sort(names)
		c.l.ps.add(at, "unknown !fake kind %q (%s, int <min> <max>)", arg, strings.Join(names, ", "))
		return jsonNull
	}
	e.kind = kind
	return e
}

// pick compiles !pick <table>/*, filled once every file is parsed.
func (c *compiler) pick(at pos, arg string) expr {
	tbl, ok := strings.CutSuffix(arg, "/*")
	if !ok || tbl == "" || strings.ContainsAny(tbl, "/: ") {
		c.l.ps.add(at, "!pick takes <table>/*, not %q", arg)
		return jsonNull
	}
	e := &pickExpr{seed: c.f.name + "\x00" + c.r.ident + "\x00" + c.path, generated: c.gen != nil}
	c.l.picks = append(c.l.picks, &pendingPick{e: e, at: at, table: tbl, from: c.r, col: c.col})
	return e
}
