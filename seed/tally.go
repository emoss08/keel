package seed

import "sync"

// tally is what one or more committed runs of a seed reported.
type tally struct {
	rows, inserted, updated, deleted int64
	changes                          []Change
	truncated                        bool
}

// tallyOf returns what r reported.
func tallyOf(r *Run) tally {
	r.mu.Lock()
	defer r.mu.Unlock()
	return tally{rows: r.rows.Load(), inserted: r.inserted.Load(), updated: r.updated.Load(),
		deleted: r.deleted.Load(), changes: r.changes, truncated: r.truncated}
}

// add adds o to t, keeping at most limit changes.
func (t *tally) add(o tally, limit int) {
	t.rows += o.rows
	t.inserted += o.inserted
	t.updated += o.updated
	t.deleted += o.deleted
	t.truncated = t.truncated || o.truncated
	room := max(limit-len(t.changes), 0)
	if len(o.changes) > room {
		t.truncated = true
		o.changes = o.changes[:room]
	}
	t.changes = append(t.changes, o.changes...)
}

// sharedTally is a tally the runs of one PerTenant seed add to from several goroutines.
type sharedTally struct {
	mu    sync.Mutex
	t     tally
	limit int
}

func (s *sharedTally) add(o tally) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.t.add(o, s.limit)
}

func (s *sharedTally) get() tally {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.t
}
