// Package project reads keel.yaml, the project file that describes every database of a
// repository, and builds the keelcli.App the prebuilt keel command runs for each.
//
// A project file lists databases by name. Each names its connection, its migration directories,
// the statements the migrator runs after them, its seed and fixture directories, its tenants,
// the login roles keel logins provisions and the lint rules its migrations follow:
//
//	version: 1
//	events:
//	  contracts: contracts/events
//	databases:
//	  identity:
//	    url: postgres://${DB_USER}:${DB_PASSWORD}@${DB_HOST:-localhost}:5432/identity
//	    envFile: dev/identity.env
//	    environment: ${APP_ENVIRONMENT:-development}
//	    migrations:
//	      - {name: identity, path: services/identity/migrations}
//	    after: ["SELECT app_rls.reconcile()"]
//	    seeds: services/identity/seeds
//
// Paths are relative to the directory of keel.yaml and may not leave it. String values may read
// the environment: ${NAME}, or ${NAME:-default} when NAME is unset or empty; $$ is a literal $.
// Values are interpolated per database, when the database is used, so a command for one database
// never needs another's variables; the connection URL, the environment and the logins are
// interpolated only when a command needs them, so checks that need no database run without the
// connection's secrets.
//
// Load reports every problem of the file at once, each at its file:line:col and key path.
package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-yaml/ast"

	"github.com/emoss08/keel/migrate"
	"github.com/emoss08/keel/seed"
)

// FileName is the name of the project file Find looks for.
const FileName = "keel.yaml"

// Version is the project file format version this package reads.
const Version = 1

// ErrNotFound is returned by Find when no directory up to the root holds a keel.yaml.
var ErrNotFound = errors.New("project: no " + FileName + " found")

// Project is a loaded project file.
type Project struct {
	// Path is the project file's path, as given to Load.
	Path string
	// Dir is the absolute directory that holds the project file; every path is relative to it.
	Dir string
	// Events configures the event contracts data seeds' outbox rows are checked against.
	Events Events
	// Inventory is the seed inventory's path, relative to the project directory: where keel seed
	// inventory writes by default and what keel check compares; empty for none.
	Inventory string

	file  string
	specs []*dbSpec
	env   lookup

	mu    sync.Mutex
	roots []*os.Root // the seed trees of the sets Seeds returned, open until Close
}

