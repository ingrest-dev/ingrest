package node

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestNodeCompatComesFromTheController(t *testing.T) {
	tapi, _, svc := renameAPI(t)
	var st RemoteStatus
	svc.SetRemotes(func(string) (RemoteStatus, bool) { return st, true })
	claim := []byte(`{"api_level":7,"compat":"current","online":true,"version":"9.9.9"}`)
	for _, step := range []struct {
		name   string
		st     RemoteStatus
		level  *int
		compat string
	}{
		{"never checked", RemoteStatus{Node: claim}, nil, ""},
		{"release before levels", RemoteStatus{Online: true, Version: "0.2.0", APILevel: 0, Compat: "behind", Node: claim}, new(0), "behind"},
		{"updated", RemoteStatus{Online: true, Version: "0.3.0", APILevel: 1, Compat: "current", Node: claim}, new(1), "current"},
		{"offline keeps no stale level", RemoteStatus{Version: "0.3.0", APILevel: 1, Compat: "current", Node: claim}, nil, ""},
		{"newer node", RemoteStatus{Online: true, Version: "0.4.0", APILevel: 2, Compat: "ahead", Node: claim}, new(2), "ahead"},
	} {
		st = step.st
		res := tapi.Get("/nodes")
		if res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", step.name, res.Code, res.Body)
		}
		var out struct{ Items []nodeItem }
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var it *nodeItem
		for i := range out.Items {
			if out.Items[i].Remote || out.Items[i].Fingerprint != "" {
				it = &out.Items[i]
			}
		}
		if it == nil {
			t.Fatalf("%s: no remote node in %s", step.name, res.Body)
		}
		if (it.APILevel == nil) != (step.level == nil) || it.APILevel != nil && *it.APILevel != *step.level || it.Compat != step.compat {
			t.Fatalf("%s: level %v compat %q", step.name, it.APILevel, it.Compat)
		}
		if it.Online != step.st.Online || it.Version != step.st.Version {
			t.Fatalf("%s: the node's own claim leaked: %+v", step.name, it)
		}
	}
}
