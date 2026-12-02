package seedfile

import (
	"slices"
	"strings"
)

// include returns x, or the root of the file x includes when it is !include <path>. A file may
// not include itself, directly or through the files that include it.
func (l *loader) include(x node) node {
	for {
		tag, arg := x.tag()
		if tag != "!include" {
			return x
		}
		dead := node{d: x.d, dead: true}
		rel, ok := arg.scalar()
		if !ok {
			l.ps.add(x.at(), "!include takes a path")
			return dead
		}
		src := x.d.src
		p, err := src.resolve(x.at(), x.d.path, rel)
		if err != nil {
			l.ps.addErr(err)
			return dead
		}
		if p == x.d.path || slices.Contains(x.d.chain, p) {
			l.ps.add(x.at(), "!include %s: a file cannot include itself", rel)
			return dead
		}
		data, err := src.readPath(x.at(), p)
		if err != nil {
			l.ps.addErr(err)
			return dead
		}
		root, err := parseYAML(src.name(p), data, src)
		if err != nil {
			l.ps.addErr(err)
			return dead
		}
		root.d.path, root.d.chain = p, append(slices.Clone(x.d.chain), x.d.path)
		x = root
	}
}

// text returns the text of a scalar under key, reporting anything else.
func (l *loader) text(x node, key string) string {
	x = l.include(x)
	s, ok := x.scalar()
	if !ok && !x.dead {
		l.ps.add(x.at(), "%s takes a string", key)
	}
	return strings.TrimSpace(s)
}

// flag returns a boolean under key, reporting anything else.
func (l *loader) flag(x node, key string) bool {
	x = l.include(x)
	switch s, _ := x.scalar(); s {
	case "true":
		return true
	case "false":
		return false
	}
	if !x.dead {
		l.ps.add(x.at(), "%s takes true or false", key)
	}
	return false
}

// list returns the items of a sequence under key, reporting anything else; a scalar is a list of
// one.
func (l *loader) list(x node, key string) []node {
	x = l.include(x)
	if items, ok := x.sequence(); ok {
		return items
	}
	if _, ok := x.scalar(); ok {
		return []node{x}
	}
	if !x.dead {
		l.ps.add(x.at(), "%s takes a list", key)
	}
	return nil
}
