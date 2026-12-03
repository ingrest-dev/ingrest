package edge

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mdlayher/netlink"
	"golang.org/x/sys/unix"
)

const (
	auditAVC        = 1400
	auditReadLog    = 1
	denialsMax      = 1000
	denialsKeep     = 24 * time.Hour
	denialsRetry    = 10 * time.Minute
	denialFieldSize = 512
	denialEvents    = 256
	profileRefresh  = 10 * time.Second

	DenialExec   = "exec"
	DenialHidden = "hidden"
	DenialRead   = "read"
	DenialWrite  = "write"
)

type EdgeDenial struct {
	Path      string    `json:"path"`
	Site      string    `json:"site,omitempty" doc:"Site whose folder holds the path"`
	Operation string    `json:"operation" doc:"Kernel operation, e.g. open, exec, mknod"`
	Mask      string    `json:"mask" doc:"Denied access: r read, w write, x exec, k lock, m map"`
	Profile   string    `json:"profile" doc:"ingrest-edge (master) or ingrest-edge-worker"`
	Command   string    `json:"command"`
	Class     string    `json:"class" enum:"exec,write,hidden,read" doc:"exec: a program start; write: a write, create, delete or link; hidden: a read of a hidden file in a site folder; read: any other read"`
	Count     int       `json:"count"`
	First     time.Time `json:"first"`
	Last      time.Time `json:"last"`
}

type denials struct {
	mu        sync.Mutex
	items     map[string]*EdgeDenial
	events    map[string]struct{}
	sites     string
	profile   func() []byte
	saved     []byte
	savedAt   time.Time
	denies    auditDenies
	now       func() time.Time
	listening atomic.Bool
}

func newDenials(sites string) *denials {
	return &denials{items: map[string]*EdgeDenial{}, events: map[string]struct{}{}, sites: sites, now: time.Now}
}

var untrusted = map[string]bool{"name": true, "comm": true, "profile": true, "target": true}

type avc struct {
	stamp  string
	fields map[string]string
}

func parseAVC(msg string) (avc, bool) {
	rest, ok := strings.CutPrefix(msg, "audit(")
	if !ok {
		return avc{}, false
	}
	head, rest, ok := strings.Cut(rest, "):")
	if !ok {
		return avc{}, false
	}
	stamp, _, _ := strings.Cut(head, ":")
	a := avc{stamp: stamp, fields: map[string]string{}}
	for rest = strings.TrimSpace(rest); rest != ""; rest = strings.TrimLeft(rest, " ") {
		key, after, ok := strings.Cut(rest, "=")
		if !ok || strings.Contains(key, " ") {
			break
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			end := strings.IndexByte(after[1:], '"')
			if end < 0 {
				return avc{}, false
			}
			value, rest = after[1:end+1], after[end+2:]
		} else {
			value, rest, _ = strings.Cut(after, " ")
			if raw, err := hex.DecodeString(value); err == nil && len(value) > 0 && untrusted[key] {
				value = string(raw)
			}
		}
		a.fields[key] = clip(value)
	}
	return a, true
}

func clip(s string) string {
	if len(s) > denialFieldSize {
		return s[:denialFieldSize]
	}
	return s
}

func (d *denials) add(msg string) {
	a, ok := parseAVC(msg)
	f := a.fields
	if !ok || f["apparmor"] != "DENIED" || !strings.HasPrefix(f["profile"], ProfileName) {
		return
	}
	path := f["name"]
	mask := cmp.Or(f["denied_mask"], f["requested_mask"])
	key := f["operation"] + "\x00" + mask + "\x00" + path
	worker := strings.HasSuffix(f["profile"], WorkerProfileName)
	event := a.stamp + "\x00" + f["pid"] + "\x00" + key
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	it, seen := d.items[key]
	if _, twin := d.events[event]; seen && twin {
		delete(d.events, event)
		if worker {
			it.Profile = WorkerProfileName
		}
		return
	}
	if len(d.events) >= denialEvents {
		clear(d.events)
	}
	d.events[event] = struct{}{}
	if seen {
		it.Count++
		it.Last = now
		if worker {
			it.Profile = WorkerProfileName
		}
		d.classify(it)
		return
	}
	if len(d.items) >= denialsMax {
		d.evict(now)
	}
	d.items[key] = &EdgeDenial{
		Path: path, Site: d.siteOf(path), Operation: f["operation"], Mask: mask, Profile: f["profile"],
		Command: f["comm"], Count: 1, First: now, Last: now,
	}
	d.classify(d.items[key])
}

