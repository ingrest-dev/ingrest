package backups

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type storageState struct {
	Epoch string            `json:"epoch"`
	Keys  map[string]string `json:"keys"`
	At    time.Time         `json:"at"`
}

type BackupStorageAuth struct {
	Error     string    `json:"error"`
	At        time.Time `json:"at"`
	Reconnect bool      `json:"reconnect,omitempty" doc:"The storage must be connected again before it can be used"`
}

var ErrReconnect = errors.New("the storage must be connected again: its sign-in was reset")

const restoredReconnect = "the panel was restored from a backup: this provider changes its sign-in token on every use, and the token in the backup is no longer valid"

func reconnectNeeded(r db.BackupStorage) error {
	if a := parseStatus(r).Auth; a != nil && a.Reconnect {
		return fmt.Errorf("%w (%s)", ErrReconnect, a.Error)
	}
	return nil
}

func rotatingProvider(kind, providerID string) bool {
	if kind != KindRclone {
		return false
	}
	p, ok := providerByID(providerID)
	return ok && p.connect != "" && p.serial
}

func statefulStorage(v storageView) bool {
	if v.kind != KindRclone {
		return false
	}
	p, ok := providerByID(v.cfg.Provider)
	return ok && p.connect != ""
}

func newEpoch() string {
	return hex.EncodeToString(randutil.Bytes(8))
}

func (s *Service) openState(r db.BackupStorage) (storageState, error) {
	var st storageState
	if len(r.State) == 0 {
		return st, nil
	}
	raw, err := s.deps.Box.Open(r.State, "backup-storage-state:"+r.ID)
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(raw, &st)
	return st, err
}

func (s *Service) saveState(ctx context.Context, id string, st storageState) error {
	var sealed []byte
	if st.Epoch != "" {
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		if sealed, err = s.deps.Box.Seal(raw, "backup-storage-state:"+id); err != nil {
			return err
		}
	}
	return s.deps.Store.Q.SetBackupStorageState(ctx, db.SetBackupStorageStateParams{State: sealed, ID: id})
}

func (s *Service) stateFile(id string) string {
	return s.backupsDir("rclone", id+".conf")
}

func (s *Service) stateLock(id string) *sync.Mutex {
	m, _ := s.stateMu.LoadOrStore(id, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func (s *Service) rcloneConfig(v storageView) string {
	if !statefulStorage(v) {
		return ""
	}
	if v.conn != nil {
		return v.conn.probeFile(v)
	}
	return s.stateFile(v.id)
}

func (s *Service) ensureState(ctx context.Context, v storageView) error {
	if !statefulStorage(v) {
		return nil
	}
	if v.conn != nil {
		return v.conn.writeFor(v)
	}
	mu := s.stateLock(v.id)
	mu.Lock()
	defer mu.Unlock()
	row, err := s.storageRow(ctx, v.id)
	if err != nil {
		return err
	}
	if err := reconnectNeeded(row); err != nil {
		return err
	}
	st, err := s.openState(row)
	if err != nil {
		return err
	}
	path := s.stateFile(v.id)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if st.Epoch == "" {
		removeState(path)
		return nil
	}
	epoch, _ := os.ReadFile(path + ".epoch")
	if string(epoch) == st.Epoch {
		if _, err := os.Stat(path); err != nil {
			recoverState(path, rclone.RemoteName(v.id))
		}
		if _, err := os.Stat(path); err == nil {
			return s.syncStateLocked(ctx, v, st)
		}
	}
	return writeState(path, rclone.RemoteName(v.id), st)
}

func (s *Service) syncState(ctx context.Context, v storageView) {
	if !statefulStorage(v) {
		return
	}
	if v.conn != nil {
		v.conn.readBack(v)
		return
	}
	mu := s.stateLock(v.id)
	mu.Lock()
	defer mu.Unlock()
	row, err := s.storageRow(context.WithoutCancel(ctx), v.id)
	if err != nil {
		return
	}
	st, err := s.openState(row)
	if err != nil || st.Epoch == "" {
		return
	}
	path := s.stateFile(v.id)
	if epoch, _ := os.ReadFile(path + ".epoch"); string(epoch) != st.Epoch {
		return
	}
	if _, err := os.Stat(path); err != nil {
		recoverState(path, rclone.RemoteName(v.id))
	}
	store.LogErr("sync the storage sign-in state", s.syncStateLocked(context.WithoutCancel(ctx), v, st))
}

func (s *Service) syncStateLocked(ctx context.Context, v storageView, st storageState) error {
	keys, err := readSection(s.stateFile(v.id), rclone.RemoteName(v.id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(keys) == 0 || maps.Equal(keys, st.Keys) {
		return nil
	}
	return s.saveState(ctx, v.id, storageState{Epoch: st.Epoch, Keys: keys, At: s.now().UTC()})
}

func writeState(path, name string, st storageState) error {
	var b strings.Builder
	b.WriteString("[" + name + "]\n")
	for _, k := range slices.Sorted(maps.Keys(st.Keys)) {
		b.WriteString(k + " = " + st.Keys[k] + "\n")
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return os.WriteFile(path+".epoch", []byte(st.Epoch), 0o600)
}

func removeState(path string) {
	matches, _ := filepath.Glob(path + "*")
	for _, m := range matches {
		_ = os.Remove(m)
	}
}

func recoverState(path, name string) {
	matches, _ := filepath.Glob(path + "*")
	var best string
	var bestAt time.Time
	bestOld := true
	for _, m := range matches {
		if m == path || strings.HasSuffix(m, ".epoch") || strings.HasSuffix(m, ".new") {
			continue
		}
		fi, err := os.Stat(m)
		if err != nil || fi.Size() == 0 {
			continue
		}
		if keys, err := readSection(m, name); err != nil || len(keys) == 0 {
			continue
		}
		isOld := strings.HasPrefix(strings.TrimPrefix(m, path), ".old")
		if best == "" || bestOld && !isOld || isOld == bestOld && fi.ModTime().After(bestAt) {
			best, bestAt, bestOld = m, fi.ModTime(), isOld
		}
	}
	if best != "" {
		_ = os.Rename(best, path)
	}
}

func readSection(path, name string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	out := map[string]string{}
	in := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";"):
		case strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]"):
			in = line[1:len(line)-1] == name
		case in:
			k, v, ok := strings.Cut(line, "=")
			if ok {
				out[strings.TrimSpace(k)] = strings.TrimSpace(v)
			}
		}
	}
	return out, sc.Err()
}

var authRe = regexp.MustCompile(`(?i)invalid_grant|invalid_token|invalid_client|unauthorized_client|couldn't fetch token|failed to refresh|token expired|empty token found|requires 2fa|reconnect`)

func authReason(stderr string) string {
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if authRe.MatchString(lines[i]) {
			return strings.TrimSpace(lines[i])
		}
	}
	return ""
}

