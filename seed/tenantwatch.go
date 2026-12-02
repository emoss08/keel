package seed

import (
	"slices"
	"strconv"
	"sync"
)

// tenantWatch follows, through one Apply, the tenants its CreatesTenants seeds create and the
// PerTenant seeds that owe them: which PerTenant seeds finished, the creation their tenants were
// last listed after, and what the catch-ups added to each.
type tenantWatch struct {
	// work serializes catch-ups, so two never apply a seed to the same tenant at once.
	work sync.Mutex

	mu sync.Mutex
	// marks are the new tenants marks the run started with, by seed.
	marks map[string]string
	// serial numbers the creations of the run, token is the last one committed.
	serial int
	token  string
	// finished are the PerTenant jobs that finished without an error.
	finished []*job
	// added is what catch-ups and previews applied for each PerTenant job.
	added map[*job]*catchUp
}

// catchUp is what applying a PerTenant seed to created tenants added to its result.
type catchUp struct {
	t       tally
	tenants int
}

func newTenantWatch(marks map[string]string) *tenantWatch {
	return &tenantWatch{marks: marks, added: map[*job]*catchUp{}}
}

// mark returns the token of the new tenants mark a PerTenant seed's listing covers when it lists
// now: the run's last creation, else the mark the run started with ("" for none).
func (w *tenantWatch) mark(seed string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.token != "" {
		return w.token
	}
	return w.marks[seed]
}

// next returns the token of a new creation of the run runID.
func (w *tenantWatch) next(runID string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.serial++
	return runID + "/" + strconv.Itoa(w.serial)
}

// created records that the creation token committed, and returns the PerTenant jobs finished so
// far, which owe its tenants; the jobs that finish later see it in settle.
func (w *tenantWatch) created(token string) []*job {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.token = token
	return append([]*job(nil), w.finished...)
}

// settle records that j finished after listing its tenants at mark, and reports whether a creation
// committed since, whose tenants j still owes.
func (w *tenantWatch) settle(j *job, mark string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !slices.Contains(w.finished, j) {
		w.finished = append(w.finished, j)
	}
	return w.token != "" && w.token != mark
}

// add records what a catch-up applied for j.
func (w *tenantWatch) add(j *job, t tally, tenants, limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.added[j]
	if c == nil {
		c = &catchUp{}
		w.added[j] = c
	}
	c.t.add(t, limit)
	c.tenants += tenants
}

// merge adds what the catch-ups applied to the jobs' results, once every job finished.
func (w *tenantWatch) merge(limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for j, c := range w.added {
		r := j.res
		t := tally{rows: r.Rows, inserted: r.Inserted, updated: r.Updated, deleted: r.Deleted,
			changes: r.Changes, truncated: r.ChangesTruncated}
		t.add(c.t, limit)
		r.Rows, r.Inserted, r.Updated, r.Deleted = t.rows, t.inserted, t.updated, t.deleted
		r.Changes, r.ChangesTruncated = t.changes, t.truncated
		r.Tenants += c.tenants
	}
}
