package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/licensecheck"

	"github.com/ingrest-dev/ingrest/internal/notices"
)

const (
	goFile  = "internal/notices/" + notices.GoFile
	stdName = "go"
)

var (
	arches    = []string{"amd64", "arm64"}
	mains     = []string{"./cmd/ingrest", "./cmd/ingrest-dns"}
	licenseRe = regexp.MustCompile(`(?i)^(licen[cs]e|copying)([-._].*)?$`)
	noticeRe  = regexp.MustCompile(`(?i)^notice([-._].*)?$`)
)

//go:embed upstream
var upstream embed.FS

var webUpstream = map[string]string{
	"@scalar/":               "scalar_scalar.txt",
	"@headlessui/vue":        "tailwindlabs_headlessui.txt",
	"@ai-sdk/provider-utils": "vercel_ai.txt",
	"@ai-sdk/provider":       "vercel_ai.txt",
	"ai":                     "vercel_ai.txt",
}

func upstreamText(name string) string {
	for prefix, file := range webUpstream {
		if name == prefix || strings.HasSuffix(prefix, "/") && strings.HasPrefix(name, prefix) {
			raw, err := upstream.ReadFile("upstream/" + file)
			if err == nil {
				return strings.TrimSpace(string(raw))
			}
		}
	}
	return ""
}

type override struct {
	spdx   string
	reason string
	extra  []string
	skip   []string
}

var overrides = map[string]override{
	"github.com/eclipse/paho.golang": {
		spdx:   "BSD-3-Clause",
		reason: "dual EPL-2.0 or Eclipse Distribution License 1.0 (BSD-3-Clause); used under EDL",
		extra:  []string{"edl-v10"},
	},
	"github.com/opencontainers/go-digest": {
		spdx:   "Apache-2.0",
		reason: "LICENSE.docs (CC-BY-SA-4.0) covers documentation that is not linked into the binary",
		skip:   []string{"LICENSE.docs"},
	},
}

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = writeGo()
	case len(os.Args) == 5 && os.Args[1] == "web":
		err = writeWeb(os.Args[2], os.Args[3], os.Args[4])
	default:
		err = errors.New("usage: notices | notices web <vite licenses.json> <node_modules> <out web.json>")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "notices:", err)
		os.Exit(1)
	}
}

type module struct {
	Path    string
	Version string
	Dir     string
	Main    bool
	Replace *module
}

type pkg struct {
	Dir      string
	Standard bool
	Module   *module
}

type linked struct {
	path, version, dir string
	pkgDirs            []string
}

func linkedModules() ([]*linked, error) {
	byPath := map[string]*linked{}
	for _, arch := range arches {
		cmd := exec.CommandContext(context.Background(), "go", append([]string{"list", "-deps", "-json=Dir,Standard,Module"}, mains...)...)
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=-mod=readonly")
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("go list (%s): %w", arch, err)
		}
		dec := json.NewDecoder(bytes.NewReader(out))
		for {
			var p pkg
			if err := dec.Decode(&p); err == io.EOF {
				break
			} else if err != nil {
				return nil, err
			}
			if p.Standard || p.Module == nil || p.Module.Main {
				continue
			}
			m := p.Module
			if m.Replace != nil {
				m = m.Replace
			}
			l := byPath[m.Path]
			if l == nil {
				l = &linked{path: m.Path, version: m.Version, dir: m.Dir}
				byPath[m.Path] = l
			}
			if !slices.Contains(l.pkgDirs, p.Dir) {
				l.pkgDirs = append(l.pkgDirs, p.Dir)
			}
		}
	}
	out := make([]*linked, 0, len(byPath))
	for _, l := range byPath {
		if l.dir == "" {
			return nil, fmt.Errorf("%s: module is not downloaded", l.path)
		}
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b *linked) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

