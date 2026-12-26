//go:build vm

package vm

import (
	"crypto/tls"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	endpointPort = 42010
	fenceTable   = "vmfence"
)

func (h *Host) fence(t *testing.T) {
	t.Helper()
	h.Run(t, "nft add table inet "+fenceTable+
		" && nft 'add chain inet "+fenceTable+" in { type filter hook input priority -10; policy drop; }'"+
		" && nft add rule inet "+fenceTable+" in ct state established,related accept"+
		" && nft add rule inet "+fenceTable+" in iif lo accept"+
		" && nft add rule inet "+fenceTable+" in meta l4proto icmp accept"+
		" && nft add rule inet "+fenceTable+" in meta l4proto ipv6-icmp accept"+
		" && nft add rule inet "+fenceTable+" in tcp dport '{ 22, 80, 443 }' accept"+
		" && nft 'add chain inet "+fenceTable+" out { type filter hook output priority -10; policy accept; }'")
	t.Cleanup(func() { _, _ = h.Try("nft delete table inet " + fenceTable) })
}

func (h *Host) cutTo(t *testing.T, peer string, cut bool) {
	t.Helper()
	if cut {
		h.Run(t, "nft add rule inet "+fenceTable+" out ip daddr "+peer+" tcp dport "+strconv.Itoa(endpointPort)+" drop")
		return
	}
	h.Run(t, "nft flush chain inet "+fenceTable+" out")
}

func (h *Host) shape(t *testing.T, peer string) func() {
	t.Helper()
	dev := strings.TrimSpace(h.Run(t, "ip -o route get "+peer+" | sed -n 's/.* dev \\([^ ]*\\).*/\\1/p'"))
	h.Run(t, "tc qdisc add dev "+dev+" root handle 1: prio"+
		" && tc qdisc add dev "+dev+" parent 1:3 handle 30: netem delay 150ms 50ms loss 15%"+
		" && tc filter add dev "+dev+" parent 1:0 protocol ip u32 match ip dst "+peer+"/32 match ip dport "+strconv.Itoa(endpointPort)+" 0xffff flowid 1:3")
	undo := func() { _, _ = h.Try("tc qdisc del dev " + dev + " root") }
	t.Cleanup(undo)
	return undo
}

