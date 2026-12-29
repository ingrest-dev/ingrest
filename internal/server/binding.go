package server

import (
	"net/http"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

const (
	wsProtocolHeader = "Sec-WebSocket-Protocol"
	wsProtocol       = "ingrest"
	wsSecretPrefix   = "csrf."
)

func isWebSocket(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func sessionBinding(r *http.Request) (auth.Binding, *http.Request) {
	if isWebSocket(r) {
		var bound auth.Binding
		for p := range strings.SplitSeq(strings.Join(r.Header.Values(wsProtocolHeader), ","), ",") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(p), wsSecretPrefix); ok {
				bound = auth.BoundBySecret(v)
			}
		}
		r = r.Clone(r.Context())
		r.Header.Del(wsProtocolHeader)
		return bound, r
	}
	if got := r.Header.Get(api.CSRFHeader); got != "" {
		return auth.BoundBySecret(got), r
	}
	target, ticket, ok := auth.CutLink(r.RequestURI)
	if !ok || r.Method != http.MethodGet {
		return nil, r
	}
	r = r.Clone(r.Context())
	r.URL.RawQuery, _, _ = auth.CutLink("?" + r.URL.RawQuery)
	r.URL.RawQuery = strings.TrimPrefix(r.URL.RawQuery, "?")
	return auth.BoundByLink(target, ticket, time.Now()), r
}
