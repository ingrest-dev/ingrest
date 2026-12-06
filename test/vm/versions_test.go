//go:build vm

package vm

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func (h *Host) asNode(t *testing.T, node string) *Host {
	t.Helper()
	session := h.adminSession(t)
	var created struct {
		Token string `json:"token"`
	}
	session.want(t, http.StatusCreated, "POST", "/api/v1/tokens", map[string]any{"name": "vm-versions-" + strings.ReplaceAll(t.Name(), "/", "-"), "scopes": []string{"*", "sudo"}}, &created)
	remote := *h
	remote.node = node
	remote.client = &http.Client{Transport: bearerTransport{token: created.Token, base: headerTransport{base: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}}}
	remote.apiBase = h.publicBase(t) + "/api/v1"
	return &remote
}

type seenController struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	APILevel *int   `json:"api_level"`
	Outdated bool   `json:"outdated"`
}

func (h *Host) controllerSeen(t *testing.T, outdated bool) seenController {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for {
		var st struct {
			Controllers []seenController `json:"controllers"`
		}
		h.API(t, "GET", "/agent", nil, &st)
		if len(st.Controllers) == 1 && st.Controllers[0].APILevel != nil && st.Controllers[0].Outdated == outdated {
			return st.Controllers[0]
		}
		if time.Now().After(end) {
			t.Fatalf("controller as the node sees it: %+v, want outdated %v", st.Controllers, outdated)
		}
		time.Sleep(2 * time.Second)
	}
}

func (h *Host) firingKind(t *testing.T, kind string, want bool) {
	t.Helper()
	end := time.Now().Add(3 * time.Minute)
	for {
		var out struct {
			Firing []struct {
				Kind  string `json:"rule_kind"`
				Title string `json:"title"`
			} `json:"firing"`
		}
		h.API(t, "GET", "/alerts", nil, &out)
		got := false
		for _, f := range out.Firing {
			got = got || f.Kind == kind
		}
		if got == want {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("alert %s firing %v, want %v: %+v", kind, got, want, out.Firing)
		}
		time.Sleep(5 * time.Second)
	}
}

func (h *Host) nodeCompat(t *testing.T, id, want string) {
	t.Helper()
	end := time.Now().Add(2 * time.Minute)
	for {
		var list struct {
			Items []struct {
				ID       string `json:"id"`
				Online   bool   `json:"online"`
				Compat   string `json:"compat"`
				APILevel *int   `json:"api_level"`
			} `json:"items"`
		}
		h.API(t, "GET", "/nodes", nil, &list)
		for _, n := range list.Items {
			if n.ID == id && n.Online && n.Compat == want {
				return
			}
		}
		if time.Now().After(end) {
			t.Fatalf("node %s compat, want %s: %+v", id, want, list.Items)
		}
		time.Sleep(2 * time.Second)
	}
}

func TestMultiNodeVersions(t *testing.T) {
	release := lastRelease(t)
	old := buildAt(t, release)
	b := secondHost(t)
	a := Ready(t)
	a.InstallBinary(t, old)
	nodeID := joinNode(t, a, b, "newer", false)
	remote := a.asNode(t, nodeID)

	t.Run("older controller", func(t *testing.T) {
		if c := b.controllerSeen(t, true); *c.APILevel != 0 {
			t.Fatalf("controller of %s as the node sees it: %+v", release, c)
		}
		var sites struct {
			Items []any `json:"items"`
		}
		remote.API(t, "GET", "/sites", nil, &sites)
		status, data, err := remote.Request("POST", "/sites", map[string]any{"name": "skew", "type": "static", "spec": map[string]any{"domains": []string{"skew.test.lan"}, "root": "public"}})
		if err != nil || status != http.StatusConflict || !strings.Contains(string(data), "controller_outdated") || !strings.Contains(string(data), "update the controller") {
			t.Fatalf("a change through the older controller: %d %v %s", status, err, data)
		}
		var mine struct {
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		}
		b.API(t, "GET", "/sites", nil, &mine)
		for _, s := range mine.Items {
			if s.Name == "skew" {
				t.Fatal("the refused site was created on the node")
			}
		}
		b.firingKind(t, "controller_outdated", true)
	})

	t.Run("controller updated", func(t *testing.T) {
		a.Put(t, env(t, "VM_BINARY"), "/root/ingrest")
		a.Run(t, "install -m755 /root/ingrest /opt/ingrest/bin/ingrest && systemctl restart ingrest")
		a.waitAPI(t, 2*time.Minute)
		if c := b.controllerSeen(t, false); *c.APILevel != 1 || c.Version == "" {
			t.Fatalf("updated controller as the node sees it: %+v", c)
		}
		a.nodeCompat(t, nodeID, "current")
		remote.addSite(t, "skew", "skew.test.lan")
		b.firingKind(t, "controller_outdated", false)
	})

	t.Run("older node", func(t *testing.T) {
		b.Put(t, old, "/root/ingrest")
		b.Run(t, "install -m755 /root/ingrest /opt/ingrest/bin/ingrest && systemctl restart ingrest")
		b.waitAPI(t, 2*time.Minute)
		a.nodeCompat(t, nodeID, "behind")
		var access map[string]json.RawMessage
		remote.API(t, "GET", "/panel/access", nil, &access)
		var ifaces []map[string]any
		if err := json.Unmarshal(access["host_interfaces"], &ifaces); err != nil || len(ifaces) == 0 {
			t.Fatalf("host interfaces of the older node: %s %v", access["host_interfaces"], err)
		}
		if _, ok := ifaces[0]["addrs"]; !ok {
			t.Fatalf("the adapter in web/src/api/compat.ts expects addrs from %s: %v", release, ifaces[0])
		}
		var listen struct {
			Family string `json:"family"`
		}
		if err := json.Unmarshal(access["listen"], &listen); err != nil || listen.Family != "both" {
			t.Fatalf("the adapter expects family both from %s: %s %v", release, access["listen"], err)
		}
		var ssh map[string]json.RawMessage
		remote.API(t, "GET", "/ssh", nil, &ssh)
		if _, ok := ssh["addresses"]; !ok {
			t.Fatalf("the adapter expects ssh addresses from %s: %v", release, ssh)
		}
		if status, _, err := remote.Request("GET", "/system/interfaces", nil); err != nil || status != http.StatusNotFound {
			t.Fatalf("the adapter expects no /system/interfaces on %s: %d %v", release, status, err)
		}
		if status, data, err := remote.Request("PUT", "/ssh", map[string]any{"port": 22, "listen_addresses": []string{}, "address_family": "ipv4", "password_auth": true, "permit_root_login": "prohibit-password"}); err != nil || status != http.StatusUnprocessableEntity {
			t.Fatalf("%s took the new family name, the adapter would be unneeded: %d %v %s", release, status, err, data)
		}
	})
}
