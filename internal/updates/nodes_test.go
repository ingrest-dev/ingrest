package updates

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/panel"
)

func TestNodesWaitingForThisServer(t *testing.T) {
	p := &fakePanel{st: panel.PanelUpdate{UpdateSettings: panel.UpdateSettings{Channel: "stable"}, Current: "0.3.0", Configured: true}}
	var nodes []NodePanel
	s := New(Deps{Store: newStore(t), Jobs: &fakeJobs{}, Panel: p, Nodes: func() []NodePanel { return nodes }})
	offer := func(v string) { p.st.Latest, p.st.Available = &panel.Release{Version: v}, true }
	for _, st := range []struct {
		name    string
		act     func()
		waiting int
		auto    int
	}{
		{"no nodes", func() {}, 0, 0},
		{"node in the window, nothing new", func() { nodes = []NodePanel{{When: "window"}} }, 0, 1},
		{"this server sees the release first", func() { offer("0.3.1") }, 0, 1},
		{"the node sees it too", func() { nodes[0].Pending = "0.3.1" }, 1, 1},
		{"node only notifies", func() { nodes[0] = NodePanel{When: "notify"} }, 0, 0},
		{"a pending version with notify is ignored", func() { nodes[0].Pending = "0.3.1" }, 0, 0},
		{"node installs at once", func() { nodes[0].When = "now" }, 1, 1},
		{"two more nodes, one notifies", func() { nodes = append(nodes, NodePanel{When: "window", Pending: "0.3.1"}, NodePanel{When: "notify"}) }, 2, 2},
		{"third installs too", func() { nodes[2] = NodePanel{When: "window", Pending: "0.3.1"} }, 3, 3},
		{"one takes no such release", func() { nodes[0].Pending = "" }, 2, 3},
		{"newer release here, nodes still on the previous one", func() { offer("0.3.2") }, 2, 3},
		{"one is held on a newer beta", func() { nodes[1].Pending = "0.4.0-beta.1" }, 1, 3},
		{"that beta is offered here too", func() { offer("0.4.0-beta.1") }, 2, 3},
		{"not held: this server already runs it", func() { nodes[2].Pending = "0.3.0" }, 1, 3},
		{"garbage from a node", func() { nodes[1].Pending = "fake" }, 0, 3},
		{"all see the release", func() {
			offer("0.4.0")
			for i := range nodes {
				nodes[i].Pending = "0.4.0"
			}
		}, 3, 3},
		{"one disconnected", func() { nodes = nodes[:2] }, 2, 2},
		{"this server updated", func() { p.st.Current, p.st.Available = "0.4.0", false }, 0, 2},
		{"the next release", func() { offer("0.4.1") }, 0, 2},
	} {
		st.act()
		if it := item(t, s, "panel"); it.WaitingNodes != st.waiting {
			t.Fatalf("%s: %d nodes wait, want %d", st.name, it.WaitingNodes, st.waiting)
		}
		v, err := s.PolicyView(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if v.AutoNodes != st.auto {
			t.Fatalf("%s: %d automatic nodes, want %d", st.name, v.AutoNodes, st.auto)
		}
	}
}
