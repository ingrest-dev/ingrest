package firewall

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
	"github.com/ingrest-dev/ingrest/internal/minisign"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	listsStateKey  = "firewall.lists"
	ListRefresh    = 6 * time.Hour
	listMaxBytes   = 32 << 20
	listMaxEntries = 300000
	listTimeout    = 2 * time.Minute
	listFetchers   = 4
)

var (
	listAddrRe = regexp.MustCompile(`[0-9]{1,3}(?:\.[0-9]{1,3}){3}(?:/[0-9]{1,2})?|[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){2,7}(?:/[0-9]{1,3})?`)
	reserved   = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("224.0.0.0/3"),
		netip.MustParsePrefix("::/127"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}
)

type ListStatus struct {
	IPList
	Entries   int        `json:"entries" doc:"Prefixes loaded after private and reserved ranges were removed"`
	Skipped   int        `json:"skipped,omitempty" doc:"Private, reserved or too broad prefixes left out"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	SignedAt  *time.Time `json:"signed_at,omitempty" doc:"When the publisher signed the loaded copy; set for lists the panel verifies by signature"`
	Error     string     `json:"error,omitempty"`
}

type listState struct {
	URL       string     `json:"url,omitempty"`
	Use       string     `json:"use,omitempty"`
	Entries   int        `json:"entries"`
	Skipped   int        `json:"skipped,omitempty"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	CheckedAt time.Time  `json:"checked_at"`
	Error     string     `json:"error,omitempty"`
	Signed    int64      `json:"signed,omitempty"`
}

