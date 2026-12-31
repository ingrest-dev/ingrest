package devlink_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/devlink"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink/devlinktest"
)

const repoID = "0198a1f2-0000-7000-8000-000000000001"

type rig struct {
	t      *testing.T
	url    string
	socket string
	port   *devlink.Port
	dev    *devlinktest.Device
}

func newRig(t *testing.T) *rig {
	t.Helper()
	dir, err := os.MkdirTemp("", "dl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	r := &rig{t: t, socket: filepath.Join(dir, "s", "d.sock"), dev: &devlinktest.Device{Dir: t.TempDir()}}
	if r.port, err = devlink.Open(t.Context(), r.socket, repoID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.port.Close() })
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx := context.WithoutCancel(req.Context())
		if sess, err := devlink.Accept(ctx, w, req); err == nil {
			_ = r.port.Attach(ctx, sess, nil)
		}
	}))
	t.Cleanup(panel.Close)
	target, _ := url.Parse(panel.URL)
	front := httptest.NewServer(&httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(target) }})
	t.Cleanup(front.Close)
	r.url = "ws" + strings.TrimPrefix(front.URL, "http")
	return r
}

func (r *rig) online(want bool) {
	r.t.Helper()
	for range 500 {
		if r.port.Online() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("online is not %v", want)
}

func (r *rig) connect() {
	r.t.Helper()
	go func() { _ = r.dev.Connect(r.t.Context(), r.url, nil, nil) }()
	r.online(true)
}

func (r *rig) request(method, path string, body io.Reader) int {
	r.t.Helper()
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", r.socket)
	}}}
	req, _ := http.NewRequestWithContext(r.t.Context(), method, "http://x"+path, body)
	res, err := c.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func (r *rig) restic(args ...string) (string, error) {
	r.t.Helper()
	return r.resticIn(r.t.Context(), args...)
}

func (r *rig) resticIn(ctx context.Context, args ...string) (string, error) {
	r.t.Helper()
	bin := os.Getenv("INGREST_TEST_RESTIC")
	if bin == "" {
		r.t.Skip("set INGREST_TEST_RESTIC to a restic binary")
	}
	cmd := exec.CommandContext(ctx, bin, append([]string{"-r", r.port.URL()}, args...)...)
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD=x", "RESTIC_CACHE_DIR="+filepath.Join(filepath.Dir(r.socket), "cache"))
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 10 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil {
		return errb.String(), err
	}
	return out.String(), nil
}

