//go:build vm

package vm

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

type replState struct {
	Endpoint *struct {
		Port    int  `json:"port"`
		Applied bool `json:"applied"`
	} `json:"endpoint"`
	Replicas []struct {
		ID              string `json:"id"`
		ReplicaInstance string `json:"replica_instance"`
		State           string `json:"state"`
		ClientAddr      string `json:"client_addr"`
	} `json:"replicas"`
}

func (h *Host) standbyState(t *testing.T, id string) (string, string) {
	t.Helper()
	var inst struct {
		Standby *struct {
			State    string `json:"state"`
			Receiver string `json:"receiver"`
		} `json:"standby"`
	}
	h.API(t, "GET", "/postgres/"+id, nil, &inst)
	if inst.Standby == nil {
		return "", ""
	}
	return inst.Standby.State, inst.Standby.Receiver
}

func (h *Host) replPrimary(t *testing.T, name string) pgInstance {
	t.Helper()
	t.Cleanup(func() {
		_, _ = h.Try("ingrest firewall reset")
		h.waitAPI(t, time.Minute)
	})
	cfg := firewallConfig()
	cfg["policy"] = "accept"
	h.applyFirewall(t, cfg)
	p := h.newPg(t, name, 0)
	h.API(t, "PUT", "/postgres/"+p.ID+"/hba", map[string]any{"preset": "private", "extra": []string{}}, nil)
	h.Job(t, "PUT", "/postgres/"+p.ID+"/replication/endpoint", map[string]any{"advertise": h.IP})
	return p
}

type replAdded struct {
	Node     string `json:"node"`
	Instance string `json:"instance"`
	Replica  string `json:"replica"`
	Source   string `json:"source"`
	JobID    string `json:"job_id"`
}

func (h *Host) running(t *testing.T, container string) bool {
	t.Helper()
	out, _ := h.Try("docker inspect -f '{{.State.Running}}' " + container)
	return strings.TrimSpace(out) == "true"
}

func (h *Host) fencedState(t *testing.T, id string) bool {
	t.Helper()
	var inst struct {
		Fenced *struct {
			Reason string `json:"reason"`
		} `json:"fenced"`
	}
	h.API(t, "GET", "/postgres/"+id, nil, &inst)
	return inst.Fenced != nil
}

func TestPostgresReplica(t *testing.T) {
	b := secondHost(t)
	a := Shared(t)
	nodeID := joinNode(t, a, b, "second", false)
	p := a.replPrimary(t, "prim")
	var rep replState
	a.API(t, "GET", "/postgres/"+p.ID+"/replication", nil, &rep)
	if rep.Endpoint == nil || !rep.Endpoint.Applied {
		t.Fatalf("endpoint %+v", rep.Endpoint)
	}
	port := rep.Endpoint.Port
	probe := fmt.Sprintf("timeout 5 bash -c '</dev/tcp/%s/%d'", a.IP, port)
	if _, err := b.Try(probe); err == nil {
		t.Fatal("endpoint answers a node that is not a replica yet")
	}
	p.sql(t, "postgres", "CREATE TABLE t (v int); INSERT INTO t VALUES (42);")

	t.Log("add through the controller")
	var added replAdded
	a.API(t, "POST", "/replication", map[string]any{"primary_node": "local", "primary_instance": p.ID, "replica_node": nodeID, "name": "rep"}, &added)
	if added.Node != nodeID || added.Source != b.IP {
		t.Fatalf("added %+v", added)
	}
	b.WaitJob(t, added.JobID)
	r := b.pgByName(t, "rep")
	r.waitSQL(t, "postgres", "SELECT v FROM t", "42")
	p.sql(t, "postgres", "INSERT INTO t VALUES (43);")
	r.waitSQL(t, "postgres", "SELECT count(*) FROM t", "2")
	if state, recv := b.standbyState(t, r.ID); state != "streaming" || recv != "streaming" {
		t.Fatalf("standby %s, receiver %s", state, recv)
	}
	a.API(t, "GET", "/postgres/"+p.ID+"/replication", nil, &rep)
	if len(rep.Replicas) != 1 || rep.Replicas[0].State != "streaming" || rep.Replicas[0].ClientAddr != b.IP {
		t.Fatalf("replicas %+v", rep.Replicas)
	}
	if got := p.sql(t, "postgres", "SELECT s.ssl, s.version FROM pg_stat_replication r JOIN pg_stat_ssl s USING (pid)"); got != "t|TLSv1.3" {
		t.Fatalf("replication connection: %q", got)
	}
	if out := b.Run(t, fmt.Sprintf("echo | timeout 10 openssl s_client -connect %s:%d -starttls postgres -tls1_2 2>&1 || true", a.IP, port)); strings.Contains(out, "BEGIN CERTIFICATE") {
		t.Fatalf("TLS 1.2 accepted:\n%s", out)
	}
	if out := a.Run(t, "nft list chain inet ingrest forward"); !strings.Contains(out, b.IP) || !strings.Contains(out, fmt.Sprintf("proto-dst %d drop", port)) {
		t.Fatalf("forward chain:\n%s", out)
	}
	if status, data, _ := b.Request("POST", "/postgres/"+r.ID+"/databases", map[string]any{"name": "nope"}); status != http.StatusConflict {
		t.Fatalf("database on a standby: %d %s", status, data)
	}
	if _, err := b.Try("docker exec -u postgres ingrest-pg-rep psql -tA -c 'INSERT INTO t VALUES (1)'"); err == nil {
		t.Fatal("standby accepted a write")
	}
	a.API(t, "POST", "/replication/resync", map[string]any{"primary_instance": p.ID, "replica_instance": r.ID}, nil)

	t.Log("remove through the controller")
	var removed struct {
		JobID    string   `json:"job_id"`
		Problems []string `json:"problems"`
	}
	a.API(t, "POST", "/replication/remove", map[string]any{"primary_instance": p.ID, "replica_instance": r.ID}, &removed)
	if len(removed.Problems) > 0 || removed.JobID == "" {
		t.Fatalf("removed %+v", removed)
	}
	b.WaitJob(t, removed.JobID)
	a.API(t, "GET", "/postgres/"+p.ID+"/replication", nil, &rep)
	if len(rep.Replicas) != 0 {
		t.Fatalf("replicas left %+v", rep.Replicas)
	}
	if got := p.sql(t, "postgres", "SELECT (SELECT count(*) FROM pg_roles WHERE rolname LIKE 'ingrest_repl_%') || '|' || (SELECT count(*) FROM pg_replication_slots)"); got != "0|0" {
		t.Fatalf("roles|slots left: %s", got)
	}
	if status, _, _ := b.Request("GET", "/postgres/"+r.ID, nil); status != http.StatusNotFound {
		t.Fatalf("standby left on the node: %d", status)
	}
	end := time.Now().Add(30 * time.Second)
	for strings.Contains(a.Run(t, "nft list chain inet ingrest forward"), b.IP) {
		if time.Now().After(end) {
			t.Fatal("replica address still passes the firewall")
		}
		time.Sleep(time.Second)
	}
	a.Job(t, "DELETE", "/postgres/"+p.ID+"/replication/endpoint", nil)
}

