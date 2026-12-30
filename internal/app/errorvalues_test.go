package app

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

func TestValidationErrorsNeverEchoTheRequest(t *testing.T) {
	a, _ := newTestApp(t)
	const secret = "MARK-3f9c-SECRET"
	h, spec := a.Server.Inner(), a.Server.Registry().API.OpenAPI()
	send := func(method, path, body string) (int, string) {
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set(api.CSRFHeader, "csrf")
		p := &auth.Principal{Source: auth.SourceUI, Actor: "admin", SessionID: "s1", CSRFToken: "csrf", SudoUntil: time.Now().Add(time.Hour), IP: netip.IPv6Loopback()}
		if strings.HasPrefix(path, "/backups/device") {
			p = &auth.Principal{Source: auth.SourceToken, Actor: "token:app", TokenID: "t1", Scopes: []string{auth.ScopeBackupsDevice}, IP: p.IP}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(httpx.WithClientIP(r.Context(), p.IP), p)))
		return w.Code, w.Body.String()
	}

	param := regexp.MustCompile(`\{[^}]+\}`)
	checked := 0
	for path, item := range spec.Paths {
		for method, op := range map[string]*huma.Operation{http.MethodPost: item.Post, http.MethodPut: item.Put, http.MethodPatch: item.Patch, http.MethodDelete: item.Delete} {
			if op == nil || op.RequestBody == nil || op.RequestBody.Content["application/json"] == nil {
				continue
			}
			s := op.RequestBody.Content["application/json"].Schema
			if s.Ref != "" {
				s = spec.Components.Schemas.SchemaFromRef(s.Ref)
			}
			if strict, ok := s.AdditionalProperties.(bool); !ok || strict {
				continue
			}
			target := param.ReplaceAllString(path, "01a2bce5-ffb5-7cdc-aa0b-285ee699e4a9")
			for _, body := range []string{`{"unknown_field":"` + secret + `"}`, `{"unknown_field":"` + secret} {
				code, out := send(method, target, body)
				if strings.Contains(out, secret) {
					t.Errorf("%s %s answers %d with the sent value: %s", method, path, code, out)
				}
				if code == http.StatusUnprocessableEntity || code == http.StatusBadRequest {
					checked++
				} else {
					t.Errorf("%s %s: %d %s", method, path, code, out)
				}
			}
		}
	}
	if checked < 300 {
		t.Fatalf("only %d refused requests", checked)
	}

	code, out := send(http.MethodPost, "/certificates", `{"private_key":"`+secret+`"}`)
	if code != http.StatusUnprocessableEntity || strings.Contains(out, secret) || !strings.Contains(out, `"location":"body`) || !strings.Contains(out, "expected required property") {
		t.Fatalf("certificate without its other fields: %d %s", code, out)
	}
}
