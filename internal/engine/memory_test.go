package engine

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

func TestRunOnceMemoryLimit(t *testing.T) {
	const limit = 1 << 30
	var oom bool
	var asked struct {
		HostConfig struct{ Memory, MemorySwap int64 }
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Api-Version", "1.52")
		w.Header().Set("Content-Type", "application/json")
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		switch versionPrefix.ReplaceAllString(r.URL.Path, "") {
		case "/containers/json":
			reply([]any{})
		case "/containers/create":
			if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			reply(map[string]any{"Id": "scan"})
		case "/containers/scan/wait":
			reply(map[string]any{"StatusCode": 137})
		case "/containers/scan/json":
			reply(map[string]any{"Id": "scan", "State": map[string]any{"OOMKilled": oom, "ExitCode": 137}})
		case "/containers/scan/logs":
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	cli, err := client.New(client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")), client.WithAPIVersion("1.52"))
	if err != nil {
		t.Fatal(err)
	}
	r := &engineRuntime{cli: cli}
	for _, c := range []struct {
		name   string
		memory int64
		oom    bool
		want   error
	}{
		{"over the limit", limit, true, ErrOutOfMemory},
		{"killed for another reason", limit, false, nil},
		{"no limit", 0, true, nil},
	} {
		oom = c.oom
		code, _, err := r.RunOnce(t.Context(), ContainerSpec{Image: "scanner", Memory: c.memory})
		if code != 137 || !errors.Is(err, c.want) {
			t.Fatalf("%s: code %d, %v", c.name, code, err)
		}
		if asked.HostConfig.Memory != c.memory || asked.HostConfig.MemorySwap != c.memory {
			t.Fatalf("%s: asked for %+v", c.name, asked.HostConfig)
		}
	}
}