func secondHost(t *testing.T) *Host {
	t.Helper()
	h := secondBare(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	return h
}

func secondBare(t *testing.T) *Host {
	t.Helper()
	addr := os.Getenv("VM_HOST2")
	if addr == "" {
		t.Skip("VM_HOST2 is not set")
	}
	h := openAt(t, addr, os.Getenv("VM_RESET2"))
	h.reset(t, "ready")
	t.Cleanup(func() {
		h.collect(t)
		h.pullCover(t.Name())
		h.close()
	})
	h.meter(t)
	return h
}

func joinNode(t *testing.T, a, b *Host, name string, hold bool) string {
	t.Helper()
	var ep struct {
		Enabled   bool   `json:"enabled"`
		Listening bool   `json:"listening"`
		Address   string `json:"address"`
		Error     string `json:"error"`
	}
	a.API(t, "PUT", "/nodes/endpoint", map[string]any{"enabled": true, "port": endpointPort}, &ep)
	if !hold {
		t.Cleanup(func() { _, _, _ = a.Request("PUT", "/nodes/endpoint", map[string]any{"enabled": false}) })
	}
	if !ep.Listening || ep.Address != net.JoinHostPort(a.IP, strconv.Itoa(endpointPort)) {
		t.Fatalf("endpoint: %+v", ep)
	}
	if !a.portOpen(endpointPort) {
		t.Fatal("the panel did not open the endpoint port in its firewall")
	}
	var join struct {
		Code    string `json:"code"`
		Address string `json:"address"`
	}
	a.API(t, "POST", "/nodes/join-codes", map[string]any{"name": name}, &join)
	out := b.Run(t, "ingrest node join "+join.Code)
	if !strings.Contains(out, "Joined controller") {
		t.Fatalf("node join: %s", out)
	}
	if status, data, _ := b.Request("POST", "/agent/controllers", map[string]any{"code": join.Code}); status < 400 {
		t.Fatalf("a join code worked twice: %d %s", status, data)
	}
	var id string
	end := time.Now().Add(time.Minute)
	for id == "" {
		var list struct {
			Items []struct {
				ID     string `json:"id"`
				Name   string `json:"name"`
				Online bool   `json:"online"`
			} `json:"items"`
		}
		a.API(t, "GET", "/nodes", nil, &list)
		for _, n := range list.Items {
			if n.Name == name && n.Online {
				id = n.ID
			}
		}
		if id == "" && time.Now().After(end) {
			t.Fatalf("node %s did not come online: %+v", name, list.Items)
		}
		time.Sleep(time.Second)
	}
	if !hold {
		t.Cleanup(func() {
			if status, data, err := a.Request("DELETE", "/nodes/"+id, nil); err != nil || status >= 300 {
				t.Logf("remove node: %d %v %s", status, err, data)
			}
		})
	}
	return id
}

func TestMultiNode(t *testing.T) {
	b := secondHost(t)
	a := Shared(t)
	b.fence(t)
	nodeID := joinNode(t, a, b, "second", false)
	if out := b.Run(t, "ss -ltnH"); strings.Contains(out, ":"+strconv.Itoa(endpointPort)+" ") {
		t.Fatalf("the node listens on the endpoint port:\n%s", out)
	}
	for _, port := range []int{endpointPort, b.panelPort(t)} {
		if b.portOpen(port) {
			t.Fatalf("port %d of the fenced node answers", port)
		}
	}

	session := a.adminSession(t)
	var created struct {
		Token string `json:"token"`
	}
	session.want(t, http.StatusCreated, "POST", "/api/v1/tokens", map[string]any{"name": "vm-node", "scopes": []string{"*", "sudo", "mcp:destructive"}}, &created)
	tcp := &http.Client{Transport: bearerTransport{token: created.Token, base: headerTransport{base: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}}}
	remote := *a
	remote.node = nodeID
	remote.client = tcp
	public := a.publicBase(t)
	remote.apiBase = public + "/api/v1"
	remote.addSite(t, "remote", "remote.test.lan")
	b.Run(t, "mkdir -p /srv/sites/remote/public && echo remote-ok > /srv/sites/remote/public/index.html")
	b.eventually(t, "http://remote.test.lan/", "remote-ok")
	if res, err := a.TryOutside("http://remote.test.lan/"); err == nil && strings.Contains(res.Body, "remote-ok") {
		t.Fatal("site of the second node is served by the first")
	}

	var local, far struct {
		Items []struct {
			Name string `json:"name"`
		} `json:"items"`
	}
	a.API(t, "GET", "/sites", nil, &local)
	remote.API(t, "GET", "/sites", nil, &far)
	for _, s := range local.Items {
		if s.Name == "remote" {
			t.Fatal("remote site is listed on the controller")
		}
	}

	c := mcp.NewClient(&mcp.Implementation{Name: "vmtest", Version: "1"}, nil)
	s, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: public + "/mcp?profile=full", HTTPClient: tcp}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	listed := items(t, call(t, s, "sites_list", map[string]any{"node": nodeID}))
	found := false
	for _, site := range listed {
		found = found || site["name"] == "remote"
	}
	if !found {
		t.Fatalf("sites_list on the node: %v", listed)
	}
	if plain := items(t, call(t, s, "sites_list", nil)); len(plain) != len(local.Items) {
		t.Fatalf("sites_list without node: %v", plain)
	}
	site := destructive(t, s, "sites_create", map[string]any{"node": nodeID, "body": map[string]any{
		"name": "agent", "type": "static", "spec": map[string]any{"domains": []string{"agent.test.lan"}, "root": "public"},
	}})
	if _, ok := site["site"]; !ok {
		t.Fatalf("sites_create on the node: %v", site)
	}
	remote.dropSiteLater(t, "agent")

	remote.Job(t, "POST", "/postgres", map[string]any{"name": "far"})

	remote.nodeHook(t, a, nodeID, session.base)
	a.nodePolicies(t, b)

	unshape := b.shape(t, a.IP)
	for i := range 5 {
		if status, data, err := remote.Request("GET", "/sites", nil); err != nil || status != http.StatusOK {
			t.Fatalf("request %d over a bad link: %d %v %s", i, status, err, data)
		}
	}
	remote.addSite(t, "lossy", "lossy.test.lan")
	unshape()

	b.cutTo(t, a.IP, true)
	start := time.Now()
	if status, _, err := remote.Request("GET", "/sites", nil); err == nil && status < 500 {
		t.Fatalf("cut link: %d", status)
	}
	took := time.Since(start)
	t.Logf("cut link answered in %v", took)
	if took > 30*time.Second {
		t.Fatalf("cut link took %v to answer", took)
	}
	if status, data, err := a.Request("GET", "/sites", nil); err != nil || status != http.StatusOK {
		t.Fatalf("controller with a cut link: %d %v %s", status, err, data)
	}
	if res := b.Outside(t, "http://remote.test.lan/"); res.Status != http.StatusOK {
		t.Fatalf("edge of a cut node: %d", res.Status)
	}
	b.cutTo(t, a.IP, false)
	a.waitNode(t, &remote)

	a.Run(t, "systemctl restart ingrest")
	a.waitAPI(t, time.Minute)
	a.waitNode(t, &remote)

	b.panelWhen(t, "window")
	a.autoNodes(t, 1)
	b.Run(t, "systemctl stop ingrest")
	start = time.Now()
	if status, _, err := remote.Request("GET", "/sites", nil); err != nil || status < 500 {
		t.Fatalf("stopped node: %d %v", status, err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Fatalf("stopped node took %v to answer", took)
	}
	if res := b.Outside(t, "http://remote.test.lan/"); res.Status != http.StatusOK {
		t.Fatalf("edge of a node with the panel down: %d", res.Status)
	}
	a.autoNodes(t, 0)
	b.Run(t, "systemctl start ingrest")
	a.waitNode(t, &remote)
	a.autoNodes(t, 1)
	b.panelWhen(t, "notify")
	a.autoNodes(t, 0)
	b.Run(t, "ingrest doctor")
}

func (h *Host) panelWhen(t *testing.T, when string) {
	t.Helper()
	var view struct {
		Policy map[string]any `json:"policy"`
	}
	h.API(t, "GET", "/updates/policy", nil, &view)
	view.Policy["panel"] = map[string]any{"what": "minor", "when": when}
	h.Job(t, "PUT", "/updates/policy", view.Policy)
}

func (h *Host) autoNodes(t *testing.T, want int) {
	t.Helper()
	end := time.Now().Add(90 * time.Second)
	for {
		var view struct {
			AutoNodes int `json:"auto_nodes"`
		}
		h.API(t, "GET", "/updates/policy", nil, &view)
		if view.AutoNodes == want {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d nodes with automatic panel updates, want %d", view.AutoNodes, want)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *Host) nodePolicies(t *testing.T, node *Host) {
	t.Helper()
	for _, s := range []struct {
		when string
		want int
	}{{"notify", 0}, {"window", 1}, {"now", 1}, {"notify", 0}} {
		node.panelWhen(t, s.when)
		h.autoNodes(t, s.want)
	}
}

func (h *Host) waitNode(t *testing.T, remote *Host) {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for {
		if status, _, err := remote.Request("GET", "/sites", nil); err == nil && status == http.StatusOK {
			return
		}
		if time.Now().After(end) {
			t.Fatal("node did not come back")
		}
		time.Sleep(time.Second)
	}
}

func (h *Host) nodeHook(t *testing.T, controller *Host, nodeID, mainBase string) {
	t.Helper()
	public := controller.publicBase(t)
	var created struct {
		App   app    `json:"app"`
		JobID string `json:"job_id"`
	}
	h.API(t, "POST", "/apps", map[string]any{
		"name":   "hooked",
		"deploy": false,
		"spec": map[string]any{
			"source": map[string]any{"provider": "git", "auth": "none", "trigger": "webhook"},
			"build":  map[string]any{"builder": "image", "image": whoamiImage},
			"run":    map[string]any{"port": 80, "domain": "hooked.test.lan", "health_timeout": 60, "drain": 1},
		},
	}, &created)
	t.Cleanup(func() {
		if status, data, err := h.Request("DELETE", "/apps/"+created.App.ID, nil); err != nil || status >= 300 {
			t.Logf("delete app hooked: %d %v %s", status, err, data)
		}
	})
	var hook struct {
		URL    string `json:"url"`
		Secret string `json:"secret"`
	}
	h.API(t, "GET", "/apps/"+created.App.ID+"/webhook", nil, &hook)
	if len(h.releases(t, created.App.ID)) != 0 {
		t.Fatal("the app deployed before the hook")
	}

	plain := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	var reply struct {
		Status string `json:"status"`
		App    string `json:"app"`
		Reason string `json:"reason"`
	}
	send := func(base, secret string) (int, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, base+"/hooks/node/"+url.PathEscape(nodeID)+hook.URL, strings.NewReader("{}"))
		if err != nil {
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Ingrest-Token", secret)
		res, err := plain.Do(req)
		if err != nil {
			return 0, err
		}
		defer res.Body.Close()
		_ = json.NewDecoder(res.Body).Decode(&reply)
		return res.StatusCode, nil
	}
	main, err := url.Parse(mainBase)
	if err != nil {
		t.Fatal(err)
	}
	if status, err := send(main.Scheme+"://"+main.Host, hook.Secret); err == nil {
		t.Fatalf("the main port answered a node hook: %d", status)
	}
	if status, err := send(public, "wrong-secret"); err != nil || status != http.StatusUnauthorized {
		t.Fatalf("node hook with a wrong secret: %d %v", status, err)
	}
	if status, err := send(public, hook.Secret); err != nil || status != http.StatusAccepted || reply.Status != "queued" || reply.App != created.App.ID {
		t.Fatalf("node hook: %d %v %+v", status, err, reply)
	}
	end := time.Now().Add(3 * time.Minute)
	for {
		list := h.releases(t, created.App.ID)
		if len(list) > 0 && list[0].Current {
			if list[0].Trigger != "webhook" {
				t.Fatalf("release through the node hook has trigger %q", list[0].Trigger)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatalf("the node hook did not deploy: %+v", list)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *Host) panelPort(t *testing.T) int {
	t.Helper()
	for _, f := range strings.Fields(h.Run(t, "ingrest url")) {
		if u, err := url.Parse(f); err == nil && u.Scheme == "https" {
			if p, err := strconv.Atoi(u.Port()); err == nil {
				return p
			}
		}
	}
	t.Fatal("no panel port in ingrest url")
	return 0
}
