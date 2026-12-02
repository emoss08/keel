package seedfile

import (
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/emoss08/keel"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// quotedInput matches the quoted input a Postgres data exception repeats in its message.
var quotedInput = regexp.MustCompile(`"(?:[^"]|"")*"`)

// carriesSecret reports whether e's value is a secret (an !env value or a !hash), or holds or
// names one, so that no error may repeat it.
func carriesSecret(e expr) bool {
	switch v := e.(type) {
	case *envExpr, *hashExpr:
		return true
	case arrayExpr:
		for _, item := range v {
			if carriesSecret(item) {
				return true
			}
		}
	case *objectExpr:
		for _, item := range v.vals {
			if carriesSecret(item) {
				return true
			}
		}
	case *refExpr:
		return v.link != nil && carriesSecret(v.link)
	case *scopedExpr:
		return carriesSecret(v.e)
	case *pickExpr:
		for _, item := range v.from {
			if carriesSecret(item) {
				return true
			}
		}
	}
	return false
}

// secretColumns returns the columns whose values in rows are secrets, each once, in row order.
func secretColumns(rows []*row) []string {
	var out []string
	for _, r := range rows {
		for _, c := range r.cells {
			if !slices.Contains(out, c.col) && carriesSecret(c.e) {
				out = append(out, c.col)
			}
		}
	}
	return out
}

// redact returns a statement's error without the values it was given: the Postgres error keeps
// its SQLSTATE, constraint, table and column, loses its detail, hint and context, and a data
// exception's (class 22) message loses the input it quotes. A constraint violation stays a
// *keel.ConstraintError over the redacted Postgres error. Any other error is returned as it is.
func redact(err error) error {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	if !ok {
		return err
	}
	safe := *pe
	safe.Detail, safe.Hint, safe.Where, safe.InternalQuery = "", "", "", ""
	if strings.HasPrefix(pe.Code, "22") {
		safe.Message = quotedInput.ReplaceAllString(pe.Message, `"[redacted]"`)
	}
	if ce, ok := errors.AsType[*keel.ConstraintError](err); ok {
		c := *ce
		c.Err = &safe
		return &c
	}
	return &safe
}

// contractError describes a payload's failure to match its contract by where and which keyword
// failed, never by the value, which may be a secret: one "- at '<path>': <keyword>" line per
// failing keyword.
func contractError(err error) error {
	ve, ok := errors.AsType[*jsonschema.ValidationError](err)
	if !ok {
		return err
	}
	var b strings.Builder
	b.WriteString("jsonschema validation failed with '" + ve.SchemaURL + "'")
	var walk func(v *jsonschema.ValidationError)
	walk = func(v *jsonschema.ValidationError) {
		if len(v.Causes) == 0 {
			b.WriteString("\n- at '/" + strings.Join(v.InstanceLocation, "/") + "': " +
				strings.Join(v.ErrorKind.KeywordPath(), "/"))
			return
		}
		for _, c := range v.Causes {
			walk(c)
		}
	}
	walk(ve)
	return errors.New(b.String())
}
