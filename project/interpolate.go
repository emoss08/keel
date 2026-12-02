package project

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// lookup returns the value of an environment variable and whether it is set.
type lookup func(name string) (string, bool)

// interpolate expands ${NAME} and ${NAME:-default} in v from env and turns $$ into $. A $ before
// anything else stays as it is, so SQL's $1 needs no escaping, but a dollar quote is written $$$$.
// ${NAME:-default} takes the default when NAME is unset or empty; the default is literal text, so
// a ${ inside it, a nested reference, is a problem. An unset NAME without a default
// is a problem at v; so is a malformed reference.
func interpolate(ps *problems, v value, env lookup) (string, bool) {
	s := v.text
	if !strings.Contains(s, "$") {
		return s, true
	}
	var b strings.Builder
	ok := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '$' || i+1 == len(s) {
			b.WriteByte(c)
			continue
		}
		switch s[i+1] {
		case '$':
			b.WriteByte('$')
			i++
		case '{':
			end := strings.IndexByte(s[i+2:], '}')
			if end < 0 {
				ps.add(v.pos, "an unclosed ${ at character %d: close it with }, or write $$ for a literal $", i+1)
				return "", false
			}
			ref := s[i+2 : i+2+end]
			i += 2 + end
			name, def, hasDef := strings.Cut(ref, ":-")
			if strings.Contains(def, "${") {
				ps.add(v.pos, "${%s}: a default is literal text, without ${", ref)
				ok = false
				continue
			}
			if !validName(name) {
				ps.add(v.pos, "${%s}: %q is not a variable name (letters, digits and _, not starting with a digit)", ref, name)
				ok = false
				continue
			}
			val, set := env(name)
			switch {
			case set && (val != "" || !hasDef):
				b.WriteString(val)
			case hasDef:
				b.WriteString(def)
			default:
				ps.add(v.pos, "${%s} is not set: set it, add it to the database's envFile, or give a default with ${%s:-default}", name, name)
				ok = false
			}
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), ok
}

// validName reports whether name is an environment variable name.
func validName(name string) bool {
	if name == "" || name[0] >= '0' && name[0] <= '9' {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if c != '_' && !('a' <= c && c <= 'z') && !('A' <= c && c <= 'Z') && !('0' <= c && c <= '9') {
			return false
		}
	}
	return true
}

// readEnvFile reads a dotenv file: KEY=VALUE lines, optionally starting with export, values
// optionally in single or double quotes, blank lines and lines starting with # ignored, and a
// " #" comment after an unquoted value. A file that does not exist reads as empty. Every
// malformed line is reported at once; no value appears in a problem.
func readEnvFile(path, shown string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("project: read %s: %w", shown, err)
	}
	out := map[string]string{}
	var errs []error
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for line := 1; sc.Scan(); line++ {
		text := strings.TrimSpace(sc.Text())
		if line == 1 {
			text = strings.TrimPrefix(text, "\ufeff")
		}
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		text = strings.TrimPrefix(text, "export ")
		key, val, ok := strings.Cut(text, "=")
		key = strings.TrimSpace(key)
		if !ok || !validName(key) {
			errs = append(errs, fmt.Errorf("project: %s:%d: expected NAME=value", shown, line))
			continue
		}
		v, err := envValue(strings.TrimSpace(val))
		if err != nil {
			errs = append(errs, fmt.Errorf("project: %s:%d: %s: %w", shown, line, key, err))
			continue
		}
		out[key] = v
	}
	if err := sc.Err(); err != nil {
		errs = append(errs, fmt.Errorf("project: read %s: %w", shown, err))
	}
	return out, errors.Join(errs...)
}

// envValue unquotes a dotenv value. Double quotes understand \n, \t, \" and \\; single quotes
// keep everything.
func envValue(v string) (string, error) {
	if v == "" {
		return "", nil
	}
	switch q := v[0]; q {
	case '\'', '"':
		end := closingQuote(v, q)
		if end < 0 {
			return "", errors.New("unclosed quote")
		}
		if rest := strings.TrimSpace(v[end+1:]); rest != "" && !strings.HasPrefix(rest, "#") {
			return "", errors.New("text after the closing quote")
		}
		if q == '\'' {
			return v[1:end], nil
		}
		return strings.NewReplacer(`\n`, "\n", `\t`, "\t", `\"`, `"`, `\\`, `\`).Replace(v[1:end]), nil
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = strings.TrimSpace(v[:i])
	}
	return v, nil
}

// closingQuote returns the index of the quote q closing v, skipping backslash escapes inside
// double quotes, or -1.
func closingQuote(v string, q byte) int {
	for i := 1; i < len(v); i++ {
		switch {
		case q == '"' && v[i] == '\\':
			i++
		case v[i] == q:
			return i
		}
	}
	return -1
}
