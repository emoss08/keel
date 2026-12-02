package project

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-yaml/ast"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/emoss08/keel/migrate"
	"github.com/emoss08/keel/seed"
)

// Database is one database of the project, interpolated and checked. It is safe for concurrent
// use.
type Database struct {
	// Name is the database's key under databases.
	Name string
	// EnvFile is the dotenv file whose variables the database's values read, relative to the
	// project directory; empty for none. The process environment wins over it.
	EnvFile string
	// Migrations are the migration sources, in order, with paths relative to the project
	// directory.
	Migrations []migrate.Dir
	// CreateSource is the source migrate create writes into without -source: the one marked
	// create: true, or the only one; empty when there are several and none is marked.
	CreateSource string
	// After are the statements the migrator runs after a run that applied anything; Ensure the
	// ones it runs at the end of every run that leaves nothing pending.
	After, Ensure []string
	// LockTimeout and Retries configure the migrator: zero is migrate's default, negative is
	// none.
	LockTimeout time.Duration
	Retries     int
	// AllowOutOfOrder applies migrations older than the newest applied one.
	AllowOutOfOrder bool
	// MigrationsSchema is the schema of keel_migrations; empty for public.
	MigrationsSchema string
	// Stamp is the schema version file migrate stamp writes, relative to the project directory.
	Stamp string
	// Schema is the schema manifest keel gen -manifest writes (keel.schema.json), relative to
	// the project directory; empty for none.
	Schema string
	// Dump is the pg_dump command migrate squash runs; empty for pg_dump.
	Dump []string
	// Parallel bounds the seed transactions in flight; zero for one.
	Parallel int
	// Extensions are the extensions doctor requires.
	Extensions []string
	// Tenants describes the tenants.
	Tenants Tenants
	// Seeds and Fixtures are the directories of reference and once seed files, and of fixture
	// files, relative to the project directory; empty for none.
	Seeds, Fixtures string
	// Lint switches on the project lint rules.
	Lint Lint
	// Outbox is the table data seeds' events go to; nil for none.
	Outbox *Outbox
	// Effects are what every data seed that writes the listed tables also does.
	Effects []Effect

	project     *Project
	spec        *dbSpec
	env         lookup
	mu          sync.Mutex
	url         lazyValue
	environment lazyValue
}

// String names the database.
func (db *Database) String() string { return db.Name }

// Format writes the database's name whatever the verb, so neither its connection URL, which
// holds a password, nor the logins it holds are ever formatted.
func (db *Database) Format(f fmt.State, verb rune) {
	if verb == 'v' && f.Flag('#') {
		fmt.Fprintf(f, "&project.Database{Name:%q}", db.Name)
		return
	}
	fmt.Fprintf(f, fmt.FormatString(f, verb), db.Name)
}

// Outbox is the table data seeds write events to.
type Outbox struct {
	Table         string
	IDPrefix      string
	IDColumn      string
	TypeColumn    string
	PayloadColumn string
}

// Effect is what every data seed that writes one of Tables also does: PerTenant runs once per
// tenant written, with $1… bound to the tenant columns; Emit writes an event per row written.
type Effect struct {
	Tables    []string
	PerTenant string
	Emit      *Emit
}

// Emit describes the outbox event an effect writes.
type Emit struct {
	// Type is the event type, and the name of its contract.
	Type string
	// On lists the actions that emit: insert, update; empty for both.
	On []string
	// Per is "row" (an event per row written; empty means it) or "tenant" (an event per tenant
	// written).
	Per string
	// Payload is the event's JSON object template: the YAML mapping as written, its strings
	// interpolated; seedfile substitutes "$row.<column>", "$tenant.<column>" and
	// "$event.id|type|occurredAt" at any depth.
	Payload json.RawMessage
}

// dbSpec is a database's section as the file spells it, before interpolation.
type dbSpec struct {
	name string
	pos  pos

	url, envFile, environment value
	migrations                []dirSpec
	after, ensure             []value
	lockTimeout               value
	retries                   *int
	allowOutOfOrder           bool
	migrationsSchema          value
	stamp, schema, dump       value
	parallel                  int
	extensions                []value
	tenantColumns             []value
	roots                     []rootSpec
	tenantList                value
	seeds, fixtures           value
	logins                    []loginSpec
	lint                      Lint
	outbox                    *outboxSpec
	effects                   []effectSpec
}

// dirSpec is a migration source.
type dirSpec struct {
	name, path value
	create     bool
}

// rootSpec is a tenant root table and the tenant columns it fills.
type rootSpec struct {
	table string
	pos   pos
	cols  []pairSpec
}