func parseList(r io.Reader, source bool) (out []netip.Prefix, skipped int, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexAny(line, "#;"); i >= 0 {
			line = line[:i]
		}
		p, ok := lineAddr(line)
		if !ok {
			continue
		}
		if p.Addr().Is4In6() {
			p = netip.PrefixFrom(p.Addr().Unmap(), max(p.Bits()-96, 0))
		}
		p = p.Masked()
		if tooWide(p) || !source && isReserved(p) {
			skipped++
			continue
		}
		out = append(out, p)
		if len(out) > listMaxEntries {
			return nil, 0, fmt.Errorf("more than %d entries", listMaxEntries)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	slices.SortFunc(out, func(a, b netip.Prefix) int {
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	return slices.Compact(out), skipped, nil
}

func lineAddr(line string) (netip.Prefix, bool) {
	for _, raw := range listAddrRe.FindAllString(line, -1) {
		if p, err := netip.ParsePrefix(raw); err == nil {
			return p, true
		}
		if a, err := netip.ParseAddr(raw); err == nil {
			return netip.PrefixFrom(a, a.BitLen()), true
		}
	}
	return netip.Prefix{}, false
}

func tooWide(p netip.Prefix) bool {
	return p.Addr().Is4() && p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 19
}

func isReserved(p netip.Prefix) bool {
	for _, r := range reserved {
		if r.Overlaps(p) {
			return true
		}
	}
	return false
}

func (s *Service) listPath(id string) string { return filepath.Join(s.env.ListsDir, id+".txt") }

func (s *Service) listPrefixes(ctx context.Context, cfg Config) map[string][]netip.Prefix {
	return s.readLists(ctx, s.fetchLists(cfg), s.readList)
}

func (s *Service) readLists(ctx context.Context, lists []IPList, read func(IPList) ([]netip.Prefix, error)) map[string][]netip.Prefix {
	out := map[string][]netip.Prefix{}
	if s.env.ListsDir == "" || len(lists) == 0 {
		return out
	}
	keep := s.protected(ctx)
	for _, l := range lists {
		if l.Disabled {
			continue
		}
		list, err := read(l)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			slog.Warn("firewall list", "list", l.Name, "err", err)
			continue
		}
		if !l.source() {
			list = spare(list, keep)
		}
		out[l.ID] = list
	}
	return out
}

func (s *Service) readList(l IPList) ([]netip.Prefix, error) {
	f, err := os.Open(s.listPath(l.ID))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	list, _, err := parseList(f, l.source())
	return list, err
}

type parsedList struct {
	file   os.FileInfo
	source bool
	list   []netip.Prefix
}

func (s *Service) parsedList(l IPList) ([]netip.Prefix, error) {
	file, err := os.Stat(s.listPath(l.ID))
	if err != nil {
		return nil, err
	}
	old, ok := s.parsed[l.ID]
	if ok && old.source == l.source() && os.SameFile(old.file, file) && old.file.ModTime().Equal(file.ModTime()) && old.file.Size() == file.Size() {
		return old.list, nil
	}
	list, err := s.readList(l)
	if err != nil {
		return nil, err
	}
	if s.parsed == nil {
		s.parsed = map[string]parsedList{}
	}
	s.parsed[l.ID] = parsedList{file: file, source: l.source(), list: list}
	return list, nil
}

const sourceListsTTL = time.Minute

func (s *Service) SourceList(id string) []netip.Prefix {
	s.srcMu.Lock()
	defer s.srcMu.Unlock()
	if s.srcLists == nil || s.now().Sub(s.srcAt) >= sourceListsTTL {
		ctx := context.Background()
		s.mu.Lock()
		confirmed, pending, err := s.load(ctx)
		s.mu.Unlock()
		if err != nil {
			return s.srcLists[id]
		}
		s.srcLists, s.srcAt = s.listPrefixes(ctx, effective(confirmed, pending)), s.now()
	}
	return s.srcLists[id]
}

func spare(list []netip.Prefix, keep []netip.Addr) []netip.Prefix {
	if len(keep) == 0 {
		return list
	}
	return slices.DeleteFunc(slices.Clone(list), func(p netip.Prefix) bool { return slices.ContainsFunc(keep, p.Contains) })
}

func (s *Service) listStates(ctx context.Context) (map[string]listState, error) {
	out := map[string]listState{}
	_, err := store.LoadJSON(ctx, s.st.Q, listsStateKey, &out)
	return out, err
}

func (s *Service) saveListStates(ctx context.Context, st map[string]listState) error {
	return store.SaveJSON(ctx, s.st.Q, listsStateKey, st)
}

func (s *Service) Lists(ctx context.Context) ([]ListStatus, error) {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	states, err := s.listStates(ctx)
	if err != nil {
		return nil, err
	}
	cfg := effective(confirmed, pending)
	out := make([]ListStatus, 0, len(cfg.Lists))
	for _, l := range cfg.Lists {
		st := states[l.ID]
		ls := ListStatus{IPList: l, Entries: st.Entries, Skipped: st.Skipped, UpdatedAt: st.UpdatedAt, Error: st.Error}
		if _, ok := signedLists[l.URL]; ok && st.Signed > 0 {
			at := time.Unix(st.Signed, 0).UTC()
			ls.SignedAt = &at
		}
		out = append(out, ls)
	}
	return out, nil
}

func (s *Service) fetchList(ctx context.Context, l IPList) ([]byte, error) {
	return s.fetch(ctx, l.URL, listMaxBytes)
}

func (s *Service) fetch(ctx context.Context, url string, max int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, hideURL(err)
	}
	res, err := s.http().Do(req)
	if err != nil {
		return nil, hideURL(err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: %s", shownURL(req.URL), res.Status)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > max {
		limit := fmt.Sprintf("%d bytes", max)
		if max >= 1<<20 {
			limit = fmt.Sprintf("%d MiB", max>>20)
		}
		return nil, fmt.Errorf("%s is larger than %s", shownURL(req.URL), limit)
	}
	return body, nil
}

func shownURL(u *url.URL) string {
	c := *u
	c.User, c.RawQuery, c.ForceQuery, c.Fragment, c.RawFragment = nil, "", false, "", ""
	return c.String()
}

func hideURL(err error) error {
	var ue *url.Error
	if !errors.As(err, &ue) {
		return err
	}
	shown := "invalid URL"
	if u, perr := url.Parse(ue.URL); perr == nil {
		shown = shownURL(u)
	}
	return &url.Error{Op: ue.Op, URL: shown, Err: ue.Err}
}

func (s *Service) http() *http.Client {
	if s.client != nil {
		return s.client
	}
	return &http.Client{Timeout: listTimeout, CheckRedirect: httpsOnly}
}

func httpsOnly(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("too many redirects")
	}
	if req.URL.Scheme != "https" || req.URL.User != nil {
		return fmt.Errorf("redirect to %s is not a plain https URL", shownURL(req.URL))
	}
	return nil
}

func (s *Service) UpdateLists(ctx context.Context, force bool) (err error) {
	s.listsMu.Lock()
	if s.listsRunning {
		s.listsAgain = true
		s.listsForce = s.listsForce || force
		s.listsMu.Unlock()
		return ErrListsBusy
	}
	s.listsRunning = true
	s.listsMu.Unlock()
	running := true
	defer func() {
		if running {
			s.listsMu.Lock()
			s.listsAgain, s.listsForce, s.listsRunning = false, false, false
			s.listsMu.Unlock()
		}
	}()
	for running {
		err = s.updateLists(ctx, force)
		s.listsMu.Lock()
		running = s.listsAgain && ctx.Err() == nil
		force = s.listsForce
		s.listsAgain, s.listsForce, s.listsRunning = false, false, running
		s.listsMu.Unlock()
	}
	return err
}

func wantedOff(l IPList, st listState, panelLists []string) bool {
	return !l.Disabled && (slices.Contains(panelLists, l.ID) || l.source() && st.CheckedAt.IsZero())
}

func (s *Service) updateLists(ctx context.Context, force bool) error {
	if s.env.ListsDir == "" {
		return nil
	}
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil {
		return err
	}
	cfg := effective(confirmed, pending)
	var panelLists []string
	for _, src := range cfg.accessOf(ServicePanel) {
		if id, ok := strings.CutPrefix(src, listPrefix); ok {
			panelLists = append(panelLists, id)
		}
	}
	onlyPanel := !cfg.Enabled && !force
	states, err := s.listStates(ctx)
	if err != nil {
		return err
	}
	lists := s.fetchLists(cfg)
	if onlyPanel && !slices.ContainsFunc(lists, func(l IPList) bool { return wantedOff(l, states[l.ID], panelLists) }) {
		return nil
	}
	if err := os.MkdirAll(s.env.ListsDir, 0o700); err != nil {
		return err
	}
	now := s.now().UTC()
	changed := false
	keep := map[string]listState{}
	var errs []error
	type fetched struct {
		key  string
		body []byte
		sig  []byte
		err  error
	}
	due := map[string]*fetched{}
	for _, l := range lists {
		st := states[l.ID]
		keep[l.ID] = st
		if onlyPanel && !wantedOff(l, st, panelLists) {
			continue
		}
		if !l.Disabled && (force || st.Error != "" || s.listStale(l, st) || now.Sub(st.CheckedAt) >= ListRefresh-time.Minute) {
			due[l.ID] = &fetched{key: signedLists[l.URL]}
		}
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, listFetchers)
	for _, l := range lists {
		if f := due[l.ID]; f != nil {
			wg.Go(func() {
				sem <- struct{}{}
				defer func() { <-sem }()
				f.body, f.err = s.fetchList(ctx, l)
				if f.key != "" && f.err == nil {
					f.sig, f.err = s.fetch(ctx, l.URL+".minisig", minisign.FeedSigMax)
				}
			})
		}
	}
	wg.Wait()
	for _, l := range lists {
		f := due[l.ID]
		if f == nil {
			continue
		}
		st := keep[l.ID]
		st.CheckedAt = now
		body, err := f.body, f.err
		var list []netip.Prefix
		var skipped int
		var signed int64
		if f.key != "" && err == nil {
			signed, err = minisign.VerifyFeed(f.key, l.URL, body, string(f.sig), st.signedFor(l), now)
		}
		if err == nil {
			list, skipped, err = parseList(strings.NewReader(string(body)), l.source())
		}
		if err == nil && len(list) == 0 {
			err = errors.New("no addresses found")
		}
		var same bool
		if err == nil {
			same, err = writeList(s.listPath(l.ID), list)
		}
		if err != nil {
			st.Error = err.Error()
			errs = append(errs, fmt.Errorf("%s: %w", l.Name, err))
			keep[l.ID] = st
			continue
		}
		at := now
		changed = changed || !same
		keep[l.ID] = listState{URL: l.URL, Use: l.Use, Entries: len(list), Skipped: skipped, UpdatedAt: &at, CheckedAt: now, Signed: signed}
	}
	for _, l := range s.fetchLists(confirmed) {
		if _, ok := keep[l.ID]; !ok {
			if st, ok := states[l.ID]; ok {
				keep[l.ID] = st
			}
		}
	}
	if err := s.saveListStates(ctx, keep); err != nil {
		return err
	}
	used := func(id string) bool {
		in := func(l IPList) bool { return l.ID == id }
		return slices.ContainsFunc(lists, in) || slices.ContainsFunc(s.fetchLists(confirmed), in)
	}
	entries, _ := os.ReadDir(s.env.ListsDir)
	for _, e := range entries {
		if id, ok := strings.CutSuffix(e.Name(), ".txt"); ok && !used(id) {
			_ = os.Remove(filepath.Join(s.env.ListsDir, e.Name()))
		}
	}
	if changed {
		if err := s.Refresh(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func writeList(path string, list []netip.Prefix) (bool, error) {
	var b strings.Builder
	for _, p := range list {
		b.WriteString(p.String())
		b.WriteByte('\n')
	}
	changed, err := fsutil.WriteIfChanged(path, []byte(b.String()), 0o600)
	return !changed, err
}

func (s *Service) updateStale(ctx context.Context) {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	if err != nil || !s.staleLists(ctx, effective(confirmed, pending)) {
		return
	}
	if err := s.UpdateLists(ctx, false); err != nil && !errors.Is(err, ErrListsBusy) {
		slog.Warn("firewall lists", "err", err)
	}
}

func (s *Service) staleLists(ctx context.Context, cfg Config) bool {
	if s.env.ListsDir == "" {
		return false
	}
	states, err := s.listStates(ctx)
	if err != nil {
		return false
	}
	for _, l := range s.fetchLists(cfg) {
		if l.Disabled {
			continue
		}
		if s.listStale(l, states[l.ID]) {
			return true
		}
	}
	return false
}

func (st listState) signedFor(l IPList) int64 {
	if st.URL != "" && st.URL != l.URL {
		return 0
	}
	return st.Signed
}

func (s *Service) listStale(l IPList, st listState) bool {
	_, err := os.Stat(s.listPath(l.ID))
	return err != nil || st.Use != l.Use || st.URL != l.URL
}
