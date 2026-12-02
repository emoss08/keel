package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/emoss08/keel/keelcli"
	"github.com/emoss08/keel/project"
)

// projectCommands are the commands only a project has; they run on an App without seeds.
var projectCommands = []string{"check", "logins", "seed check", "seed inventory"}

// revisionTimeout bounds git rev-parse, which reads the project's revision for the seed history.
const revisionTimeout = 5 * time.Second

// projectFile returns the project file keel runs against: -project's, or the keel.yaml found in
// the working directory or above it. It returns "" for flag mode: no project file, or -dsn or
// -dir given without -project.
func projectFile(inv invocation) (string, error) {
	if inv.project != "" {
		info, err := os.Stat(inv.project)
		if err != nil {
			return "", fmt.Errorf("keel: -project: %w", err)
		}
		if info.IsDir() {
			return filepath.Join(inv.project, project.FileName), nil
		}
		return inv.project, nil
	}
	if inv.flags {
		return "", nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("keel: %w", err)
	}
	path, err := project.Find(wd)
	if errors.Is(err, project.ErrNotFound) {
		return "", nil
	}
	return path, err
}

// runProject runs the command line against the project file at path: against the database -db
// names (or the only one), or with -all against each in file order, stopping at the first that
// fails or finds problems; verify -all passes over a database without a schema manifest. keel
// check without -db checks every database, each headed, a database that does not resolve
// included, and fails after the last.
func runProject(ctx context.Context, path string, inv invocation, stdin io.Reader, stdout, stderr io.Writer) (code int) {
	p, err := project.Load(path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return keelcli.ExitFailure
	}
	defer func() {
		if err := p.Close(); err != nil {
			fmt.Fprintln(stderr, err)
			code = max(code, keelcli.ExitFailure)
		}
	}()
	names, err := databases(p, inv)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return keelcli.ExitUsage
	}
	rev := revision(ctx, p.Dir)
	check := inv.command == "check"
	worst := keelcli.ExitOK
	for i, name := range names {
		if inv.all || check && inv.db == "" {
			if err := header(stdout, name, i, inv.json); err != nil {
				fmt.Fprintln(stderr, err)
				return keelcli.ExitFailure
			}
		}
		a, err := databaseApp(p, name, inv, rev, i == len(names)-1)
		if err != nil {
			fmt.Fprintln(stderr, err)
			if check {
				worst = keelcli.ExitFailure
				continue
			}
			return keelcli.ExitFailure
		}
		if inv.all && a.Seeds == nil && (inv.command == "seed status" || inv.command == "seed plan") {
			if !inv.json {
				fmt.Fprintf(stdout, "%s has no seeds to run.\n", name)
			}
			continue
		}
		if inv.command == "verify" && a.Manifest == "" {
			if !inv.all {
				fmt.Fprintf(stderr, "keel: %s has no schema manifest to verify: set its schema in %s and run keel gen -manifest\n",
					name, p.Path)
				return keelcli.ExitUsage
			}
			if !inv.json {
				fmt.Fprintf(stdout, "%s has no schema manifest to verify.\n", name)
			}
			continue
		}
		code := a.Run(ctx, inv.args, stdin, stdout, stderr)
		switch {
		case check && code != keelcli.ExitUsage:
			worst = worse(worst, code)
		case code != keelcli.ExitOK:
			return code
		}
	}
	return worst
}

// worse is the exit code of two runs together: a failure over problems over success.
func worse(a, b int) int {
	if a == keelcli.ExitFailure || b == keelcli.ExitFailure {
		return keelcli.ExitFailure
	}
	return max(a, b)
}

// databases returns the databases the command runs against: every one with -all or keel check,
// -db's, or the only one. Help, the console and seed inventory, which covers every database, need
// no choice and take the first.
func databases(p *project.Project, inv invocation) ([]string, error) {
	names := p.Names()
	switch {
	case inv.all && inv.db != "":
		return nil, keelcli.Usagef("keel: -all runs every database; drop -db %s", inv.db)
	case inv.all, inv.command == "check" && inv.db == "":
		return names, nil
	case inv.db != "":
		if !slices.Contains(names, inv.db) {
			return nil, keelcli.Usagef("keel: %s has no database %q; it has %s", p.Path, inv.db, strings.Join(names, ", "))
		}
		return []string{inv.db}, nil
	case len(names) == 1 || inv.command == "" || inv.group() == "help" || inv.command == "seed inventory":
		return names[:1], nil
	}
	return nil, keelcli.Usagef("keel: %s has several databases (%s): name one with -db, or run every one with -all",
		p.Path, strings.Join(names, ", "))
}

// header heads one database's output under -all: a line naming it, or a JSON document with -json.
func header(w io.Writer, name string, i int, asJSON bool) error {
	var err error
	switch {
	case asJSON:
		err = json.NewEncoder(w).Encode(map[string]string{"database": name})
	case i == 0:
		_, err = fmt.Fprintf(w, "== %s ==\n", name)
	default:
		_, err = fmt.Fprintf(w, "\n== %s ==\n", name)
	}
	if err != nil {
		return fmt.Errorf("keel: write: %w", err)
	}
	return nil
}

// databaseApp builds the keelcli.App for one database. The project's own commands (check, logins,
// seed check, seed inventory) run on an App without seeds, so a seed file that does not load is
// what they report rather than a reason they cannot run, and verify, which compares the schema
// manifest with the database, on one without seeds too. Under keel check, the last database of
// the run also checks the project's seed inventory.
func databaseApp(p *project.Project, name string, inv invocation, rev string, last bool) (keelcli.App, error) {
	db, err := p.Database(name)
	if err != nil {
		return keelcli.App{}, err
	}
	var a keelcli.App
	switch {
	case slices.Contains(projectCommands, inv.command):
		a = keelcli.App{Name: "keel", Config: db.Config}
	case inv.command == "verify":
		a, err = project.MigrationsApp(p, db)
	default:
		a, err = project.App(p, db)
	}
	if err != nil {
		return keelcli.App{}, err
	}
	a.Description = fmt.Sprintf("%s Databases come from %s; this is %s.", description, p.Path, name)
	a.Version, a.Revision = version(), rev
	a.Commands = append(toolCommands(), checkCommand(p, db, last), loginsCommand(db), seedCheckCommand(p, db),
		seedInventoryCommand(p))
	return a, nil
}

// revision is the project's git revision, or "" when git or the repository is not there.
func revision(ctx context.Context, dir string) string {
	ctx, cancel := context.WithTimeout(ctx, revisionTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
