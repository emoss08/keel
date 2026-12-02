package seedfile

import (
	"strings"
)

// loader is the state of one Load: the files parsed so far, the keys they declare and the refs
// that wait for every file to be parsed.
type loader struct {
	cfg    Config
	tables map[string]*table
	ps     problems
	files  []*seedFile
	byName map[string]*seedFile
	keys   map[string]*row
	refs   []*pendingRef
	picks  []*pendingPick
}

// keyRef is a row named in a file: [database:]table/key.
type keyRef struct {
	db, table, key string
}

// String returns the ref as files write it.
func (k keyRef) String() string {
	s := k.table + "/" + k.key
	if k.db != "" {
		return k.db + ":" + s
	}
	return s
}

// parseKeyRef reads [database:]table/key.
func parseKeyRef(s string) (keyRef, bool) {
	var k keyRef
	db, rest, qualified := strings.Cut(s, ":")
	if qualified {
		k.db, s = db, rest
	}
	table, key, ok := strings.Cut(s, "/")
	k.table, k.key = table, key
	return k, ok && table != "" && key != "" && (!qualified || db != "") &&
		!strings.ContainsAny(s, " \t:")
}

// pendingRef is a refExpr Load links once every file is parsed.
type pendingRef struct {
	e       *refExpr
	ref     keyRef
	from    *row
	fromCol string
	toCol   string
	iter    string
	tenant  bool
	what    string
}

// pendingPick is a pickExpr Load fills once every file is parsed.
type pendingPick struct {
	e     *pickExpr
	at    pos
	table string
	from  *row
	col   string
}

// declare records the key of r, refusing a key declared twice.
func (l *loader) declare(r *row) {
	name := r.block.table + "/" + r.key
	if prev, ok := l.keys[name]; ok {
		l.ps.add(r.at, "key %s is already declared at %s", name, prev.at)
		return
	}
	l.keys[name] = r
}
