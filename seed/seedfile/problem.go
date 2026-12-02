package seedfile

import (
	"cmp"
	"errors"
	"fmt"
	"strconv"
)

// pos is a place in a seed file or a file it includes, as messages name it.
type pos struct {
	file      string
	line, col int
}

// String returns file:line:col, or the file alone when the place within it is unknown.
func (p pos) String() string {
	if p.line == 0 {
		return p.file
	}
	return p.file + ":" + strconv.Itoa(p.line) + ":" + strconv.Itoa(p.col)
}

// errorAt returns a problem at p.
func errorAt(p pos, format string, args ...any) error {
	return fmt.Errorf("seedfile: %s: %s", p, fmt.Sprintf(format, args...))
}

// problems collects every problem found, so Load reports them all at once, each once.
type problems struct {
	errs []error
	seen map[string]bool
}

// add records a problem at p.
func (ps *problems) add(p pos, format string, args ...any) {
	ps.addErr(errorAt(p, format, args...))
}

// addErr records err, which already names its place, unless the same problem is recorded.
func (ps *problems) addErr(err error) {
	if ps.seen == nil {
		ps.seen = map[string]bool{}
	}
	if msg := err.Error(); !ps.seen[msg] {
		ps.seen[msg] = true
		ps.errs = append(ps.errs, err)
	}
}

// err joins the problems, nil when there are none.
func (ps *problems) err() error { return errors.Join(ps.errs...) }

// comparePos orders positions by file, line and column.
func comparePos(a, b pos) int {
	return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.col, b.col))
}
