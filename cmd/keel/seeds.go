package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/emoss08/keel"
	"github.com/emoss08/keel/keelcli"
	"github.com/emoss08/keel/project"
)

// problemsError is a check that found problems: keelcli exits with ExitProblems.
type problemsError struct{ err error }

// Error returns the problems.
func (e problemsError) Error() string { return e.err.Error() }

// Unwrap returns the problems and keelcli.ErrProblems.
func (e problemsError) Unwrap() []error { return []error{e.err, keelcli.ErrProblems} }

// seedCheckCommand is keel seed check: it loads the database's seed and fixture files as up
// would, and checks them against its catalog when the database is reachable.
func seedCheckCommand(p *project.Project, db *project.Database) keelcli.Command {
	return keelcli.Command{
		Name: "seed check",
		Summary: "check the seed and fixture files (tables, columns, enums, refs, effects) without applying " +
			"them, and against the database's catalog when it is reachable",
		Run: func(ctx context.Context, env *keelcli.Env, args []string) error {
			fs := env.FlagSet("seed check")
			if err := env.Parse(fs, args); err != nil {
				return err
			}
			if fs.NArg() > 0 {
				return keelcli.Usagef("keel: seed check takes no arguments")
			}
			return checkSeeds(ctx, env, p, db, catalogIfReachable)
		},
	}
}

// catalogMode says whether a seed check reads the database's catalog.
type catalogMode uint8

// The catalog modes.
const (
	// catalogNever reads no URL: keel check without -catalog.
	catalogNever catalogMode = iota
	// catalogIfReachable checks the catalog when the database opens, else reports why not: seed
	// check.
	catalogIfReachable
	// catalogRequired fails when the database does not open: keel check -catalog.
	catalogRequired
)

// checkSeeds loads db's seed and fixture files, checks them against the catalog as mode says,
// and writes the report.
func checkSeeds(ctx context.Context, env *keelcli.Env, p *project.Project, db *project.Database, mode catalogMode) error {
	doc := seedCheckDoc{Database: db.Name}
	if db.Seeds != "" || db.Fixtures != "" {
		set, err := p.Seeds(db, true)
		if err != nil {
			return problemsError{err}
		}
		doc.Seeds = len(set.Seeds())
		if mode == catalogNever {
			doc.Skipped = "keel check reads it only with -catalog"
			return writeSeedCheck(env, doc)
		}
		kdb, err := openCatalog(ctx, env)
		switch {
		case err != nil && mode == catalogRequired:
			return err
		case err != nil:
			doc.Skipped = err.Error()
		default:
			if err := set.CheckCatalog(ctx, kdb); err != nil {
				return problemsError{err}
			}
			doc.Catalog = true
		}
	}
	return writeSeedCheck(env, doc)
}

// openCatalog opens the database and pings it, so a database that cannot be reached is an error
// of its own rather than a problem the catalog check reports.
func openCatalog(ctx context.Context, env *keelcli.Env) (*keel.DB, error) {
	kdb, err := env.DB(ctx)
	if err != nil {
		return nil, err
	}
	if err := kdb.Ping(ctx); err != nil {
		return nil, fmt.Errorf("keel: reach the database: %w", err)
	}
	return kdb, nil
}

// seedCheckDoc is keel seed check -json's document.
type seedCheckDoc struct {
	Database string `json:"database"`
	Seeds    int    `json:"seeds"`
	Catalog  bool   `json:"catalog"`
	Skipped  string `json:"catalogSkipped,omitempty"`
}

// writeSeedCheck reports a passing check.
func writeSeedCheck(env *keelcli.Env, doc seedCheckDoc) error {
	if env.JSON() {
		return json.NewEncoder(env.Stdout).Encode(doc)
	}
	var msg string
	switch {
	case doc.Seeds == 0:
		msg = fmt.Sprintf("%s has no seed files.\n", doc.Database)
	case doc.Catalog:
		msg = fmt.Sprintf("The %s of %s check out, against the database's catalog too.\n", plural(doc.Seeds, "seed file"), doc.Database)
	default:
		msg = fmt.Sprintf("The %s of %s check out; the catalog was not checked: %s\n", plural(doc.Seeds, "seed file"), doc.Database, doc.Skipped)
	}
	_, err := io.WriteString(env.Stdout, msg)
	return err
}

