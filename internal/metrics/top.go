package metrics

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"runtime"
	"slices"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
)

const topWait = 5 * time.Second

type MetricsTopProcess struct {
	PID    int     `json:"pid"`
	Name   string  `json:"name"`
	User   string  `json:"user"`
	CPU    float64 `json:"cpu" doc:"Percent of one CPU since the previous read"`
	Memory uint64  `json:"memory" doc:"Resident set size in bytes"`
}

type MetricsTopProcesses struct {
	At       time.Time           `json:"at"`
	CPUs     int                 `json:"cpus" doc:"Divide cpu by it to get the share of the server"`
	Total    int                 `json:"total" doc:"Running processes"`
	ByCPU    []MetricsTopProcess `json:"by_cpu"`
	ByMemory []MetricsTopProcess `json:"by_memory"`
}

type processesIn struct {
	Limit int `query:"limit" minimum:"1" maximum:"50" default:"5" doc:"Processes in each list"`
}

type processesOut struct {
	Body *MetricsTopProcesses
}

func topOf(items []MetricsProcess, limit int) []MetricsTopProcess {
	out := make([]MetricsTopProcess, 0, limit)
	for _, p := range items[:min(limit, len(items))] {
		out = append(out, MetricsTopProcess{PID: p.PID, Name: p.Name, User: p.User, CPU: p.CPU, Memory: p.Memory})
	}
	return out
}

func (s *Service) TopProcesses(ctx context.Context, limit int) (*MetricsTopProcesses, error) {
	ctx, cancel := context.WithTimeoutCause(ctx, topWait, errors.New("the process table was not read in time"))
	defer cancel()
	smp, ok := <-s.procs.subscribe(ctx)
	if !ok {
		return nil, api.NewError(http.StatusServiceUnavailable, "processes_unavailable", context.Cause(ctx).Error())
	}
	byMemory := slices.SortedStableFunc(slices.Values(smp.items), func(a, b MetricsProcess) int { return cmp.Compare(b.Memory, a.Memory) })
	return &MetricsTopProcesses{At: smp.at, CPUs: runtime.NumCPU(), Total: smp.total, ByCPU: topOf(smp.items, limit), ByMemory: topOf(byMemory, limit)}, nil
}
