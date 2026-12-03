package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/components"
	"github.com/ingrest-dev/ingrest/internal/components/catalog"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

type componentSource struct {
	Name     string `yaml:"name"`
	Image    string `yaml:"image"`
	Tool     string `yaml:"tool"`
	MinPanel string `yaml:"min_panel"`
	Security bool   `yaml:"security"`
}

var toolSpecs = map[string]func(version string) tools.Spec{
	"restic": func(v string) tools.Spec { return backups.ResticSpec(v, nil) },
	"rclone": func(v string) tools.Spec { return backups.RcloneSpec(v, nil) },
	"wal-g":  func(v string) tools.Spec { return postgres.WalGSpec(v, nil) },
}

type resolver struct {
	index func(ctx context.Context, image string) (*containers.ImageIndex, error)
	sums  func(ctx context.Context, s tools.Spec) (map[string]string, error)
}

func (r resolver) entry(ctx context.Context, src componentSource) (components.Entry, error) {
	e := components.Entry{Name: src.Name, MinPanel: src.MinPanel, Security: src.Security}
	if src.MinPanel != "" && !relchan.Published(src.MinPanel) {
		return e, fmt.Errorf("%s: min_panel %q is not a published version", src.Name, src.MinPanel)
	}
	switch {
	case src.Image != "" && src.Tool == "":
		if strings.Contains(src.Image, "@") {
			return e, fmt.Errorf("%s: give a tag, the digest is resolved", src.Name)
		}
		idx, err := r.index(ctx, src.Image)
		if err != nil {
			return e, fmt.Errorf("%s: %w", src.Name, err)
		}
		for _, a := range components.Arches {
			if !slices.Contains(idx.Platforms, "linux/"+a) {
				return e, fmt.Errorf("%s: %s is not a multi-arch index with linux/%s", src.Name, src.Image, a)
			}
		}
		e.Ref = src.Image + "@" + idx.Digest
		e.Version = components.Tag(e.Ref)
	case src.Tool != "" && src.Image == "":
		spec, ok := toolSpecs[src.Name]
		if !ok {
			return e, fmt.Errorf("%s: unknown tool", src.Name)
		}
		sums, err := r.sums(ctx, spec(src.Tool))
		if err != nil {
			return e, err
		}
		e.Version, e.Tool = src.Tool, &components.ToolEntry{Version: src.Tool, SHA256: sums}
	default:
		return e, fmt.Errorf("%s: give either image or tool", src.Name)
	}
	return e, nil
}

func buildComponents(ctx context.Context, r resolver, known []components.Known, in []byte, serial int64, now time.Time) (*components.Manifest, error) {
	var src struct {
		Entries []componentSource `yaml:"entries"`
	}
	dec := yaml.NewDecoder(strings.NewReader(string(in)))
	dec.KnownFields(true)
	if err := dec.Decode(&src); err != nil {
		return nil, err
	}
	m := &components.Manifest{Kind: components.ManifestKind, Serial: serial, PublishedAt: now, Entries: []components.Entry{}}
	seen := map[string]bool{}
	for _, s := range src.Entries {
		if seen[s.Name] {
			return nil, fmt.Errorf("%s is listed twice", s.Name)
		}
		seen[s.Name] = true
		e, err := r.entry(ctx, s)
		if err != nil {
			return nil, err
		}
		i := slices.IndexFunc(known, func(k components.Known) bool { return k.Name == e.Name })
		if i < 0 {
			return nil, fmt.Errorf("%s: unknown component", e.Name)
		}
		if err := components.Validate(known[i], e, ""); err != nil {
			return nil, fmt.Errorf("%s: panels would reject it: %w", e.Name, err)
		}
		m.Entries = append(m.Entries, e)
	}
	if len(m.Entries) == 0 {
		return nil, errors.New("no entries")
	}
	return m, nil
}

func componentsCmd(args []string) error {
	fs := flag.NewFlagSet("components", flag.ExitOnError)
	in := fs.String("in", "packaging/components.yaml", "component list")
	out := fs.String("out", "dist", "directory for the manifests and their signatures")
	keyPath := fs.String("key", "", "unencrypted minisign secret key")
	channel := fs.String("channel", "stable", "stable (also written as beta) or beta")
	_ = fs.Parse(args)
	if *keyPath == "" {
		return errors.New("-key is required")
	}
	files := map[string][]string{"stable": {components.File, components.BetaFile}, "beta": {components.BetaFile}}[*channel]
	if files == nil {
		return errors.New("-channel must be stable or beta")
	}
	raw, err := os.ReadFile(*keyPath)
	if err != nil {
		return err
	}
	sk, err := minisign.ParseSecretKey(string(raw))
	if err != nil {
		return err
	}
	src, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 2 * time.Minute}
	r := resolver{
		index: containers.IndexOf,
		sums: func(ctx context.Context, s tools.Spec) (map[string]string, error) {
			return tools.SpecSums(ctx, client, s, components.Arches)
		},
	}
	now := time.Now().UTC().Truncate(time.Second)
	m, err := buildComponents(ctx, r, catalog.Known(), src, now.Unix(), now)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	for _, file := range files {
		if err := os.WriteFile(filepath.Join(*out, file), data, 0o600); err != nil {
			return err
		}
		sig := sk.Sign(data, fmt.Sprintf("timestamp:%d\tfile:%s\tserial:%d", now.Unix(), file, m.Serial))
		if err := os.WriteFile(filepath.Join(*out, file+".minisig"), []byte(sig), 0o600); err != nil {
			return err
		}
	}
	for _, e := range m.Entries {
		fmt.Printf("%-12s %s\n", e.Name, e.Version)
	}
	fmt.Printf("wrote %s serial %d in %s\n", strings.Join(files, ", "), m.Serial, *out)
	return nil
}