// plural is n and noun, with an s unless n is 1.
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

// seedInventoryCommand is keel seed inventory: a Markdown table of every database's seeds, to
// check in beside the project file.
func seedInventoryCommand(p *project.Project) keelcli.Command {
	return keelcli.Command{
		Name:    "seed inventory",
		Usage:   "[-out path] [-check]",
		Summary: "write a Markdown inventory of every database's seeds, or check it is up to date",
		Run: func(_ context.Context, env *keelcli.Env, args []string) error {
			fs := env.FlagSet("seed inventory")
			out := fs.String("out", p.Abs(p.Inventory), "Markdown file to write (default the project file's inventory)")
			check := fs.Bool("check", false, "fail when the file is not up to date instead of writing it")
			if err := env.Parse(fs, args); err != nil {
				return err
			}
			if fs.NArg() > 0 || *out == "" {
				return keelcli.Usagef("keel: seed inventory [-out path] [-check]: name the file with -out, or with inventory: in %s", p.Path)
			}
			return checkInventory(env, p, *out, *check)
		},
	}
}

// checkInventory renders the inventory and writes it to path, or with check compares it.
func checkInventory(env *keelcli.Env, p *project.Project, path string, check bool) error {
	text, err := inventory(p)
	if err != nil {
		return problemsError{err}
	}
	return writeInventory(env, path, text, check)
}

// inventory renders the project's seeds as Markdown: a section per database in file order, a row
// per seed in the order the set lists them.
func inventory(p *project.Project) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("# Seeds\n\nWritten by keel seed inventory from " + filepath.Base(p.Path) + "; do not edit.\n")
	var errs []error
	for _, name := range p.Names() {
		fmt.Fprintf(&b, "\n## %s\n\n", name)
		db, err := p.Database(name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if db.Seeds == "" && db.Fixtures == "" {
			b.WriteString("No seed files.\n")
			continue
		}
		set, err := p.Seeds(db, true)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		b.WriteString("| Seed | Kind | Per tenant | Tables | Description |\n|---|---|---|---|---|\n")
		for _, s := range set.Seeds() {
			perTenant := "no"
			if s.PerTenant {
				perTenant = "yes"
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", cell(s.Name), cell(s.Kind), perTenant,
				cell(strings.Join(s.Tables, ", ")), cell(s.Description))
		}
	}
	return b.Bytes(), errors.Join(errs...)
}

// cell makes text one Markdown table cell: one line, its pipes escaped.
func cell(text string) string {
	return strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "|", `\|`)
}

// inventoryDoc is keel seed inventory -json's document.
type inventoryDoc struct {
	Path    string `json:"path"`
	Written bool   `json:"written,omitempty"`
	Current bool   `json:"current,omitempty"`
}

// writeInventory writes the inventory to path, or with check compares it.
func writeInventory(env *keelcli.Env, path string, text []byte, check bool) error {
	doc := inventoryDoc{Path: path, Written: !check, Current: check}
	if check {
		cur, err := os.ReadFile(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return problemsError{fmt.Errorf("keel: %s is missing; run keel seed inventory -out %s", path, path)}
		case err != nil:
			return fmt.Errorf("keel: %w", err)
		case !bytes.Equal(cur, text):
			return problemsError{fmt.Errorf("keel: %s is out of date; run keel seed inventory -out %s", path, path)}
		}
	} else {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return fmt.Errorf("keel: %w", err)
		}
		if err := os.WriteFile(path, text, 0o644); err != nil {
			return fmt.Errorf("keel: %w", err)
		}
	}
	if env.JSON() {
		return json.NewEncoder(env.Stdout).Encode(doc)
	}
	msg := "wrote %s\n"
	if check {
		msg = "%s is up to date.\n"
	}
	_, err := fmt.Fprintf(env.Stdout, msg, path)
	return err
}
