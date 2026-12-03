package config

import "testing"

func TestPlainHTTPUpdateURLOnlyOnLoopback(t *testing.T) {
	for u, ok := range map[string]bool{
		"http://127.0.0.1:8080/ch":         true,
		"http://localhost/ch":              true,
		"http://[::1]:9000":                true,
		"http://127.0.0.1.evil.example/ch": false,
		"http://localhost.evil.example":    false,
		"http://localhost@evil.example":    false,
		"http://10.0.0.1/ch":               false,
		"ftp://127.0.0.1/ch":               false,
	} {
		if got := loopbackHTTP(u); got != ok {
			t.Errorf("%s: %v, want %v", u, got, ok)
		}
	}
}
