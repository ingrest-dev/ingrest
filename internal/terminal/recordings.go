package terminal

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	ErrNoRecording = errors.New("recording not found")
	castIDRe       = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

type Recording struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind" enum:"host,container" doc:"host shell or container exec"`
	Target    string    `json:"target"`
	Shell     string    `json:"shell,omitempty"`
	Actor     string    `json:"actor,omitempty"`
	StartedAt time.Time `json:"started_at"`
	Duration  float64   `json:"duration" doc:"Seconds"`
	Size      int64     `json:"size" doc:"Bytes"`
	Cols      uint16    `json:"cols"`
	Rows      uint16    `json:"rows"`
	Truncated bool      `json:"truncated" doc:"The recording hit the 64 MB cap"`
}

func (m *Manager) Recordings(limit int) ([]Recording, error) {
	out := []Recording{}
	if m.dir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(m.dir)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".cast")
		if !ok || !castIDRe.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		if r, err := readRecording(m.dir, id); err == nil {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Recording) int { return b.StartedAt.Compare(a.StartedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func readRecording(dir, id string) (Recording, error) {
	f, err := os.Open(CastPath(dir, id))
	if err != nil {
		return Recording{}, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return Recording{}, err
	}
	line, err := bufio.NewReaderSize(io.LimitReader(f, 8<<10), 8<<10).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Recording{}, err
	}
	var h castHeader
	if err := json.Unmarshal(line, &h); err != nil || h.Version != 2 {
		return Recording{}, errors.New("invalid cast header")
	}
	r := Recording{
		ID: id, Kind: h.Kind, Target: h.Target, Shell: h.Shell, Actor: h.Actor, StartedAt: time.Unix(h.Timestamp, 0).UTC(),
		Size: fi.Size(), Cols: h.Width, Rows: h.Height, Truncated: fi.Size() >= maxCast-(64<<10),
	}
	if r.Kind == "" {
		r.Kind = "container"
	}
	if r.Target == "" {
		r.Target = h.Title
	}
	r.Duration = lastOffset(f, fi.Size())
	return r, nil
}

func lastOffset(f *os.File, size int64) float64 {
	n := min(size, 64<<10)
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, size-n); err != nil && !errors.Is(err, io.EOF) {
		return 0
	}
	lines := bytes.Split(bytes.TrimRight(buf, "\n"), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var ev []json.RawMessage
		if json.Unmarshal(lines[i], &ev) != nil || len(ev) < 1 {
			continue
		}
		var t float64
		if json.Unmarshal(ev[0], &t) == nil {
			return t
		}
	}
	return 0
}

func (m *Manager) Recording(id string) (Recording, []byte, error) {
	if m.dir == "" || !castIDRe.MatchString(id) {
		return Recording{}, nil, ErrNoRecording
	}
	r, err := readRecording(m.dir, id)
	if errors.Is(err, os.ErrNotExist) {
		return Recording{}, nil, ErrNoRecording
	}
	if err != nil {
		return Recording{}, nil, err
	}
	b, err := os.ReadFile(CastPath(m.dir, id))
	return r, b, err
}

func (m *Manager) DeleteRecording(id string) error {
	if m.dir == "" || !castIDRe.MatchString(id) {
		return ErrNoRecording
	}
	err := os.Remove(CastPath(m.dir, id))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNoRecording
	}
	return err
}

func (m *Manager) PruneRecordings(maxAge time.Duration) int {
	if m.dir == "" {
		return 0
	}
	entries, err := os.ReadDir(m.dir)
	if err != nil {
		return 0
	}
	cut := m.now().Add(-maxAge)
	n := 0
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".cast")
		if !ok || !castIDRe.MatchString(id) {
			continue
		}
		if fi, err := e.Info(); err == nil && fi.ModTime().Before(cut) {
			if os.Remove(filepath.Join(m.dir, e.Name())) == nil {
				n++
			}
		}
	}
	return n
}
