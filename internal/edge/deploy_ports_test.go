package edge

import (
	"net"
	"testing"
)

func TestPortTaken(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if !portTaken(t.Context(), port) {
		t.Fatal("listening port is not reported")
	}
	ln.Close()
	if portTaken(t.Context(), port) {
		t.Fatal("free port is reported")
	}
}
