package library

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"
)

type LibraryImportInput struct {
	Kind     string `json:"kind" enum:"compose,dokploy"`
	Slug     string `json:"slug" minLength:"1" maxLength:"40"`
	Name     string `json:"name" minLength:"1" maxLength:"60"`
	Category string `json:"category,omitempty" maxLength:"32"`
	Compose  string `json:"compose" minLength:"1" maxLength:"262144" doc:"compose.yml"`
	Template string `json:"template,omitempty" maxLength:"65536" doc:"Dokploy template.toml"`
	Service  string `json:"service,omitempty" maxLength:"63" doc:"Web service; defaults to the first service that publishes a port or the Dokploy domain"`
	Port     int    `json:"port,omitempty" minimum:"0" maximum:"65535" doc:"Container port of the web service"`
}

type LibraryImportResult struct {
	Manifest string   `json:"manifest" doc:"Generated app.yaml; review it and save it as a local app"`
	Warnings []string `json:"warnings"`
	Error    string   `json:"error,omitempty" doc:"Why the generated manifest does not validate yet"`
}

var (
	varRe       = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)(?:(:?[-?])([^}]*))?\}`)
	secretName  = regexp.MustCompile(`(?i)(PASS|SECRET|KEY|TOKEN|SALT)`)
	dokployGen  = regexp.MustCompile(`^\$\{(password|base64|hash|jwt|uuid)(?::(\d+))?\}$`)
	dokployVar  = regexp.MustCompile(`\$\{([a-zA-Z0-9_]+)(?::\d+)?\}`)
	panelPrefix = []string{"INGREST_", "DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_URL"}
)

type dokployTemplate struct {
	Variables map[string]string `toml:"variables"`
	Config    struct {
		Domains []struct {
			ServiceName string `toml:"serviceName"`
			Port        int    `toml:"port"`
			Host        string `toml:"host"`
		} `toml:"domains"`
		Env    any `toml:"env"`
		Mounts []struct {
			FilePath string `toml:"filePath"`
		} `toml:"mounts"`
	} `toml:"config"`
}

type importer struct {
	params   map[string]map[string]any
	order    []string
	inline   map[string]string
	warnings []string
}

func (im *importer) warn(format string, args ...any) {
	im.warnings = append(im.warnings, fmt.Sprintf(format, args...))
}

func (im *importer) param(name string, p map[string]any) {
	if _, ok := im.params[name]; ok {
		return
	}
	im.params[name] = p
	im.order = append(im.order, name)
}

func reservedName(n string) bool {
	return slices.ContainsFunc(panelPrefix, func(p string) bool { return n == p || strings.HasSuffix(p, "_") && strings.HasPrefix(n, p) })
}

func (s *Service) Import(ctx context.Context, in LibraryImportInput) (*LibraryImportResult, error) {
	in.Slug, in.Name = strings.TrimSpace(in.Slug), strings.TrimSpace(in.Name)
	if !slugRe.MatchString(in.Slug) {
		return nil, invalid("slug", "lowercase letters, digits and dashes, up to 40 characters")
	}
	if in.Category == "" {
		in.Category = "other"
	}
	if !slices.Contains(Categories, in.Category) {
		return nil, invalid("category", "one of %s", strings.Join(Categories, ", "))
	}
	im := &importer{params: map[string]map[string]any{}, inline: map[string]string{}}
	service, port := in.Service, in.Port
	if in.Kind == "dokploy" {
		var t dokployTemplate
		if _, err := toml.Decode(in.Template, &t); err != nil {
			return nil, invalid("template", "%s", err.Error())
		}
		if len(t.Config.Domains) > 0 {
			d := t.Config.Domains[0]
			if service == "" {
				service = d.ServiceName
			}
			if port == 0 {
				port = d.Port
			}
		}
		if len(t.Config.Mounts) > 0 {
			im.warn("Dokploy mounts are not imported: %d file(s); add them as files in the stack directory", len(t.Config.Mounts))
		}
		im.dokployEnv(t)
	}
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(in.Compose), &doc); err != nil {
		return nil, invalid("compose", "%s", strings.TrimPrefix(err.Error(), "yaml: "))
	}
	delete(doc, "version")
	services, _ := doc["services"].(map[string]any)
	if len(services) == 0 {
		return nil, invalid("compose", "no services")
	}
	names := make([]string, 0, len(services))
	for n := range services {
		names = append(names, n)
	}
	sort.Strings(names)
	if service == "" {
		for _, n := range names {
			if svc, ok := services[n].(map[string]any); ok && svc["ports"] != nil {
				service = n
				break
			}
		}
	}
	volumes, _ := doc["volumes"].(map[string]any)
	if volumes == nil {
		volumes = map[string]any{}
	}
	var backupVolumes []string
	for _, n := range names {
		svc, ok := services[n].(map[string]any)
		if !ok {
			continue
		}
		delete(svc, "container_name")
		if svc["build"] != nil {
			im.warn("Service %s builds an image; replace build with a published image", n)
		}
		if n == service && port == 0 {
			port = firstTarget(svc["ports"])
		}
		if n == service && port > 0 {
			svc["ports"] = []any{fmt.Sprintf("127.0.0.1:${INGREST_PORT}:%d", port)}
		} else if svc["ports"] != nil {
			delete(svc, "ports")
			im.warn("Published ports of %s were removed; only the web service is published, on 127.0.0.1", n)
		}
		if list, ok := svc["volumes"].([]any); ok {
			for i, v := range list {
				str, ok := v.(string)
				if !ok {
					continue
				}
				src, rest, found := strings.Cut(str, ":")
				if !found {
					continue
				}
				if strings.HasPrefix(src, "/") || strings.HasPrefix(src, "~") || strings.HasPrefix(src, ".") {
					name := fmt.Sprintf("%s-%d", n, i)
					list[i] = name + ":" + rest
					volumes[name] = nil
					im.warn("Host path %s of %s became the named volume %s", src, n, name)
				}
			}
		}
	}
	for v := range volumes {
		backupVolumes = append(backupVolumes, v)
	}
	sort.Strings(backupVolumes)
	if len(volumes) > 0 {
		doc["volumes"] = volumes
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	compose := buf.String()
	for k, v := range im.inline {
		compose = strings.ReplaceAll(compose, "${"+k+"}", v)
	}
	for _, m := range varRe.FindAllStringSubmatch(compose, -1) {
		name := m[1]
		if reservedName(name) {
			continue
		}
		p := map[string]any{"type": "string"}
		if m[2] != "" && strings.Contains(m[2], "-") {
			p["default"] = m[3]
		}
		switch {
		case !secretName.MatchString(name):
		case p["default"] == nil || p["default"] == "":
			delete(p, "default")
			p["x-generate"] = float64(32)
		default:
			p["x-secret"] = true
		}
		im.param(name, p)
	}
	compose = varRe.ReplaceAllStringFunc(compose, func(s string) string {
		m := varRe.FindStringSubmatch(s)
		if reservedName(m[1]) {
			return s
		}
		return "${" + m[1] + "}"
	})
	man := map[string]any{"slug": in.Slug, "name": in.Name, "version": "1.0.0", "category": in.Category, "description": "Imported from " + in.Kind}
	if len(im.order) > 0 {
		props := map[string]any{}
		for i, n := range im.order {
			p := im.params[n]
			p["x-order"] = float64(i + 1)
			props[n] = p
		}
		man["params"] = map[string]any{"type": "object", "properties": props}
	}
	if service != "" && port > 0 {
		man["web"] = map[string]any{"service": service, "port": port}
	} else {
		im.warn("No web service found; set service and port to publish one")
	}
	if len(backupVolumes) > 0 {
		man["backup"] = map[string]any{"volumes": backupVolumes}
	}
	out, err := marshalManifest(man, compose)
	if err != nil {
		return nil, err
	}
	res := &LibraryImportResult{Manifest: out, Warnings: im.warnings}
	if res.Warnings == nil {
		res.Warnings = []string{}
	}
	m, err := ParseManifest([]byte(out))
	if err == nil {
		err = m.Validate(ctx, false)
	}
	if err != nil {
		res.Error = err.Error()
	}
	return res, nil
}

const maxImportValue = 64 << 10

func (im *importer) dokployEnv(t dokployTemplate) {
	env := map[string]string{}
	switch e := t.Config.Env.(type) {
	case map[string]any:
		for k, v := range e {
			env[k] = fmt.Sprint(v)
		}
	case []any:
		for _, x := range e {
			if s, ok := x.(string); ok {
				if k, v, ok := strings.Cut(s, "="); ok {
					env[strings.TrimSpace(k)] = strings.TrimSpace(v)
				}
			}
		}
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	resolve := func(k, v string) string {
		for range 5 {
			budget, over := maxImportValue-len(v), false
			nv := dokployVar.ReplaceAllStringFunc(v, func(ref string) string {
				name := dokployVar.FindStringSubmatch(ref)[1]
				x, ok := t.Variables[name]
				if over || !ok || dokployGen.MatchString(x) {
					return ref
				}
				if budget -= len(x) - len(ref); budget < 0 {
					over = true
					return ref
				}
				return x
			})
			if over {
				im.warn("Variable %s grows over %d KiB when its references are filled in; set its value by hand", k, maxImportValue>>10)
				return v
			}
			if nv == v {
				break
			}
			v = nv
		}
		return v
	}
	for _, k := range keys {
		v := resolve(k, env[k])
		if m := dokployGen.FindStringSubmatch(t.Variables[strings.TrimSuffix(strings.TrimPrefix(v, "${"), "}")]); m != nil {
			v = "${" + m[1] + ":" + m[2] + "}"
		}
		switch {
		case dokployGen.MatchString(v):
			m := dokployGen.FindStringSubmatch(v)
			n := 32
			if m[2] != "" {
				n, _ = strconv.Atoi(m[2])
			}
			im.param(k, map[string]any{"type": "string", "x-generate": float64(min(max(n, 8), 128)), "x-secret": true})
		case strings.Contains(v, "${domain}"):
			im.inline[k] = strings.ReplaceAll(v, "${domain}", "${INGREST_DOMAIN}")
		case dokployVar.MatchString(v):
			im.warn("Variable %s uses %s; set its value by hand", k, v)
			im.param(k, map[string]any{"type": "string"})
		default:
			p := map[string]any{"type": "string", "default": v}
			if secretName.MatchString(k) {
				p["x-secret"] = true
			}
			im.param(k, p)
		}
	}
}

func firstTarget(ports any) int {
	list, _ := ports.([]any)
	for _, p := range list {
		switch v := p.(type) {
		case string:
			parts := strings.Split(strings.Split(v, "/")[0], ":")
			n, err := strconv.Atoi(parts[len(parts)-1])
			if err == nil {
				return n
			}
		case int:
			return v
		case map[string]any:
			if n, ok := v["target"].(int); ok {
				return n
			}
		}
	}
	return 0
}

func marshalManifest(man map[string]any, compose string) (string, error) {
	order := []string{"slug", "name", "version", "category", "description", "params", "web", "backup"}
	var b strings.Builder
	for _, k := range order {
		v, ok := man[k]
		if !ok {
			continue
		}
		var buf bytes.Buffer
		enc := yaml.NewEncoder(&buf)
		enc.SetIndent(2)
		if err := enc.Encode(map[string]any{k: v}); err != nil {
			return "", err
		}
		b.Write(buf.Bytes())
	}
	b.WriteString("compose: |\n")
	for _, line := range strings.Split(strings.TrimRight(compose, "\n"), "\n") {
		b.WriteString("  " + line + "\n")
	}
	return b.String(), nil
}