func TestPostgresFailover(t *testing.T) {
	b := secondHost(t)
	a := Shared(t)
	nodeID := joinNode(t, a, b, "second", false)

	t.Log("planned: primary here, standby on the node")
	p := a.replPrimary(t, "prim")
	p.sql(t, "postgres", "CREATE TABLE t (v int); INSERT INTO t SELECT generate_series(1, 1000);")
	var added replAdded
	a.API(t, "POST", "/replication", map[string]any{"primary_node": "local", "primary_instance": p.ID, "replica_node": nodeID, "name": "rep"}, &added)
	b.WaitJob(t, added.JobID)
	r := b.pgByName(t, "rep")
	r.waitSQL(t, "postgres", "SELECT count(*) FROM t", "1000")
	p.sql(t, "postgres", "INSERT INTO t SELECT generate_series(1001, 1500);")
	var promoted struct {
		Node   string `json:"node"`
		JobID  string `json:"job_id"`
		Fenced bool   `json:"fenced"`
		LSN    string `json:"lsn"`
	}
	a.API(t, "POST", "/replication/promote", map[string]any{"replica_instance": r.ID}, &promoted)
	if !promoted.Fenced || promoted.LSN == "" || promoted.Node != nodeID {
		t.Fatalf("promote %+v", promoted)
	}
	b.WaitJob(t, promoted.JobID)
	if got := r.sql(t, "postgres", "SELECT pg_is_in_recovery() || '|' || count(*) FROM t"); got != "false|1500" {
		t.Fatalf("new primary: %s", got)
	}
	r.sql(t, "postgres", "INSERT INTO t VALUES (1501);")
	if state, _ := b.standbyState(t, r.ID); state != "promoted" {
		t.Fatalf("standby state %s", state)
	}
	if status, data, _ := b.Request("POST", "/postgres/"+r.ID+"/databases", map[string]any{"name": "after"}); status >= 300 {
		t.Fatalf("database on the new primary: %d %s", status, data)
	}
	if a.running(t, "ingrest-pg-prim") || !a.fencedState(t, p.ID) {
		t.Fatal("old primary is not stopped and fenced")
	}
	if status, data, _ := a.Request("POST", "/postgres/"+p.ID+"/action", map[string]any{"action": "start"}); status != http.StatusConflict || !strings.Contains(string(data), "fenced") {
		t.Fatalf("start of a fenced instance: %d %s", status, data)
	}
	a.Run(t, "docker start ingrest-pg-prim")
	end := time.Now().Add(150 * time.Second)
	for a.running(t, "ingrest-pg-prim") {
		if time.Now().After(end) {
			t.Fatal("a fenced instance started outside the panel keeps running")
		}
		time.Sleep(3 * time.Second)
	}
	a.Run(t, "systemctl restart ingrest")
	a.waitAPI(t, time.Minute)
	time.Sleep(10 * time.Second)
	if a.running(t, "ingrest-pg-prim") || !a.fencedState(t, p.ID) {
		t.Fatal("fenced instance after a panel restart")
	}

	t.Log("forced: primary on the node is cut off, standby here")
	p2 := b.replPrimary(t, "prim2")
	p2.sql(t, "postgres", "CREATE TABLE u (v int); INSERT INTO u VALUES (1);")
	a.API(t, "POST", "/replication", map[string]any{"primary_node": nodeID, "primary_instance": p2.ID, "replica_node": "local", "name": "rep2"}, &added)
	a.WaitJob(t, added.JobID)
	r2 := a.pgByName(t, "rep2")
	r2.waitSQL(t, "postgres", "SELECT count(*) FROM u", "1")
	b.Run(t, "systemctl stop ingrest")
	if status, data, _ := a.Request("POST", "/replication/promote", map[string]any{"replica_instance": r2.ID}); status != http.StatusConflict {
		t.Fatalf("promote with the primary unreachable: %d %s", status, data)
	}
	a.API(t, "POST", "/replication/promote", map[string]any{"replica_instance": r2.ID, "primary_dead": true}, &promoted)
	if promoted.Fenced {
		t.Fatalf("fenced an unreachable primary: %+v", promoted)
	}
	a.WaitJob(t, promoted.JobID)
	r2.sql(t, "postgres", "INSERT INTO u VALUES (2);")
	if !b.running(t, "ingrest-pg-prim2") {
		t.Fatal("the cut-off primary should still run while its panel is down")
	}
	b.Run(t, "systemctl start ingrest")
	b.waitAPI(t, time.Minute)
	end = time.Now().Add(3 * time.Minute)
	for b.running(t, "ingrest-pg-prim2") || !b.fencedState(t, p2.ID) {
		if time.Now().After(end) {
			t.Fatal("the controller did not fence the old primary when its node came back")
		}
		a.runTask(t, "postgres.fence_old", time.Minute)
		time.Sleep(3 * time.Second)
	}
}

