package guard

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cilium/tetragon/api/v1/tetragon"
	"github.com/google/uuid"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	customPolicy = "ingrest-custom"
	KindExec     = "exec"
	KindWrite    = "write"
	SeverityInfo = "info"
	maxPrefix    = 255
	maxSuffix    = 127
	maxValues    = 100
	rpcTimeout   = 15 * time.Second
)

var (
	severityLevels = []string{SeverityInfo, SeverityWarning, SeverityCritical}
	errRestart     = errors.New("event filters changed")
)

func customErr(i int, field, msg string) error {
	f := "custom[" + strconv.Itoa(i) + "]"
	if field != "" {
		f += "." + field
	}
	return &fielderr.Error{Field: f, Msg: msg}
}

const (
	anyValue = iota
	pathValue
	binValue
)

func cleanValues(in []string, limit int, kind int) ([]string, string) {
	out := []string{}
	for _, v := range in {
		v = strings.TrimSpace(v)
		switch {
		case v == "":
			continue
		case len(v) > limit:
			return nil, "at most " + strconv.Itoa(limit) + " bytes: " + v
		case strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }):
			return nil, "control characters are not allowed"
		case kind == pathValue && !strings.HasPrefix(v, "/"):
			return nil, "a path starts with /: " + v
		case kind == binValue && strings.Contains(v, "/") && !strings.HasPrefix(v, "/"):
			return nil, "use a file name or a full path: " + v
		}
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out, ""
}

func validateCustom(in []RuntimeCustomRule) ([]RuntimeCustomRule, error) {
	out := make([]RuntimeCustomRule, 0, len(in))
	ids := map[string]bool{}
	prefixes, suffixes := 0, 0
	for i, r := range in {
		r.Name, r.Workload, r.Args = strings.TrimSpace(r.Name), strings.TrimSpace(r.Workload), strings.TrimSpace(r.Args)
		if r.Name == "" || utf8.RuneCountInString(r.Name) > 80 {
			return nil, customErr(i, "name", "from 1 to 80 characters")
		}
		if !slices.Contains(severityLevels, r.Severity) {
			return nil, customErr(i, "severity", "use info, warning or critical")
		}
		if r.ID == "" {
			id, err := uuid.NewV7()
			if err != nil {
				return nil, err
			}
			r.ID = id.String()
		} else if u, err := uuid.Parse(r.ID); err != nil || u.Version() != 7 || u.String() != r.ID {
			return nil, customErr(i, "id", "not a rule id")
		}
		if ids[r.ID] {
			return nil, customErr(i, "id", "two rules share this id")
		}
		ids[r.ID] = true
		var msg string
		switch r.Kind {
		case KindExec:
			if r.Binaries, msg = cleanValues(r.Binaries, maxPrefix, binValue); msg != "" {
				return nil, customErr(i, "binaries", msg)
			}
			if r.Parents, msg = cleanValues(r.Parents, maxPrefix, binValue); msg != "" {
				return nil, customErr(i, "parents", msg)
			}
			if len(r.Binaries) == 0 && len(r.Parents) == 0 {
				return nil, customErr(i, "binaries", "set a program or a parent program")
			}
			r.Prefixes, r.Suffixes = nil, nil
		case KindWrite:
			if r.Prefixes, msg = cleanValues(r.Prefixes, maxPrefix, pathValue); msg != "" {
				return nil, customErr(i, "prefixes", msg)
			}
			if r.Suffixes, msg = cleanValues(r.Suffixes, maxSuffix, anyValue); msg != "" {
				return nil, customErr(i, "suffixes", msg)
			}
			if len(r.Prefixes) == 0 && len(r.Suffixes) == 0 {
				return nil, customErr(i, "prefixes", "set a path start or a path end")
			}
			r.Binaries, r.Parents, r.Args = nil, nil, ""
			prefixes += len(r.Prefixes)
			suffixes += len(r.Suffixes)
		default:
			return nil, customErr(i, "kind", "use exec or write")
		}
		out = append(out, r)
	}
	if prefixes > maxValues || suffixes > maxValues {
		return nil, &fielderr.Error{Field: "custom", Msg: "file rules take at most " + strconv.Itoa(maxValues) + " path starts and " + strconv.Itoa(maxValues) + " path ends together"}
	}
	return out, nil
}

func binMatch(values []string, bin string) bool {
	return slices.ContainsFunc(values, func(v string) bool {
		if strings.Contains(v, "/") {
			return v == bin
		}
		return v == base(bin)
	})
}

func binRegex(values []string) []string {
	out := make([]string, 0, len(values))
	for _, v := range values {
		if strings.Contains(v, "/") {
			out = append(out, "^"+regexp.QuoteMeta(v)+"$")
		} else {
			out = append(out, "(^|/)"+regexp.QuoteMeta(v)+"$")
		}
	}
	return out
}

func execFilters(rules []RuntimeCustomRule) (binaries, parents []string) {
	for _, r := range rules {
		if !r.Enabled || r.Kind != KindExec {
			continue
		}
		if len(r.Binaries) > 0 {
			binaries = append(binaries, binRegex(r.Binaries)...)
		} else {
			parents = append(parents, binRegex(r.Parents)...)
		}
	}
	slices.Sort(binaries)
	slices.Sort(parents)
	return slices.Compact(binaries), slices.Compact(parents)
}

