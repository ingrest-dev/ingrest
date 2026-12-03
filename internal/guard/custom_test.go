package guard

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cilium/tetragon/api/v1/tetragon"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

type fakeSensors struct {
	tetragon.FineGuidanceSensorsClient
	calls  []string
	addErr error
}

func (f *fakeSensors) AddTracingPolicy(_ context.Context, in *tetragon.AddTracingPolicyRequest, _ ...grpc.CallOption) (*tetragon.AddTracingPolicyResponse, error) {
	f.calls = append(f.calls, "add "+in.GetYaml())
	return &tetragon.AddTracingPolicyResponse{}, f.addErr
}

func (f *fakeSensors) DeleteTracingPolicy(_ context.Context, in *tetragon.DeleteTracingPolicyRequest, _ ...grpc.CallOption) (*tetragon.DeleteTracingPolicyResponse, error) {
	f.calls = append(f.calls, "delete "+in.GetName())
	return &tetragon.DeleteTracingPolicyResponse{}, nil
}

func TestValidateCustom(t *testing.T) {
	ok := []RuntimeCustomRule{
		{Name: " curl in web ", Kind: KindExec, Severity: SeverityWarning, Enabled: true, Binaries: []string{"curl", " curl", ""}, Prefixes: []string{"/x"}},
		{Name: "keys", Kind: KindWrite, Severity: SeverityCritical, Prefixes: []string{"/etc/ssh/"}, Suffixes: []string{".pem", "wp-content/x.php"}, Binaries: []string{"x"}, Args: "y"},
	}
	got, err := validateCustom(ok)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].Name != "curl in web" || !slices.Equal(got[0].Binaries, []string{"curl"}) || got[0].Prefixes != nil || got[0].ID == "" {
		t.Fatalf("exec %+v", got[0])
	}
	if got[1].Binaries != nil || got[1].Args != "" || got[1].ID == got[0].ID {
		t.Fatalf("write %+v", got[1])
	}
	v4 := []RuntimeCustomRule{{ID: "0b6f1c7e-3f1a-4c55-9a2d-1d6b1e8a9c11", Name: "x", Kind: KindExec, Severity: SeverityInfo, Binaries: []string{"sh"}}}
	if _, err := validateCustom(v4); err == nil {
		t.Fatal("rule ids are uuid v7")
	}
	braced := []RuntimeCustomRule{{ID: "{0193a1b2-0000-7000-8000-0000000000a0}", Name: "x", Kind: KindExec, Severity: SeverityInfo, Binaries: []string{"sh"}}, {ID: "0193a1b2-0000-7000-8000-0000000000a0", Name: "y", Kind: KindExec, Severity: SeverityInfo, Binaries: []string{"sh"}}}
	if _, err := validateCustom(braced); err == nil {
		t.Fatal("rule ids are canonical, or one id passes twice")
	}
	again, err := validateCustom(got)
	if err != nil || again[0].ID != got[0].ID {
		t.Fatalf("ids must survive a re-save: %v %+v", err, again)
	}
	for field, r := range map[string]RuntimeCustomRule{
		"custom[0].name":     {Kind: KindExec, Severity: SeverityInfo, Binaries: []string{"sh"}},
		"custom[0].severity": {Name: "x", Kind: KindExec, Severity: "high", Binaries: []string{"sh"}},
		"custom[0].kind":     {Name: "x", Kind: "connect", Severity: SeverityInfo},
		"custom[0].binaries": {Name: "x", Kind: KindExec, Severity: SeverityInfo, Binaries: []string{" "}},
		"custom[0].prefixes": {Name: "x", Kind: KindWrite, Severity: SeverityInfo, Prefixes: []string{"etc/"}},
		"custom[0].suffixes": {Name: "x", Kind: KindWrite, Severity: SeverityInfo, Suffixes: []string{strings.Repeat("a", maxSuffix+1)}},
		"custom[0].id":       {ID: "nope", Name: "x", Kind: KindExec, Severity: SeverityInfo, Binaries: []string{"sh"}},
		"custom[0].parents":  {Name: "x", Kind: KindExec, Severity: SeverityInfo, Parents: []string{"bin/sh"}},
	} {
		_, err := validateCustom([]RuntimeCustomRule{r})
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestCustomPolicy(t *testing.T) {
	rules := []RuntimeCustomRule{
		{Kind: KindWrite, Enabled: true, Prefixes: []string{"/srv/app/", `/odd"path`}},
		{Kind: KindWrite, Enabled: true, Suffixes: []string{".pem"}},
		{Kind: KindWrite, Enabled: false, Suffixes: []string{".off"}},
		{Kind: KindExec, Enabled: true, Binaries: []string{"curl", "/usr/bin/wget"}},
		{Kind: KindExec, Enabled: true, Parents: []string{"node"}},
	}
	y := customYAML(rules)
	for _, want := range []string{"name: ingrest-custom", "operator: Prefix", `- "/odd\"path"`, `- "/srv/app/"`, "operator: Postfix", `- ".pem"`, "rateLimit: 1m"} {
		if !strings.Contains(y, want) {
			t.Fatalf("missing %q in\n%s", want, y)
		}
	}
	if strings.Contains(y, ".off") {
		t.Fatal("a disabled rule must not reach the kernel")
	}
	if customYAML(rules[3:]) != "" {
		t.Fatal("no file rules, no policy")
	}
	b, p := execFilters(rules)
	if !slices.Equal(b, []string{"(^|/)curl$", "^/usr/bin/wget$"}) || !slices.Equal(p, []string{"(^|/)node$"}) {
		t.Fatalf("%v %v", b, p)
	}
	req := eventsRequest(RuntimeSettings{Custom: rules})
	if n := len(req.GetAllowList()); n != 4 {
		t.Fatalf("filters %d", n)
	}
	if !slices.Contains(req.GetAllowList()[1].GetPolicyNames(), customPolicy) {
		t.Fatal("custom file events must pass the filter")
	}
}

func TestCustomRulesFollowEdits(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	f.s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{{ID: "aaaa1111", Name: "wp", Runtime: "docker"}}, nil
	}
	fake := &fakeSensors{}
	cancelled := 0
	f.s.setClient(fake, func() { cancelled++ }, filterKey(defaultSettings()))
	set := defaultSettings()
	save := func(step string) RuntimeSettings {
		t.Helper()
		out, err := f.s.SaveSettings(ctx, set)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := f.s.settingsNow(); len(got.Custom) != len(out.Custom) {
			t.Fatalf("%s: live settings lag behind", step)
		}
		back, _ := f.s.Settings(ctx)
		if len(back.Custom) != len(out.Custom) || (len(out.Custom) > 0 && back.Custom[0].ID != out.Custom[0].ID) {
			t.Fatalf("%s: stored %+v", step, back.Custom)
		}
		set = out
		return out
	}
	write := func(path, container string) {
		f.s.handle(ctx, &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessKprobe{ProcessKprobe: &tetragon.ProcessKprobe{
			FunctionName: "security_file_permission", PolicyName: customPolicy,
			Process: &tetragon.Process{Binary: "/bin/sh", Docker: container},
			Args:    []*tetragon.KprobeArgument{{Arg: &tetragon.KprobeArgument_FileArg{FileArg: &tetragon.KprobeFile{Path: path}}}},
		}}})
	}
	execOf := func(bin, parent string) {
		f.s.handle(ctx, &tetragon.GetEventsResponse{Event: &tetragon.GetEventsResponse_ProcessExec{ProcessExec: &tetragon.ProcessExec{
			Process: &tetragon.Process{Binary: bin, Arguments: "-s https://x"}, Parent: &tetragon.Process{Binary: parent},
		}}})
	}
	recent := func() []string {
		var out []string
		for _, r := range f.s.Recent("") {
			out = append(out, r.Name+"|"+r.Severity+"|"+r.Workload+"|"+r.Target)
		}
		slices.Sort(out)
		return out
	}

	set.Custom = []RuntimeCustomRule{{Name: "pem", Kind: KindWrite, Severity: SeverityInfo, Enabled: true, Suffixes: []string{".pem"}, Workload: "container:wp"}}
	out := save("add file rule")
	if len(fake.calls) != 2 || fake.calls[0] != "delete ingrest-custom" || !strings.Contains(fake.calls[1], `".pem"`) || cancelled != 0 {
		t.Fatalf("file rules load without a restart: %q %d", fake.calls, cancelled)
	}
	write("/srv/key.pem", "aaaa1111")
	write("/srv/key.pem", "")
	write("/srv/key.txt", "aaaa1111")
	if got := recent(); !slices.Equal(got, []string{"pem|info|container:wp|/srv/key.pem"}) {
		t.Fatalf("scope and suffix: %v", got)
	}

	set.Custom[0].Name = "pem files"
	save("rename")
	if len(fake.calls) != 2 {
		t.Fatalf("the same policy must not be loaded again: %q", fake.calls)
	}

	set.Custom = append(set.Custom, RuntimeCustomRule{Name: "curl", Kind: KindExec, Severity: SeverityWarning, Enabled: true, Binaries: []string{"curl"}})
	save("add exec rule")
	if cancelled != 1 {
		t.Fatal("new exec filters need a new event stream")
	}
	f.s.setClient(fake, func() { cancelled++ }, filterKey(set))
	execOf("/usr/bin/curl", "/usr/bin/node")
	if got := recent(); len(got) != 2 || !strings.HasPrefix(got[0], "curl|warning|host|node → curl") {
		t.Fatalf("exec rule: %v", got)
	}

	set.Ignores = append(set.Ignores, RuntimeIgnore{Rule: out.Custom[0].ID, Path: "/srv/"})
	set.Severity = map[string]string{RuleWebShell: SeverityWarning, RuleCodeWrite: SeverityWarning}
	saved := save("ignore a custom rule")
	if _, ok := saved.Severity[RuleCodeWrite]; ok || saved.Severity[RuleWebShell] != SeverityWarning {
		t.Fatalf("a default severity is not an override: %v", saved.Severity)
	}

	set.Custom = set.Custom[1:]
	if _, err := f.s.SaveSettings(ctx, set); err == nil {
		t.Fatal("an ignore of a deleted rule must be refused")
	}
	set.Ignores = set.Ignores[:len(set.Ignores)-1]
	save("delete file rule")
	if last := fake.calls[len(fake.calls)-1]; last != "delete ingrest-custom" {
		t.Fatalf("no file rules left: %q", fake.calls)
	}

	fake.addErr = errors.New("bad selector")
	set.Custom = append(set.Custom, RuntimeCustomRule{Name: "x", Kind: KindWrite, Severity: SeverityInfo, Enabled: true, Prefixes: []string{"/x/"}})
	save("rejected policy")
	if f.s.streamStatus().Custom != "bad selector" {
		t.Fatal("a rejected policy must show")
	}
	fake.addErr = nil
	f.s.syncCustom(ctx, true)
	if f.s.streamStatus().Custom != "" {
		t.Fatal("the error must clear once the policy loads")
	}
}

