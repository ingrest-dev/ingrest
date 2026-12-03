package procs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/envvars"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/systemd"
)

type fakeHost struct {
	mu    sync.Mutex
	files map[string][]byte
	perms map[string]os.FileMode
	calls []string
	props map[string]map[string]string
	fail  string
}

func newFake() *fakeHost {
	return &fakeHost{files: map[string][]byte{}, perms: map[string]os.FileMode{}, props: map[string]map[string]string{}}
}

func (f *fakeHost) WriteFile(path string, data []byte, perm os.FileMode) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files[path] = append([]byte(nil), data...)
	f.perms[path] = perm
	return nil
}

func (f *fakeHost) ReadFile(path string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.files[path]
	if !ok {
		return nil, fs.ErrNotExist
	}
	return b, nil
}

func (f *fakeHost) Remove(path string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.files, path)
	return nil
}

func (f *fakeHost) Systemctl(_ context.Context, args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	call := strings.Join(args, " ")
	f.calls = append(f.calls, call)
	if f.fail != "" && strings.HasPrefix(call, f.fail) {
		return errors.New("boom")
	}
	return nil
}

func (f *fakeHost) Show(_ context.Context, units []string) (map[string]map[string]string, error) {
	out := map[string]map[string]string{}
	for _, u := range units {
		if p, ok := f.props[u]; ok {
			out[u] = p
		}
	}
	return out, nil
}

func (f *fakeHost) Journal(context.Context, string, int, string) ([]ProcLogLine, error) {
	return []ProcLogLine{{Message: "hello"}}, nil
}

func (f *fakeHost) CheckUser(spec string) error {
	if spec != "root" && spec != "www-data:www-data" {
		return invalid("spec.user", "no such user")
	}
	return nil
}

func (f *fakeHost) DirExists(path string) bool { return path == "/srv/app" }