// pairSpec is a key and its string value.
type pairSpec struct {
	key string
	pos pos
	val value
}

// loginSpec is a login.
type loginSpec struct {
	pos                           pos
	user, password, grant, revoke value
}

// outboxSpec is the outbox table.
type outboxSpec struct {
	pos                                     pos
	table, idPrefix, idColumn, typ, payload value
}

// effectSpec is an effect.
type effectSpec struct {
	pos       pos
	tables    []value
	perTenant value
	emit      *emitSpec
}

// emitSpec is an effect's event.
type emitSpec struct {
	pos     pos
	typ     value
	on      []value
	per     value
	payload *template
}

// decodeDatabase reads a database's section.
func decodeDatabase(d *decoder, db field) *dbSpec {
	s := &dbSpec{name: db.name, pos: db.pos}
	for _, f := range d.fields(db.node, db.key,
		"url", "envFile", "environment", "migrations", "after", "ensure", "lockTimeout", "retries",
		"allowOutOfOrder", "migrationsSchema", "stamp", "schema", "dump", "parallel", "extensions",
		"tenants", "seeds", "fixtures", "logins", "lint", "outbox", "effects") {
		switch f.name {
		case "url":
			s.url = d.str(f)
		case "envFile":
			s.envFile = d.str(f)
		case "environment":
			s.environment = d.str(f)
		case "migrations":
			s.migrations = decodeDirs(d, f)
		case "after":
			s.after = d.strs(f)
		case "ensure":
			s.ensure = d.strs(f)
		case "lockTimeout":
			s.lockTimeout = d.str(f)
		case "retries":
			if n, ok := d.integer(f); ok {
				s.retries = &n
			}
		case "allowOutOfOrder":
			s.allowOutOfOrder = d.boolean(f)
		case "migrationsSchema":
			s.migrationsSchema = d.str(f)
		case "stamp":
			s.stamp = d.str(f)
		case "schema":
			s.schema = d.str(f)
		case "dump":
			s.dump = d.str(f)
		case "parallel":
			if n, ok := d.integer(f); ok {
				if n < 1 {
					d.add(posOf(f.node, f.key), "must be 1 or more")
				}
				s.parallel = n
			}
		case "extensions":
			s.extensions = d.strs(f)
		case "tenants":
			decodeTenants(d, f, s)
		case "seeds":
			s.seeds = d.str(f)
		case "fixtures":
			s.fixtures = d.str(f)
		case "logins":
			s.logins = decodeLogins(d, f)
		case "lint":
			s.lint = decodeLint(d, f)
		case "outbox":
			s.outbox = decodeOutbox(d, f)
		case "effects":
			s.effects = decodeEffects(d, f)
		}
	}
	if !s.url.set {
		d.add(db.pos, "url is required")
	}
	if len(s.migrations) == 0 {
		d.add(db.pos, "migrations is required and lists at least one {name, path}")
	}
	if s.lint.TenantPolicies && len(s.tenantColumns) == 0 {
		d.add(db.pos, "lint.tenantPolicies needs tenants.columns")
	}
	if s.tenantList.set && len(s.tenantColumns) == 0 {
		d.add(db.pos, "tenants.list needs tenants.columns")
	}
	return s
}

// decodeDirs reads the migration sources.
func decodeDirs(d *decoder, f field) []dirSpec {
	items := d.items(f.node, f.key)
	out := make([]dirSpec, 0, len(items))
	names := map[string]bool{}
	var creates *dirSpec
	for i, it := range items {
		key := fmt.Sprintf("%s[%d]", f.key, i)
		var ds dirSpec
		for _, g := range d.fields(it, key, "name", "path", "create") {
			switch g.name {
			case "name":
				ds.name = d.str(g)
			case "path":
				ds.path = d.str(g)
			case "create":
				if ds.create = d.boolean(g); ds.create && creates != nil {
					d.add(posOf(g.node, g.key), "source %q is already where migrate create writes: mark one source", creates.name.text)
				}
			}
		}
		if ds.create && creates == nil {
			creates = &ds
		}
		at := posOf(it, key)
		switch {
		case !ds.name.set || ds.name.text == "":
			d.add(at, "name is required")
		case strings.ContainsAny(ds.name.text, "=/ "):
			d.add(ds.name.pos, "a source name has no =, / or space")
		case names[ds.name.text]:
			d.add(ds.name.pos, "source %q is listed twice", ds.name.text)
		}
		names[ds.name.text] = true
		if !ds.path.set {
			d.add(at, "path is required")
		}
		out = append(out, ds)
	}
	return out
}

