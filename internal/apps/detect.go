package apps

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/upstream"
)

type DetectedItem struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Kind    string `json:"kind" enum:"framework,runtime,package_manager,tool"`
	Icon    string `json:"icon" doc:"Short key for the UI icon"`
}

type Detection struct {
	Ref     string            `json:"ref" doc:"Branch or tag that was inspected"`
	Items   []DetectedItem    `json:"items"`
	Builder string            `json:"builder,omitempty" enum:"railpack,dockerfile,static,compose"`
	Port    int               `json:"port,omitempty"`
	Image   string            `json:"image,omitempty" doc:"Static builder: image to build in"`
	Install string            `json:"install,omitempty"`
	Command string            `json:"command,omitempty"`
	Start   string            `json:"start,omitempty"`
	Output  string            `json:"output,omitempty"`
	Release string            `json:"release,omitempty"`
	LFS     bool              `json:"lfs" doc:"The repository stores files in Git LFS"`
	Compose []string          `json:"compose,omitempty" doc:"Compose files found in the project directory"`
	Files   []DetectedCompose `json:"compose_files,omitempty" doc:"What each compose file defines, with every profile enabled"`
	Service string            `json:"service,omitempty" doc:"Compose builder: suggested web service"`
}

type DetectedCompose struct {
	File     string                   `json:"file"`
	Profiles []string                 `json:"profiles"`
	Services []DetectedComposeService `json:"services"`
	Error    string                   `json:"error,omitempty" doc:"Why the file could not be read; the deploy shows the same error"`
}

type DetectedComposeService struct {
	Name     string   `json:"name"`
	Image    string   `json:"image,omitempty"`
	Build    bool     `json:"build" doc:"Built from the repository"`
	Profiles []string `json:"profiles"`
	Ports    []int    `json:"ports" doc:"Container ports the service publishes or exposes"`
}

type SourceDetect struct {
	SourceCheck
	Ref string `json:"ref" minLength:"1" maxLength:"200" doc:"Branch or tag to inspect"`
}