type alertIncident struct {
	RuleKind string `json:"rule_kind"`
	Key      string `json:"key"`
	Title    string `json:"title"`
}

func (h *Host) firing(t *testing.T) []alertIncident {
	t.Helper()
	var out struct {
		Firing []alertIncident `json:"firing"`
	}
	h.API(t, "GET", "/alerts", nil, &out)
	return out.Firing
}

func (h *Host) waitIncident(t *testing.T, limit time.Duration, what string, want func(alertIncident) bool, present bool) alertIncident {
	t.Helper()
	end := time.Now().Add(limit)
	for {
		list := h.firing(t)
		i := slices.IndexFunc(list, want)
		if present && i >= 0 {
			return list[i]
		}
		if !present && i < 0 {
			return alertIncident{}
		}
		if time.Now().After(end) {
			t.Fatalf("%s: not within %s, firing %+v", what, limit, list)
		}
		time.Sleep(3 * time.Second)
	}
}

func (h *Host) tuneRule(t *testing.T, kind string, params map[string]any) {
	t.Helper()
	type rule struct {
		ID           string         `json:"id"`
		Name         string         `json:"name"`
		Kind         string         `json:"kind"`
		Params       map[string]any `json:"params"`
		Severity     string         `json:"severity"`
		Channels     []string       `json:"channels"`
		ChannelsOnly bool           `json:"channels_only"`
	}
	var out struct {
		Rules []rule `json:"rules"`
	}
	h.API(t, "GET", "/alerts", nil, &out)
	i := slices.IndexFunc(out.Rules, func(r rule) bool { return r.Kind == kind })
	if i < 0 {
		t.Fatalf("no %s rule", kind)
	}
	r := out.Rules[i]
	body := func(p map[string]any) map[string]any {
		b := map[string]any{"name": r.Name, "kind": r.Kind, "params": p, "severity": r.Severity, "channels_only": r.ChannelsOnly}
		if len(r.Channels) > 0 {
			b["channels"] = r.Channels
		}
		return b
	}
	tuned := maps.Clone(r.Params)
	maps.Copy(tuned, params)
	h.API(t, "PUT", "/alerts/rules/"+r.ID, body(tuned), nil)
	t.Cleanup(func() { _, _, _ = h.Request("PUT", "/alerts/rules/"+r.ID, body(r.Params)) })
}

