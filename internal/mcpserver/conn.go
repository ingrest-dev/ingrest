package mcpserver

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
)

type Conn struct {
	Profile  string
	Toolsets []string
}

type connKey struct{}

func withConn(ctx context.Context, c Conn) context.Context {
	return context.WithValue(ctx, connKey{}, c)
}

func connFrom(ctx context.Context) Conn {
	c, _ := ctx.Value(connKey{}).(Conn)
	return c
}

func (c Conn) compact() bool { return c.Profile == ProfileCompact }

func alwaysOn(t *tool) bool {
	return t.domain == "mcp" || t.domain == "jobs" && t.op.ReadOnly || t.def.Name == "nodes_list"
}

func (c Conn) allows(t *tool) bool {
	return len(c.Toolsets) == 0 || slices.Contains(c.Toolsets, t.domain) || alwaysOn(t)
}

func (c Conn) refusal() string {
	return "this tool is not in the toolsets of this connection (" + strings.Join(c.Toolsets, ", ") + ")"
}

var multiWordDomains = []string{"private_network"}

func toolDomain(name, tag string) string {
	for _, d := range multiWordDomains {
		if strings.HasPrefix(name, d+"_") {
			return d
		}
	}
	if i := strings.IndexByte(name, '_'); i > 0 {
		return name[:i]
	}
	return strings.ToLower(tag)
}

func (s *Server) domainList() []string {
	s.allTools()
	return s.domains
}

func (s *Server) parseConn(q url.Values) (Conn, *api.Error) {
	var c Conn
	if v, ok := q["profile"]; ok {
		if len(v) != 1 || v[0] != ProfileCompact && v[0] != ProfileFull {
			return c, api.NewError(http.StatusBadRequest, "bad_profile", "profile must be compact or full")
		}
		c.Profile = v[0]
	}
	if v, ok := q["toolsets"]; ok {
		known := s.domainList()
		for _, raw := range v {
			for name := range strings.SplitSeq(raw, ",") {
				name = strings.TrimSpace(name)
				if name == "" {
					continue
				}
				if !slices.Contains(known, name) {
					return c, api.NewError(http.StatusBadRequest, "bad_toolsets", fmt.Sprintf("unknown toolset %q; known: %s", name, strings.Join(known, ", ")))
				}
				if !slices.Contains(c.Toolsets, name) {
					c.Toolsets = append(c.Toolsets, name)
				}
			}
		}
		if len(c.Toolsets) == 0 {
			return c, api.NewError(http.StatusBadRequest, "bad_toolsets", "toolsets is empty; known: "+strings.Join(known, ", "))
		}
		slices.Sort(c.Toolsets)
	}
	return c, nil
}