// decodeTenants reads the tenants section.
func decodeTenants(d *decoder, f field, s *dbSpec) {
	for _, g := range d.fields(f.node, f.key, "columns", "roots", "list") {
		switch g.name {
		case "columns":
			s.tenantColumns = d.strs(g)
		case "roots":
			for _, r := range d.fields(g.node, g.key) {
				rs := rootSpec{table: r.name, pos: r.pos}
				for _, c := range d.fields(r.node, r.key) {
					if v := d.str(c); v.set {
						rs.cols = append(rs.cols, pairSpec{key: c.name, pos: c.pos, val: v})
					}
				}
				s.roots = append(s.roots, rs)
			}
		case "list":
			s.tenantList = d.str(g)
		}
	}
}

// decodeLogins reads the logins.
func decodeLogins(d *decoder, f field) []loginSpec {
	items := d.items(f.node, f.key)
	out := make([]loginSpec, 0, len(items))
	for i, it := range items {
		key := fmt.Sprintf("%s[%d]", f.key, i)
		l := loginSpec{pos: posOf(it, key)}
		for _, g := range d.fields(it, key, "user", "password", "grant", "revoke") {
			switch g.name {
			case "user":
				l.user = d.str(g)
			case "password":
				l.password = d.str(g)
			case "grant":
				l.grant = d.str(g)
			case "revoke":
				l.revoke = d.str(g)
			}
		}
		if !l.user.set {
			d.add(l.pos, "user is required")
		}
		if !l.password.set {
			d.add(l.pos, "password is required")
		}
		out = append(out, l)
	}
	return out
}

// decodeLint reads the lint switches.
func decodeLint(d *decoder, f field) Lint {
	var l Lint
	for _, g := range d.fields(f.node, f.key, "requireAfter", "tenantPolicies", "rerunSafeIndexes") {
		switch g.name {
		case "requireAfter":
			l.RequireAfter = d.boolean(g)
		case "tenantPolicies":
			l.TenantPolicies = d.boolean(g)
		case "rerunSafeIndexes":
			l.RerunSafeIndexes = d.boolean(g)
		}
	}
	return l
}

// decodeOutbox reads the outbox table.
func decodeOutbox(d *decoder, f field) *outboxSpec {
	o := &outboxSpec{pos: f.pos}
	for _, g := range d.fields(f.node, f.key, "table", "idPrefix", "idColumn", "type", "payload") {
		switch g.name {
		case "table":
			o.table = d.str(g)
		case "idPrefix":
			o.idPrefix = d.str(g)
		case "idColumn":
			o.idColumn = d.str(g)
		case "type":
			o.typ = d.str(g)
		case "payload":
			o.payload = d.str(g)
		}
	}
	for _, req := range []struct {
		v    value
		name string
	}{{o.table, "table"}, {o.typ, "type"}, {o.payload, "payload"}} {
		if !req.v.set {
			d.add(o.pos, "%s is required: the outbox's table, and its type and payload columns", req.name)
		}
	}
	return o
}

// decodeEffects reads the effects.
func decodeEffects(d *decoder, f field) []effectSpec {
	items := d.items(f.node, f.key)
	out := make([]effectSpec, 0, len(items))
	for i, it := range items {
		key := fmt.Sprintf("%s[%d]", f.key, i)
		e := effectSpec{pos: posOf(it, key)}
		for _, g := range d.fields(it, key, "tables", "perTenant", "emit") {
			switch g.name {
			case "tables":
				e.tables = d.strs(g)
			case "perTenant":
				e.perTenant = d.str(g)
			case "emit":
				e.emit = decodeEmit(d, g)
			}
		}
		if len(e.tables) == 0 {
			d.add(e.pos, "tables is required and lists at least one table")
		}
		if !e.perTenant.set && e.emit == nil {
			d.add(e.pos, "an effect has perTenant, emit or both")
		}
		out = append(out, e)
	}
	return out
}

// decodeEmit reads an effect's event.
func decodeEmit(d *decoder, f field) *emitSpec {
	e := &emitSpec{pos: f.pos}
	for _, g := range d.fields(f.node, f.key, "type", "on", "per", "payload") {
		switch g.name {
		case "type":
			e.typ = d.str(g)
		case "on":
			e.on = d.strs(g)
			for _, v := range e.on {
				if v.text != "insert" && v.text != "update" {
					d.add(v.pos, "%q: an event is emitted on insert or update", v.text)
				}
			}
		case "per":
			e.per = d.str(g)
			if e.per.set && e.per.text != "row" && e.per.text != "tenant" {
				d.add(e.per.pos, "%q: an event is emitted per row or per tenant", e.per.text)
			}
		case "payload":
			if _, ok := d.unwrap(g.node).(*ast.MappingNode); !ok {
				if _, ok := d.unwrap(g.node).(*ast.MappingValueNode); !ok {
					d.add(posOf(g.node, g.key), "must be a mapping: the event's JSON object")
					continue
				}
			}
			e.payload = d.decodeTemplate(g.node, g.key)
		}
	}
	if !e.typ.set {
		d.add(e.pos, "type is required: the event type")
	}
	return e
}

