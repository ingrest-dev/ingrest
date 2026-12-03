package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
)

type CertPEM struct {
	Chain string `json:"chain"`
	Key   string `json:"key"`
}

func (m *Manager) RefreshCerts(ctx context.Context, meta Meta, certs map[string]CertPEM) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, rt, cur, err := m.current(ctx)
	if err != nil {
		return err
	}
	b, snapshot, err := m.bundle(ctx)
	if err != nil {
		return err
	}
	meta.Snapshot = snapshot
	res, err := m.apply(ctx, b, meta, nil)
	if err != nil || res.Changed || len(certs) == 0 {
		return err
	}
	if err := m.pushCerts(ctx, certs); err != nil {
		slog.Warn("push certificates, reloading", "err", err)
		return m.reload(ctx, rt, cur.ID)
	}
	return nil
}

func (m *Manager) pushCerts(ctx context.Context, certs map[string]CertPEM) error {
	body, err := json.Marshal(certs)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://edge/certs", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.api.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
		return fmt.Errorf("push certificates: status %d: %s", res.StatusCode, bytes.TrimSpace(msg))
	}
	return nil
}
