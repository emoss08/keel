package seed_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/emoss08/keel/seed"
)

func TestFingerprintsMatchThePlanWithoutADatabase(t *testing.T) {
	fsys := fstest.MapFS{"plants.yaml": {Data: []byte("- P1\n")}}
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "plants", Kind: seed.Reference, Run: noop, Inputs: seed.Files(fsys, "plants.yaml")})
	g.Add(seed.Seed{Name: "demo", Kind: seed.Fixture, Run: noop, Version: "2"})
	fps, err := g.Fingerprints()
	ok(t, err)
	eq(t, len(fps), 2)

	p, err := g.Plan(context.Background(), newDB(t), opts(nil))
	ok(t, err)
	for _, it := range p.Seeds {
		eq(t, fps[it.Seed.Name], it.Fingerprint)
	}

	fsys["plants.yaml"] = &fstest.MapFile{Data: []byte("- P2\n")}
	changed, err := g.Fingerprints()
	ok(t, err)
	if changed["plants"] == fps["plants"] {
		t.Fatal("an edited input left the fingerprint unchanged")
	}
	eq(t, changed["demo"], fps["demo"])
}

func TestFingerprintsReportRegistryProblems(t *testing.T) {
	g := seed.NewRegistry()
	g.Add(seed.Seed{Name: "broken", Kind: seed.Reference, Run: noop,
		Fingerprint: func() (string, error) { return "", errors.New("registry not loaded") }})
	fps, err := g.Fingerprints()
	if err == nil || !strings.Contains(err.Error(), "registry not loaded") || fps != nil {
		t.Fatalf("fingerprints %v, error %v", fps, err)
	}
}
