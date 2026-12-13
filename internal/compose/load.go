package compose

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/compose-spec/compose-go/v2/dotenv"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type Source struct {
	Name     string
	Dir      string
	File     string
	Content  string
	More     []File
	Env      map[string]string
	Profiles []string
	Root     string
	Loaded   func(path string)
}

type File struct {
	Name    string
	Content string
}

func ParseEnv(env string) (map[string]string, error) {
	m, err := ParseDotenv([]byte(env))
	if err != nil {
		return nil, &fielderr.Error{Field: "env", Msg: err.Error()}
	}
	return m, nil
}

func ParseDotenv(data []byte) (map[string]string, error) {
	m, err := dotenv.UnmarshalBytesWithLookup(bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF")), func(string) (string, bool) { return "", false })
	if err != nil {
		return nil, errors.New(envError(err))
	}
	return m, nil
}

var envEcho = regexp.MustCompile(`^(line \d+: )(unterminated quoted value|unexpected character)`)

func envError(err error) string {
	msg := err.Error()
	if m := envEcho.FindStringSubmatch(msg); m != nil {
		if m[2] == "unexpected character" {
			return m[1] + "unexpected character in a variable name"
		}
		return m[1] + m[2]
	}
	return msg
}

func Load(ctx context.Context, src Source) (*types.Project, error) {
	if strings.TrimSpace(src.Content) == "" {
		return nil, &fielderr.Error{Field: "compose", Msg: "compose file is empty"}
	}
	main := filepath.Join(src.Dir, src.File)
	files := []types.ConfigFile{{Filename: main, Content: []byte(src.Content)}}
	for _, f := range src.More {
		files = append(files, types.ConfigFile{Filename: filepath.Join(src.Dir, f.Name), Content: []byte(f.Content)})
	}
	details := types.ConfigDetails{
		WorkingDir:  src.Dir,
		ConfigFiles: files,
		Environment: src.Env,
	}
	p, err := loader.LoadWithContext(ctx, details, func(o *loader.Options) {
		o.SetProjectName(src.Name, true)
		o.SkipResolveEnvironment = true
		o.SkipResolveLabels = true
		o.SkipInclude = true
		o.ResourceLoaders = []loader.ResourceLoader{confinedLoader{dir: src.Dir, root: cmp.Or(src.Root, src.Dir), loaded: src.Loaded}}
		if src.Profiles != nil {
			o.Profiles = src.Profiles
		}
	})
	if err != nil {
		msg, field, hit := err.Error(), "compose", ""
		for _, f := range src.More {
			if full := filepath.Join(src.Dir, f.Name); len(full) > len(hit) && strings.Contains(msg, full) {
				field, hit = "compose:"+f.Name, full
			}
		}
		if hit != "" {
			msg = strings.TrimPrefix(msg, hit+": ")
		}
		msg = strings.TrimPrefix(msg, main+": ")
		if len(src.More) > 0 {
			msg = strings.ReplaceAll(msg, filepath.Clean(src.Dir)+"/", "")
		}
		return nil, &fielderr.Error{Field: field, Msg: msg}
	}
	if len(p.Services) == 0 {
		return nil, &fielderr.Error{Field: "compose", Msg: "no services defined"}
	}
	return p, nil
}

type confinedLoader struct {
	dir, root string
	loaded    func(string)
}

func (l confinedLoader) abs(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(l.dir, p)
}

func (l confinedLoader) Accept(string) bool { return true }

func (l confinedLoader) Load(_ context.Context, p string) (string, error) {
	real, err := filepath.EvalSymlinks(l.abs(p))
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(l.root)
	if err != nil {
		root = l.root
	}
	if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("%s is outside the project directory", p)
	}
	if l.loaded != nil {
		l.loaded(real)
	}
	return real, nil
}

func (l confinedLoader) Dir(p string) string {
	rel, err := filepath.Rel(l.dir, filepath.Dir(l.abs(p)))
	if err != nil {
		return filepath.Dir(l.abs(p))
	}
	return rel
}
