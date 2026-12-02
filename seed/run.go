package seed

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/emoss08/keel"
)

// ErrUndeclaredInput is returned when a seed reads a file it did not declare in Inputs. Reading only
// declared files keeps the fingerprint honest: every file that shapes the data is hashed.
var ErrUndeclaredInput = errors.New("seed: file is not a declared input")

// Run is what a seed's Run function works with: the database, the tenant, the environment, its
// inputs, a deterministic random source and the row counters. A Run belongs to one run of one seed
// (one tenant, or one batch of tenants, of a PerTenant seed); its Rand is not safe for concurrent
// use, its counters are.
type Run struct {
	// DB is the database being seeded. Use it with the context Run receives, which carries the
	// seed's transaction.
	DB *keel.DB
	// Seed is the seed being run.
	Seed *Seed
	// Tenant is the tenant being seeded by a PerTenant seed's Run; zero otherwise, and for
	// RunTenants, which receives its tenants as an argument.
	Tenant Tenant
	// Environment is the environment of the run: Options.Environment, or the one recorded on the
	// database when the options name none.
	Environment Env

	prep     *prepared
	values   *values
	rows     atomic.Int64
	inserted atomic.Int64
	updated  atomic.Int64
	deleted  atomic.Int64
	created  atomic.Bool
	rnd      *rand.Rand
	limit    int
	batch    []Tenant

	mu        sync.Mutex
	changes   []Change
	truncated bool
}

// Change is one row a seed inserted, updated or deleted, reported through Run.Change for plan
// diffs and the Report.
type Change struct {
	// Table is the table the row is in.
	Table string
	// Action is "insert", "update" or "delete".
	Action string
	// Key is the row's key as the seed names it (a data seed's table/key), or its primary key as
	// text.
	Key string
	// Columns are, for an update, the columns whose values changed.
	Columns []string
}

// Change actions.
const (
	ActionInsert = "insert"
	ActionUpdate = "update"
	ActionDelete = "delete"
)

// Rand returns the run's random source: a PCG generator seeded from the seed's name and fingerprint,
// and the tenant's key for a PerTenant seed, so generated data is the same on every machine until
// the seed changes.
func (r *Run) Rand() *rand.Rand {
	if r.rnd == nil {
		h := sha256.New()
		writeField(h, r.Seed.Name)
		writeField(h, r.prep.fingerprint)
		writeField(h, r.Tenant.Key)
		sum := h.Sum(nil)
		r.rnd = rand.New(rand.NewPCG(binary.LittleEndian.Uint64(sum[:8]), binary.LittleEndian.Uint64(sum[8:16])))
	}
	return r.rnd
}

// Count adds n to the rows the seed reports. Feed it the results of Copy, CreateOrSkip and the like.
// It is safe for concurrent use. A seed that knows what each row was, inserted, updated or
// deleted, reports through Changed instead.
func (r *Run) Count(n int64) { r.rows.Add(n) }

// Changed adds to the rows the seed inserted, updated and deleted, and their sum to Rows. A seed
// whose second run changes nothing reports zeros, which keeltest.Idempotent checks. It is safe for
// concurrent use.
func (r *Run) Changed(inserted, updated, deleted int64) {
	r.inserted.Add(inserted)
	r.updated.Add(updated)
	r.deleted.Add(deleted)
	r.rows.Add(inserted + updated + deleted)
}

// TenantsCreated reports that the run inserted tenants (rows Options.Tenants lists), so Apply
// gives them the PerTenant seeds once the seed commits. Only a seed that declares CreatesTenants
// may call it; a run of another seed that does fails. It is safe for concurrent use.
func (r *Run) TenantsCreated() { r.created.Store(true) }

// Change records one changed row for the Report and plan diffs, keeping the first
// Options.ChangeLimit of the seed's run. It records only what to show; report the counts with
// Changed. It is safe for concurrent use.
func (r *Run) Change(c Change) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.changes) >= r.limit {
		r.truncated = true
		return
	}
	r.changes = append(r.changes, c)
}

// Rows returns the rows counted so far.
func (r *Run) Rows() int64 { return r.rows.Load() }

// Inputs returns the paths of the seed's input files, with glob patterns expanded, sorted.
func (r *Run) Inputs() []string { return slices.Sorted(maps.Keys(r.prep.files)) }

// Open opens one of the seed's input files, for a format the readers do not cover.
func (r *Run) Open(path string) (fs.File, error) {
	fsys, err := r.input(path)
	if err != nil {
		return nil, err
	}
	f, err := fsys.Open(path)
	if err != nil {
		return nil, fmt.Errorf("seed: %s: %w", r.Seed.Name, err)
	}
	return f, nil
}

// ReadFile reads one of the seed's input files.
func (r *Run) ReadFile(path string) ([]byte, error) {
	fsys, err := r.input(path)
	if err != nil {
		return nil, err
	}
	b, err := fs.ReadFile(fsys, path)
	if err != nil {
		return nil, fmt.Errorf("seed: %s: %w", r.Seed.Name, err)
	}
	return b, nil
}

func (r *Run) input(path string) (fs.FS, error) {
	fsys, ok := r.prep.files[path]
	if !ok {
		return nil, fmt.Errorf("%w: seed %q reads %q; add it to the seed's Inputs", ErrUndeclaredInput,
			r.Seed.Name, path)
	}
	return fsys, nil
}
