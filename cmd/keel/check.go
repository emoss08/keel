package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/emoss08/keel/keelcli"
	"github.com/emoss08/keel/project"
)

// checkCommand is keel check: every check of db that needs no database, for CI. It lints every
// migration, checks the schema stamp when the database has one, and loads the seed and fixture
// files; with -catalog it also verifies the schema manifest against the database when the database
// has one (keel verify) and checks the seed files against its catalog, the only parts that read
// its URL. withInventory also checks the project's seed inventory, once per run. Every check runs
// and reports; the command fails when any of them did.
func checkCommand(p *project.Project, db *project.Database, withInventory bool) keelcli.Command {
	return keelcli.Command{
		Name:  "check",
		Usage: "[-catalog]",
		Summary: "run every offline check of the project's databases: migrate lint -all, migrate stamp -check, " +
			"seed check and seed inventory -check; -catalog adds verify",
		Run: func(ctx context.Context, env *keelcli.Env, args []string) error {
			fs := env.FlagSet("check")
			catalog := fs.Bool("catalog", false,
				"also verify the schema manifest and check the seed files against the database's catalog, which reads its URL")
			if err := env.Parse(fs, args); err != nil {
				return err
			}
			if fs.NArg() > 0 {
				return keelcli.Usagef("keel: check takes no arguments")
			}
			var r checkResult
			if a, err := project.MigrationsApp(p, db); err != nil {
				r.err(env, "migrations", err)
			} else {
				r.code("migrate lint", env.Run(ctx, a, "migrate", "lint", "-all"))
				if db.Stamp != "" {
					r.code("migrate stamp", env.Run(ctx, a, "migrate", "stamp", "-check"))
				}
				if *catalog && db.Schema != "" {
					r.code("verify", env.Run(ctx, a, "verify"))
				}
			}
			mode := catalogNever
			if *catalog {
				mode = catalogRequired
			}
			r.err(env, "seed check", checkSeeds(ctx, env, p, db, mode))
			if withInventory && p.Inventory != "" {
				r.err(env, "seed inventory", checkInventory(env, p, p.Abs(p.Inventory), true))
			}
			return r.result(db.Name)
		},
	}
}

// checkResult collects which checks failed and which found problems.
type checkResult struct{ failed, problems []string }

// code records a check that ran as a command and reported its own errors.
func (r *checkResult) code(what string, code int) {
	switch code {
	case keelcli.ExitOK:
	case keelcli.ExitProblems:
		r.problems = append(r.problems, what)
	default:
		r.failed = append(r.failed, what)
	}
}

// err reports err on stderr and records it.
func (r *checkResult) err(env *keelcli.Env, what string, err error) {
	switch {
	case err == nil:
		return
	case errors.Is(err, keelcli.ErrProblems):
		r.problems = append(r.problems, what)
	default:
		r.failed = append(r.failed, what)
	}
	fmt.Fprintln(env.Stderr, err)
}

// result is the command's error: a failure when a check could not run, problems when one found
// some, nil when every check passed.
func (r *checkResult) result(name string) error {
	switch {
	case len(r.failed) > 0:
		return fmt.Errorf("keel: check %s: %s failed", name, strings.Join(r.failed, ", "))
	case len(r.problems) > 0:
		return problemsError{fmt.Errorf("keel: check %s: %s found problems", name, strings.Join(r.problems, ", "))}
	}
	return nil
}
