package edge

import (
	"context"
	"encoding/json"
	"fmt"
)

type EdgeConnections struct {
	Accepted int64 `json:"accepted"`
	Dropped  int64 `json:"dropped"`
	Active   int64 `json:"active"`
	Idle     int64 `json:"idle"`
}

type EdgeZone struct {
	Name string `json:"name"`
	Kind string `json:"kind" enum:"stats" doc:"stats: upstream and cache counters"`
	Used int64  `json:"used" doc:"Used bytes"`
	Size int64  `json:"size" doc:"Zone size in bytes"`
}

type EdgeUsage struct {
	Connections *EdgeConnections `json:"connections,omitempty"`
	Zones       []EdgeZone       `json:"zones"`
	Error       string           `json:"error,omitempty"`
}

func (m *Manager) apiGet(ctx context.Context, path string, v any) error {
	body, err := m.apiRead(ctx, path, 8<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(body, v)
}

func (m *Manager) Usage(ctx context.Context) EdgeUsage {
	out := EdgeUsage{Zones: []EdgeZone{}}
	conns, err := m.connections(ctx)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	out.Connections = conns
	st, err := m.Stats(ctx, false)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	for _, z := range st.Zones {
		out.Zones = append(out.Zones, EdgeZone{Name: z.Name, Kind: "stats", Used: z.Size - z.Free, Size: z.Size})
	}
	return out
}

func (m *Manager) connections(ctx context.Context) (*EdgeConnections, error) {
	body, err := m.apiRead(ctx, "connections", 4096)
	if err != nil {
		return nil, err
	}
	return parseStubStatus(string(body))
}

func parseStubStatus(text string) (*EdgeConnections, error) {
	var active, accepted, handled, requests, reading, writing, waiting int64
	_, err := fmt.Sscanf(text, "Active connections: %d \nserver accepts handled requests\n %d %d %d \nReading: %d Writing: %d Waiting: %d",
		&active, &accepted, &handled, &requests, &reading, &writing, &waiting)
	if err != nil {
		return nil, fmt.Errorf("connections: %w", err)
	}
	return &EdgeConnections{Accepted: accepted, Dropped: accepted - handled, Active: active - waiting, Idle: waiting}, nil
}
