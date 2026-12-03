package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/version"
)

const (
	binaryKey       = "panel.binary"
	sourceUpdate    = "update"
	sourceFirstSeen = "first_seen"
)

var (
	ErrUpdatePending = errors.New("an installed update waits for the restart")
	selfExe          = "/proc/self/exe"
)

type binaryRecord struct {
	Version string    `json:"version"`
	Built   string    `json:"built,omitempty"`
	SHA256  string    `json:"sha256"`
	Source  string    `json:"source"`
	At      time.Time `json:"at"`
}

type BinaryState struct {
	Path    string
	Version string
	Changed bool
}

func (r binaryRecord) running() bool {
	return r.Version == version.Version && (r.Source == sourceUpdate || r.Built == version.Built)
}

func (s *Service) CheckBinary(ctx context.Context) (BinaryState, error) {
	if s.installed.Load() != nil {
		return BinaryState{}, ErrUpdatePending
	}
	bin, err := s.binary()
	if err != nil {
		return BinaryState{}, err
	}
	var rec binaryRecord
	found, err := store.LoadJSON(ctx, s.d.Store.Q, binaryKey, &rec)
	if err != nil && !errors.Is(err, store.ErrDamaged) {
		return BinaryState{}, err
	}
	if !found || !rec.running() {
		sum, err := sha256File(selfExe)
		if err != nil {
			sum, err = sha256File(bin)
		}
		if err != nil {
			return BinaryState{}, err
		}
		rec = binaryRecord{Version: version.Version, Built: version.Built, SHA256: sum, Source: sourceFirstSeen, At: time.Now().UTC()}
		if err := s.saveJSON(ctx, binaryKey, rec); err != nil {
			return BinaryState{}, err
		}
	}
	got, err := sha256File(bin)
	if err != nil {
		return BinaryState{}, err
	}
	return BinaryState{Path: bin, Version: version.Version, Changed: !strings.EqualFold(got, rec.SHA256)}, nil
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
