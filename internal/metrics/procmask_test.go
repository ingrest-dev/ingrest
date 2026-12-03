package metrics

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/auth"
)

func TestProcessArgumentsNeedContainersWrite(t *testing.T) {
	items := []MetricsProcess{
		{PID: 1, Name: "redis-server", Cmd: "redis-server --requirepass s3cret"},
		{PID: 2, Name: "nginx", Cmd: "nginx: worker process"},
		{PID: 3, Name: "sleep", Cmd: "sleep"},
		{PID: 4, Name: "x", Cmd: "x "},
	}
	read := &auth.Principal{TokenID: "t1", Scopes: []string{"metrics:read"}}
	got := processesFor(read, items)
	want := []string{"redis-server ••••", "nginx: ••••", "sleep", "x "}
	for i, w := range want {
		if got[i].Cmd != w {
			t.Errorf("metrics:read sees %q, want %q", got[i].Cmd, w)
		}
	}
	if items[0].Cmd != "redis-server --requirepass s3cret" {
		t.Fatalf("masking changed the shared slice: %q", items[0].Cmd)
	}
	for _, p := range []*auth.Principal{
		{TokenID: "t2", Scopes: []string{"metrics:read", "containers:write"}},
		{SessionID: "s1", Actor: "admin"},
	} {
		if got := processesFor(p, items); got[0].Cmd != items[0].Cmd {
			t.Errorf("%+v sees %q, want the full command", p.Scopes, got[0].Cmd)
		}
	}
	if got := processesFor(nil, items); got[0].Cmd != "redis-server ••••" {
		t.Errorf("no principal sees %q", got[0].Cmd)
	}
}
