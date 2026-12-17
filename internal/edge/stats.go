package edge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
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

type StaticCount struct {
	Site     string `json:"site"`
	Hour     int64  `json:"hour"`
	Requests int64  `json:"req"`
	Bytes    int64  `json:"bytes"`
	S2xx     int64  `json:"2xx"`
	S3xx     int64  `json:"3xx"`
}

func (m *Manager) TakeStatic(ctx context.Context) ([]StaticCount, error) {
	body, err := m.apiCall(ctx, http.MethodPost, "stats/static", 1<<20)
	if errors.Is(err, errAPIMissing) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []StaticCount
	return out, json.Unmarshal(body, &out)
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