func fill(t *testing.T, dir string, files, size int, seed uint64) {
	t.Helper()
	src := rand.NewChaCha8([32]byte{byte(seed)})
	for i := range files {
		b := make([]byte, size)
		_, _ = src.Read(b)
		if err := os.WriteFile(filepath.Join(dir, "f"+strconv.FormatUint(seed, 10)+"-"+strconv.Itoa(i)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func treeSize(dir string) (n int64) {
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

func added(t *testing.T, out string) int64 {
	t.Helper()
	for line := range strings.Lines(out) {
		var m struct {
			Type  string `json:"message_type"`
			Added int64  `json:"data_added_packed"`
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Type == "summary" {
			return m.Added
		}
	}
	t.Fatalf("no summary in %s", out)
	return 0
}

func TestOnlyRepositoryRequestsReachTheDevice(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.connect()
	id := strings.Repeat("a", 64)
	for _, c := range []struct {
		method, path string
		want         int
	}{
		{"POST", "/" + repoID + "/?create=true", 200},
		{"GET", "/" + repoID + "/keys/", 200},
		{"GET", "/" + repoID + "/config", 404},
		{"DELETE", "/" + repoID + "/snapshots/" + id, 404},
		{"DELETE", "/" + repoID + "/data/" + id, 404},
		{"DELETE", "/" + repoID + "/config", 404},
		{"DELETE", "/" + repoID + "/", 404},
		{"PUT", "/" + repoID + "/config", 404},
		{"GET", "/other/keys/", 404},
		{"GET", "/" + repoID + "/../other/keys/", 404},
		{"GET", "/" + repoID + "/keys/../../x", 404},
	} {
		if got := r.request(c.method, c.path, nil); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
		}
	}
	if n := r.dev.Refused.Load(); n != 0 {
		t.Errorf("%d forbidden requests reached the device", n)
	}
}

func (r *rig) local(args ...string) {
	r.t.Helper()
	cmd := exec.CommandContext(r.t.Context(), os.Getenv("INGREST_TEST_RESTIC"), append([]string{"-r", filepath.Join(r.dev.Dir, repoID), "--no-cache"}, args...)...)
	cmd.Env = append(os.Environ(), "RESTIC_PASSWORD=x")
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("restic %v on the computer: %v %s", args, err, out)
	}
}

func (r *rig) sources(files, size int) string {
	r.t.Helper()
	src := r.t.TempDir()
	fill(r.t, src, files, size, 1)
	r.connect()
	if out, err := r.restic("init"); err != nil {
		r.t.Fatal(out, err)
	}
	return src
}

func (r *rig) backup(src string) string {
	r.t.Helper()
	out, err := r.restic("backup", "--json", src)
	if err != nil {
		r.t.Fatal(out, err)
	}
	return out
}

func TestGoneDeviceDoesNotHoldTheLockRemoval(t *testing.T) {
	r := newRig(t)
	lock, data := "/"+repoID+"/locks/"+strings.Repeat("a", 64), "/"+repoID+"/data/"+strings.Repeat("a", 64)
	r.connect()
	if got := r.request(http.MethodDelete, lock, nil); got != http.StatusNotFound {
		t.Fatalf("a connected device answers itself: %d", got)
	}
	r.dev.Disconnect()
	r.online(false)
	if got := r.request(http.MethodDelete, lock, nil); got != http.StatusOK {
		t.Errorf("lock removal without the device: %d", got)
	}
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		if got := r.request(m, data, nil); got != http.StatusBadGateway {
			t.Errorf("%s without the device: %d", m, got)
		}
	}
	if got := r.request(http.MethodDelete, data, nil); got != http.StatusNotFound {
		t.Errorf("data removal: %d", got)
	}
}

func TestShortCutStaysInOneRun(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	src := r.sources(12, 8<<20)
	r.dev.CutAfter(40 << 20)
	back := make(chan struct{})
	go func() {
		defer close(back)
		r.online(false)
		time.Sleep(time.Second)
		r.connect()
	}()
	start := time.Now()
	ctx, stop := r.port.Watch(t.Context(), 30*time.Second)
	defer stop()
	if out, err := r.resticIn(ctx, "backup", "--json", src); err != nil {
		t.Fatal(out, err)
	}
	<-back
	t.Logf("finished in %s, %d MB sent for %d MB", time.Since(start), r.dev.Bytes.Load()>>20, treeSize(src)>>20)
	if out, err := r.restic("check"); err != nil {
		t.Fatal(out, err)
	}
}

func TestLostAnswerIsNoFailure(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	src := r.sources(4, 8<<20)
	r.dev.LoseNextAnswer()
	back := make(chan struct{})
	go func() {
		defer close(back)
		r.online(false)
		r.connect()
	}()
	r.backup(src)
	<-back
	if out, err := r.restic("check"); err != nil {
		t.Fatal(out, err)
	}
}

func TestLongCutEndsTheRunAndTheNextOneResumes(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	src := r.sources(24, 8<<20)
	r.dev.CutAfter(120 << 20)
	ctx, stop := r.port.Watch(t.Context(), 2*time.Second)
	defer stop()
	start := time.Now()
	out, err := r.resticIn(ctx, "backup", "--json", src)
	if err == nil || context.Cause(ctx) != devlink.ErrOffline { //nolint:errorlint
		t.Fatalf("the backup survived: %v, cause %v, %s", err, context.Cause(ctx), out)
	}
	t.Logf("ended after %s: %s", time.Since(start), lastLine(out))
	kept := treeSize(r.dev.Dir)
	r.local("unlock", "--remove-all")
	r.local("repair", "index")
	r.connect()
	before := r.dev.Bytes.Load()
	out = r.backup(src)
	sent := r.dev.Bytes.Load() - before
	t.Logf("kept %d MB, the next run sent %d MB, added %d MB", kept>>20, sent>>20, added(t, out)>>20)
	if all := treeSize(src); sent > all-kept+(20<<20) {
		t.Errorf("sent %d MB again although %d of %d MB were kept", sent>>20, kept>>20, all>>20)
	}

	fill(t, src, 1, 1<<20, 2)
	if n := added(t, r.backup(src)); n > 3<<20 {
		t.Errorf("a 1 MB change sent %d bytes", n)
	}
	if out, err := r.restic("forget", "--keep-last", "1", "--prune"); err == nil {
		t.Errorf("the server pruned the copies: %s", out)
	}
	dst := t.TempDir()
	if out, err := r.restic("restore", "latest", "--target", dst); err != nil {
		t.Fatal(out, err)
	}
	if got, want := treeSize(dst), treeSize(src); got != want {
		t.Errorf("restored %d bytes, want %d", got, want)
	}
	t.Logf("server cache %d KB for %d MB of data", treeSize(filepath.Join(filepath.Dir(r.socket), "cache"))>>10, treeSize(src)>>20)
}

func TestNewLinkReplacesTheOld(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.connect()
	second := &devlinktest.Device{Dir: t.TempDir()}
	ended := make(chan error, 1)
	go func() { ended <- second.Connect(t.Context(), r.url, nil, nil) }()
	for range 500 {
		if r.request("POST", "/"+repoID+"/?create=true", nil) == http.StatusOK {
			if _, err := os.Stat(filepath.Join(second.Dir, repoID, "keys")); err == nil {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(second.Dir, repoID, "keys")); err != nil {
		t.Fatal("requests still go to the first device")
	}
	r.online(true)
	_ = r.port.Close()
	select {
	case err := <-ended:
		t.Logf("the device was released: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("closing the port left the device connected")
	}
}

func TestFullDeviceEndsTheRunAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	src := r.sources(4, 8<<20)
	r.dev.Full.Store(http.StatusInsufficientStorage)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	out, err := r.resticIn(ctx, "backup", "--json", src)
	if err == nil || ctx.Err() != nil || !strings.Contains(out, "507") {
		t.Fatalf("a full disk: %v, timed out %v, %s", err, ctx.Err() != nil, out)
	}
}

func TestSlowDevice(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	src := r.sources(1, 4<<20)
	r.dev.Slow.Store(256 << 10)
	start := time.Now()
	r.backup(src)
	t.Logf("4 MB at 256 KB/s per stream took %s", time.Since(start))
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}
