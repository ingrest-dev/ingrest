package tools

import (
	_ "embed"
	"encoding/json"
	"log/slog"
	"maps"
	"sync"
)

//go:embed sums.json
var sumsJSON []byte

type Pin struct {
	Version string            `json:"version"`
	SHA256  map[string]string `json:"sha256"`
}

var pins = sync.OnceValue(func() map[string]Pin {
	var p map[string]Pin
	if err := json.Unmarshal(sumsJSON, &p); err != nil {
		slog.Error("tools: bad sums.json, downloads are refused until make tool-sums rewrites it", "err", err)
	}
	return p
})

func Sums(name, version string) map[string]string {
	p, ok := pins()[name]
	if !ok || p.Version != version {
		return map[string]string{}
	}
	return maps.Clone(p.SHA256)
}
