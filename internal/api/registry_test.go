package api

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/humatest"
)

func TestProxyTimeoutLookup(t *testing.T) {
	r := &Registry{ops: []*Op{
		{Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/execute", ProxyTimeout: time.Minute},
		{Method: http.MethodPost, Path: "/postgres/{id}/databases/{database}/query"},
	}}
	for _, tc := range []struct {
		method, path string
		want         time.Duration
	}{
		{http.MethodPost, "/api/v1/postgres/a/databases/b/execute", time.Minute},
		{http.MethodGet, "/api/v1/postgres/a/databases/b/execute", 0},
		{http.MethodPost, "/api/v1/postgres/a/databases/b/query", 0},
		{http.MethodPost, "/api/v1/postgres/a/databases/execute", 0},
		{http.MethodPost, "/api/v1/postgres/a/databases/b/execute/x", 0},
	} {
		if got := r.ProxyTimeout(tc.method, tc.path); got != tc.want {
			t.Fatalf("%s %s: %v", tc.method, tc.path, got)
		}
	}
}

func TestStreamedOpDeclaresMediaTypes(t *testing.T) {
	_, hapi := humatest.New(t)
	r := NewRegistry(hapi, nil)
	stream := func(context.Context, *struct{}) (*huma.StreamResponse, error) { return nil, nil }
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("a streamed operation without Produces registered")
			}
		}()
		Register(r, Op{ID: "bare", Method: http.MethodGet, Path: "/bare", Scope: "x:read"}, stream)
	}()
	Register(r, Op{ID: "file", Method: http.MethodGet, Path: "/file", Scope: "x:read", Produces: []string{"text/csv", "application/gzip"}}, stream)
	content := hapi.OpenAPI().Paths["/file"].Get.Responses["200"].Content
	if len(content) != 2 || content["text/csv"] == nil || content["application/gzip"] == nil {
		t.Fatalf("200 content: %v", slices.Collect(maps.Keys(content)))
	}
	if s := content["text/csv"].Schema; s.Type != huma.TypeString || s.Format != "" {
		t.Fatalf("text/csv schema %s/%s, want a plain string", s.Type, s.Format)
	}
	if s := content["application/gzip"].Schema; s.Type != huma.TypeString || s.Format != "binary" {
		t.Fatalf("application/gzip schema %s/%s, want binary", s.Type, s.Format)
	}
}

type hiddenParams struct {
	Age int `query:"age" default:"-1"`
}

type SharedParams struct {
	Age int `query:"age" default:"-1"`
}

func TestEmbeddedParametersAreRead(t *testing.T) {
	_, hapi := humatest.New(t)
	r := NewRegistry(hapi, nil)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("an operation whose parameters are ignored registered")
			}
		}()
		Register(r, Op{ID: "hidden", Method: http.MethodGet, Path: "/hidden", Scope: "x:read"}, func(context.Context, *struct{ hiddenParams }) (*struct{}, error) { return nil, nil })
	}()
	Register(r, Op{ID: "shared", Method: http.MethodGet, Path: "/shared", Scope: "x:read"}, func(context.Context, *struct{ SharedParams }) (*struct{}, error) { return nil, nil })
	if p := hapi.OpenAPI().Paths["/shared"].Get.Parameters; len(p) != 1 || p[0].Name != "age" {
		t.Fatalf("parameters: %+v", p)
	}
}
