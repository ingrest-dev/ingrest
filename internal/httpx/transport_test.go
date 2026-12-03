package httpx

import (
	"net/http"
	"testing"
)

type otherTransport struct{}

func (otherTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, http.ErrNotSupported
}

func TestDefaultTransport(t *testing.T) {
	check := func(name string) {
		a, b := DefaultTransport(), DefaultTransport()
		if a == b || a == http.DefaultTransport {
			t.Fatalf("%s: callers must get their own transport", name)
		}
		if a.Proxy == nil || !a.ForceAttemptHTTP2 || a.TLSHandshakeTimeout == 0 || a.IdleConnTimeout == 0 {
			t.Fatalf("%s: lost the stdlib defaults: %+v", name, a)
		}
		a.MaxIdleConnsPerHost = 99
		if b.MaxIdleConnsPerHost == 99 {
			t.Fatalf("%s: shared settings", name)
		}
	}
	check("stdlib")
	saved := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = saved })
	http.DefaultTransport = otherTransport{}
	check("replaced")
}
