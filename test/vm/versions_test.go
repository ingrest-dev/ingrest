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

func (h *Host) sshSettings(t *testing.T) map[string]any {
	t.Helper()
	var st struct {
		Settings map[string]any `json:"settings"`
		Pending  any            `json:"pending"`
	}
	h.API(t, "GET", "/ssh", nil, &st)
	if st.Pending != nil {
		t.Fatalf("ssh change pending: %+v", st.Pending)
	}
	return st.Settings
}

func (h *Host) sshdFamily(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(h.Run(t, "sshd -T | awk '$1 == \"addressfamily\" {print $2}'"))
}

func (h *Host) setSSHFamily(t *testing.T, family string) {
	t.Helper()
	st := h.sshSettings(t)
	st["address_family"] = family
	h.API(t, "PUT", "/ssh", st, nil)
	h.API(t, "POST", "/ssh/confirm", nil, nil)
}

func (h *Host) panelFamily(t *testing.T) string {
	t.Helper()
	var access struct {
		Listen struct {
			Family string `json:"family"`
		} `json:"listen"`
	}
	h.API(t, "GET", "/panel/access", nil, &access)
	return access.Listen.Family
}

func (h *Host) setPanelFamily(t *testing.T, family string) {
	t.Helper()
	var access struct {
		Port int `json:"port"`
	}
	h.API(t, "GET", "/panel/access", nil, &access)
	h.API(t, "PUT", "/panel/access", map[string]any{"port": access.Port, "listen": map[string]any{"family": family, "interfaces": []string{}}}, nil)
}

func (h *Host) swapBinary(t *testing.T, binary string) {
	t.Helper()
	h.Put(t, binary, "/root/ingrest")
	h.Run(t, "install -m755 /root/ingrest /opt/ingrest/bin/ingrest && systemctl restart ingrest")
	h.waitAPI(t, 2*time.Minute)
}

func TestMultiNodeVersions(t *testing.T) {
	release := lastRelease(t)
	old := buildAt(t, release)
	b := secondBare(t)
	b.InstallBinary(t, old)
	b.devSetup(t)
	b.Job(t, "POST", "/webserver/deploy", nil)
	a := Ready(t)
	a.InstallBinary(t, old)
	a.devSetup(t)
	nodeID := joinNode(t, a, b, "newer", false)
	remote := a.asNode(t, nodeID)

	t.Run("settings in the old names", func(t *testing.T) {
		b.setSSHFamily(t, "inet")
		b.setPanelFamily(t, "ipv4")
		if f := b.sshdFamily(t); f != "inet" {
			t.Fatalf("sshd address family on %s: %q", release, f)
		}
	})

	t.Run("node updated before its controller", func(t *testing.T) {
		b.swapBinary(t, env(t, "VM_BINARY"))
		if ref := b.pinLocalEdge(t); ref != "" {
			b.Job(t, "POST", "/webserver/image/update", nil)
			if img := strings.TrimSpace(b.Run(t, "docker inspect -f '{{.Config.Image}}' ingrest-edge")); img != ref {
				t.Fatalf("edge after the update runs %s, want the pinned %s", img, ref)
			}
		}
		b.Job(t, "POST", "/webserver/deploy", nil)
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
		if f := b.sshSettings(t)["address_family"]; f != "ipv4" {
			t.Fatalf("ssh family read from the %s config: %v", release, f)
		}
		if f := b.panelFamily(t); f != "ipv4" {
			t.Fatalf("panel family kept from %s: %q", release, f)
		}
		b.API(t, "PUT", "/ssh", b.sshSettings(t), nil)
		if f := b.sshdFamily(t); f != "inet" {
			t.Fatalf("sshd address family after saving the same settings: %q", f)
		}
		if f := b.sshSettings(t)["address_family"]; f != "ipv4" {
			t.Fatalf("ssh family after saving the same settings: %v", f)
		}
	})

	t.Run("controller updated", func(t *testing.T) {
		a.swapBinary(t, env(t, "VM_BINARY"))
		if c := b.controllerSeen(t, false); *c.APILevel != 1 || c.Version == "" {
			t.Fatalf("updated controller as the node sees it: %+v", c)
		}
		a.nodeCompat(t, nodeID, "current")
		remote.addSite(t, "skew", "skew.test.lan")
		b.firingKind(t, "controller_outdated", false)
		if f := remote.panelFamily(t); f != "ipv4" {
			t.Fatalf("panel family through the controller: %q", f)
		}
		remote.setPanelFamily(t, "any")
		remote.setSSHFamily(t, "any")
		if f := b.sshdFamily(t); f != "any" {
			t.Fatalf("sshd address family after any through the controller: %q", f)
		}
	})

	t.Run("older node", func(t *testing.T) {
		b.swapBinary(t, old)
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
