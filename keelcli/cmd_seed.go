package keelcli

import (
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"

	"github.com/emoss08/keel/keelcli/internal/guard"
	"github.com/emoss08/keel/keelcli/internal/render"
	"github.com/emoss08/keel/keelcli/internal/ui/live"
	"github.com/emoss08/keel/keelcli/seedport"
)

func setupSeedApply(fs *flag.FlagSet) runner {
	force := fs.Bool("force", false, "run the named seeds, or all, whatever their fingerprints say")
	dry := fs.Bool("dry-run", false, "print the plan instead of applying it")
	only := fs.Bool("tenants-only", false, "apply only the tenants of per-tenant seeds, those up -tenants=defer left pending")
	return func(ctx context.Context, s *session, args []string) error {
		opts := seedport.PlanOptions{Only: args, Force: *force, OnlyTenants: *only}
		if *dry {
			return s.seedPlan(ctx, opts)
		}
		return s.runJobs(ctx, []live.Job{live.SeedJob(s.seeds(), seedport.ApplyOptions(opts))})
	}
}

// deferTenants parses up's -tenants mode: whether per-tenant seeds leave their tenants pending.
func deferTenants(mode string) (bool, error) {
	switch mode {
	case "apply":
		return false, nil
	case "defer":
		return true, nil
	default:
		return false, Usagef("keelcli: -tenants is apply or defer, not %q", mode)
	}
}

func setupSeedPlan(fs *flag.FlagSet) runner {
	force := fs.Bool("force", false, "plan as if -force were given to seed apply")
	diff := fs.Bool("diff", false, "run the seeds that would run, roll each back, and list the rows they would change")
	return func(ctx context.Context, s *session, args []string) error {
		opts := seedport.PlanOptions{Only: args, Force: *force}
		if *diff {
			return s.seedDiff(ctx, opts)
		}
		return s.seedPlan(ctx, opts)
	}
}

func (s *session) seedPlan(ctx context.Context, opts seedport.PlanOptions) error {
	items, err := s.seeds().Plan(ctx, opts)
	if err != nil {
		return err
	}
	return s.emit(render.SeedPlanJSON(items), func(p render.Painter, width int) string {
		t := render.SeedPlanTable(items, !render.IsPlain(p))
		t.Width = width
		runs := 0
		for _, it := range items {
			if it.Reason.Runs() {
				runs++
			}
		}
		return t.String(p) + "\n" + p.Paint(render.Muted, render.Plural(runs, "seed runs", "seeds run")+".") + "\n"
	})
}

// seedDiff prints what the seeds that would run would change. A seed failing in its rolled back
// run is listed with its error, and the command fails after printing every result.
func (s *session) seedDiff(ctx context.Context, opts seedport.PlanOptions) error {
	results, err := s.seeds().Diff(ctx, opts)
	if err != nil && !slices.ContainsFunc(results, func(r seedport.Result) bool { return r.Ran || r.Err != nil }) {
		return err
	}
	if perr := s.emit(render.SeedDiffJSON(results), func(p render.Painter, _ int) string {
		return render.SeedDiffText(results, p)
	}); perr != nil {
		return perr
	}
	return err
}

func setupSeedHistory(fs *flag.FlagSet) runner {
	limit := fs.Int("limit", 50, "list at most `n` runs")
	return func(ctx context.Context, s *session, args []string) error {
		if len(args) > 1 {
			return Usagef("keelcli: seed history takes at most one seed name, got %q", strings.Join(args, " "))
		}
		if *limit < 1 {
			return Usagef("keelcli: -limit must be at least 1, got %d", *limit)
		}
		name := ""
		if len(args) == 1 {
			name = args[0]
		}
		es, err := s.seeds().History(ctx, name, *limit)
		if err != nil {
			return err
		}
		return s.emit(render.SeedHistoryJSON(es), func(p render.Painter, width int) string {
			if len(es) == 0 {
				return p.Paint(render.Muted, "No seed runs recorded.") + "\n"
			}
			t := render.SeedHistoryTable(es, !render.IsPlain(p))
			t.Width = width
			return t.String(p)
		})
	}
}

func setupSeedStatus(*flag.FlagSet) runner {
	return func(ctx context.Context, s *session, args []string) error {
		if err := noArgs("seed status", args); err != nil {
			return err
		}
		rows, err := s.seeds().Status(ctx)
		if err != nil {
			return err
		}
		return s.emit(render.SeedStatusJSON(rows), func(p render.Painter, width int) string {
			t := render.SeedStatusTable(rows, !render.IsPlain(p))
			t.Width = width
			return t.String(p)
		})
	}
}

func setupSeedPrune(*flag.FlagSet) runner {
	return func(ctx context.Context, s *session, args []string) error {
		if err := noArgs("seed prune", args); err != nil {
			return err
		}
		rows, err := s.seeds().Status(ctx)
		if err != nil {
			return err
		}
		var names []string
		for _, r := range rows {
			if r.State == seedport.Orphaned {
				names = append(names, r.Seed.Name)
			}
		}
		if len(names) == 0 {
			return s.emit(render.SeedStatusJSON(nil), func(p render.Painter, _ int) string {
				return p.Paint(render.OK, "Nothing to prune: every recorded seed is registered.") + "\n"
			})
		}
		if err := s.confirm(ctx, guard.Action{
			Verb:   "prune seed records",
			Title:  "Delete the records of " + render.Plural(len(names), "seed", "seeds") + " no longer registered?",
			Detail: []string{"Seeds: " + strings.Join(names, ", "), "Their data stays; only keel_seeds forgets them."},
		}); err != nil {
			return err
		}
		pruned, err := s.seeds().Prune(ctx)
		if err != nil {
			return err
		}
		return s.emit(render.SeedStatusJSON(pruned), func(p render.Painter, _ int) string {
			return fmt.Sprintf("%s %s.\n", p.Paint(render.OK, "Pruned"), render.Plural(len(pruned), "seed record", "seed records"))
		})
	}
}
