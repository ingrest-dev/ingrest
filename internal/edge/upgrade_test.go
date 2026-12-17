package edge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/engine"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const legacyInclude = "include /usr/local/legacy/nginx/conf/mime.types;"

func makeLegacy(t *testing.T, m *Manager) {
	t.Helper()
	ctx := t.Context()
	cur := "include " + m.paths.MimeTypes() + ";"
	geoip := func(s string) string {
		return strings.Replace(s, "load_module modules/ngx_http_geoip2_module.so;\n", "load_module modules/ngx_http_geoip2_module.so;\nload_module modules/ngx_stream_geoip2_module.so;\n", 1)
	}
	old := func(s string) string { return geoip(strings.ReplaceAll(s, cur, legacyInclude)) }
	var f mainFile
	if err := m.load(ctx, confKey, &f); err != nil {
		t.Fatal(err)
	}
	if err := m.save(ctx, confKey, mainFile{Conf: old(f.Conf), Base: old(f.Base)}); err != nil {
		t.Fatal(err)
	}
	rows, err := m.Versions(ctx, "", 100)
	if err != nil || len(rows) < 2 {
		t.Fatalf("versions %d %v, want a geoip-only one too", len(rows), err)
	}
	for i, row := range rows {
		v, err := m.Version(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		var raw map[string]string
		if err := json.Unmarshal([]byte(v.Files), &raw); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			raw[ConfFile] = geoip(raw[ConfFile])
		} else {
			raw[ConfFile] = old(raw[ConfFile])
		}
		fj, _ := json.Marshal(raw)
		if err := m.st.Q.SetConfigVersionFiles(ctx, db.SetConfigVersionFilesParams{ID: row.ID, Files: string(fj), Hash: v.Hash}); err != nil {
			t.Fatal(err)
		}
	}
	paths, _ := filepath.Glob(filepath.Join(m.paths.Conf, versionsDir, "*", ConfFile))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(old(string(data))), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(m.paths.MimeTypes()); err != nil {
		t.Fatal(err)
	}
}

func checkUpgraded(t *testing.T, m *Manager, step, hand string) {
	t.Helper()
	ctx := t.Context()
	bad := func(where, s string) {
		t.Helper()
		if strings.Contains(s, "/usr/local/") || strings.Contains(s, "ngx_stream_geoip2_module") {
			t.Fatalf("%s: %s still has the image path or the stream geoip2 module", step, where)
		}
	}
	var f mainFile
	if err := m.load(ctx, confKey, &f); err != nil {
		t.Fatal(err)
	}
	bad("stored conf", f.Conf)
	bad("stored base", f.Base)
	if !strings.Contains(f.Conf, hand) {
		t.Fatalf("%s: hand edit lost", step)
	}
	if !strings.Contains(f.Conf, "include "+m.paths.MimeTypes()+";") {
		t.Fatalf("%s: no mime include", step)
	}
	rows, err := m.Versions(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		files, err := m.versionFiles(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		bad("version "+row.ID, string(files[ConfFile]))
		if row.Hash != hashFiles(files) {
			t.Fatalf("%s: version %s hash does not match its files", step, row.ID)
		}
	}
	paths, _ := filepath.Glob(filepath.Join(m.paths.Conf, versionsDir, "*", ConfFile))
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		bad(p, string(data))
	}
	if data, err := os.ReadFile(m.paths.MimeTypes()); err != nil || string(data) != mimeTypes {
		t.Fatalf("%s: mime.types %v", step, err)
	}
}