func TestOptInRulesFollowSettings(t *testing.T) {
	f := newFixture(t, fakeHost{})
	ctx := t.Context()
	f.s.d.Containers = func(context.Context) ([]containers.ContainerSummary, error) {
		return []containers.ContainerSummary{{ID: "aaaa1111", Name: "api", Runtime: "docker"}}, nil
	}
	fake := &fakeSensors{}
	cancelled := 0
	set := defaultSettings()
	f.s.setClient(fake, func() { cancelled++ }, filterKey(set))
	now := time.Now()
	start := timestamppb.New(now.Add(-time.Hour))
	appExec := func(bin, parent string) {
		f.s.handle(ctx, &tetragon.GetEventsResponse{Time: timestamppb.New(now), Event: &tetragon.GetEventsResponse_ProcessExec{ProcessExec: &tetragon.ProcessExec{
			Process: &tetragon.Process{Binary: bin, Docker: "aaaa1111"}, Parent: &tetragon.Process{Binary: parent, Docker: "aaaa1111", StartTime: start},
		}}})
	}
	hostExec := func(bin, parent string) {
		f.s.handle(ctx, &tetragon.GetEventsResponse{Time: timestamppb.New(now), Event: &tetragon.GetEventsResponse_ProcessExec{ProcessExec: &tetragon.ProcessExec{
			Process: &tetragon.Process{Binary: bin}, Parent: &tetragon.Process{Binary: parent}, Ancestors: []*tetragon.Process{{Binary: "/usr/lib/systemd/systemd"}},
		}}})
	}
	step := func(name string, wantCancelled int, want ...string) {
		t.Helper()
		out, err := f.s.SaveSettings(ctx, set)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		set = out
		if cancelled != wantCancelled {
			t.Fatalf("%s: stream restarts %d, want %d", name, cancelled, wantCancelled)
		}
		f.s.setClient(fake, func() { cancelled++ }, filterKey(set))
		f.s.bufMu.Lock()
		f.s.recent, f.s.buf = nil, map[string]*pending{}
		f.s.bufMu.Unlock()
		appExec("/bin/sh", "/usr/local/bin/node")
		hostExec("/bin/sh", "/usr/lib/postgresql/17/bin/postgres")
		hostExec("/bin/sh", "/usr/sbin/networkd-dispatcher")
		var got []string
		for _, r := range f.s.Recent("") {
			got = append(got, r.Rule+"|"+r.Severity+"|"+r.Workload+"|"+r.Target)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: findings %q, want %q", name, got, want)
		}
	}

	step("off by default", 0)
	set.Enabled = []string{RuleAppShell}
	step("app_shell on restarts the stream", 1, "app_shell|warning|container:api|node → sh")
	set.Enabled = []string{RuleAppShell, RuleHostShell}
	step("host_shell on as well", 2,
		"app_shell|warning|container:api|node → sh", "host_shell|warning|host|postgres → sh", "host_shell|warning|host|networkd-dispatcher → sh")
	set.Ignores = append(set.Ignores, RuntimeIgnore{Rule: RuleHostShell, Parent: "networkd-dispatcher"})
	set.Severity = map[string]string{RuleAppShell: SeverityCritical}
	step("an ignore by parent and a severity change keep the stream", 2,
		"app_shell|critical|container:api|node → sh", "host_shell|warning|host|postgres → sh")
	set.Enabled = []string{RuleHostShell}
	step("app_shell off restarts the stream again", 3, "host_shell|warning|host|postgres → sh")

	for _, bad := range []RuntimeSettings{
		{Enabled: []string{RuleWebShell}, RetentionDays: 30},
		{Disabled: []string{RuleAppShell}, RetentionDays: 30},
		{Ignores: []RuntimeIgnore{{Rule: RuleHostShell}}, RetentionDays: 30},
	} {
		if _, err := f.s.SaveSettings(ctx, bad); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}
