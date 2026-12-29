package files

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/edge"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/sites"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrProtected = errors.New("panel data is protected")
	ErrReadOnly  = errors.New("location is read-only")
	ErrSudo      = errors.New("sudo required")
	ErrExists    = errors.New("already exists")
	ErrConflict  = errors.New("file changed since it was read")
	ErrNotDir    = errors.New("not a directory")
	ErrIsDir     = errors.New("is a directory")
	ErrBinary    = errors.New("binary file")
	ErrTooLarge  = errors.New("file is too large")
)

func invalid(field, format string, args ...any) error {
	return fielderr.New(nil, field, format, args...)
}

type LinkedError struct{ Real []string }

func (e *LinkedError) Error() string {
	return "the path leads through a link out of its site folder, to " + strings.Join(e.Real, ", ") + "; to change files there, repeat the request with real_path set to every path named here"
}

func linked(errs ...error) error {
	var all LinkedError
	for _, err := range errs {
		var le *LinkedError
		switch {
		case errors.As(err, &le):
			for _, real := range le.Real {
				if !slices.Contains(all.Real, real) {
					all.Real = append(all.Real, real)
				}
			}
		case err != nil:
			return err
		}
	}
	if len(all.Real) == 0 {
		return nil
	}
	return &all
}

type Zone string

const (
	ZoneFree      Zone = "free"
	ZoneSudo      Zone = "sudo"
	ZoneReadOnly  Zone = "readonly"
	ZoneProtected Zone = "protected"
)

type Policy struct {
	Free      []string
	ReadOnly  []string
	Protected []string
	Viewable  []string
	EdgeConf  string
	Sensitive []string
	Fixed     []string
}

func (p Policy) sensitive(path string) bool {
	for _, v := range p.Sensitive {
		if fsutil.Within(v, path) {
			return true
		}
	}
	return false
}

func (p Policy) holdsProtected(path string) bool {
	for _, v := range p.Protected {
		if v != path && fsutil.Within(path, v) {
			return true
		}
	}
	return false
}

func secretName(name string) bool {
	return name == ".env" || strings.HasPrefix(name, ".env.")
}

func secretPath(path string) bool {
	for part := range strings.SplitSeq(path, string(filepath.Separator)) {
		if secretName(part) {
			return true
		}
	}
	return false
}

func (p Policy) edgeSecret(path string) bool {
	if !fsutil.Within(p.EdgeConf, path) || path == p.EdgeConf {
		return false
	}
	rel, err := filepath.Rel(p.EdgeConf, path)
	if err != nil {
		return false
	}
	for part := range strings.SplitSeq(rel, string(filepath.Separator)) {
		if part == edge.AuthDir || part == filepath.Base(sites.GuardFile) {
			return true
		}
	}
	return false
}

func (p Policy) holdsEdgeSecret(path string) bool {
	if p.edgeSecret(path) {
		return true
	}
	if !fsutil.Within(p.EdgeConf, path) && !fsutil.Within(path, p.EdgeConf) {
		return false
	}
	found := false
	_ = filepath.WalkDir(path, func(q string, _ fs.DirEntry, err error) error {
		if err == nil && p.edgeSecret(q) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

func (p Policy) zone(path string) Zone {
	for _, v := range p.Viewable {
		if fsutil.Within(v, path) {
			return ZoneReadOnly
		}
	}
	for _, v := range p.Protected {
		if fsutil.Within(v, path) {
			return ZoneProtected
		}
	}
	for _, v := range p.ReadOnly {
		if fsutil.Within(v, path) {
			return ZoneReadOnly
		}
	}
	for _, v := range p.Free {
		if fsutil.Within(v, path) {
			return ZoneFree
		}
	}
	return ZoneSudo
}

func (p Policy) managed(path string) bool {
	for _, v := range p.Viewable {
		if fsutil.Within(v, path) {
			return true
		}
	}
	return false
}

func clean(field, p string) (string, error) {
	if p == "" || !filepath.IsAbs(p) {
		return "", invalid(field, "must be an absolute path")
	}
	if strings.ContainsRune(p, 0) {
		return "", invalid(field, "contains a NUL byte")
	}
	return filepath.Clean(p), nil
}

func location(p string) string {
	if p == "/" {
		return p
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return p
	}
	return filepath.Join(dir, filepath.Base(p))
}

func ancestorReal(p string) string {
	dir, tail := filepath.Dir(p), filepath.Base(p)
	for dir != "/" {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, tail)
		}
		dir, tail = filepath.Dir(dir), filepath.Join(filepath.Base(dir), tail)
	}
	return p
}

func resolved(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return location(p)
	}
	return r
}

func validName(field, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") || len(name) > 255 {
		return invalid(field, "invalid file name")
	}
	return nil
}

func notExist(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}
