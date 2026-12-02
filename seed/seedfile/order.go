package seedfile

import (
	"slices"
	"strings"
)

// order resolves after: names, refuses cycles between seeds and within a seed, and sorts each
// seed's blocks so every block runs after the blocks it names.
func (l *loader) order() {
	for _, f := range l.files {
		for _, a := range f.after {
			to, ok := l.byName[a.name]
			switch {
			case !ok:
				l.ps.add(a.at, "after: unknown seed %s", a.name)
			case to == f:
				l.ps.add(a.at, "after: a seed cannot run after itself")
			default:
				f.deps = append(f.deps, dep{to: to, at: a.at, what: "after " + a.name})
			}
		}
	}
	l.seedCycles()
	for _, f := range l.files {
		l.sortBlocks(f)
	}
}

// seedCycles reports every cycle of seeds, each with the refs that make it.
func (l *loader) seedCycles() {
	const (
		unseen = iota
		open
		done
	)
	state := map[*seedFile]int{}
	reported := map[string]bool{}
	var path []dep
	var visit func(f *seedFile)
	visit = func(f *seedFile) {
		state[f] = open
		for _, d := range f.deps {
			switch state[d.to] {
			case open:
				start := slices.IndexFunc(path, func(p dep) bool { return p.to == d.to })
				l.reportCycle(d.to, append(slices.Clone(path[start+1:]), d), reported)
			case unseen:
				path = append(path, d)
				visit(d.to)
				path = path[:len(path)-1]
			}
		}
		state[f] = done
	}
	for _, f := range l.files {
		if state[f] == unseen {
			path = append(path[:0], dep{to: f})
			visit(f)
		}
	}
}

// reportCycle reports the cycle that starts at first and follows steps, once per set of seeds.
func (l *loader) reportCycle(first *seedFile, steps []dep, reported map[string]bool) {
	names := []string{first.name}
	parts := make([]string, 0, len(steps))
	for _, s := range steps {
		names = append(names, s.to.name)
		parts = append(parts, s.what+" at "+s.at.String())
	}
	key := slices.Clone(names)
	slices.Sort(key)
	k := strings.Join(slices.Compact(key), ",")
	if reported[k] {
		return
	}
	reported[k] = true
	l.ps.add(first.at, "seeds %s run after each other in a cycle: %s", strings.Join(names, " → "),
		strings.Join(parts, "; "))
}

// sortBlocks orders f's blocks so each runs after the blocks it names, otherwise in file order,
// and reports blocks that name each other.
func (l *loader) sortBlocks(f *seedFile) {
	placed := make(map[*block]bool, len(f.blocks))
	out := make([]*block, 0, len(f.blocks))
	for len(out) < len(f.blocks) {
		progress := false
		for _, b := range f.blocks {
			if placed[b] || slices.ContainsFunc(b.deps, func(d *block) bool { return !placed[d] }) {
				continue
			}
			placed[b] = true
			out = append(out, b)
			progress = true
			break
		}
		if progress {
			continue
		}
		var stuck []string
		for _, b := range f.blocks {
			if !placed[b] {
				stuck = append(stuck, b.table+" at "+b.at.String())
				placed[b] = true
				out = append(out, b)
			}
		}
		l.ps.add(f.at, "table blocks name each other's rows in a cycle: %s", strings.Join(stuck, ", "))
	}
	f.blocks = out
}