func (d *denials) classify(it *EdgeDenial) {
	if it.Class == "" {
		it.Class = d.class(*it)
	}
}

func (d *denials) class(it EdgeDenial) string {
	switch {
	case it.Operation == "exec":
		return DenialExec
	case fileMask(it.Mask) && strings.ContainsAny(it.Mask, "wacdl"):
		return DenialWrite
	case it.Site == "":
		return DenialRead
	}
	text := d.savedProfile()
	if text == nil {
		return ""
	}
	if d.denies.match(text, it.Path) {
		return DenialHidden
	}
	return DenialRead
}

func (d *denials) savedProfile() []byte {
	if d.profile == nil {
		return nil
	}
	if now := d.now(); d.savedAt.IsZero() || now.Sub(d.savedAt) >= profileRefresh || now.Before(d.savedAt) {
		d.saved, d.savedAt = d.profile(), now
	}
	return d.saved
}

func (d *denials) forget() {
	d.mu.Lock()
	d.savedAt = time.Time{}
	d.mu.Unlock()
}

func fileMask(m string) bool {
	return m != "" && strings.Trim(m, "rwacdlkmx") == ""
}

func (d *denials) evict(now time.Time) {
	var oldest string
	for k, it := range d.items {
		if now.Sub(it.Last) > denialsKeep {
			delete(d.items, k)
			continue
		}
		if oldest == "" || it.Last.Before(d.items[oldest].Last) {
			oldest = k
		}
	}
	if len(d.items) >= denialsMax && oldest != "" {
		delete(d.items, oldest)
	}
}

func (d *denials) siteOf(path string) string {
	rel, err := filepath.Rel(d.sites, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	site, _, _ := strings.Cut(rel, "/")
	return site
}

func (d *denials) list(site string, limit int) []EdgeDenial {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	var out []EdgeDenial
	for k, it := range d.items {
		if now.Sub(it.Last) > denialsKeep {
			delete(d.items, k)
			continue
		}
		if site == "" || it.Site == site {
			d.classify(it)
			c := *it
			c.Class = cmp.Or(c.Class, DenialRead)
			out = append(out, c)
		}
	}
	slices.SortFunc(out, func(a, b EdgeDenial) int {
		return cmp.Or(b.Last.Compare(a.Last), strings.Compare(a.Path, b.Path))
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

func (m *Manager) Denials(site string, limit int) []EdgeDenial { return m.den.list(site, limit) }

func (m *Manager) WatchDenials(ctx context.Context) {
	for {
		if m.armor != nil && m.armor.Unavailable(ctx) == "" {
			if err := m.readDenials(ctx); err != nil && ctx.Err() == nil {
				slog.Warn("read web server kernel denials", "err", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(denialsRetry):
		}
	}
}

func (m *Manager) readDenials(ctx context.Context) error {
	conn, err := netlink.Dial(unix.NETLINK_AUDIT, &netlink.Config{Groups: auditReadLog})
	if err != nil {
		return err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer func() {
		if stop() {
			_ = conn.Close()
		}
	}()
	m.den.listening.Store(true)
	defer m.den.listening.Store(false)
	for {
		msgs, err := conn.Receive()
		if err != nil {
			if errors.Is(err, unix.ENOBUFS) {
				continue
			}
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		for _, msg := range msgs {
			if msg.Header.Type == auditAVC {
				m.den.add(strings.TrimRight(string(msg.Data), "\x00"))
			}
		}
	}
}
