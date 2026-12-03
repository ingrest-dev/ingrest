package postgres

import (
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestReplicaHbaLines(t *testing.T) {
	reps := []replicaHba{
		{Role: "ingrest_repl_aaaaaaaaaaaa", Sources: []string{"192.0.2.7", "198.51.100.4"}},
		{Role: "ingrest_repl_bbbbbbbbbbbb", Sources: []string{"192.0.2.7"}},
	}
	c := hbaContent("private", "postgres", "postgres", []string{"host shop shop 10.0.0.0/8 scram-sha-256"}, true, reps)
	lines := strings.Split(c, "\n")
	idx := func(l string) int {
		for i, x := range lines {
			if x == l {
				return i
			}
		}
		t.Fatalf("missing %q in\n%s", l, c)
		return -1
	}
	cert := idx("hostssl replication ingrest_repl_aaaaaaaaaaaa 192.0.2.7/32 cert")
	idx("hostssl replication ingrest_repl_aaaaaaaaaaaa 198.51.100.4/32 cert")
	idx("hostssl replication ingrest_repl_bbbbbbbbbbbb 192.0.2.7/32 cert")
	rejRepl := idx("host replication all 192.0.2.7/32 reject")
	rejAll := idx("host all all 192.0.2.7/32 reject")
	idx("host all all 198.51.100.4/32 reject")
	if strings.Count(c, "host all all 192.0.2.7/32 reject") != 1 {
		t.Fatalf("duplicate reject lines:\n%s", c)
	}
	if order := []int{idx("host replication all ::1/128 trust"), cert, rejRepl, rejAll, idx(hbaExtraBegin), idx("host replication all samenet scram-sha-256")}; !slices.IsSorted(order) {
		t.Fatalf("order:\n%s", c)
	}
	if p, extra := parseHba(c); p != "private" || len(extra) != 1 {
		t.Fatalf("parse %q %v", p, extra)
	}
	if strings.Contains(hbaContent("private", "postgres", "postgres", nil, false, nil), "reject\nhost all all") {
		t.Fatal("replica lines without replicas")
	}
}

func TestReplicaCSR(t *testing.T) {
	now := time.Now()
	ca, err := newCA("main", now)
	if err != nil {
		t.Fatal(err)
	}
	role := replRole("01a1ccce-7958-7e9b-b117-1728a2089d12")
	if role != "ingrest_repl_1728a2089d12" {
		t.Fatal(role)
	}
	csr, _, err := clientCSR(role)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := signClient(ca, csr, role, now)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(parsePEMCert(t, ca.cert))
	leaf := parsePEMCert(t, cert)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil || leaf.Subject.CommonName != role {
		t.Fatalf("%v %s", err, leaf.Subject.CommonName)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err == nil {
		t.Fatal("client certificate valid for servers")
	}
	other, _, _ := clientCSR(replRolePrefix + "000000000000")
	for name, in := range map[string][]byte{"cn": other, "pem": []byte("junk"), "type": ca.cert} {
		var fe *fielderr.Error
		if _, err := signClient(ca, in, role, now); !errors.As(err, &fe) || fe.Field != "csr" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	fp, err := certFingerprint(cert)
	if err != nil || len(fp) != 64 {
		t.Fatalf("%q %v", fp, err)
	}
}

func TestReplicaSources(t *testing.T) {
	got, err := parseSources([]string{" 192.0.2.7", "::ffff:192.0.2.7", "198.51.100.4"})
	if err != nil || strings.Join(got, ",") != "192.0.2.7,198.51.100.4" {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range [][]string{nil, {"2001:db8::1"}, {"127.0.0.1"}, {"0.0.0.0"}, {"x"}, make([]string, 9)} {
		if _, err := parseSources(bad); err == nil {
			t.Fatalf("%v accepted", bad)
		}
	}
}

func TestRemoveReplicaKeepsRowWhileServerDown(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: "pg1", ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: "ingrest_repl_1728a2089d12", Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if _, err := e.st.DB.ExecContext(ctx, "UPDATE pg_instances SET port = ? WHERE id = 'pg1'", port); err != nil {
		t.Fatal(err)
	}
	changes := e.changes
	for _, step := range []string{"first remove", "retry"} {
		err := e.svc.RemoveReplica(ctx, "pg1", "r1")
		if err == nil || errors.Is(err, ErrNotFound) {
			t.Fatalf("%s with the server down: %v", step, err)
		}
		if _, err := e.st.Q.GetPgReplica(ctx, db.GetPgReplicaParams{InstanceID: "pg1", ID: "r1"}); err != nil {
			t.Fatalf("%s: replica row lost before its slot and role were dropped: %v", step, err)
		}
		if ports := e.svc.ReplPorts(ctx); len(ports) != 1 || len(ports[0].Sources) != 1 {
			t.Fatalf("%s: replica source left the firewall: %+v", step, ports)
		}
		if e.changes != changes {
			t.Fatalf("%s: firewall refreshed for a replica that was not removed", step)
		}
	}
}

func TestReplRoleReserved(t *testing.T) {
	if err := validIdent("name", "ingrest_repl_x"); err == nil {
		t.Fatal("reserved prefix accepted")
	}
}

func TestReplicaRowsGuard(t *testing.T) {
	e := newEndpointRig(t)
	ctx := t.Context()
	if err := e.svc.SetEndpoint(ctx, "pg1", PgReplEndpointInput{Advertise: "192.0.2.10"}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.noReplicas(ctx, "pg1", "x"); err != nil {
		t.Fatal(err)
	}
	if err := e.st.Q.InsertPgReplica(ctx, db.InsertPgReplicaParams{ID: "r1", InstanceID: "pg1", ReplicaInstance: "01a1ccce-7958-7e9b-b117-1728a2089d12", Label: "b", Role: "ingrest_repl_1728a2089d12", Sources: `["192.0.2.7"]`, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	ports := e.svc.ReplPorts(ctx)
	if len(ports) != 1 || len(ports[0].Sources) != 1 || ports[0].Sources[0].String() != "192.0.2.7" {
		t.Fatalf("%+v", ports)
	}
	if err := e.svc.RemoveEndpoint(ctx, "pg1"); !errors.Is(err, ErrHasReplicas) {
		t.Fatal(err)
	}
	if err := e.svc.noReplicas(ctx, "pg1", "a major upgrade"); !errors.Is(err, ErrHasReplicas) {
		t.Fatal(err)
	}
}
