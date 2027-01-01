package metrics

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ingrest-dev/ingrest/internal/realtime"
)

const (
	TopicProcesses  = "processes"
	procsInterval   = Interval
	procsWarmup     = time.Second
	procsLimit      = 500
	procsCmdLimit   = 300
	procsClockTicks = 100
	pfKthread       = 0x00200000
)

type MetricsProcess struct {
	PID    int     `json:"pid"`
	Name   string  `json:"name"`
	Cmd    string  `json:"cmd" doc:"Command line, cut at 300 characters; arguments are masked without containers:write"`
	User   string  `json:"user"`
	CPU    float64 `json:"cpu" doc:"Percent of one CPU since the previous read"`
	Memory uint64  `json:"memory" doc:"Resident set size in bytes"`
}

type procTimes struct {
	start uint64
	ticks uint64
}

type procReader struct {
	total int
	root  string
	page  uint64
	now   func() time.Time
	users map[uint32]string
	prev  map[int]procTimes
	at    time.Time
}

func newProcReader(root string, now func() time.Time) *procReader {
	page := os.Getpagesize()
	if page <= 0 {
		page = 4096
	}
	return &procReader{root: root, page: uint64(page), now: now, users: map[uint32]string{}}
}

func (r *procReader) read() []MetricsProcess {
	entries, err := os.ReadDir(r.root)
	if err != nil {
		return []MetricsProcess{}
	}
	now := r.now()
	secs := now.Sub(r.at).Seconds()
	cur := make(map[int]procTimes, len(entries))
	out := make([]MetricsProcess, 0, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		dir := filepath.Join(r.root, e.Name())
		it, t, ok := r.one(dir, pid)
		if !ok {
			continue
		}
		cur[pid] = t
		if p, ok := r.prev[pid]; ok && p.start == t.start && secs > 0 && t.ticks >= p.ticks {
			it.CPU = float64(t.ticks-p.ticks) / procsClockTicks / secs * 100
		}
		out = append(out, it)
	}
	r.prev, r.at = cur, now
	slices.SortFunc(out, func(a, b MetricsProcess) int {
		return cmp.Or(cmp.Compare(b.CPU, a.CPU), cmp.Compare(b.Memory, a.Memory), cmp.Compare(a.PID, b.PID))
	})
	r.total = len(out)
	if len(out) > procsLimit {
		out = out[:procsLimit]
	}
	return out
}

func (r *procReader) one(dir string, pid int) (MetricsProcess, procTimes, bool) {
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return MetricsProcess{}, procTimes{}, false
	}
	open, end := bytes.IndexByte(stat, '('), bytes.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return MetricsProcess{}, procTimes{}, false
	}
	name := string(stat[open+1 : end])
	f := strings.Fields(string(stat[end+1:]))
	if len(f) < 22 || f[0] == "Z" {
		return MetricsProcess{}, procTimes{}, false
	}
	num := func(i int) uint64 {
		v, _ := strconv.ParseUint(f[i], 10, 64)
		return v
	}
	if num(6)&pfKthread != 0 {
		return MetricsProcess{}, procTimes{}, false
	}
	t := procTimes{start: num(19), ticks: num(11) + num(12)}
	it := MetricsProcess{PID: pid, Name: name, Cmd: r.cmdline(dir, name), Memory: num(21) * r.page}
	if info, err := os.Stat(dir); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			it.User = r.user(st.Uid)
		}
	}
	return it, t, true
}

func (r *procReader) cmdline(dir, name string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
	if err != nil {
		return name
	}
	cmd := strings.TrimSpace(string(bytes.ReplaceAll(raw, []byte{0}, []byte{' '})))
	if cmd == "" {
		return name
	}
	n := 0
	for i := range cmd {
		if n == procsCmdLimit {
			return strings.ToValidUTF8(cmd[:i], "�") + "…"
		}
		n++
	}
	return cmd
}

func (r *procReader) user(uid uint32) string {
	if name, ok := r.users[uid]; ok {
		return name
	}
	name := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(name); err == nil {
		name = u.Username
	}
	r.users[uid] = name
	return name
}

type procSample struct {
	at    time.Time
	total int
	items []MetricsProcess
}

type procFeed struct {
	root string
	now  func() time.Time
	feed *realtime.Feed[procSample]
}

func newProcFeed(root string) *procFeed {
	p := &procFeed{root: root, now: time.Now}
	p.feed = realtime.NewFeed(p.loop)
	return p
}

func (p *procFeed) subscribe(ctx context.Context) <-chan procSample {
	return p.feed.Subscribe(ctx)
}

func (p *procFeed) loop(ctx context.Context, publish func(procSample)) {
	r := newProcReader(p.root, p.now)
	r.read()
	wait := procsWarmup
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = procsInterval
		items := r.read()
		publish(procSample{at: r.at, total: r.total, items: items})
	}
}