// resolve interpolates the database's values, except its URL, environment and logins, and checks
// them.
func (p *Project) resolve(s *dbSpec) (*Database, error) {
	ps := &problems{file: p.file}
	db := &Database{Name: s.name, project: p, spec: s, Parallel: s.parallel, AllowOutOfOrder: s.allowOutOfOrder, Lint: s.lint}
	env := p.env
	if s.envFile.set {
		if text, ok := interpolate(ps, s.envFile, p.env); ok {
			if rel, ok := p.path(ps, s.envFile, text); ok {
				db.EnvFile = rel
				vars, err := readEnvFile(p.Abs(rel), rel)
				if err != nil {
					ps.errs = append(ps.errs, err)
				}
				env = func(name string) (string, bool) {
					if v, ok := p.env(name); ok {
						return v, true
					}
					v, ok := vars[name]
					return v, ok
				}
			}
		}
	}
	db.env = env
	str := func(v value) string {
		if !v.set {
			return ""
		}
		out, _ := interpolate(ps, v, env)
		return out
	}
	strs := func(vs []value) []string {
		out := make([]string, len(vs))
		for i, v := range vs {
			out[i] = str(v)
		}
		return out
	}
	pathOf := func(v value) string {
		if !v.set {
			return ""
		}
		text, ok := interpolate(ps, v, env)
		if !ok {
			return ""
		}
		rel, _ := p.path(ps, v, text)
		return rel
	}
	for _, m := range s.migrations {
		db.Migrations = append(db.Migrations, migrate.Dir{Name: m.name.text, Path: pathOf(m.path)})
		if m.create || len(s.migrations) == 1 {
			db.CreateSource = m.name.text
		}
	}
	db.After, db.Ensure = strs(s.after), strs(s.ensure)
	if s.lockTimeout.set {
		db.LockTimeout = duration(ps, s.lockTimeout, str(s.lockTimeout))
	}
	if s.retries != nil {
		db.Retries = *s.retries
		if db.Retries <= 0 {
			db.Retries = -1
		}
	}
	db.MigrationsSchema = str(s.migrationsSchema)
	db.Stamp, db.Schema = pathOf(s.stamp), pathOf(s.schema)
	db.Dump = strings.Fields(str(s.dump))
	db.Extensions = strs(s.extensions)
	db.Seeds, db.Fixtures = pathOf(s.seeds), pathOf(s.fixtures)
	db.resolveTenants(ps, str)
	db.resolveOutbox(str)
	db.resolveEffects(ps, str)
	if err := ps.err(); err != nil {
		return nil, err
	}
	return db, nil
}

// resolveTenants interpolates the tenants section and checks the roots fill tenant columns.
func (db *Database) resolveTenants(ps *problems, str func(value) string) {
	s := db.spec
	for _, c := range s.tenantColumns {
		col := str(c)
		if slices.Contains(db.Tenants.Columns, col) {
			ps.add(c.pos, "tenant column %q is listed twice", col)
		}
		db.Tenants.Columns = append(db.Tenants.Columns, col)
	}
	if len(s.roots) > 0 {
		db.Tenants.Roots = make(map[string]map[string]string, len(s.roots))
	}
	for _, r := range s.roots {
		cols := make(map[string]string, len(r.cols))
		for _, c := range r.cols {
			if !slices.Contains(db.Tenants.Columns, c.key) {
				ps.add(c.pos, "%q is not one of tenants.columns", c.key)
			}
			cols[c.key] = str(c.val)
		}
		db.Tenants.Roots[r.table] = cols
	}
	db.Tenants.List = str(s.tenantList)
}

// resolveOutbox interpolates the outbox section.
func (db *Database) resolveOutbox(str func(value) string) {
	o := db.spec.outbox
	if o == nil {
		return
	}
	db.Outbox = &Outbox{
		Table: str(o.table), IDPrefix: str(o.idPrefix), IDColumn: str(o.idColumn),
		TypeColumn: str(o.typ), PayloadColumn: str(o.payload),
	}
	if db.Outbox.IDColumn == "" {
		db.Outbox.IDColumn = "id"
	}
}

