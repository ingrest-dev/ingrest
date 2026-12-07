package racetest

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/anishathalye/porcupine"
)

func Together(fns ...func()) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, fn := range fns {
		wg.Go(func() {
			<-start
			fn()
		})
	}
	close(start)
	wg.Wait()
}

type History struct {
	clock atomic.Int64
	mu    sync.Mutex
	ops   []porcupine.Operation
}

func (h *History) Call(client int, input any) func(output any) {
	call := h.clock.Add(1)
	return func(output any) {
		ret := h.clock.Add(1)
		h.mu.Lock()
		h.ops = append(h.ops, porcupine.Operation{ClientId: client, Input: input, Call: call, Output: output, Return: ret})
		h.mu.Unlock()
	}
}

func (h *History) Event(client int, input, output any) {
	h.Call(client, input)(output)
}

func (h *History) Ops() []porcupine.Operation {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]porcupine.Operation(nil), h.ops...)
}

type Fataler interface {
	Helper()
	Fatalf(format string, args ...any)
}

func Linearizable(t Fataler, model porcupine.Model, h *History) {
	t.Helper()
	res, info := porcupine.CheckOperationsVerbose(model, h.Ops(), time.Minute)
	switch res {
	case porcupine.Ok:
		return
	case porcupine.Unknown:
		t.Fatalf("linearizability check timed out")
	}
	where := "no visualization"
	if dir, err := os.MkdirTemp("", "porcupine-"); err == nil {
		path := filepath.Join(dir, "history.html")
		if err := porcupine.VisualizePath(model, info, path); err == nil {
			where = path
		}
	}
	t.Fatalf("history is not linearizable: %s", where)
}