func filesIn(dir string, re *regexp.Regexp) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && re.MatchString(e.Name()) {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

func readText(p string) (string, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(strings.ReplaceAll(string(raw), "\r\n", "\n")), nil
}

func classify(text string) []string {
	cov := licensecheck.Scan([]byte(text))
	if cov.Percent < 75 {
		return nil
	}
	var ids []string
	for _, m := range cov.Match {
		if !m.IsURL && !slices.Contains(ids, m.ID) {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

func moduleNotices(l *linked) (license, notice, spdx string, err error) {
	var texts, labels []string
	var ids []string
	o, overridden := overrides[l.path]
	add := func(dir string) error {
		files, err := filesIn(dir, licenseRe)
		if err != nil {
			return err
		}
		if dir == l.dir {
			for _, x := range o.extra {
				files = append(files, filepath.Join(dir, x))
			}
		}
		for _, f := range files {
			if dir == l.dir && slices.Contains(o.skip, filepath.Base(f)) {
				continue
			}
			t, err := readText(f)
			if err != nil {
				return err
			}
			if t == "" || slices.Contains(texts, t) {
				continue
			}
			texts = append(texts, t)
			rel, _ := filepath.Rel(l.dir, f)
			labels = append(labels, filepath.ToSlash(rel))
			got := classify(t)
			if len(got) == 0 && !overridden {
				return fmt.Errorf("%s: license not recognized: add an override after reading it", filepath.ToSlash(rel))
			}
			for _, id := range got {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
		return nil
	}
	if err := add(l.dir); err != nil {
		return "", "", "", err
	}
	for _, d := range l.pkgDirs {
		for ; d != l.dir && strings.HasPrefix(d, l.dir+string(filepath.Separator)); d = filepath.Dir(d) {
			if err := add(d); err != nil {
				return "", "", "", err
			}
		}
	}
	if len(texts) == 0 {
		return "", "", "", errors.New("no license file")
	}
	if len(texts) == 1 {
		license = texts[0]
	} else {
		parts := make([]string, len(texts))
		for i, t := range texts {
			parts[i] = "== " + labels[i] + " ==\n\n" + t
		}
		license = strings.Join(parts, "\n\n")
	}
	spdx = strings.Join(ids, " AND ")
	if overridden {
		spdx = o.spdx
	}
	if spdx == "" {
		return "", "", "", errors.New("license not recognized: add an override after reading it")
	}
	files, err := filesIn(l.dir, noticeRe)
	if err != nil {
		return "", "", "", err
	}
	var ns []string
	for _, f := range files {
		t, err := readText(f)
		if err != nil {
			return "", "", "", err
		}
		if t != "" {
			ns = append(ns, t)
		}
	}
	return license, strings.Join(ns, "\n\n"), spdx, nil
}

func goSet() (notices.NoticeSet, error) {
	mods, err := linkedModules()
	if err != nil {
		return notices.NoticeSet{}, err
	}
	set := notices.NewSet()
	std, err := goToolchain()
	if err != nil {
		return set, err
	}
	std.License = set.Put(std.License)
	set.Components = append(set.Components, std)
	var errs []error
	for _, l := range mods {
		license, notice, spdx, err := moduleNotices(l)
		if err == nil {
			err = notices.Check(spdx)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", l.path, l.version, err))
			continue
		}
		set.Components = append(set.Components, notices.NoticeComponent{Name: l.path, Version: l.version, SPDX: spdx, License: set.Put(license), Notice: set.Put(notice)})
	}
	set.Sort()
	return set, errors.Join(errs...)
}

func goEnv(name string) (string, error) {
	out, err := exec.CommandContext(context.Background(), "go", "env", name).Output()
	return strings.TrimSpace(string(out)), err
}

func goToolchain() (notices.NoticeComponent, error) {
	version, err := goEnv("GOVERSION")
	if err != nil {
		return notices.NoticeComponent{}, err
	}
	root, err := goEnv("GOROOT")
	if err != nil {
		return notices.NoticeComponent{}, err
	}
	text, err := readText(filepath.Join(root, "LICENSE"))
	if err != nil {
		return notices.NoticeComponent{}, fmt.Errorf("go toolchain license: %w", err)
	}
	return notices.NoticeComponent{Name: stdName, Version: version, SPDX: "BSD-3-Clause", License: text}, nil
}

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(raw, '\n'), 0o600)
}

func writeGo() error {
	set, err := goSet()
	if err != nil {
		return err
	}
	return writeJSON(goFile, set)
}

type viteEntry struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Identifier string `json:"identifier"`
	Text       string `json:"text"`
}

func writeWeb(file, nodeModules, out string) error {
	defer func() {
		_ = os.Remove(file)
		_ = os.Remove(filepath.Dir(file))
	}()
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var entries []viteEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	dirs, err := packageDirs(nodeModules)
	if err != nil {
		return err
	}
	set := notices.NewSet()
	var errs []error
	for _, e := range entries {
		text := strings.TrimSpace(strings.ReplaceAll(e.Text, "\r\n", "\n"))
		if text == "" {
			text = upstreamText(e.Name)
		}
		err := notices.Check(e.Identifier)
		if err == nil && text == "" {
			err = errors.New("no license file")
		}
		var notice string
		if err == nil {
			notice, err = webNotice(dirs[e.Name+"@"+e.Version])
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %s: %w", e.Name, e.Version, err))
			continue
		}
		set.Components = append(set.Components, notices.NoticeComponent{Name: e.Name, Version: e.Version, SPDX: e.Identifier, License: set.Put(text), Notice: set.Put(notice)})
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	set.Sort()
	return writeJSON(out, set)
}

func webNotice(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	files, err := filesIn(dir, noticeRe)
	if err != nil {
		return "", err
	}
	var ns []string
	for _, f := range files {
		t, err := readText(f)
		if err != nil {
			return "", err
		}
		if t != "" {
			ns = append(ns, t)
		}
	}
	return strings.Join(ns, "\n\n"), nil
}

func packageRoot(dir string) bool {
	parent := filepath.Dir(dir)
	if strings.HasPrefix(filepath.Base(parent), "@") {
		parent = filepath.Dir(parent)
	}
	return filepath.Base(parent) == "node_modules"
}

func packageDirs(root string) (map[string]string, error) {
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != root {
			return filepath.SkipDir
		}
		if d.Name() != "package.json" || d.IsDir() || !packageRoot(filepath.Dir(p)) {
			return nil
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		var meta struct{ Name, Version string }
		if json.Unmarshal(raw, &meta) == nil && meta.Name != "" {
			key := meta.Name + "@" + meta.Version
			if _, ok := out[key]; !ok {
				out[key] = filepath.Dir(p)
			}
		}
		return nil
	})
	return out, err
}