// resolveEffects interpolates the effects and checks that events have an outbox to go to.
func (db *Database) resolveEffects(ps *problems, str func(value) string) {
	for _, e := range db.spec.effects {
		out := Effect{PerTenant: str(e.perTenant)}
		for _, t := range e.tables {
			out.Tables = append(out.Tables, str(t))
		}
		if e.emit != nil {
			if db.Outbox == nil {
				ps.add(e.emit.pos, "an effect that emits events needs the database's outbox")
			}
			em := &Emit{Type: str(e.emit.typ), Per: str(e.emit.per)}
			for _, o := range e.emit.on {
				em.On = append(em.On, str(o))
			}
			if e.emit.payload != nil {
				em.Payload = e.emit.payload.render(ps, db.env)
			}
			out.Emit = em
		}
		db.Effects = append(db.Effects, out)
	}
}

// lazyValue is a value interpolated the first time it is asked for, so a command that never
// needs it never needs its variables.
type lazyValue struct {
	done bool
	text string
	err  error
}

// get interpolates v once and checks the result with check, when not nil.
func (db *Database) get(l *lazyValue, v value, check func(ps *problems, text string) string) (string, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	if l.done {
		return l.text, l.err
	}
	l.done = true
	ps := &problems{file: db.project.file}
	if text, ok := interpolate(ps, v, db.env); ok {
		l.text = text
		if check != nil {
			l.text = check(ps, text)
		}
	}
	l.err = ps.err()
	if l.err != nil {
		l.text = ""
	}
	return l.text, l.err
}

// URL returns the database's connection string, interpolated. It never appears in a problem.
func (db *Database) URL() (string, error) {
	return db.get(&db.url, db.spec.url, func(ps *problems, text string) string {
		if text == "" {
			ps.add(db.spec.url.pos, "the URL is empty")
		}
		return text
	})
}

// Environment returns the environment the database is marked with on every up; empty when the
// file names none. It reads only the variables of the environment key, not the URL's.
func (db *Database) Environment() (seed.Env, error) {
	if !db.spec.environment.set {
		return "", nil
	}
	text, err := db.get(&db.environment, db.spec.environment, func(ps *problems, text string) string {
		return string(environment(ps, db.spec.environment, text))
	})
	return seed.Env(text), err
}

// Logins returns the login roles keel logins provisions, interpolated. Two logins, or a login and
// the migrator (the URL's user), may not share a user: each plays one role. Every problem is
// reported at once; no password appears in one.
func (db *Database) Logins() ([]Login, error) {
	u, err := db.URL()
	if err != nil {
		return nil, err
	}
	ps := &problems{file: db.project.file}
	migrator := ""
	if cfg, perr := pgconn.ParseConfig(u); perr != nil {
		ps.add(db.spec.url.pos, "the URL is not a connection string")
	} else {
		migrator = cfg.User
	}
	out := make([]Login, 0, len(db.spec.logins))
	users := map[string]pos{}
	for _, l := range db.spec.logins {
		str := func(v value) string {
			if !v.set {
				return ""
			}
			s, _ := interpolate(ps, v, db.env)
			return s
		}
		login := Login{User: str(l.user), Password: str(l.password), Grant: str(l.grant), Revoke: str(l.revoke)}
		out = append(out, login)
		if login.User == "" {
			ps.add(l.user.pos, "the user is empty")
			continue
		}
		if login.Password == "" {
			ps.add(l.password.pos, "the password of %s is empty", login.User)
		}
		if migrator != "" && strings.EqualFold(login.User, migrator) {
			ps.add(l.user.pos, "%s is the migrator, the URL's user: a login plays one role", login.User)
		}
		if login.Grant != "" && login.Grant == login.Revoke {
			ps.add(l.grant.pos, "%s both grants and revokes %s", login.User, login.Grant)
		}
		folded := strings.ToLower(login.User)
		if prev, ok := users[folded]; ok {
			ps.add(l.user.pos, "%s is also the login at line %d: a login plays one role", login.User, prev.line)
			continue
		}
		users[folded] = l.user.pos
	}
	for i, l := range out {
		if l.User == "" {
			continue
		}
		for j, o := range out {
			for _, r := range []struct{ name, verb string }{{o.Grant, "grants"}, {o.Revoke, "revokes"}} {
				if r.name != "" && strings.EqualFold(l.User, r.name) {
					ps.add(db.spec.logins[i].user.pos, "%s is also the role the login at line %d %s: a login is not a group role",
						l.User, db.spec.logins[j].pos.line, r.verb)
				}
			}
		}
	}
	if err := ps.err(); err != nil {
		return nil, err
	}
	return out, nil
}
