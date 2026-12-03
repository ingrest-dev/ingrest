package edge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"time"
)

type Stats struct {
	Peers map[string]map[string]map[string]int64 `json:"peers"`
	Cache map[string]map[string]int64            `json:"cache"`
	Zones []struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
		Free int64  `json:"free"`
	} `json:"zones"`
}

func (m *Manager) Stats(ctx context.Context, stream bool) (*Stats, error) {
	var st Stats
	if !stream {
		return &st, m.apiGet(ctx, "stats", &st)
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", m.paths.StreamSocket())
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(conn, 8<<20))
	if err != nil {
		return nil, err
	}
	return &st, json.Unmarshal(data, &st)
}

func (m *Manager) Discovered() (Discovered, error) {
	var d Discovered
	data, err := os.ReadFile(m.paths.DiscoveryFile())
	if errors.Is(err, fs.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	return d, json.Unmarshal(data, &d)
}
