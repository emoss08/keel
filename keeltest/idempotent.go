package keeltest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/seed"
)

// Idempotent applies g to db with opts, then applies it again with every Reference seed the first
// run selected forced and rolled back (seed.Options.Force, Only and Rollback), and fails the test
// naming every seed whose second run inserted, updated or deleted a row, with the changes it
// reported. A reference seed re-runs whenever its fingerprint changes, so a second run must find
// nothing to do; one that rewrites unchanged rows bumps versions and timestamps, fires triggers and
// writes outbox events on every deploy.
//
// The check reads the counts seeds report through seed.Run.Changed: a seed that reports only
// seed.Run.Count is not judged. The second run changes nothing and records nothing. Either run
// failing fails the test at once.
func Idempotent(t testing.TB, ctx context.Context, db *keel.DB, g *seed.Registry, opts seed.Options) {
	t.Helper()
	opts.DryRun, opts.Rollback = false, false
	first, err := g.Apply(ctx, db, opts)
	if err != nil {
		t.Fatalf("keeltest: apply the seeds: %v", err)
	}
	var refs []string
	for _, res := range first.Results {
		if res.Seed.Kind == seed.Reference && res.Reason != seed.Excluded {
			refs = append(refs, res.Name)
		}
	}
	if len(refs) == 0 {
		return
	}
	opts.Only, opts.Force, opts.Rollback = refs, true, true
	second, err := g.Apply(ctx, db, opts)
	if err != nil {
		t.Fatalf("keeltest: apply the reference seeds again: %v", err)
	}
	var problems []string
	for _, res := range second.Results {
		if res.Inserted+res.Updated+res.Deleted > 0 {
			problems = append(problems, changedAgain(res))
		}
	}
	if len(problems) > 0 {
		t.Errorf("keeltest: reference seeds changed rows when applied again:\n%s", strings.Join(problems, "\n"))
	}
}

// changedAgain describes what a seed's second run changed.
func changedAgain(res seed.Result) string {
	var b strings.Builder
	fmt.Fprintf(&b, "  %s: inserted %d, updated %d, deleted %d", res.Name, res.Inserted, res.Updated, res.Deleted)
	for _, c := range res.Changes {
		b.WriteString("\n    " + c.Action + " " + c.Key)
		if len(c.Columns) > 0 {
			b.WriteString(" (" + strings.Join(c.Columns, ", ") + ")")
		}
	}
	if res.ChangesTruncated {
		b.WriteString("\n    …")
	}
	return b.String()
}