var (
	exposeRe  = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d+)`)
	versionRe = regexp.MustCompile(`\d+(\.\d+)*`)
)

type packageJSON struct {
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
	PackageManager  string            `json:"packageManager"`
	Engines         map[string]string `json:"engines"`
}

func (p packageJSON) dep(name string) (string, bool) {
	if v, ok := p.Dependencies[name]; ok {
		return v, true
	}
	v, ok := p.DevDependencies[name]
	return v, ok
}

func cleanVersion(v string) string {
	m := versionRe.FindString(v)
	parts := strings.Split(m, ".")
	if len(parts) > 2 {
		parts = parts[:2]
	}
	return strings.Join(parts, ".")
}

func exists(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}

func readSmall(root, name string) string {
	f, err := os.Open(filepath.Join(root, name))
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, 256<<10)
	n, _ := f.Read(buf)
	return string(buf[:n])
}

func detect(ctx context.Context, repo, root string) Detection {
	dir := filepath.Join(repo, filepath.FromSlash(root))
	d := Detection{Items: []DetectedItem{}}
	add := func(name, version, kind, icon string) {
		d.Items = append(d.Items, DetectedItem{Name: name, Version: version, Kind: kind, Icon: icon})
	}
	for _, f := range []string{".gitattributes", filepath.Join(root, ".gitattributes")} {
		if strings.Contains(readSmall(repo, f), "filter=lfs") {
			d.LFS = true
		}
	}
	for _, f := range []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"} {
		if exists(dir, f) {
			d.Compose = append(d.Compose, f)
			d.Files = append(d.Files, detectCompose(ctx, dir, f))
		}
	}
	if df := readSmall(dir, "Dockerfile"); df != "" {
		add("Dockerfile", "", "tool", "docker")
		d.Builder = "dockerfile"
		if m := exposeRe.FindStringSubmatch(df); m != nil {
			d.Port, _ = strconv.Atoi(m[1])
		}
	}
	if raw := readSmall(dir, "package.json"); raw != "" {
		var p packageJSON
		_ = json.Unmarshal([]byte(raw), &p)
		d.detectNode(dir, p, add)
	}
	if raw := readSmall(dir, "composer.json"); raw != "" {
		var c struct {
			Require map[string]string `json:"require"`
		}
		_ = json.Unmarshal([]byte(raw), &c)
		if v, ok := c.Require["php"]; ok {
			add("PHP", cleanVersion(v), "runtime", "php")
		}
		switch {
		case c.Require["laravel/framework"] != "":
			add("Laravel", cleanVersion(c.Require["laravel/framework"]), "framework", "laravel")
			d.Release = "php artisan migrate --force"
		case c.Require["symfony/framework-bundle"] != "":
			add("Symfony", cleanVersion(c.Require["symfony/framework-bundle"]), "framework", "symfony")
		}
		add("Composer", "", "package_manager", "composer")
		d.suggestRailpack(8080)
	}
	if raw := readSmall(dir, "go.mod"); raw != "" {
		v := ""
		sc := bufio.NewScanner(strings.NewReader(raw))
		for sc.Scan() {
			if f := strings.Fields(sc.Text()); len(f) == 2 && f[0] == "go" {
				v = cleanVersion(f[1])
			}
		}
		add("Go", v, "runtime", "go")
		d.suggestRailpack(8080)
	}
	py := readSmall(dir, "requirements.txt") + readSmall(dir, "pyproject.toml")
	if py != "" || exists(dir, "Pipfile") {
		add("Python", strings.TrimSpace(readSmall(dir, ".python-version")), "runtime", "python")
		low := strings.ToLower(py)
		switch {
		case strings.Contains(low, "django"):
			add("Django", "", "framework", "django")
			d.Release = "python manage.py migrate --noinput"
		case strings.Contains(low, "fastapi"):
			add("FastAPI", "", "framework", "fastapi")
		case strings.Contains(low, "flask"):
			add("Flask", "", "framework", "flask")
		}
		d.suggestRailpack(8000)
	}
	if gem := readSmall(dir, "Gemfile"); gem != "" {
		add("Ruby", "", "runtime", "ruby")
		if strings.Contains(gem, "'rails'") || strings.Contains(gem, `"rails"`) {
			add("Rails", "", "framework", "rails")
			d.Release = "bin/rails db:migrate"
		}
		d.suggestRailpack(3000)
	}
	if exists(dir, "Cargo.toml") {
		add("Rust", "", "runtime", "rust")
		d.suggestRailpack(8080)
	}
	if d.Builder == "" && len(d.Items) == 0 && exists(dir, "index.html") {
		add("HTML", "", "framework", "html")
	}
	if len(d.Files) > 0 {
		d.suggestCompose(d.Files[0])
	}
	return d
}

func detectCompose(ctx context.Context, dir, file string) DetectedCompose {
	out := DetectedCompose{File: file, Profiles: []string{}, Services: []DetectedComposeService{}}
	p, err := loadComposeAt(ctx, "detect", dir, dir, file, nil, []string{"*"}, nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	profiles := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		svc := p.Services[name]
		cs := DetectedComposeService{Name: name, Image: svc.Image, Build: svc.Build != nil, Profiles: slices.Clone(svc.Profiles), Ports: []int{}}
		if cs.Profiles == nil {
			cs.Profiles = []string{}
		}
		for _, pr := range svc.Profiles {
			profiles[pr] = true
		}
		for _, pt := range svc.Ports {
			if pt.Target > 0 && !slices.Contains(cs.Ports, int(pt.Target)) {
				cs.Ports = append(cs.Ports, int(pt.Target))
			}
		}
		for _, e := range svc.Expose {
			port, _, _ := strings.Cut(e, "/")
			if n, err := strconv.Atoi(port); err == nil && n > 0 && !slices.Contains(cs.Ports, n) {
				cs.Ports = append(cs.Ports, n)
			}
		}
		out.Services = append(out.Services, cs)
	}
	out.Profiles = slices.Sorted(maps.Keys(profiles))
	return out
}

func (d *Detection) suggestCompose(f DetectedCompose) {
	if f.Error != "" || len(f.Services) == 0 {
		return
	}
	multi := len(f.Services) > 1
	if !multi && d.Builder != "" {
		return
	}
	d.Builder, d.Port, d.Service = BuilderCompose, 0, ""
	var pick *DetectedComposeService
	for _, prefer := range []string{"web", "app", "frontend", "nginx", "caddy", "server"} {
		for i := range f.Services {
			if s := &f.Services[i]; s.Name == prefer && len(s.Ports) > 0 {
				pick = s
				break
			}
		}
		if pick != nil {
			break
		}
	}
	for i := range f.Services {
		if s := &f.Services[i]; pick == nil && len(s.Ports) > 0 && len(s.Profiles) == 0 {
			pick = s
		}
	}
	for i := range f.Services {
		if s := &f.Services[i]; pick == nil && len(s.Ports) > 0 {
			pick = s
		}
	}
	if pick != nil {
		d.Service, d.Port = pick.Name, pick.Ports[0]
	}
}

func (d *Detection) suggestRailpack(port int) {
	if d.Builder == "" {
		d.Builder = "railpack"
	}
	if d.Port == 0 {
		d.Port = port
	}
}

const (
	nodeBuildImage = upstream.Node
	bunBuildImage  = "oven/bun:1.5.0-alpine"
)

func staticToolchain(dir, pm string) (image, install string) {
	switch pm {
	case "bun":
		return bunBuildImage, "bun install --frozen-lockfile"
	case "pnpm":
		return nodeBuildImage, "corepack enable && pnpm install --frozen-lockfile"
	case "yarn":
		if exists(dir, ".yarnrc.yml") {
			return nodeBuildImage, "corepack enable && yarn install --immutable"
		}
		return nodeBuildImage, "corepack enable && yarn install --frozen-lockfile"
	}
	if exists(dir, "package-lock.json") || exists(dir, "npm-shrinkwrap.json") {
		return nodeBuildImage, "npm ci"
	}
	return nodeBuildImage, "npm install"
}

func (d *Detection) detectNode(dir string, p packageJSON, add func(name, version, kind, icon string)) {
	pm, run := "npm", "npm run"
	switch {
	case exists(dir, "bun.lock") || exists(dir, "bun.lockb") || strings.HasPrefix(p.PackageManager, "bun@"):
		pm, run = "bun", "bun run"
	case exists(dir, "pnpm-lock.yaml") || strings.HasPrefix(p.PackageManager, "pnpm@"):
		pm, run = "pnpm", "pnpm run"
	case exists(dir, "yarn.lock") || strings.HasPrefix(p.PackageManager, "yarn@"):
		pm, run = "yarn", "yarn"
	}
	pmVersion := ""
	if _, v, ok := strings.Cut(p.PackageManager, "@"); ok {
		pmVersion = cleanVersion(v)
	}
	type fw struct{ dep, name, icon string }
	server := []fw{{"nuxt", "Nuxt", "nuxt"}, {"next", "Next.js", "next"}, {"@sveltejs/kit", "SvelteKit", "svelte"}, {"@remix-run/node", "Remix", "remix"}, {"@nestjs/core", "NestJS", "nest"}, {"express", "Express", "express"}, {"fastify", "Fastify", "fastify"}, {"hono", "Hono", "hono"}}
	static := []fw{{"astro", "Astro", "astro"}, {"vite", "Vite", "vite"}}
	found := false
	for _, f := range server {
		if v, ok := p.dep(f.dep); ok {
			add(f.name, cleanVersion(v), "framework", f.icon)
			found = true
			break
		}
	}
	if !found {
		for _, f := range static {
			if v, ok := p.dep(f.dep); ok {
				add(f.name, cleanVersion(v), "framework", f.icon)
				if p.Scripts["build"] != "" && d.Builder == "" {
					d.Builder, d.Command, d.Output = "static", run+" build", "dist"
					d.Image, d.Install = staticToolchain(dir, pm)
				}
				break
			}
		}
	}
	if pm == "bun" {
		add("Bun", pmVersion, "runtime", "bun")
	} else {
		add("Node", cleanVersion(p.Engines["node"]), "runtime", "node")
		if pm != "npm" {
			add(pm, pmVersion, "package_manager", pm)
		}
	}
	if _, ok := p.dep("prisma"); ok {
		add("Prisma", "", "tool", "prisma")
		if d.Release == "" {
			d.Release = "npx prisma migrate deploy"
		}
	}
	d.suggestRailpack(3000)
}

func (s *Service) DetectSource(ctx context.Context, in SourceDetect) (*Detection, error) {
	src := in.Source
	if err := src.normalize(); err != nil {
		return nil, err
	}
	pattern := src.Trigger == "tag" && strings.Contains(in.Ref, "*")
	if !validRef(in.Ref, pattern) {
		return nil, invalid("ref", "invalid branch or tag")
	}
	cred, err := s.sourceCred(ctx, in.SourceCheck)
	if err != nil {
		return nil, err
	}
	if pattern {
		src.Branch = in.Ref
		if in.Ref, err = ResolveTag(ctx, src, cred); err != nil {
			return nil, &SourceError{Err: err}
		}
	}
	tmp, err := os.MkdirTemp(s.deps.Data, "detect-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if _, err := Checkout(ctx, tmp, src, in.Ref, cred, nil); err != nil {
		return nil, &SourceError{Err: err}
	}
	d := detect(ctx, tmp, src.Root)
	d.Ref = in.Ref
	return &d, nil
}