func TestPostgresReplicaAlerts(t *testing.T) {
	b := secondHost(t)
	a := Shared(t)
	nodeID := joinNode(t, a, b, "second", false)
	p := a.replPrimary(t, "prim")
	p.sql(t, "postgres", "CREATE TABLE t (v int); INSERT INTO t VALUES (1);")
	var added replAdded
	a.API(t, "POST", "/replication", map[string]any{"primary_node": "local", "primary_instance": p.ID, "replica_node": nodeID, "name": "rep"}, &added)
	b.WaitJob(t, added.JobID)
	r := b.pgByName(t, "rep")
	r.waitSQL(t, "postgres", "SELECT count(*) FROM t", "1")
	var rep replState
	a.API(t, "GET", "/postgres/"+p.ID+"/replication", nil, &rep)
	if len(rep.Replicas) != 1 {
		t.Fatalf("replicas %+v", rep.Replicas)
	}
	rid := rep.Replicas[0].ID
	t.Cleanup(func() {
		_, _ = b.Try("docker unpause ingrest-pg-rep")
		_, _, _ = a.Request("POST", "/replication/remove", map[string]any{"primary_instance": p.ID, "replica_instance": r.ID})
	})
	a.tuneRule(t, "pg_repl_lag", map[string]any{"threshold": 5, "window": 10})
	isLag := func(f alertIncident) bool { return f.RuleKind == "pg_repl_lag" && f.Key == "prim/"+rid }
	isDown := func(f alertIncident) bool { return f.RuleKind == "drift" && f.Key == "pg.repl."+rid }

	t.Log("a frozen standby that keeps its connection: lag alert")
	p.sql(t, "postgres", "ALTER SYSTEM SET wal_sender_timeout = '15min'; SELECT pg_reload_conf();")
	b.Run(t, "docker pause ingrest-pg-rep")
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Second):
				_, _ = a.Try("docker exec -u postgres ingrest-pg-prim psql -tA -c 'INSERT INTO t VALUES (2)'")
			}
		}
	}()
	f := a.waitIncident(t, 2*time.Minute, "lag alert", isLag, true)
	if !strings.Contains(f.Title, "replica second / rep is behind") {
		t.Fatalf("lag incident %+v", f)
	}
	close(stop)
	b.Run(t, "docker unpause ingrest-pg-rep")
	a.waitIncident(t, time.Minute, "lag alert resolves after catching up", isLag, false)
	p.sql(t, "postgres", "ALTER SYSTEM RESET wal_sender_timeout; SELECT pg_reload_conf();")

	t.Log("standby stopped: replica down after dev.replica_down_wait")
	b.Run(t, "docker stop ingrest-pg-rep")
	f = a.waitIncident(t, 2*time.Minute, "replica down", func(f alertIncident) bool { return isDown(f) && strings.Contains(f.Title, "disconnected") }, true)
	if !strings.Contains(f.Title, "replica second / rep has been disconnected") {
		t.Fatalf("down incident %+v", f)
	}
	for _, f := range a.firing(t) {
		if isLag(f) {
			t.Fatalf("a disconnected replica opened a lag incident: %+v", f)
		}
	}

	t.Log("the slot passes max_slot_wal_keep_size: slot lost")
	p.sql(t, "postgres", "ALTER SYSTEM SET max_slot_wal_keep_size = '64MB'; SELECT pg_reload_conf();")
	for range 8 {
		p.sql(t, "postgres", "INSERT INTO t SELECT generate_series(1, 1000); SELECT pg_switch_wal();")
	}
	p.sql(t, "postgres", "CHECKPOINT;")
	p.sql(t, "postgres", "CHECKPOINT;")
	if got := p.sql(t, "postgres", "SELECT wal_status FROM pg_replication_slots WHERE slot_name LIKE 'ingrest_repl_%'"); got != "lost" {
		t.Fatalf("slot wal_status %q", got)
	}
	a.waitIncident(t, time.Minute, "slot lost", func(f alertIncident) bool { return isDown(f) && strings.Contains(f.Title, "WAL is gone") }, true)
	a.API(t, "GET", "/postgres/"+p.ID+"/replication", nil, &rep)
	if rep.Replicas[0].State != "lost" {
		t.Fatalf("replica state %s", rep.Replicas[0].State)
	}

	t.Log("removing the replica clears the incident")
	var removed struct {
		JobID string `json:"job_id"`
	}
	a.API(t, "POST", "/replication/remove", map[string]any{"primary_instance": p.ID, "replica_instance": r.ID}, &removed)
	b.WaitJob(t, removed.JobID)
	a.waitIncident(t, time.Minute, "incident resolves after remove", isDown, false)
	a.Job(t, "DELETE", "/postgres/"+p.ID+"/replication/endpoint", nil)
}
