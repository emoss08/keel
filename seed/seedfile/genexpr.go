package seedfile

import "strconv"

// seqExpr is !seq <name> [start]: a counter that runs through a seed's rows in file order, so a
// row's value never depends on anything but the file. A generated row's value is
// start + index*stride, where stride is how often its template uses the counter.
type seqExpr struct {
	start, stride int64
}

func (e seqExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	return strconv.AppendInt(b, e.start+int64(ev.index)*e.stride, 10), nil
}

// pickExpr is !pick <table>/*: one of the IDs of the rows declared in table, chosen from the
// seed's name, the row's path and the column (and a generated row's index).
type pickExpr struct {
	seed      string
	from      []expr
	generated bool
}

func (e *pickExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	index := 0
	if e.generated {
		index = ev.index
	}
	return e.from[seededRand(e.seed, index).IntN(len(e.from))].appendJSON(b, ev)
}

// lookupKey is one batched lookup: the rows of table whose column match is one of the values,
// read as their column result ("" for the table's primary key).
type lookupKey struct {
	table, match, result string
}

// lookupExpr is !lookup <table> <column>=<value>: the ID of an existing row no seed declares,
// read with every other lookup of its key in one query per run.
type lookupExpr struct {
	at    pos
	key   lookupKey
	value string
}

func (e *lookupExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	v, ok := ev.lookups[e.key][e.value]
	if !ok {
		return nil, errorAt(e.at, "no %s row has %s = %q", e.key.table, e.key.match, e.value)
	}
	return append(b, v...), nil
}
