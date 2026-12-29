package resolver

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/fsutil"
)

const (
	DefaultCacheSize = 10000
	MaxStats         = 20000
	MaxWorkloadStats = 5000
	MaxAnswers       = 20000
	MaxRaw           = 2000
	OtherNames       = "*"
)

type CacheConfig struct {
	Enabled bool `json:"enabled"`
	Size    int  `json:"size"`
	Stale   int  `json:"stale"`
}

type Rule struct {
	ID       string   `json:"id"`
	Workload string   `json:"workload"`
	Name     string   `json:"name"`
	Action   string   `json:"action"`
	Answers  []string `json:"answers,omitempty"`
}

type EnforcedWorkload struct {
	Set    string   `json:"set"`
	Set6   string   `json:"set6"`
	Domain []string `json:"domains"`
}

type Route struct {
	Domain    string   `json:"domain"`
	Upstreams []string `json:"upstreams"`
}

type Config struct {
	Subnet      string                      `json:"subnet"`
	Listen      []string                    `json:"listen"`
	Addresses   map[string]string           `json:"addresses"`
	Clients     map[string]string           `json:"clients"`
	Passthrough bool                        `json:"passthrough"`
	Upstreams   []string                    `json:"upstreams"`
	Fallback    []string                    `json:"fallback"`
	Routes      []Route                     `json:"routes"`
	Bootstrap   []string                    `json:"bootstrap"`
	Cache       CacheConfig                 `json:"cache"`
	LogRaw      bool                        `json:"log_raw"`
	Rules       []Rule                      `json:"rules"`
	Enforce     map[string]EnforcedWorkload `json:"enforce"`
	Bridges     []string                    `json:"bridges,omitempty"`
}

func (c *Config) Validate() error {
	if _, err := netip.ParsePrefix(c.Subnet); err != nil {
		return fmt.Errorf("subnet: %w", err)
	}
	if len(c.Listen) == 0 {
		return fmt.Errorf("no listen addresses")
	}
	for _, a := range c.Listen {
		if _, err := netip.ParseAddr(a); err != nil {
			return fmt.Errorf("listen: %w", err)
		}
	}
	if len(c.Upstreams) == 0 && len(c.Fallback) == 0 {
		return fmt.Errorf("no upstreams")
	}
	return nil
}

func LoadConfig(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func SaveConfig(path string, c *Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(path, raw, 0o600)
}
