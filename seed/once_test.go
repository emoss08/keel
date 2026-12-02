package seed_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/emoss08/keel/seed"
)

func TestOnceRunsOnceEverywhereAndReportsDrift(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	fsys := fstest.MapFS{"backfill.sql": {Data: []byte("v1")}}
	c := newCounter()
	g := seed.NewRegistry()
	once := g.Add(seed.Seed{Name: "backfill", Kind: seed.Once, Inputs: seed.Files(fsys, "backfill.sql"),
		Run: c.run("backfill")})
	g.Add(seed.Seed{Name: "after_once", Kind: seed.Reference, After: []*seed.Seed{once}, Run: c.run("after_once")})
	o := opts(nil)
	o.Environment = seed.Production

	rep := must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "backfill").Reason, seed.New)
	eq(t, result(t, rep, "backfill").Ran, true)
	eq(t, c.count("backfill"), 1)
	eq(t, scalar[string](t, d, "SELECT kind FROM keel_seeds WHERE name = 'backfill'"), "once")

	o.Force = true
	rep = must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "backfill").Reason, seed.OnceApplied)
	eq(t, result(t, rep, "backfill").Ran, false)
	eq(t, result(t, rep, "after_once").Reason, seed.Forced)
	eq(t, c.count("backfill"), 1)
	o.Force = false

	plan := must(g.Plan(ctx, d, o))(t)
	eq(t, item(t, plan, "backfill").Drifted, false)
	eq(t, item(t, plan, "backfill").Detail, "once seeds run once")

	fsys["backfill.sql"] = &fstest.MapFile{Data: []byte("v2")}
	plan = must(g.Plan(ctx, d, o))(t)
	it := item(t, plan, "backfill")
	eq(t, it.Reason, seed.OnceApplied)
	eq(t, it.Run, false)
	eq(t, it.Drifted, true)
	eq(t, strings.Join(it.Changed, ","), "backfill.sql")
	eq(t, it.Detail, "once seeds run once; changed since applied: inputs changed: backfill.sql")

	rep = must(g.Apply(ctx, d, o))(t)
	eq(t, result(t, rep, "backfill").Ran, false)
	eq(t, c.count("backfill"), 1)

	st := must(g.Status(ctx, d))(t)
	eq(t, st[0].Name, "backfill")
	eq(t, st[0].State, seed.Drifted)
	eq(t, st[0].State.String(), "drifted")
	eq(t, st[0].Kind, seed.Once)
	eq(t, st[0].Reason, seed.OnceApplied)
	eq(t, strings.Join(st[0].Changed, ","), "backfill.sql")

	pruned := seed.NewRegistry()
	removed := must(pruned.Status(ctx, d))(t)
	eq(t, len(removed), 2)
	eq(t, removed[1].Name, "backfill")
	eq(t, removed[1].State, seed.Removed)
	eq(t, removed[1].Kind, seed.Once)
}

func TestOnceAndFixtureDriftNamesEveryChange(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	code := "a"
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "fix", Kind: seed.Fixture, Version: "1", Run: noop,
		Fingerprint: func() (string, error) { return code, nil }})
	must(g.Apply(ctx, d, opts(nil)))(t)

	g2 := seed.NewRegistry()
	g2.Add(seed.Seed{Name: "fix", Kind: seed.Fixture, Version: "2", Run: noop,
		Fingerprint: func() (string, error) { return "b", nil }})
	it := item(t, must(g2.Plan(ctx, d, opts(nil)))(t), "fix")
	eq(t, it.Drifted, true)
	eq(t, it.Changed == nil, true)
	eq(t, it.Detail, `fixtures run once; changed since applied: version "1" → "2"; Fingerprint function result changed`)
}

func TestFingerprintErrorsNameTheSeed(t *testing.T) {
	ctx := context.Background()
	d := newDB(t)
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "failing", Kind: seed.Reference, Run: noop,
		Fingerprint: func() (string, error) { return "", errors.New("the catalog is unreadable") }})
	g.Add(seed.Seed{Name: "panicking", Kind: seed.Reference, Run: noop,
		Fingerprint: func() (string, error) { panic("no catalog") }})
	want := `seed: seed "failing": Fingerprint: the catalog is unreadable` + "\n" +
		`seed: seed "panicking": Fingerprint panicked: no catalog`
	eq(t, g.Validate().Error(), want)
	_, err := g.Plan(ctx, d, opts(nil))
	eq(t, err.Error(), want)
	_, err = g.Status(ctx, d)
	eq(t, err.Error(), want)
	_, err = g.Apply(ctx, d, opts(nil))
	eq(t, err.Error(), want)
	_, err = seed.ApplyTenant(ctx, d, g, seed.Tenant{Key: "t1"}, opts(nil))
	eq(t, err.Error(), want)
	eq(t, scalar[bool](t, d, "SELECT to_regclass('keel_seeds') IS NULL"), true)
}
