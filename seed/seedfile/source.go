package seedfile

import (
	"errors"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// source reads one seed file and the files it includes, confined to the seed file's directory
// tree, and remembers every file read so they join the seed's fingerprint.
type source struct {
	fsys  fs.FS
	dir   string
	root  string
	files []string
}

// newSource returns the source of the seed file at file in fsys, whose files messages name under
// dir.
func newSource(fsys fs.FS, dir, file string) *source {
	return &source{fsys: fsys, dir: dir, root: path.Dir(file)}
}

// name returns the path messages give the file at p of the source's FS.
func (s *source) name(p string) string {
	if s.dir == "" {
		return p
	}
	return path.Join(s.dir, p)
}

// resolve returns the FS path of rel, written in the file at from, refusing an empty, absolute or
// escaping path: every file a seed reads is inside the seed file's directory.
func (s *source) resolve(at pos, from, rel string) (string, error) {
	switch {
	case rel == "":
		return "", errorAt(at, "the path is empty")
	case path.IsAbs(rel) || strings.HasPrefix(rel, `\`) || strings.Contains(rel, ":"):
		return "", errorAt(at, "%q is not a relative path", rel)
	case strings.Contains(rel, `\`):
		return "", errorAt(at, "%q uses backslashes; write paths with /", rel)
	}
	p := path.Join(path.Dir(from), rel)
	inside := s.root == "." || p == s.root || strings.HasPrefix(p, s.root+"/")
	if !fs.ValidPath(p) || !inside || p == s.root {
		return "", errorAt(at, "%q is outside the seed file's directory", rel)
	}
	return p, nil
}

// read reads the file rel names from the file at from, recording it as an input.
func (s *source) read(at pos, from, rel string) (string, []byte, error) {
	p, err := s.resolve(at, from, rel)
	if err != nil {
		return "", nil, err
	}
	b, err := s.readPath(at, p)
	return p, b, err
}

// readPath reads the file at p, a path resolve returned, recording it as an input.
func (s *source) readPath(at pos, p string) ([]byte, error) {
	b, err := fs.ReadFile(s.fsys, p)
	if err != nil {
		return nil, errorAt(at, "read %s: %v", s.name(p), unwrapPathError(err))
	}
	if !slices.Contains(s.files, p) {
		s.files = append(s.files, p)
	}
	return b, nil
}

// unwrapPathError drops the path a *fs.PathError repeats, since the message already names it.
func unwrapPathError(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	return err
}
