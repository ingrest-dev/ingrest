package terminal

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unicode/utf8"
)

const maxCast = 64 << 20

type cast struct {
	id      string
	mu      sync.Mutex
	f       *os.File
	w       *bufio.Writer
	start   time.Time
	written int64
	full    bool
}

type castHeader struct {
	Version   int               `json:"version"`
	Width     uint16            `json:"width"`
	Height    uint16            `json:"height"`
	Timestamp int64             `json:"timestamp"`
	Title     string            `json:"title,omitempty"`
	Env       map[string]string `json:"env"`
	Kind      string            `json:"x_kind,omitempty"`
	Target    string            `json:"x_target,omitempty"`
	Shell     string            `json:"x_shell,omitempty"`
	Actor     string            `json:"x_actor,omitempty"`
}

func CastPath(dir, id string) string { return filepath.Join(dir, id+".cast") }

func newCast(dir, id string, cols, rows uint16, start time.Time, spec Spec, actor string) (*cast, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(CastPath(dir, id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	c := &cast{id: id, f: f, w: bufio.NewWriter(f), start: start}
	title := spec.Target
	if spec.Shell != "" {
		title += " " + spec.Shell
	}
	h, _ := json.Marshal(castHeader{
		Version: 2, Width: cols, Height: rows, Timestamp: start.Unix(), Title: title, Env: map[string]string{"TERM": "xterm-256color"},
		Kind: spec.Kind, Target: spec.Target, Shell: spec.Shell, Actor: actor,
	})
	c.line(h)
	return c, nil
}

func (c *cast) line(b []byte) {
	if c.full || c.w == nil {
		return
	}
	if c.written+int64(len(b))+1 > maxCast {
		c.full = true
		return
	}
	n, _ := c.w.Write(b)
	_ = c.w.WriteByte('\n')
	c.written += int64(n) + 1
}

func (c *cast) event(now time.Time, kind, data string) {
	if data == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b, _ := json.Marshal([]any{now.Sub(c.start).Seconds(), kind, data})
	c.line(b)
}

func (c *cast) resize(now time.Time, cols, rows uint16) {
	c.event(now, "r", fmt.Sprintf("%dx%d", cols, rows))
}

func (c *cast) close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.w == nil {
		return
	}
	_ = c.w.Flush()
	_ = c.f.Close()
	c.w = nil
}

func splitUTF8(b []byte) ([]byte, []byte) {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if !utf8.RuneStart(b[i]) {
			continue
		}
		if utf8.FullRune(b[i:]) {
			return b, nil
		}
		return b[:i], append([]byte(nil), b[i:]...)
	}
	return b, nil
}
