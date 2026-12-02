package seedfile

import (
	"github.com/emoss08/keel/seed"
)

// syncMode is how a table block's rows meet the rows already there.
type syncMode uint8

const (
	// syncInsert inserts the rows; a row whose key exists is an error.
	syncInsert syncMode = iota + 1
	// syncUpsert inserts the rows and updates those whose key exists.
	syncUpsert
	// syncOwn upserts the rows and deletes the rows the seed wrote before and no longer lists.
	syncOwn
)

// syncModes names the sync modes as files write them.
var syncModes = map[string]syncMode{"insert": syncInsert, "upsert": syncUpsert, "own": syncOwn}

// seedFile is one seed file, parsed.
type seedFile struct {
	name        string
	path        string
	at          pos
	src         *source
	fixtureDir  bool
	kind        seed.Kind
	description string
	perTenant   bool
	after       []named
	blocks      []*block
	lookups     map[lookupKey]map[string]pos
	deps        []dep
	seq         map[string]int64
	seed        *seed.Seed
}

// named is a name written in a file, with where.
type named struct {
	name string
	at   pos
}

// dep is a reason one seed runs after another: a ref, a tenant, a pick or an after entry.
type dep struct {
	to   *seedFile
	at   pos
	what string
}

// block is one table block of a seed file, or the child rows of a block's rows.
type block struct {
	file     *seedFile
	at       pos
	table    string
	info     *table
	sync     syncMode
	on       []string
	onAt     pos
	parent   *block
	via      string
	childKey string
	rows     []*row
	gen      int
	deps     []*block
	index    int
}

// row is one row a block writes; a generated block's rows are its templates, one per forEach
// iteration.
type row struct {
	block *block
	at    pos
	key   string
	label string
	ident string
	iter  string
	// tenant is the tenant root row the row belongs to (its own, its block's or file's, its forEach
	// iteration's, or its parent's); nil for a row of no tenant and for a perTenant seed's rows.
	tenant *named
	cells  []*cell
	// keyExpr and genBase are a generated row template's key and the start of its rows' identity.
	keyExpr expr
	genBase string
}

// cell is one column a row writes.
type cell struct {
	col string
	at  pos
	e   expr
}

// get returns the row's cell of col, nil when the row does not write it.
func (r *row) get(col string) *cell {
	for _, c := range r.cells {
		if c.col == col {
			return c
		}
	}
	return nil
}