func (s *Service) authGen(id string) uint64 {
	g, _ := s.connGen.LoadOrStore(id, new(atomic.Uint64))
	return g.(*atomic.Uint64).Load()
}

func (s *Service) bumpAuthGen(id string) {
	g, _ := s.connGen.LoadOrStore(id, new(atomic.Uint64))
	g.(*atomic.Uint64).Add(1)
}

func (s *Service) afterProcess(ctx context.Context, v storageView, tail *tailBuffer, failed bool) {
	if !statefulStorage(v) {
		return
	}
	s.syncState(ctx, v)
	if v.conn != nil {
		return
	}
	reason := ""
	if failed {
		reason = authReason(tail.buf.String())
	}
	if !failed || reason != "" {
		s.noteAuth(ctx, v, reason, false, tail.gen)
	}
}

func (s *Service) noteAuth(ctx context.Context, v storageView, reason string, reconnect bool, gen uint64) {
	bad := reason != ""
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if gen != s.authGen(v.id) {
		return
	}
	if was, ok := s.authBad.Load(v.id); ok && was.(bool) == bad && !bad {
		return
	}
	s.authBad.Store(v.id, bad)
	store.LogErr("record the storage sign-in status", s.updateStatus(context.WithoutCancel(ctx), v.id, func(st *storageStatus) {
		if !bad {
			st.Auth = nil
			return
		}
		st.Auth = &BackupStorageAuth{Error: reason, At: s.now().UTC(), Reconnect: reconnect}
	}))
}

const tokenIdle = 7 * 24 * time.Hour

func (s *Service) RefreshTokens(ctx context.Context, _ bool) error {
	rows, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	var errs []error
	for _, r := range rows {
		v, err := s.open(r)
		if err != nil || !statefulStorage(v) {
			continue
		}
		st := parseStatus(r)
		if st.Auth != nil && st.Auth.Reconnect {
			continue
		}
		if st.UsedAt != nil && s.now().Sub(*st.UsedAt) < tokenIdle {
			continue
		}
		if err := s.touchStorage(ctx, v); err != nil && !errors.Is(err, ErrStorageBusy) {
			errs = append(errs, fmt.Errorf("%s: %w", v.name, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) forgetStorage(id string) {
	mu := s.stateLock(id)
	mu.Lock()
	removeState(s.stateFile(id))
	mu.Unlock()
	s.authBad.Delete(id)
	s.usedAt.Delete(id)
	s.sems.Delete(id)
	s.connGen.Delete(id)
}

func (s *Service) exportState(ctx context.Context, v storageView) (map[string]string, bool, error) {
	if !statefulStorage(v) {
		return nil, false, nil
	}
	if serialStorage(v) {
		return nil, true, nil
	}
	s.syncState(ctx, v)
	row, err := s.storageRow(ctx, v.id)
	if err != nil {
		return nil, false, err
	}
	st, err := s.openState(row)
	if err != nil {
		return nil, false, err
	}
	return st.Keys, false, nil
}

func markRotatingRestored(ctx context.Context, q *db.Queries) error {
	rows, err := q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return err
	}
	for _, r := range rows {
		var c storageConfig
		if json.Unmarshal([]byte(r.Config), &c) != nil || !rotatingProvider(r.Kind, c.Provider) {
			continue
		}
		st := parseStatus(r)
		st.Auth = &BackupStorageAuth{Error: restoredReconnect, At: time.Now().UTC(), Reconnect: true}
		raw, err := json.Marshal(st)
		if err != nil {
			return err
		}
		if err := q.SetBackupStorageStatus(ctx, db.SetBackupStorageStatusParams{Status: sql.NullString{String: string(raw), Valid: true}, ID: r.ID}); err != nil {
			return err
		}
		if err := q.SetBackupStorageState(ctx, db.SetBackupStorageStateParams{ID: r.ID}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) touchStorage(ctx context.Context, v storageView) error {
	ctx, release, err := s.hold(ctx, v, interactiveWait, nil)
	if err != nil {
		return err
	}
	defer release()
	st, err := s.baseRcloneStore(ctx, v)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	_, err = st.run(ctx, nil, "lsjson", "--max-depth", "1", "--dirs-only", "--contimeout", "10s", "--retries", "1", "--low-level-retries", "2", st.root)
	if rcloneExit(err) == rcloneDirNotFound {
		return nil
	}
	return err
}
