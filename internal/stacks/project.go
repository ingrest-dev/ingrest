package stacks

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"
	"github.com/pmezard/go-difflib/difflib"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

func fieldErr(err error) error {
	var fe *fielderr.Error
	if errors.As(err, &fe) {
		return &fielderr.Error{Field: fe.Field, Msg: fe.Msg, Err: ErrInvalid}
	}
	return err
}

func parseEnv(env string) (map[string]string, error) {
	m, err := compose.ParseEnv(env)
	return m, fieldErr(err)
}

func loadProject(ctx context.Context, name, dir string, f Files) (*types.Project, error) {
	env, err := parseEnv(f.Env)
	if err != nil {
		return nil, err
	}
	p, err := compose.Load(ctx, compose.Source{Name: name, Dir: dir, File: defaultFile, Content: f.Compose, Env: env})
	return p, fieldErr(err)
}

func loadBundle(ctx context.Context, name, dir string, st StackSetup, b StackBundle) (*types.Project, error) {
	env := map[string]string{}
	var composes []StackFile
	for _, f := range b.Files {
		if f.Kind == KindCompose {
			composes = append(composes, f)
			continue
		}
		m, err := compose.ParseEnv(f.Content)
		if err != nil {
			var fe *fielderr.Error
			if errors.As(err, &fe) {
				return nil, &fielderr.Error{Field: f.Path, Msg: fe.Msg, Err: ErrInvalid}
			}
			return nil, err
		}
		maps.Copy(env, m)
	}
	if len(composes) == 0 {
		return nil, invalid("files", "the stack has no compose file")
	}
	more := make([]compose.File, 0, len(composes)-1)
	for _, f := range composes[1:] {
		more = append(more, compose.File{Name: f.Path, Content: f.Content})
	}
	var profiles []string
	if len(st.Profiles) > 0 {
		profiles = st.Profiles
	}
	p, err := compose.Load(ctx, compose.Source{Name: name, Dir: dir, File: composes[0].Path, Content: composes[0].Content, More: more, Env: env, Profiles: profiles})
	if err != nil {
		var fe *fielderr.Error
		if errors.As(err, &fe) {
			field := composes[0].Path
			if rest, ok := strings.CutPrefix(fe.Field, "compose:"); ok {
				field = rest
			}
			return nil, &fielderr.Error{Field: field, Msg: fe.Msg, Err: ErrInvalid}
		}
		return nil, err
	}
	return p, nil
}

func serviceImage(s types.ServiceConfig) string {
	if s.Image != "" {
		return s.Image
	}
	if s.Build != nil {
		return "build: " + s.Build.Context
	}
	return ""
}

func serviceMap(s types.ServiceConfig) map[string]any {
	buf, err := json.Marshal(s)
	if err != nil {
		return nil
	}
	var m map[string]any
	if json.Unmarshal(buf, &m) != nil {
		return nil
	}
	return m
}

func diffServices(prev, next *types.Project) []StackServiceChange {
	var out []StackServiceChange
	prevSvcs := types.Services{}
	if prev != nil {
		prevSvcs = prev.Services
	}
	for _, name := range slices.Sorted(maps.Keys(next.Services)) {
		svc := next.Services[name]
		c := StackServiceChange{Name: name, Image: serviceImage(svc), Action: "unchanged", Fields: []string{}}
		old, ok := prevSvcs[name]
		if !ok {
			c.Action = "create"
			out = append(out, c)
			continue
		}
		a, b := serviceMap(old), serviceMap(svc)
		keys := map[string]bool{}
		for k := range a {
			keys[k] = true
		}
		for k := range b {
			keys[k] = true
		}
		for _, k := range slices.Sorted(maps.Keys(keys)) {
			if !reflect.DeepEqual(a[k], b[k]) {
				c.Fields = append(c.Fields, k)
			}
		}
		if len(c.Fields) > 0 {
			c.Action = "update"
		}
		out = append(out, c)
	}
	for _, name := range slices.Sorted(maps.Keys(prevSvcs)) {
		if _, ok := next.Services[name]; !ok {
			out = append(out, StackServiceChange{Name: name, Image: serviceImage(prevSvcs[name]), Action: "remove", Fields: []string{}})
		}
	}
	return out
}

var maskKey = func() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}()

func maskEnv(env string) string {
	lines := strings.Split(env, "\n")
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok {
			continue
		}
		if strings.TrimSpace(v) == "" {
			lines[i] = k + "="
			continue
		}
		m := hmac.New(sha256.New, maskKey)
		m.Write([]byte(v))
		lines[i] = k + "=•••" + hex.EncodeToString(m.Sum(nil))[:6]
	}
	return strings.Join(lines, "\n")
}

func diffText(name, a, b string) (string, int) {
	if a == b {
		return "", 0
	}
	from, to := "a/"+name, "b/"+name
	if a == "" {
		from = "/dev/null"
	}
	if b == "" {
		to = "/dev/null"
	}
	text, _ := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{A: splitLines(a), B: splitLines(b), FromFile: from, ToFile: to, Context: 3})
	n := 0
	for l := range strings.SplitSeq(text, "\n") {
		if (strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++")) || (strings.HasPrefix(l, "-") && !strings.HasPrefix(l, "---")) {
			n++
		}
	}
	return text, n
}

func splitLines(s string) []string {
	lines := strings.SplitAfter(s, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func normalizeText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		s += "\n"
	}
	return s
}

func projectImages(p *types.Project) []string {
	out := []string{}
	for _, s := range p.Services {
		if s.Image != "" && !slices.Contains(out, s.Image) {
			out = append(out, s.Image)
		}
	}
	slices.Sort(out)
	return out
}

func projectWarnings(p *types.Project) []string {
	out := []string{}
	for _, name := range slices.Sorted(maps.Keys(p.Services)) {
		s := p.Services[name]
		if s.Privileged {
			out = append(out, name+": runs privileged")
		}
		if s.NetworkMode == "host" {
			out = append(out, name+": uses the host network")
		}
		if s.Pid == "host" || s.Ipc == "host" || s.UserNSMode == "host" {
			out = append(out, name+": shares host namespaces")
		}
		if len(s.CapAdd) > 0 || len(s.Devices) > 0 {
			out = append(out, name+": adds capabilities or devices")
		}
		if s.UseAPISocket {
			out = append(out, name+": gets the Docker API socket")
		}
		if len(s.PreStart) > 0 || slices.ContainsFunc(append(slices.Clone(s.PostStart), s.PreStop...), func(h types.ServiceHook) bool { return h.Privileged }) {
			out = append(out, name+": runs lifecycle hooks that can be privileged containers")
		}
		for _, port := range s.Ports {
			if port.Published != "" && (port.HostIP == "" || port.HostIP == "0.0.0.0" || port.HostIP == "::") {
				out = append(out, fmt.Sprintf("%s: port %s is published on all interfaces", name, port.Published))
			}
		}
		for _, v := range s.Volumes {
			if v.Type == types.VolumeTypeBind && (v.Source == "/" || engine.IsSocket(v.Source)) {
				out = append(out, fmt.Sprintf("%s: mounts %s", name, v.Source))
			}
		}
		if s.Build != nil {
			out = append(out, name+": builds an image on this host")
		}
	}
	return out
}

func LoadProject(ctx context.Context, name, dir string, f Files) (*types.Project, error) {
	return loadProject(ctx, name, dir, f)
}

func ParseEnv(env string) (map[string]string, error) { return parseEnv(env) }

func LoadStack(ctx context.Context, name, dir string, f *StackFiles) (*types.Project, error) {
	return loadBundle(ctx, name, dir, f.Setup, f.StackBundle)
}
