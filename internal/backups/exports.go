package backups

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	exportKeys   = "keys"
	exportAccess = "storage-access"

	keysInputsSetting   = "backups.keys_exported_inputs"
	accessInputsSetting = "backups.access_exported_inputs"

	exportKeep = 16
	exportTTL  = time.Hour
)

var (
	ErrExportExpired    = errors.New("this text is no longer known to the panel: open it again")
	ErrExportIncomplete = errors.New("parts of this text could not be read, so it is not marked as saved")
)

type BackupExport struct {
	Text        string    `json:"text"`
	GeneratedAt time.Time `json:"generated_at"`
	Complete    bool      `json:"complete" doc:"false when some part could not be read; such a text cannot be marked as saved"`
	Version     string    `json:"version" doc:"Pass it to the saved call once the text is stored"`
}

type exportIssue struct {
	kind     string
	text     []byte
	at       time.Time
	complete bool
	inputs   []string
}

type exportRegistry struct {
	mu     sync.Mutex
	issued map[string]*exportIssue
	markMu sync.Mutex
}

func exportSettings(kind string) (at, inputs string, err error) {
	switch kind {
	case exportKeys:
		return keysSetting, keysInputsSetting, nil
	case exportAccess:
		return accessSetting, accessInputsSetting, nil
	}
	return "", "", invalid("kind", "unknown export %q", kind)
}

func digest(parts ...[]byte) string {
	h := sha256.New()
	for _, p := range parts {
		_ = binary.Write(h, binary.BigEndian, uint64(len(p)))
		h.Write(p)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func exportedSets(sets []db.BackupSet, storages []db.BackupStorage) []db.BackupSet {
	return slices.DeleteFunc(sets, func(set db.BackupSet) bool { return archiveSet(set) || deviceSet(set, storages) })
}

func (s *Service) exportInputs(ctx context.Context, kind string) ([]string, error) {
	var out []string
	add := func(prefix, id string, parts ...[]byte) {
		out = append(out, prefix+":"+id+"#"+digest(parts...))
	}
	sts, err := s.deps.Store.Q.ListBackupStorages(ctx, store.LocalNode)
	if err != nil {
		return nil, err
	}
	own := slices.DeleteFunc(slices.Clone(sts), func(st db.BackupStorage) bool { return st.Kind == KindDevice })
	switch kind {
	case exportAccess:
		for _, st := range own {
			if st.Kind != KindLocal {
				state, err := s.openState(st)
				if err != nil {
					state.Epoch = "unreadable"
				}
				add("storage", st.ID, []byte(st.Name), []byte(st.Kind), []byte(st.Config), st.Secret, []byte(state.Epoch))
			}
		}
	case exportKeys:
		sets, err := s.deps.Store.Q.ListBackupSets(ctx, store.LocalNode)
		if err != nil {
			return nil, err
		}
		for _, set := range exportedSets(sets, sts) {
			add("set", set.ID, []byte(set.Name), []byte(set.Spec), set.Password)
		}
		for _, st := range own {
			var secret []byte
			if st.Kind == KindRclone {
				secret = st.Secret
			}
			add("repo", st.ID, []byte(st.Name), []byte(st.Kind), []byte(st.Config), secret)
		}
		if s.deps.PG != nil {
			keys, err := s.deps.PG.PitrKeys(ctx)
			if err != nil {
				return nil, err
			}
			for _, k := range keys {
				add("pitr", k.Instance+"|"+k.StorageID+"|"+k.Sub, []byte(k.Key), []byte(strconv.FormatBool(k.Deleted)))
			}
		}
		raw, err := s.deps.Store.Q.GetSetting(ctx, safetySetting)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if _, err := os.Stat(filepath.Join(s.safetyPath(), "config")); err == nil && raw != "" {
			add("safety", "", []byte(raw))
		}
	default:
		return nil, invalid("kind", "unknown export %q", kind)
	}
	slices.Sort(out)
	return out, nil
}

func (s *Service) issueExport(ctx context.Context, kind string) (*exportIssue, error) {
	inputs, err := s.exportInputs(ctx, kind)
	if err != nil {
		return nil, err
	}
	at := s.now().UTC()
	var data []byte
	var complete bool
	if kind == exportKeys {
		data, complete, err = s.KeysFile(ctx)
	} else {
		data, complete, err = s.StorageAccessFile(ctx)
	}
	if err != nil {
		return nil, err
	}
	return &exportIssue{kind: kind, text: data, at: at, complete: complete, inputs: inputs}, nil
}

func (s *Service) markExport(ctx context.Context, iss *exportIssue) error {
	if !iss.complete {
		return ErrExportIncomplete
	}
	atKey, inputsKey, err := exportSettings(iss.kind)
	if err != nil {
		return err
	}
	s.exports.markMu.Lock()
	defer s.exports.markMu.Unlock()
	if prev := s.exportedAt(ctx, atKey); prev != nil && prev.After(iss.at) {
		return nil
	}
	raw, err := json.Marshal(iss.inputs)
	if err != nil {
		return err
	}
	now := store.Now()
	if err := s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: inputsKey, Value: string(raw), UpdatedAt: now}); err != nil {
		return err
	}
	return s.deps.Store.Q.SetSetting(ctx, db.SetSettingParams{Key: atKey, Value: iss.at.Format(time.RFC3339Nano), UpdatedAt: now})
}

func (s *Service) exportedAt(ctx context.Context, key string) *time.Time {
	v, err := s.deps.Store.Q.GetSetting(ctx, key)
	if err != nil {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return nil
	}
	return &t
}

func (s *Service) exportStale(ctx context.Context, kind string) (stale, known bool) {
	_, inputsKey, err := exportSettings(kind)
	if err != nil {
		return true, true
	}
	raw, err := s.deps.Store.Q.GetSetting(ctx, inputsKey)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false
	}
	var saved []string
	if err != nil || json.Unmarshal([]byte(raw), &saved) != nil {
		return true, true
	}
	cur, err := s.exportInputs(ctx, kind)
	if err != nil {
		return true, true
	}
	for _, in := range cur {
		if !slices.Contains(saved, in) {
			return true, true
		}
	}
	return false, true
}

func (s *Service) Export(ctx context.Context, kind string) (*BackupExport, error) {
	if _, _, err := exportSettings(kind); err != nil {
		return nil, err
	}
	iss, err := s.issueExport(ctx, kind)
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	version := hex.EncodeToString(buf)
	r := &s.exports
	r.mu.Lock()
	if r.issued == nil {
		r.issued = map[string]*exportIssue{}
	}
	now := s.now()
	for k, v := range r.issued {
		if now.Sub(v.at) > exportTTL {
			delete(r.issued, k)
		}
	}
	for len(r.issued) >= exportKeep {
		oldest := ""
		for k, v := range r.issued {
			if oldest == "" || v.at.Before(r.issued[oldest].at) {
				oldest = k
			}
		}
		delete(r.issued, oldest)
	}
	r.issued[version] = &exportIssue{kind: iss.kind, at: iss.at, complete: iss.complete, inputs: iss.inputs}
	r.mu.Unlock()
	return &BackupExport{Text: string(iss.text), GeneratedAt: iss.at, Complete: iss.complete, Version: version}, nil
}

func (s *Service) MarkExportSaved(ctx context.Context, kind, version string) error {
	if _, _, err := exportSettings(kind); err != nil {
		return err
	}
	r := &s.exports
	r.mu.Lock()
	iss, ok := r.issued[version]
	r.mu.Unlock()
	if !ok || iss.kind != kind {
		return ErrExportExpired
	}
	return s.markExport(ctx, iss)
}