func setup(t *testing.T) (*Service, *fakeHost) {
	t.Helper()
	st := storetest.Open(t)
	box, err := secrets.New(make([]byte, secrets.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	h := newFake()
	return NewService(Deps{Store: st, Box: box, Host: h, Dir: "/opt/ingrest/etc/procs", UnitDir: "/etc/systemd/system"}), h
}

func ptr[T any](v T) *T { return &v }

func TestRenderUnit(t *testing.T) {
	sp := ProcSpec{Command: "node server.js", User: "www-data:www-data", Dir: "/srv/app", MemoryMax: "512M", CPUQuota: 150, Description: "API 100%"}
	sp.normalize()
	u := string(renderUnit("api", sp, "/opt/ingrest/etc/procs"))
	for _, want := range []string{
		"Description=API 100%%\n", "User=www-data\n", "Group=www-data\n", "WorkingDirectory=/srv/app\n",
		"EnvironmentFile=-/opt/ingrest/etc/procs/api.env\n", "ExecStart=/bin/sh -c \"exec node server.js\"\n",
		"Restart=always\n", "RestartSec=5\n", "MemoryMax=512M\n", "CPUQuota=150%\n", "WantedBy=multi-user.target\n",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit misses %q:\n%s", want, u)
		}
	}
	sp.Command = "while true; do echo \"$HOME\" 100% \\; done\nexit 1"
	if got := string(renderUnit("api", sp, "/opt/ingrest/etc/procs")); !strings.Contains(got, `ExecStart=/bin/sh -c "while true; do echo \"$$HOME\" 100%% \\; done\nexit 1"`+"\n") {
		t.Errorf("exec line:\n%s", got)
	}
	for _, cmd := range []string{"cd /srv && node a.js", "FOO=1 node a.js", "a; b", "echo 1\necho 2"} {
		if execable(cmd) {
			t.Errorf("%q must not get exec", cmd)
		}
	}
	env := string(renderEnv([]envvars.Entry{{Key: "A", Value: `x"y$z\`}}))
	if env != `A="x\"y\$z\\"`+"\n" {
		t.Errorf("env %q", env)
	}
}

func TestValidate(t *testing.T) {
	s, _ := setup(t)
	cases := map[string]ProcInput{
		"name":             {Name: "Bad Name", Spec: ProcSpec{Command: "x"}},
		"spec.command":     {Name: "a", Spec: ProcSpec{}},
		"spec.user":        {Name: "a", Spec: ProcSpec{Command: "x", User: "nobody2"}},
		"spec.dir":         {Name: "a", Spec: ProcSpec{Command: "x", Dir: "/missing"}},
		"spec.memory_max":  {Name: "a", Spec: ProcSpec{Command: "x", MemoryMax: "lots"}},
		"spec.restart":     {Name: "a", Spec: ProcSpec{Command: "x", Restart: "sometimes"}},
		"env[0].value":     {Name: "a", Spec: ProcSpec{Command: "x"}, Env: []envvars.EnvVarInput{{Key: "A"}}},
		"env[1].key":       {Name: "a", Spec: ProcSpec{Command: "x"}, Env: []envvars.EnvVarInput{{Key: "A", Value: ptr("1")}, {Key: "A", Value: ptr("2")}}},
		"spec.description": {Name: "a", Spec: ProcSpec{Command: "x", Description: "a\nb"}},
	}
	for field, in := range map[string]ProcInput{
		"spec.description": {Name: "a", Spec: ProcSpec{Command: "x", Description: `trailing \`}},
		"spec.dir":         {Name: "a", Spec: ProcSpec{Command: "x", Dir: `/srv/app\`}},
	} {
		_, err := s.Create(t.Context(), in)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s with a trailing backslash: got %v", field, err)
		}
	}
	for field, in := range cases {
		_, err := s.Create(t.Context(), in)
		var fe *fielderr.Error
		if !errors.As(err, &fe) || fe.Field != field {
			t.Errorf("%s: got %v", field, err)
		}
	}
}

func TestLifecycle(t *testing.T) {
	s, h := setup(t)
	ctx := t.Context()
	p, err := s.Create(ctx, ProcInput{Name: "api", Spec: ProcSpec{Command: "node server.js", Dir: "/srv/app", Autostart: true}, Env: []envvars.EnvVarInput{
		{Key: "PORT", Value: ptr("3000")}, {Key: "TOKEN", Value: ptr("s3cret"), Secret: true},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if p.Unit != "ingrest-proc-api.service" || p.Status.Active != "unknown" || len(p.Env) != 2 || p.Env[1].Value != "" {
		t.Fatalf("created %+v", p)
	}
	if string(h.files["/opt/ingrest/etc/procs/api.env"]) != "PORT=\"3000\"\nTOKEN=\"s3cret\"\n" || h.perms["/opt/ingrest/etc/procs/api.env"] != 0o600 {
		t.Fatalf("env file %q", h.files["/opt/ingrest/etc/procs/api.env"])
	}
	if strings.Join(h.calls, ",") != "daemon-reload,enable ingrest-proc-api.service,start ingrest-proc-api.service" {
		t.Fatalf("calls %v", h.calls)
	}
	if _, err := s.Create(ctx, ProcInput{Name: "api", Spec: ProcSpec{Command: "x"}}); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate: %v", err)
	}

	h.props["ingrest-proc-api.service"] = map[string]string{
		"Id": "ingrest-proc-api.service", "LoadState": "loaded", "ActiveState": "active", "SubState": "running", "MainPID": "4242",
		"NRestarts": "2", "ActiveEnterTimestamp": "@1761200000", "MemoryCurrent": "1048576", "CPUUsageNSec": "1000000000", "UnitFileState": "enabled",
	}
	now := time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	if _, err := s.Get(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(10 * time.Second)
	h.props["ingrest-proc-api.service"]["CPUUsageNSec"] = "6000000000"
	got, err := s.Get(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	st := got.Status
	if st.Active != "active" || st.PID != 4242 || st.Restarts != 2 || st.Memory == nil || *st.Memory != 1<<20 || st.CPU == nil || *st.CPU != 50 || st.Since == nil {
		t.Fatalf("status %+v", st)
	}

	h.calls = nil
	upd, err := s.Update(ctx, p.ID, ProcInput{Spec: ProcSpec{Command: "node server.js --port $PORT", Dir: "/srv/app"}, Env: []envvars.EnvVarInput{{Key: "TOKEN", Secret: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(upd.Env) != 1 || string(h.files["/opt/ingrest/etc/procs/api.env"]) != "TOKEN=\"s3cret\"\n" {
		t.Fatalf("env after update %q", h.files["/opt/ingrest/etc/procs/api.env"])
	}
	if strings.Join(h.calls, ",") != "daemon-reload,disable ingrest-proc-api.service,try-restart ingrest-proc-api.service" {
		t.Fatalf("update calls %v", h.calls)
	}
	if _, err := s.Update(ctx, p.ID, ProcInput{Name: "other", Spec: ProcSpec{Command: "x"}}); err == nil {
		t.Fatal("rename accepted")
	}

	h.fail = "daemon-reload"
	before := string(h.files["/etc/systemd/system/ingrest-proc-api.service"])
	if _, err := s.Update(ctx, p.ID, ProcInput{Spec: ProcSpec{Command: "other", MemoryMax: "1G"}, Env: []envvars.EnvVarInput{{Key: "TOKEN"}}}); err == nil {
		t.Fatal("failed reload accepted")
	}
	if string(h.files["/etc/systemd/system/ingrest-proc-api.service"]) != before {
		t.Fatal("unit not rolled back")
	}
	h.fail = "restart"
	if _, err := s.Action(ctx, p.ID, "restart"); !errors.Is(err, ErrUnit) {
		t.Fatalf("action error %v", err)
	}
	h.fail = ""

	delete(h.files, "/etc/systemd/system/ingrest-proc-api.service")
	h.calls = nil
	s.Init(ctx)
	if _, ok := h.files["/etc/systemd/system/ingrest-proc-api.service"]; !ok || strings.Join(h.calls, ",") != "daemon-reload" {
		t.Fatalf("init calls %v", h.calls)
	}

	name, err := s.Delete(ctx, p.ID)
	if err != nil || name != "api" {
		t.Fatal(err)
	}
	if len(h.files) != 0 {
		t.Fatalf("files left %v", h.files)
	}
	if _, err := s.Get(ctx, p.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete %v", err)
	}
}

func TestParseShow(t *testing.T) {
	raw := "Id=a.service\nActiveState=active\n\nId=b.service\nActiveState=failed\nResult=exit-code\n"
	m := systemd.ParseShow([]byte(raw))
	if m["a.service"]["ActiveState"] != "active" || m["b.service"]["Result"] != "exit-code" {
		t.Fatalf("%v", m)
	}
}

func TestMergeEnvEditSequence(t *testing.T) {
	value := func(v string) *string { return &v }
	env, err := mergeEnv(nil, []envvars.EnvVarInput{{Key: "TOKEN", Value: value("s3cret"), Secret: true}, {Key: "PLAIN", Value: value("v")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mergeEnv(env, []envvars.EnvVarInput{{Key: "TOKEN"}}); err == nil {
		t.Fatal("secret turned plain without a new value")
	}
	kept, err := mergeEnv(env, []envvars.EnvVarInput{{Key: "TOKEN", Secret: true}, {Key: "PLAIN", Value: value("")}})
	if err != nil {
		t.Fatal(err)
	}
	if kept[0].Value != "s3cret" || !kept[0].Secret || kept[1].Value != "" {
		t.Fatalf("%+v", kept)
	}
	open, err := mergeEnv(kept, []envvars.EnvVarInput{{Key: "TOKEN", Value: value("new")}})
	if err != nil {
		t.Fatal(err)
	}
	if open[0].Value != "new" || open[0].Secret {
		t.Fatalf("%+v", open)
	}
}