// Close closes the seed directories the sets Seeds returned read from; those sets cannot run
// after it. A Project that loaded no seeds has nothing to close.
func (p *Project) Close() error {
	p.mu.Lock()
	roots := p.roots
	p.roots = nil
	p.mu.Unlock()
	var errs []error
	for _, r := range roots {
		if err := r.Close(); err != nil {
			errs = append(errs, fmt.Errorf("project: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Events locates event contracts.
type Events struct {
	// Contracts is the directory of <event type>.json JSON Schemas, relative to the project
	// directory; empty for none.
	Contracts string
}

// Tenants describes the database's tenants.
type Tenants struct {
	// Columns are the tenant columns, in the order keel.Config.TenantColumns lists them.
	Columns []string
	// Roots maps a tenant root table to the tenant columns its rows fill: for each tenant column,
	// the column of the root row that holds its value.
	Roots map[string]map[string]string
	// List is the query that lists the tenants per-tenant seeds run for: the tenant columns in
	// order, then a name, each read as text.
	List string
}

// Login is a login role keel logins provisions.
type Login struct {
	User     string
	Password string
	// Grant is the role the login is made a member of; empty for none.
	Grant string
	// Revoke is the role the login is taken out of; empty for none.
	Revoke string
}

// String names the login without its password.
func (l Login) String() string { return l.User }

// Format writes the login without its password, whatever the verb: %+v and %#v show its roles
// with the password redacted, every other verb formats its user.
func (l Login) Format(f fmt.State, verb rune) {
	switch {
	case verb == 'v' && f.Flag('#'):
		fmt.Fprintf(f, "project.Login{User:%q, Password:%q, Grant:%q, Revoke:%q}", l.User, redacted, l.Grant, l.Revoke)
	case verb == 'v' && f.Flag('+'):
		fmt.Fprintf(f, "{User:%s Password:%s Grant:%s Revoke:%s}", l.User, redacted, l.Grant, l.Revoke)
	default:
		fmt.Fprintf(f, fmt.FormatString(f, verb), l.User)
	}
}

// redacted stands for a secret in formatted values.
const redacted = "[redacted]"

// Lint switches on keel's project lint rules for the database's migrations.
type Lint struct {
	// RequireAfter flags a migration that repeats one of the database's after or ensure
	// statements (migrate.RequireAfter).
	RequireAfter bool
	// TenantPolicies flags a table without the tenant columns and without policies of its own
	// (migrate.TenantPolicies).
	TenantPolicies bool
	// RerunSafeIndexes flags index statements of notx migrations that fail when run again
	// (migrate.RerunSafeIndexes).
	RerunSafeIndexes bool
}

// Find returns the path of the keel.yaml in dir or the nearest directory above it, or an error
// wrapping ErrNotFound.
func Find(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("project: %w", err)
	}
	for d := abs; ; {
		path := filepath.Join(d, FileName)
		info, err := os.Stat(path)
		switch {
		case err == nil && !info.IsDir():
			return path, nil
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return "", fmt.Errorf("project: %w", err)
		}
		parent := filepath.Dir(d)
		if parent == d {
			return "", fmt.Errorf("%w in %s or a directory above it", ErrNotFound, abs)
		}
		d = parent
	}
}

// Load reads the project file at path and checks its structure: every key known, every value of
// the right kind, every required key set. Values are interpolated later, per database, by
// Database. Every problem is reported at once.
func Load(path string) (*Project, error) {
	return load(path, os.LookupEnv)
}

// load reads the project file, reading the environment through env.
func load(path string, env lookup) (*Project, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("project: %w", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("project: %w", err)
	}
	root, d, err := parse(path, data)
	if err != nil {
		return nil, err
	}
	p := &Project{Path: path, Dir: filepath.Dir(abs), file: path, env: env}
	p.decode(d, root)
	if err := d.err(); err != nil {
		return nil, err
	}
	return p, nil
}

// decode reads the top-level keys.
func (p *Project) decode(d *decoder, root ast.Node) {
	if _, ok := d.pairs(root, ""); !ok {
		return
	}
	version, databases := false, false
	for _, f := range d.fields(root, "", "version", "events", "inventory", "databases") {
		switch f.name {
		case "version":
			version = true
			if v, ok := d.integer(f); ok && v != Version {
				d.add(posOf(f.node, f.key), "version %d is not supported: this keel reads version %d", v, Version)
			}
		case "events":
			for _, e := range d.fields(f.node, f.key, "contracts") {
				v := d.str(e)
				if s, ok := interpolate(d.problems, v, p.env); ok && v.set {
					p.Events.Contracts, _ = p.path(d.problems, v, s)
				}
			}
		case "inventory":
			v := d.str(f)
			if s, ok := interpolate(d.problems, v, p.env); ok && v.set {
				p.Inventory, _ = p.path(d.problems, v, s)
			}
		case "databases":
			databases = true
			for _, db := range d.fields(f.node, f.key) {
				if !dbName.MatchString(db.name) {
					d.add(db.pos, "a database name is a letter, then letters, digits, _ and -")
				}
				p.specs = append(p.specs, decodeDatabase(d, db))
			}
		}
	}
	if !version {
		d.add(pos{line: 1, col: 1}, "version is required: start the file with version: %d", Version)
	}
	if !databases || len(p.specs) == 0 {
		d.add(pos{line: 1, col: 1}, "databases is required and names at least one database")
	}
}

// dbName is the form of a database name, which data seeds' cross-database refs (db:table/key)
// and keel -db spell.
var dbName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

// Names returns the databases' names in file order.
func (p *Project) Names() []string {
	out := make([]string, len(p.specs))
	for i, s := range p.specs {
		out[i] = s.name
	}
	return out
}

// Database interpolates and checks the database named name, reporting every problem of its
// section at once. Its URL, Environment and Logins are interpolated when called.
func (p *Project) Database(name string) (*Database, error) {
	i := slices.IndexFunc(p.specs, func(s *dbSpec) bool { return s.name == name })
	if i < 0 {
		return nil, fmt.Errorf("project: %s has no database %q; it has %s", p.file, name, strings.Join(p.Names(), ", "))
	}
	return p.resolve(p.specs[i])
}

// Abs returns the absolute path of a path relative to the project directory.
func (p *Project) Abs(rel string) string {
	if rel == "" {
		return ""
	}
	return filepath.Join(p.Dir, filepath.FromSlash(rel))
}

// path checks a path the file names: relative, inside the project directory once cleaned, and
// not reaching out of it through a symbolic link in any part of it that exists. It returns the
// cleaned path with forward slashes.
func (p *Project) path(ps *problems, v value, s string) (string, bool) {
	clean := filepath.Clean(filepath.FromSlash(s))
	if s == "" || !filepath.IsLocal(clean) {
		ps.add(v.pos, "%q must be a path inside the project directory: relative, without ..", s)
		return "", false
	}
	if real, ok := p.escapes(clean); ok {
		ps.add(v.pos, "%q links to %s, outside the project directory", s, real)
		return "", false
	}
	return filepath.ToSlash(clean), true
}

// escapes reports where the local path rel leads when that is outside the project directory:
// through a symbolic link in any part of it, a dangling one included, since writing through a
// dangling link creates its target. When the project directory itself no longer resolves,
// nothing under it does, and there is nothing to escape through.
func (p *Project) escapes(rel string) (string, bool) {
	dir, err := filepath.EvalSymlinks(p.Dir)
	if err != nil {
		return "", false
	}
	real := realPath(filepath.Join(p.Dir, rel), 0)
	if r, err := filepath.Rel(dir, real); err != nil || !filepath.IsLocal(r) && r != "." {
		return real, true
	}
	return "", false
}

// maxLinks bounds the symbolic links realPath follows, as the kernel bounds them.
const maxLinks = 40

// realPath is path with every symbolic link in it resolved, whether or not its target exists:
// where opening or creating path leads. It gives up on a loop, returning what it reached.
func realPath(path string, hops int) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	parent := filepath.Dir(path)
	if parent == path || hops > maxLinks {
		return path
	}
	dir := realPath(parent, hops)
	if target, err := os.Readlink(path); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		return realPath(target, hops+1)
	}
	return filepath.Join(dir, filepath.Base(path))
}

// duration reads a Go duration such as 5s; "0" turns the setting off.
func duration(ps *problems, v value, s string) time.Duration {
	if s == "0" {
		return -1
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		ps.add(v.pos, "%q is not a duration such as 5s or 1m30s (0 for none)", s)
		return 0
	}
	if d == 0 {
		return -1
	}
	return d
}

// environment checks an environment name.
func environment(ps *problems, v value, s string) seed.Env {
	if s == "" {
		return ""
	}
	env, err := seed.ParseEnv(s)
	if err != nil {
		ps.add(v.pos, "%q is not an environment: use production, staging, development or test", s)
		return ""
	}
	return env
}

// dirs converts the database's migration directories for keelcli, with absolute paths.
func (p *Project) dirs(db *Database) []migrate.Dir {
	out := make([]migrate.Dir, len(db.Migrations))
	for i, m := range db.Migrations {
		out[i] = migrate.Dir{Name: m.Name, Path: p.Abs(m.Path)}
	}
	return out
}
