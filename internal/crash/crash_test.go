package crash

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
	"github.com/ingrest-dev/ingrest/internal/version"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv("CRASH_CHILD"); dir != "" {
		if _, err := Arm(dir); err != nil {
			os.Exit(3)
		}
		go func() { panic("boom in a goroutine") }()
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func newJournal(t *testing.T, d Deps) *Service {
	t.Helper()
	dir := t.TempDir()
	st := storetest.OpenAt(t, filepath.Join(dir, "db"))
	d.Store = st
	if d.Dir == "" {
		d.Dir = filepath.Join(dir, "crashes")
	}
	if d.Host == nil {
		d.Host = func(context.Context) Host {
			return Host{Version: "1.2.3", Channel: "beta", OS: "debian 13.1", Kernel: "6.12.57", Arch: "x86_64", Virtualization: "kvm"}
		}
	}
	return NewService(d)
}

func TestFatalPanicReachesTheJournal(t *testing.T) {
	data := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "CRASH_CHILD="+data)
	if err := cmd.Run(); err == nil {
		t.Fatal("the child did not crash")
	} else if ee, ok := errors.AsType[*exec.ExitError](err); !ok || ee.ExitCode() == 3 {
		t.Fatalf("child: %v", err)
	}
	files, _ := filepath.Glob(filepath.Join(data, "crashes", "*.log"))
	if len(files) != 1 {
		t.Fatalf("crash files %v", files)
	}
	fi, err := os.Stat(files[0])
	if err != nil || fi.Mode().Perm() != 0o600 || fi.Size() == 0 {
		t.Fatalf("crash file %v %v", fi, err)
	}
	if err := os.WriteFile(filepath.Join(data, "crashes", "1.log"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var notified []CrashEntry
	s := newJournal(t, Deps{Dir: filepath.Join(data, "crashes"), Notify: func(_ context.Context, e CrashEntry) {
		mu.Lock()
		notified = append(notified, e)
		mu.Unlock()
	}})
	if err := s.Collect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(data, "crashes", "*.log")); len(left) != 0 {
		t.Fatalf("files left %v", left)
	}
	list, err := s.List(t.Context())
	if err != nil || len(list) != 1 {
		t.Fatalf("list %v %v", list, err)
	}
	e := list[0]
	if e.Kind != KindFatal || !strings.Contains(e.Message, "panic: boom in a goroutine") || len(notified) != 1 || notified[0].ID != e.ID {
		t.Fatalf("entry %+v notified %v", e, notified)
	}
	d, err := s.Get(t.Context(), e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Stack, "internal/crash.TestMain.func") || strings.Contains(d.Stack, "runtime.") {
		t.Fatalf("own stack %q", d.Stack)
	}
	if err := s.Collect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.List(t.Context()); len(list) != 1 || list[0].Count != 1 {
		t.Fatalf("collected twice: %+v", list)
	}
}

func TestFatalKeepsTheVersionThatCrashed(t *testing.T) {
	dir := t.TempDir()
	old := filepath.Join(dir, "7."+hex.EncodeToString([]byte("v0.9.1"))+".log")
	if err := os.WriteFile(old, []byte("fatal error: concurrent map writes\n\n"+sample), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newJournal(t, Deps{Dir: dir})
	if err := s.Collect(t.Context()); err != nil {
		t.Fatal(err)
	}
	list, _ := s.List(t.Context())
	if len(list) != 1 || list[0].Version != "v0.9.1" {
		t.Fatalf("list %+v", list)
	}
	if FileVersion(filepath.Join(dir, "8.log")) != "" {
		t.Fatal("a file without a version got one")
	}
	path, err := Arm(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = debug.SetCrashOutput(nil, debug.CrashOptions{}) })
	if FileVersion(path) != version.Version {
		t.Fatalf("armed file %s does not carry the running version", path)
	}
}

func TestUIReportsNeverPushOutPanelCrashes(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	s := newJournal(t, Deps{Now: func() time.Time { return now }})
	if _, err := s.Record(t.Context(), Event{Kind: KindFatal, Source: "panel", Message: "fatal error: out of memory", Stack: sample}); err != nil {
		t.Fatal(err)
	}
	for hour := range 8 {
		for i := range uiPerHour {
			if _, err := s.Record(t.Context(), Event{Kind: KindUI, Source: "ui:/", Message: fmt.Sprintf("TypeError %s", strings.Repeat("y", hour*uiPerHour+i))}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
		}
		now = now.Add(time.Hour)
		list, _ := s.List(t.Context())
		fatal, ui := 0, 0
		for _, e := range list {
			if e.Kind == KindFatal {
				fatal++
			} else {
				ui++
			}
		}
		if fatal != 1 || ui > keepUI {
			t.Fatalf("hour %d: %d fatal, %d ui entries", hour, fatal, ui)
		}
	}
}

func TestCurrentFileIsKept(t *testing.T) {
	dir := t.TempDir()
	cur := filepath.Join(dir, "5.log")
	if err := os.WriteFile(cur, []byte("panic: still running"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newJournal(t, Deps{Dir: dir, Current: cur})
	if err := s.Collect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cur); err != nil {
		t.Fatal("the file of the running panel was removed")
	}
	if list, _ := s.List(t.Context()); len(list) != 0 {
		t.Fatalf("list %+v", list)
	}
}

const sample = `goroutine 77 [running]:
runtime/debug.Stack()
	runtime/debug/stack.go:26 +0x5e
github.com/ingrest-dev/ingrest/internal/crash.Recover({0x1, 0x2}, 0x0)
	github.com/ingrest-dev/ingrest/internal/crash/crash.go:60 +0x45
panic({0x1a2b3c0?, 0xc000123456?})
	runtime/panic.go:792 +0x132
github.com/ingrest-dev/ingrest/internal/sites.(*Service).render(0xc0001, {0x2})
	github.com/ingrest-dev/ingrest/internal/sites/render.go:120 +0x1f
github.com/ingrest-dev/ingrest/internal/jobs.(*Runner).safeRun(...)
	github.com/ingrest-dev/ingrest/internal/jobs/jobs.go:415
created by github.com/ingrest-dev/ingrest/internal/jobs.(*Runner).Start in goroutine 1
	github.com/ingrest-dev/ingrest/internal/jobs/jobs.go:300 +0x99

goroutine 1 [select]:
main.main()
	main.go:10 +0x10
`

func TestSignatureIgnoresAddresses(t *testing.T) {
	a := Event{Kind: KindPanic, Source: "job:x", Message: "index out of range [3] with length 2", Stack: sample}
	b := a
	b.Stack = strings.NewReplacer("0xc0001", "0xc0999", "+0x1f", "+0x2f", "render.go:120", "render.go:120").Replace(sample)
	b.Source = "job:y"
	if Signature(a) != Signature(b) {
		t.Fatal("same crash with other addresses got another signature")
	}
	d := a
	d.Stack = strings.NewReplacer(" +0x1f\n", " +0x1f fp=0xc000 sp=0xc001 pc=0x49a2a1\n", "jobs.go:415\n", "jobs.go:415 fp=0x1 sp=0x2 pc=0x3\n").Replace(sample)
	if Signature(a) != Signature(d) || OwnStack(d.Stack, 4000) != OwnStack(sample, 4000) {
		t.Fatalf("frame pointers changed the crash: %q", OwnStack(d.Stack, 4000))
	}
	c := a
	c.Stack = strings.Replace(sample, "(*Service).render", "(*Service).apply", 1)
	if Signature(a) == Signature(c) {
		t.Fatal("another function got the same signature")
	}
	own := OwnStack(sample, 4000)
	if strings.Contains(own, "runtime") || strings.Contains(own, "internal/crash.") || strings.Contains(own, "main.main") || !strings.HasPrefix(own, "internal/sites.(*Service).render\n\tinternal/sites/render.go:120") {
		t.Fatalf("own stack %q", own)
	}
	e := a
	e.Stack = strings.Replace(sample,
		"github.com/ingrest-dev/ingrest/internal/crash.Recover({0x1, 0x2}, 0x0)\n\tgithub.com/ingrest-dev/ingrest/internal/crash/crash.go:60 +0x45\n",
		"github.com/ingrest-dev/ingrest/internal/server.recoverer.func1.1()\n\tgithub.com/ingrest-dev/ingrest/internal/server/recover.go:22 +0x45\n", 1)
	if e.Stack == sample || Signature(a) != Signature(e) || OwnStack(e.Stack, 4000) != own {
		t.Fatalf("the recovering frame leaked into the crash: %q", OwnStack(e.Stack, 4000))
	}
}

func TestRecordCountsRepeats(t *testing.T) {
	s := newJournal(t, Deps{})
	ev := Event{Kind: KindPanic, Source: "http GET", Message: "boom", Stack: sample}
	for range 3 {
		if _, err := s.Record(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
	}
	list, _ := s.List(t.Context())
	if len(list) != 1 || list[0].Count != 3 {
		t.Fatalf("list %+v", list)
	}
	if err := s.Delete(t.Context(), list[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(t.Context(), list[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get after delete: %v", err)
	}
}

func TestValuesInMessagesShareOneEntry(t *testing.T) {
	notified := 0
	s := newJournal(t, Deps{Notify: func(context.Context, CrashEntry) { notified++ }})
	steps := []Event{
		{Kind: KindPanic, Source: "http GET", Message: "runtime error: index out of range [5] with length 3", Stack: sample},
		{Kind: KindPanic, Source: "http GET", Message: "runtime error: index out of range [7] with length 4", Stack: sample},
		{Kind: KindUI, Source: "ui:/sites/0190a000-0000-7000-8000-000000000001", Message: "TypeError: x is undefined at 12:4"},
		{Kind: KindUI, Source: "ui:/sites/0190a000-0000-7000-8000-0000000000ff", Message: "TypeError: x is undefined at 13:9"},
		{Kind: KindPanic, Source: "http GET", Message: "nil map write", Stack: sample},
	}
	want := []struct{ entries, notified int }{{1, 1}, {1, 1}, {2, 2}, {2, 2}, {3, 3}}
	for i, ev := range steps {
		if _, err := s.Record(t.Context(), ev); err != nil {
			t.Fatal(err)
		}
		list, _ := s.List(t.Context())
		if len(list) != want[i].entries || notified != want[i].notified {
			t.Fatalf("step %d: %d entries, %d alerts", i, len(list), notified)
		}
	}
}

func TestUIReportsAreLimited(t *testing.T) {
	now := time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC)
	s := newJournal(t, Deps{Now: func() time.Time { return now }})
	for i := range uiPerHour + 5 {
		if _, err := s.Record(t.Context(), Event{Kind: KindUI, Source: "ui:/sites", Message: "TypeError " + strings.Repeat("x", i)}); err != nil {
			t.Fatal(err)
		}
	}
	if list, _ := s.List(t.Context()); len(list) != uiPerHour {
		t.Fatalf("%d ui entries", len(list))
	}
	now = now.Add(61 * time.Minute)
	if e, _ := s.Record(t.Context(), Event{Kind: KindUI, Source: "ui:/", Message: "later"}); e.ID == "" {
		t.Fatal("the limit did not reset")
	}
}

func TestIssueLinkFitsAndKeepsOwnFrames(t *testing.T) {
	s := newJournal(t, Deps{})
	long := strings.Repeat("github.com/ingrest-dev/ingrest/internal/sites.(*Service).render(0x1)\n\tgithub.com/ingrest-dev/ingrest/internal/sites/render.go:120 +0x1f\n", 400)
	e, err := s.Record(t.Context(), Event{Kind: KindPanic, Source: "job:x", Message: "boom\nsecond line", Stack: "goroutine 1 [running]:\n" + long})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.Get(t.Context(), e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.IssueURL) > maxIssueURL {
		t.Fatalf("issue link is %d bytes", len(d.IssueURL))
	}
	u, err := url.Parse(d.IssueURL)
	if err != nil || !strings.HasPrefix(d.IssueURL, "https://github.com/ingrest-dev/ingrest/issues/new?") {
		t.Fatalf("link %s %v", d.IssueURL, err)
	}
	q := u.Query()
	if q.Get("template") != "crash.yml" || q.Get("version") == "" || q.Get("channel") != "beta" || q.Get("virtualization") != "kvm" || q.Get("title") != "Crash: boom" {
		t.Fatalf("query %v", q)
	}
	if st := q.Get("stack"); st == "" || strings.Contains(st, "github.com/") {
		t.Fatalf("stack %q", st)
	}
	if !strings.Contains(d.Report, "Channel: beta") || !strings.Contains(d.Report, "debian 13.1, kernel 6.12.57, x86_64, kvm") || !strings.Contains(d.Report, long[:200]) {
		t.Fatalf("report %s", d.Report[:300])
	}
}

func TestRecoverReportsAndReturns(t *testing.T) {
	got := make(chan Event, 1)
	SetSink(func(e Event) { got <- e })
	t.Cleanup(func() { SetSink(nil) })
	var seen any
	func() {
		defer Recover("loop:test", func(r any) { seen = r })
		panic("bad state")
	}()
	if seen != "bad state" {
		t.Fatalf("also got %v", seen)
	}
	select {
	case e := <-got:
		if e.Kind != KindPanic || e.Source != "loop:test" || e.Message != "bad state" || !strings.Contains(e.Stack, "TestRecoverReportsAndReturns") {
			t.Fatalf("event %+v", e)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
}

func TestPanickingSinkDoesNotKillTheProcess(t *testing.T) {
	done := make(chan struct{}, 2)
	SetSink(func(Event) {
		done <- struct{}{}
		panic("sink broke")
	})
	t.Cleanup(func() { SetSink(nil) })
	for range 2 {
		Report("http GET", "first", []byte("goroutine 1 [running]:\n"))
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("sink not called")
		}
	}
	time.Sleep(50 * time.Millisecond)
}

func TestParseFatal(t *testing.T) {
	ev := ParseFatal("fatal error: concurrent map writes\n\ngoroutine 5 [running]:\nmain.f()\n\tmain.go:1 +0x1\n")
	if ev.Kind != KindFatal || ev.Message != "fatal error: concurrent map writes" || !strings.Contains(ev.Stack, "goroutine 5") {
		t.Fatalf("%+v", ev)
	}
	ev = ParseFatal("panic: runtime error: invalid memory address or nil pointer dereference\n[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x1]\n\ngoroutine 1 [running]:\n")
	if !strings.HasSuffix(ev.Message, "[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x1]") {
		t.Fatalf("%q", ev.Message)
	}
}