func TestUpgradeStoredReplay(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	hand := "client_max_body_size 7m;"
	c, err := m.Conf(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setConf(t, m, strings.Replace(c.Content, "default_type application/octet-stream;", "default_type application/octet-stream;\n    "+hand, 1))
	first, err := m.Versions(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	oldest := first[len(first)-1].ID

	makeLegacy(t, m)
	var legacy mainFile
	if err := m.load(ctx, confKey, &legacy); err != nil || !strings.Contains(legacy.Conf, legacyInclude) || !strings.Contains(legacy.Base, "ngx_stream_geoip2_module") {
		t.Fatalf("legacy fixture not stored: %v", err)
	}
	if files, err := m.versionFiles(ctx, oldest); err != nil || !strings.Contains(string(files[ConfFile]), legacyInclude) {
		t.Fatalf("legacy version not stored: %v", err)
	}
	if err := m.UpgradeStored(ctx); err != nil {
		t.Fatal(err)
	}
	checkUpgraded(t, m, "upgraded", hand)
	if err := m.UpgradeStored(ctx); err != nil {
		t.Fatal(err)
	}
	checkUpgraded(t, m, "upgraded twice", hand)

	if err := m.Sync(ctx, Meta{Actor: "test", Message: "after upgrade"}); err != nil {
		t.Fatal(err)
	}
	checkUpgraded(t, m, "applied", hand)

	if _, err := m.RestoreConf(ctx, oldest, Meta{Actor: "test", Message: "rollback"}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(ctx, Meta{Actor: "test", Message: "after rollback"}); err != nil {
		t.Fatal(err)
	}
	var f mainFile
	if err := m.load(ctx, confKey, &f); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.Conf, "/usr/local/") {
		t.Fatal("rollback brought the image path back")
	}
	setConf(t, m, f.Conf+"\n")
	checkUpgraded(t, m, "edited after rollback", "include "+m.paths.MimeTypes()+";")
}

func TestBelowFloor(t *testing.T) {
	now := time.Now()
	old := ref('o')
	known := []ImageEntry{{Version: "0.0.1.1", Image: old}, {Version: "99.0.0.1", Image: ref('n')}}
	for _, tc := range []struct {
		name    string
		s       imageState
		running string
		want    bool
	}{
		{"older known image", imageState{Images: known}, old, true},
		{"newer known image", imageState{Images: known}, ref('n'), false},
		{"the floor itself", imageState{Images: known}, Floor.Ref, false},
		{"pinned", imageState{Images: known, Pin: old}, old, false},
		{"already tried", imageState{Images: known, Floor: Floor.Ref}, old, false},
		{"tried an older floor", imageState{Images: known, Floor: ref('f')}, old, true},
		{"locally built", imageState{Images: known}, builtRepo + ":1.0.0.1-abc", false},
		{"unknown, channel never read", imageState{}, ref('u'), false},
		{"unknown, channel failed", imageState{Images: known, CheckedAt: &now, Error: "x"}, ref('u'), false},
		{"unknown, not in the channel", imageState{Images: known, CheckedAt: &now}, ref('u'), true},
	} {
		if got := tc.s.belowFloor(tc.running); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
	}
}

func TestRaiseToFloor(t *testing.T) {
	rt := newFakeRuntime(engine.Docker)
	m, _ := newTestManager(t, rt)
	ctx := t.Context()
	old := ref('o')
	known := []ImageEntry{{Version: "0.0.1.1", Image: old}}
	if err := m.save(ctx, stateKey, State{Image: old}); err != nil {
		t.Fatal(err)
	}
	if err := m.save(ctx, imageKey, imageState{Images: known, Floor: ref('f')}); err != nil {
		t.Fatal(err)
	}
	expect := func(step, floor string) {
		t.Helper()
		s, err := m.imageState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if s.Floor != floor || len(s.Images) != 1 || s.Images[0].Image != old {
			t.Fatalf("%s: state %+v, want floor %s", step, s, floor)
		}
	}
	queued := func(want int) {
		t.Helper()
		list, err := jobs.NewRunner(m.st, events.NewBroker(), 1).List(ctx, jobs.ListFilter{Kind: JobImageUpdate, Limit: 10})
		if err != nil || len(list) != want {
			t.Fatalf("update jobs %d, want %d: %v", len(list), want, err)
		}
	}
	runner := jobs.NewRunner(m.st, events.NewBroker(), 1)
	if m.RaiseToFloor(ctx, runner) {
		t.Fatal("raised without an update job kind")
	}
	expect("submit failed", ref('f'))
	done := make(chan *jobs.Run, 4)
	runner.Register(jobs.Kind{Name: JobImageUpdate, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		defer func() { done <- run }()
		return m.runImageUpdate(ctx, run)
	}})
	release, ok := runner.TryHold("edge")
	if !ok {
		t.Fatal("edge lock")
	}
	for range 2 {
		if !m.RaiseToFloor(ctx, runner) {
			t.Fatal("not raised")
		}
	}
	queued(0)
	release()
	if !m.RaiseToFloor(ctx, runner) {
		t.Fatal("not raised")
	}
	expect("the job has not run", ref('f'))
	queued(1)
	if !m.RaiseToFloor(ctx, runner) {
		t.Fatal("not raised")
	}
	queued(1)
	rt.pullErr = errors.New("network is unreachable")
	if err := runner.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitJob := func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("the update job did not run")
		}
		for range 200 {
			if !runner.Held("edge") {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitJob()
	expect("a failed pull", ref('f'))
	if !m.RaiseToFloor(ctx, runner) {
		t.Fatal("a failed raise is not retried")
	}
	waitJob()
	queued(2)
}

func TestApprovedImageBelowTheFloorIsRefused(t *testing.T) {
	old := Floor
	t.Cleanup(func() { Floor = old })
	s := imageState{Images: []ImageEntry{
		{Version: "50.0.0.1", Image: ref('l'), MinPanel: "0.0.1", PublishedAt: time.Now()},
		{Version: "70.0.0.1", Image: ref('h'), MinPanel: "0.0.1", PublishedAt: time.Now()},
	}}
	Floor = Image{Version: "40.0.0.1", Ref: ref('f'), Directives: old.Directives}
	if !s.allows(ref('l')) || !s.allows(ref('h')) {
		t.Fatal("approved images above the floor are refused")
	}
	Floor = Image{Version: "60.0.0.1", Ref: ref('f'), Directives: old.Directives}
	if s.allows(ref('l')) {
		t.Fatal("an approved image below a raised floor is allowed")
	}
	if !s.allows(ref('h')) || !s.allows(ref('f')) {
		t.Fatal("the floor or an image above it is refused")
	}
}

func TestLuaSandboxReachesStoredConf(t *testing.T) {
	r := newImageRig(t)
	ctx := t.Context()
	m := r.m
	if _, err := m.Deploy(ctx, io.Discard, "test"); err != nil {
		t.Fatal(err)
	}
	sandboxed := func(step string) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(m.paths.Conf, "current", ConfFile))
		if err != nil {
			t.Fatal(err)
		}
		f, err := nginxconf.ParseString(string(data))
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{
			"init_by_lua_block":        `require("ingrest.sandbox")`,
			"init_worker_by_lua_block": `require("ingrest.sandbox").confine()`,
		}
		n := map[string]int{}
		nginxconf.Walk(f.Nodes, func(node *nginxconf.Node) bool {
			prefix, ok := want[node.Name]
			if !ok {
				return true
			}
			n[node.Name]++
			if body := strings.TrimSpace(string(data[node.Open+1 : node.Close])); !strings.HasPrefix(body, prefix) {
				t.Fatalf("%s: %s does not start with %s:\n%s", step, node.Name, prefix, body)
			}
			return false
		})
		for name := range want {
			if n[name] != 2 {
				t.Fatalf("%s: %d %s, want http and stream", step, n[name], name)
			}
		}
		if _, err := os.Stat(filepath.Join(m.paths.LuaDir(), "ingrest", "sandbox.lua")); err != nil {
			t.Fatalf("%s: sandbox.lua: %v", step, err)
		}
	}
	sandboxed("fresh")

	var cur mainFile
	if err := m.load(ctx, confKey, &cur); err != nil {
		t.Fatal(err)
	}
	old := func(s string) string {
		s = regexp.MustCompile(`(?m)^ +require\("ingrest\.bans"\).*\n|^ +lua_shared_dict ingrest_(bans|ban_holds|static) .*\n`).ReplaceAllString(s, "")
		s = strings.ReplaceAll(s, "    init_worker_by_lua_block {\n        require(\"ingrest.sandbox\").confine()\n    }\n", "")
		return strings.ReplaceAll(s, "        require(\"ingrest.sandbox\")\n", "")
	}
	if strings.Contains(old(cur.Conf), "sandbox") {
		t.Fatal("the stored conf still has the sandbox")
	}
	if err := m.save(ctx, confKey, mainFile{Conf: old(cur.Conf), Base: old(cur.Base)}); err != nil {
		t.Fatal(err)
	}
	if err := m.Sync(ctx, Meta{Actor: "test", Message: "stored before the sandbox"}); err != nil {
		t.Fatal(err)
	}
	sandboxed("stored before the sandbox")
	if err := m.load(ctx, confKey, &cur); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"lua_shared_dict ingrest_bans ", "lua_shared_dict ingrest_ban_holds ", "lua_shared_dict ingrest_static ", `require("ingrest.bans").init_worker(`} {
		if !strings.Contains(cur.Conf, want) {
			t.Fatalf("stored conf before edge bans has no %s:\n%s", want, cur.Conf)
		}
	}
}
