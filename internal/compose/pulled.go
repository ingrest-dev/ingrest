package compose

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxDockerfile = 1 << 20

type pulledDoc struct {
	Services map[string]struct {
		Image string `json:"image"`
		Build *struct {
			Context          string `json:"context"`
			Dockerfile       string `json:"dockerfile"`
			DockerfileInline string `json:"dockerfile_inline"`
		} `json:"build"`
	} `json:"services"`
}

func configDoc(lines []string) (pulledDoc, bool) {
	for i, l := range lines {
		if !strings.HasPrefix(strings.TrimSpace(l), "{") {
			continue
		}
		var doc pulledDoc
		if json.NewDecoder(strings.NewReader(strings.Join(lines[i:], "\n"))).Decode(&doc) == nil {
			return doc, true
		}
	}
	return pulledDoc{}, false
}

func pulledImages(lines []string) []string {
	doc, ok := configDoc(lines)
	if !ok {
		return nil
	}
	var out []string
	for _, svc := range doc.Services {
		if svc.Image != "" {
			out = append(out, svc.Image)
		}
		if b := svc.Build; b != nil {
			if b.DockerfileInline != "" {
				out = append(out, baseImages(b.DockerfileInline)...)
			} else if text, ok := readDockerfile(b.Context, b.Dockerfile); ok {
				out = append(out, baseImages(text)...)
			}
		}
	}
	return out
}

func readDockerfile(context, name string) (string, bool) {
	if !filepath.IsAbs(context) {
		return "", false
	}
	if name == "" {
		name = "Dockerfile"
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(context, name)
	}
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", false
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", false
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxDockerfile))
	return string(raw), err == nil
}

func baseImages(dockerfile string) []string {
	stages := map[string]bool{}
	var out []string
	for line := range strings.Lines(dockerfile) {
		f := strings.Fields(line)
		if len(f) < 2 || !strings.EqualFold(f[0], "FROM") {
			continue
		}
		f = f[1:]
		for len(f) > 0 && strings.HasPrefix(f[0], "--") {
			f = f[1:]
		}
		if len(f) == 0 {
			continue
		}
		img := f[0]
		skip := strings.Contains(img, "$") || strings.EqualFold(img, "scratch") || stages[strings.ToLower(img)]
		if len(f) >= 3 && strings.EqualFold(f[1], "AS") {
			stages[strings.ToLower(f[2])] = true
		}
		if !skip {
			out = append(out, img)
		}
	}
	return out
}
