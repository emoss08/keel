package seedfile

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

// expr is a value a seed writes: known when the file is loaded (a literal, a derived ID), or
// computed when the seed runs (the time, a looked-up ID, a tenant's value, a generated row's
// fake data). appendJSON appends its JSON encoding, the form jsonb_to_recordset casts into the
// column's type.
type expr interface {
	appendJSON(b []byte, ev *eval) ([]byte, error)
}

// eval is what a run knows when it computes values: the run's instant, the tenant being seeded,
// the index of a generated row, the column the value is for and the looked-up rows.
type eval struct {
	now     time.Time
	tenant  *seed.Tenant
	index   int
	column  *catColumn
	lookups map[lookupKey]map[string][]byte
}

// litExpr is a value known at load, already encoded.
type litExpr []byte

func (e litExpr) appendJSON(b []byte, _ *eval) ([]byte, error) { return append(b, e...), nil }

// jsonNull is the null literal.
var jsonNull = litExpr("null")

// stringLit returns the literal string s.
func stringLit(s string) litExpr { return litExpr(appendString(nil, s)) }

// arrayExpr is a JSON array of values.
type arrayExpr []expr

func (e arrayExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	col := ev.column
	ev.column = nil
	defer func() { ev.column = col }()
	b = append(b, '[')
	for i, item := range e {
		if i > 0 {
			b = append(b, ',')
		}
		var err error
		if b, err = item.appendJSON(b, ev); err != nil {
			return nil, err
		}
	}
	return append(b, ']'), nil
}

// objectExpr is a JSON object; keys hold each key encoded, with its colon.
type objectExpr struct {
	keys [][]byte
	vals []expr
}

func (e *objectExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	col := ev.column
	ev.column = nil
	defer func() { ev.column = col }()
	b = append(b, '{')
	for i, v := range e.vals {
		if i > 0 {
			b = append(b, ',')
		}
		b = append(b, e.keys[i]...)
		var err error
		if b, err = v.appendJSON(b, ev); err != nil {
			return nil, err
		}
	}
	return append(b, '}'), nil
}

// idExpr is a row's derived ID: keel.DerivedID(prefix, ident), or a UUIDv8 for uuid columns.
// ident is base, then for a generated row its key (or "#<index>" without one), then suffix (a
// generated row's "@<iteration>"), extended with the tenant's values for a PerTenant seed's row
// (tenantIdent).
type idExpr struct {
	prefix    string
	base      string
	suffix    string
	uuid      bool
	perTenant bool
	generated bool
	key       expr
}

func (e *idExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	ident := e.base
	if e.generated {
		if e.key == nil {
			ident += "#" + strconv.Itoa(ev.index)
		} else {
			k, err := textOf(e.key, ev)
			if err != nil {
				return nil, err
			}
			ident += k
		}
		ident += e.suffix
	}
	if e.perTenant {
		ident = tenantIdent(ident, ev.tenant.Values)
	}
	return appendString(b, deriveID(e.prefix, ident, e.uuid)), nil
}

// static returns the ID when nothing about it waits for the run.
func (e *idExpr) static() (string, bool) {
	if e.perTenant || e.generated {
		return "", false
	}
	return deriveID(e.prefix, e.base, e.uuid), true
}

// deriveID returns the ID derived from ident: keel.DerivedID, or a UUIDv8 made of
// sha256(prefix + ident) for a uuid column.
func deriveID(prefix, ident string, uuid bool) string {
	if !uuid {
		return keel.DerivedID(prefix, ident)
	}
	sum := sha256.Sum256([]byte(prefix + ident))
	u := sum[:16]
	u[6] = u[6]&0x0f | 0x80
	u[8] = u[8]&0x3f | 0x80
	h := hex.EncodeToString(u)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// tenantExpr is the seeded tenant's value of a tenant column, by its index in Tenants.Columns.
type tenantExpr int

func (e tenantExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	return appendString(b, ev.tenant.Values[e]), nil
}

// refExpr names another row's column (!ref, a tenant root's column, a parent's ID). Load links
// it to the column's expression, to which it defers. scope is set on a ref from a row of one
// tenant to a perTenant seed's row: the tenant's root row's values of the tenant columns, which
// the linked expression is evaluated with (scopedExpr).
type refExpr struct {
	at    pos
	to    *row
	col   string
	link  expr
	scope []*refExpr
}

func (e *refExpr) appendJSON(b []byte, ev *eval) ([]byte, error) { return e.link.appendJSON(b, ev) }

// envExpr is an environment variable's value, read when the seed runs.
type envExpr struct {
	at   pos
	name string
}

func (e *envExpr) appendJSON(b []byte, _ *eval) ([]byte, error) {
	v, ok := os.LookupEnv(e.name)
	if !ok {
		return nil, errorAt(e.at, "environment variable %s is not set", e.name)
	}
	return appendString(b, v), nil
}

// textOf returns e's value as text: a string's contents or a number's digits.
func textOf(e expr, ev *eval) (string, error) {
	col := ev.column
	ev.column = nil
	b, err := e.appendJSON(nil, ev)
	ev.column = col
	if err != nil {
		return "", err
	}
	return jsonText(b), nil
}

// jsonText returns the text of an encoded JSON scalar: a string's contents, else the encoding.
func jsonText(b []byte) string {
	var s string
	if len(b) > 0 && b[0] == '"' && json.Unmarshal(b, &s) == nil {
		return s
	}
	return string(b)
}

// staticJSON returns e's encoding when it is known at load.
func staticJSON(e expr) ([]byte, bool) {
	switch v := e.(type) {
	case litExpr:
		return v, true
	case *idExpr:
		if id, ok := v.static(); ok {
			return appendString(nil, id), true
		}
	case *refExpr:
		if v.link != nil {
			return staticJSON(v.link)
		}
	case *scopedExpr:
		return v.static()
	}
	return nil, false
}

// appendString appends s as a JSON string. Invalid UTF-8 becomes U+FFFD.
func appendString(b []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	b = append(b, '"')
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			switch {
			case c == '"' || c == '\\':
				b = append(b, '\\', c)
			case c == '\n':
				b = append(b, '\\', 'n')
			case c == '\r':
				b = append(b, '\\', 'r')
			case c == '\t':
				b = append(b, '\\', 't')
			case c < 0x20:
				b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			default:
				b = append(b, c)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			b = append(b, `�`...)
		} else {
			b = append(b, s[i:i+size]...)
		}
		i += size
	}
	return append(b, '"')
}
