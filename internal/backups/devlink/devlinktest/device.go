package devlinktest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/hashicorp/yamux"

	"github.com/ingrest-dev/ingrest/internal/backups/devlink"
)

const listType = "application/vnd.x.restic.rest.v2"

type Device struct {
	Dir      string
	ReadOnly bool

	LeaveWhenSaved atomic.Bool

	Full    atomic.Int64
	Slow    atomic.Int64
	Uploads atomic.Int64
	Bytes   atomic.Int64
	Refused atomic.Int64

	mu     sync.Mutex
	conn   *yamux.Session
	cut    int64
	answer bool
	saved  bool
}

func (d *Device) CutAfter(bytes int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cut = d.Bytes.Load() + bytes
}

func (d *Device) LoseNextAnswer() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answer = true
}

func (d *Device) Connect(ctx context.Context, url string, client *http.Client, header http.Header) error {
	c, resp, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: client, HTTPHeader: header, Subprotocols: []string{devlink.Protocol}})
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return err
	}
	sess, err := yamux.Server(websocket.NetConn(ctx, c, websocket.MessageBinary), devlink.Config())
	if err != nil {
		_ = c.CloseNow()
		return err
	}
	d.mu.Lock()
	d.conn = sess
	d.mu.Unlock()
	srv := &http.Server{Handler: d, ReadHeaderTimeout: 30 * time.Second}
	defer func() { _ = srv.Close() }()
	err = srv.Serve(sess)
	if errors.Is(err, yamux.ErrSessionShutdown) || errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func (d *Device) Disconnect() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn != nil {
		_ = d.conn.Close()
	}
}

func (d *Device) refuse(w http.ResponseWriter, code int) {
	d.Refused.Add(1)
	http.Error(w, http.StatusText(code), code)
}

func (d *Device) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	repo, name, ok := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if !ok || repo == "" || strings.Contains(r.URL.Path, "..") {
		d.refuse(w, http.StatusNotFound)
		return
	}
	d.mu.Lock()
	leave := d.saved && r.Method == http.MethodGet
	d.mu.Unlock()
	if leave {
		d.Disconnect()
		return
	}
	root := filepath.Join(d.Dir, repo)
	switch {
	case name == "" && r.Method == http.MethodPost && r.URL.Query().Get("create") == "true":
		for _, dir := range []string{"keys", "locks", "snapshots", "index", "data"} {
			if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil { //nolint:gosec
				d.refuse(w, http.StatusInternalServerError)
				return
			}
		}
	case strings.HasSuffix(name, "/") && r.Method == http.MethodGet:
		d.list(w, filepath.Join(root, name))
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		f, err := os.Open(d.path(root, name))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = f.Close() }()
		w.Header().Set("Content-Type", "application/octet-stream")
		http.ServeContent(w, r, "", time.Time{}, f)
	case r.Method == http.MethodPost && !d.ReadOnly:
		d.save(w, r, d.path(root, name), name)
	case r.Method == http.MethodDelete && strings.HasPrefix(name, "locks/"):
		if err := os.Remove(d.path(root, name)); err != nil {
			http.NotFound(w, r)
		}
	default:
		d.refuse(w, http.StatusForbidden)
	}
}

func (d *Device) path(root, name string) string {
	if id, ok := strings.CutPrefix(name, "data/"); ok && len(id) > 2 {
		return filepath.Join(root, "data", id[:2], id)
	}
	return filepath.Join(root, name)
}

func (d *Device) list(w http.ResponseWriter, dir string) {
	type item struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	out := []item{}
	err := filepath.WalkDir(dir, func(_ string, e os.DirEntry, err error) error { //nolint:gosec
		if err != nil || e.IsDir() || strings.HasSuffix(e.Name(), ".part") {
			return err
		}
		info, err := e.Info()
		if err == nil {
			out = append(out, item{e.Name(), info.Size()})
		}
		return err
	})
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", listType)
	_ = json.NewEncoder(w).Encode(out)
}

func (d *Device) save(w http.ResponseWriter, r *http.Request, path, name string) {
	if code := d.Full.Load(); code > 0 && strings.HasPrefix(name, "data/") {
		_, _ = io.Copy(io.Discard, r.Body)
		d.refuse(w, int(code))
		return
	}
	if _, err := os.Stat(path); err == nil {
		if name == "config" {
			d.refuse(w, http.StatusForbidden)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		d.refuse(w, http.StatusInternalServerError)
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), "*.part")
	if err != nil {
		d.refuse(w, http.StatusInternalServerError)
		return
	}
	defer func() { _ = os.Remove(f.Name()) }()
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, sum), d.meter(r.Body))
	err = errors.Join(err, f.Close())
	if err != nil {
		d.refuse(w, http.StatusInternalServerError)
		return
	}
	if name != "config" && hex.EncodeToString(sum.Sum(nil)) != filepath.Base(name) {
		d.refuse(w, http.StatusBadRequest)
		return
	}
	if err := os.Rename(f.Name(), path); err != nil {
		d.refuse(w, http.StatusInternalServerError)
		return
	}
	d.Uploads.Add(1)
	d.mu.Lock()
	d.saved = d.saved || d.LeaveWhenSaved.Load() && strings.HasPrefix(name, "snapshots/")
	lose := d.answer && strings.HasPrefix(name, "data/")
	if lose {
		d.answer = false
	}
	d.mu.Unlock()
	if lose {
		d.Disconnect()
	}
}

type meter struct {
	io.Reader
	d *Device
}

func (d *Device) meter(r io.Reader) io.Reader { return &meter{r, d} }

func (m *meter) Read(p []byte) (int, error) {
	slow := m.d.Slow.Load()
	if slow > 0 && int64(len(p)) > slow/10 {
		p = p[:slow/10]
	}
	n, err := m.Reader.Read(p)
	total := m.d.Bytes.Add(int64(n))
	if slow > 0 {
		time.Sleep(time.Duration(n) * time.Second / time.Duration(slow))
	}
	m.d.mu.Lock()
	cut := m.d.cut > 0 && total >= m.d.cut
	if cut {
		m.d.cut = 0
	}
	m.d.mu.Unlock()
	if cut {
		m.d.Disconnect()
	}
	return n, err
}
