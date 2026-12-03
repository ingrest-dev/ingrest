package engine

import (
	"strconv"
	"sync/atomic"

	"github.com/moby/moby/api/types/container"
)

type LogLimits struct {
	Driver  string
	MaxSize string
	MaxFile int
}

var logLimits atomic.Pointer[LogLimits]

func SetLogLimits(l LogLimits) { logLimits.Store(&l) }

func LogConfig() container.LogConfig {
	l := logLimits.Load()
	if l == nil || l.MaxSize == "" {
		return container.LogConfig{}
	}
	driver := l.Driver
	if driver == "" {
		driver = "json-file"
	}
	cfg := map[string]string{"max-size": l.MaxSize}
	if l.MaxFile > 0 {
		cfg["max-file"] = strconv.Itoa(l.MaxFile)
	}
	return container.LogConfig{Type: driver, Config: cfg}
}