func filterKey(set RuntimeSettings) string {
	b, p := execFilters(set.Custom)
	on := []string{}
	for _, r := range OptIn {
		if set.on(r) {
			on = append(on, r)
		}
	}
	return strings.Join(b, "\n") + "\x00" + strings.Join(p, "\n") + "\x00" + strings.Join(on, ",")
}

func quoted(values []string) string {
	var sb strings.Builder
	for _, v := range values {
		raw, _ := json.Marshal(v)
		sb.WriteString("                - ")
		sb.Write(raw)
		sb.WriteString("\n")
	}
	return sb.String()
}

func customYAML(rules []RuntimeCustomRule) string {
	var prefixes, suffixes []string
	for _, r := range rules {
		if r.Enabled && r.Kind == KindWrite {
			prefixes = append(prefixes, r.Prefixes...)
			suffixes = append(suffixes, r.Suffixes...)
		}
	}
	if len(prefixes) == 0 && len(suffixes) == 0 {
		return ""
	}
	slices.Sort(prefixes)
	slices.Sort(suffixes)
	selector := func(op string, values []string) string {
		return `        - matchArgs:
            - index: 0
              operator: ` + op + `
              values:
` + quoted(values) + `            - index: 1
              operator: Mask
              values:
                - "2"
          matchActions:
            - action: Post
              rateLimit: 1m
              rateLimitScope: process
`
	}
	out := `apiVersion: cilium.io/v1alpha1
kind: TracingPolicy
metadata:
  name: ` + customPolicy + `
spec:
  kprobes:
    - call: security_file_permission
      syscall: false
      args:
        - index: 0
          type: file
        - index: 1
          type: int
      selectors:
`
	if len(prefixes) > 0 {
		out += selector("Prefix", slices.Compact(prefixes))
	}
	if len(suffixes) > 0 {
		out += selector("Postfix", slices.Compact(suffixes))
	}
	return out
}

func (j judge) custom(ev event, rules []RuntimeCustomRule) []hit {
	if ev.Proc.Container != "" && j.skipCtr != nil && j.skipCtr(ev.Proc.Container) {
		return nil
	}
	var out []hit
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		h := hit{Rule: r.ID, Name: r.Name, Severity: r.Severity, Scope: r.Workload, Container: ev.Proc.Container, Binary: ev.Proc.Binary, Args: ev.Proc.Args, Parent: ev.Parent.Binary, Chain: ev.Ancestors, UID: ev.Proc.UID}
		switch {
		case r.Kind == KindExec && ev.Kind == "exec":
			if len(r.Binaries) > 0 && !binMatch(r.Binaries, ev.Proc.Binary) || len(r.Parents) > 0 && !binMatch(r.Parents, ev.Parent.Binary) || r.Args != "" && !strings.Contains(ev.Proc.Args, r.Args) {
				continue
			}
			h.Target = base(ev.Parent.Binary) + " → " + base(ev.Proc.Binary)
		case r.Kind == KindWrite && ev.Kind == "write" && ev.Policy == customPolicy:
			if len(r.Prefixes) > 0 && !slices.ContainsFunc(r.Prefixes, func(p string) bool { return strings.HasPrefix(ev.Path, p) }) || len(r.Suffixes) > 0 && !slices.ContainsFunc(r.Suffixes, func(x string) bool { return strings.HasSuffix(ev.Path, x) }) {
				continue
			}
			if j.fromPanel(ev) {
				continue
			}
			h.Target = ev.Path
		default:
			continue
		}
		out = append(out, h)
	}
	return out
}

func (s *Service) settingsNow() RuntimeSettings {
	s.setMu.Lock()
	defer s.setMu.Unlock()
	return s.set
}

func (s *Service) setClient(c tetragon.FineGuidanceSensorsClient, cancel context.CancelFunc, key string) {
	s.rpcMu.Lock()
	defer s.rpcMu.Unlock()
	s.rpc, s.cancel, s.filters = c, cancel, key
	if c == nil {
		s.applied = ""
	}
}

func (s *Service) syncCustom(ctx context.Context, force bool) {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()
	s.rpcMu.Lock()
	c, applied := s.rpc, s.applied
	s.rpcMu.Unlock()
	if c == nil {
		return
	}
	want := customYAML(s.settingsNow().Custom)
	if want == applied && !force {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, rpcTimeout)
	defer cancel()
	_, _ = c.DeleteTracingPolicy(ctx, &tetragon.DeleteTracingPolicyRequest{Name: customPolicy})
	var msg string
	if want != "" {
		if _, err := c.AddTracingPolicy(ctx, &tetragon.AddTracingPolicyRequest{Yaml: want}); err != nil {
			msg, want = err.Error(), ""
		}
	}
	s.rpcMu.Lock()
	if s.rpc != nil {
		s.applied = want
	}
	s.rpcMu.Unlock()
	s.stMu.Lock()
	changed := s.stream.Custom != msg
	s.stream.Custom = msg
	s.stMu.Unlock()
	if changed {
		s.changed("stream")
	}
}

func (s *Service) rulesChanged(ctx context.Context) {
	s.rpcMu.Lock()
	cancel, key := s.cancel, s.filters
	s.rpcMu.Unlock()
	if cancel != nil && key != filterKey(s.settingsNow()) {
		cancel()
		return
	}
	s.syncCustom(ctx, false)
}
