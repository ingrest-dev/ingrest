package apps

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func names(d Detection) map[string]string {
	out := map[string]string{}
	for _, it := range d.Items {
		out[it.Name] = it.Version
	}
	return out
}

func TestDetect(t *testing.T) {
	nuxt := t.TempDir()
	writeFiles(t, nuxt, map[string]string{
		"apps/web/package.json": `{"scripts":{"build":"nuxt build"},"dependencies":{"nuxt":"^3.16.1","prisma":"6.0.0"},"packageManager":"bun@1.2.4"}`,
		"apps/web/bun.lock":     "",
		".gitattributes":        "*.png filter=lfs diff=lfs merge=lfs -text\n",
	})
	d := detect(t.Context(), nuxt, "apps/web")
	n := names(d)
	if n["Nuxt"] != "3.16" || n["Bun"] != "1.2" || d.Builder != "railpack" || d.Port != 3000 || !d.LFS || d.Release != "npx prisma migrate deploy" {
		t.Fatalf("nuxt %+v", d)
	}

	vite := t.TempDir()
	writeFiles(t, vite, map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"}}`, "pnpm-lock.yaml": ""})
	d = detect(t.Context(), vite, "")
	if d.Builder != "static" || d.Command != "pnpm run build" || d.Output != "dist" || names(d)["pnpm"] != "" {
		t.Fatalf("vite %+v", d)
	}

	laravel := t.TempDir()
	writeFiles(t, laravel, map[string]string{
		"composer.json": `{"require":{"php":"^8.3","laravel/framework":"^12.0"}}`,
		"Dockerfile":    "FROM php:8.3\nEXPOSE 9000\n",
		"compose.yaml":  "services: {}\n",
	})
	d = detect(t.Context(), laravel, "")
	if names(d)["Laravel"] != "12.0" || d.Builder != "dockerfile" || d.Port != 9000 || d.Release != "php artisan migrate --force" || len(d.Compose) != 1 || d.LFS {
		t.Fatalf("laravel %+v", d)
	}

	gomod := t.TempDir()
	writeFiles(t, gomod, map[string]string{"go.mod": "module x\n\ngo 1.25.3\n"})
	if d = detect(t.Context(), gomod, ""); names(d)["Go"] != "1.25" || d.Port != 8080 {
		t.Fatalf("go %+v", d)
	}
}

func TestDetectStaticToolchain(t *testing.T) {
	cases := []struct {
		files            map[string]string
		command, image   string
		install, builder string
	}{
		{map[string]string{"package.json": `{"scripts":{"build":"astro build"},"dependencies":{"astro":"7.3.0"}}`, "bun.lock": ""}, "bun run build", bunBuildImage, "bun install --frozen-lockfile", "static"},
		{map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"},"packageManager":"bun@1.4.4"}`}, "bun run build", bunBuildImage, "bun install --frozen-lockfile", "static"},
		{map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"}}`, "package-lock.json": "{}"}, "npm run build", nodeBuildImage, "npm ci", "static"},
		{map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"}}`}, "npm run build", nodeBuildImage, "npm install", "static"},
		{map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"}}`, "pnpm-lock.yaml": ""}, "pnpm run build", nodeBuildImage, "corepack enable && pnpm install --frozen-lockfile", "static"},
		{map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"}}`, "yarn.lock": ""}, "yarn build", nodeBuildImage, "corepack enable && yarn install --frozen-lockfile", "static"},
		{map[string]string{"package.json": `{"scripts":{"build":"vite build"},"devDependencies":{"vite":"7.1.0"}}`, "yarn.lock": "", ".yarnrc.yml": ""}, "yarn build", nodeBuildImage, "corepack enable && yarn install --immutable", "static"},
		{map[string]string{"package.json": `{"dependencies":{"astro":"7.3.0"}}`, "bun.lock": ""}, "", "", "", "railpack"},
	}
	for i, c := range cases {
		dir := t.TempDir()
		writeFiles(t, dir, c.files)
		d := detect(t.Context(), dir, "")
		if d.Builder != c.builder || d.Command != c.command || d.Image != c.image || d.Install != c.install {
			t.Fatalf("case %d: %+v", i, d)
		}
		if d.Builder == "static" {
			b := AppBuild{Builder: "static", Image: d.Image, Install: d.Install, Command: d.Command, Output: d.Output}
			df := staticDockerfile(b, nil, nil)
			if !strings.Contains(df, "FROM "+c.image+" AS build") || !strings.Contains(df, shellJSON(c.install)) {
				t.Fatalf("case %d: dockerfile %s", i, df)
			}
			if strings.Index(df, shellJSON(c.install)) > strings.Index(df, shellJSON(c.command)) {
				t.Fatalf("case %d: install after build: %s", i, df)
			}
		}
	}
}

func TestDetectCompose(t *testing.T) {
	pocket := t.TempDir()
	writeFiles(t, pocket, map[string]string{
		"package.json": `{"scripts":{"build":"astro build"},"dependencies":{"astro":"^5.0.0"}}`,
		"compose.yml": `services:
  pocketbase:
    image: ghcr.io/muchobien/pocketbase:0.40.4
    ports: ["8090:8090"]
    volumes: [./pb/data:/pb_data]
  builder:
    image: oven/bun:1
    profiles: [static]
    volumes: [.:/app]
  astro:
    build: .
    profiles: [ssr]
    expose: ["4321"]
`,
	})
	d := detect(t.Context(), pocket, "")
	if d.Builder != BuilderCompose || d.Service != "pocketbase" || d.Port != 8090 || len(d.Files) != 1 {
		t.Fatalf("detection %+v", d)
	}
	f := d.Files[0]
	if f.Error != "" || strings.Join(f.Profiles, ",") != "ssr,static" || len(f.Services) != 3 {
		t.Fatalf("file %+v", f)
	}
	for _, s := range f.Services {
		switch s.Name {
		case "astro":
			if !s.Build || len(s.Ports) != 1 || s.Ports[0] != 4321 || s.Profiles[0] != "ssr" {
				t.Fatalf("astro %+v", s)
			}
		case "builder":
			if s.Build || s.Image != "oven/bun:1" || len(s.Ports) != 0 {
				t.Fatalf("builder %+v", s)
			}
		}
	}

	web := t.TempDir()
	writeFiles(t, web, map[string]string{
		"Dockerfile":  "FROM node\nEXPOSE 3000\n",
		"compose.yml": "services:\n  db:\n    image: postgres:18\n    ports: [\"5432:5432\"]\n  web:\n    build: .\n    ports: [\"3000:3000\"]\n",
	})
	if d := detect(t.Context(), web, ""); d.Builder != BuilderCompose || d.Service != "web" || d.Port != 3000 {
		t.Fatalf("preferred name: %+v", d)
	}

	single := t.TempDir()
	writeFiles(t, single, map[string]string{"Dockerfile": "FROM node\nEXPOSE 3000\n", "compose.yaml": "services:\n  app:\n    build: .\n"})
	if d := detect(t.Context(), single, ""); d.Builder != "dockerfile" || d.Port != 3000 || len(d.Files) != 1 {
		t.Fatalf("one service with a Dockerfile: %+v", d)
	}

	broken := t.TempDir()
	writeFiles(t, broken, map[string]string{"compose.yml": "services:\n  web:\n    extends:\n      file: ../../etc/x.yml\n      service: a\n"})
	if d := detect(t.Context(), broken, ""); len(d.Files) != 1 || d.Files[0].Error == "" || d.Builder == BuilderCompose {
		t.Fatalf("broken: %+v", d)
	}
}

func TestBuildImagesArePinned(t *testing.T) {
	exact := regexp.MustCompile(`:\d+\.\d+\.\d+-alpine$`)
	for _, image := range []string{nodeBuildImage, bunBuildImage} {
		if !exact.MatchString(image) {
			t.Errorf("%s is not pinned to a release", image)
		}
	}
}
