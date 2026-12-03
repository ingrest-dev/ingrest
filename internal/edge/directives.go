package edge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sort"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/nginxconf"
)

type directiveForm struct {
	Contexts []nginxconf.Context `json:"contexts"`
	Usage    string              `json:"usage"`
	Block    bool                `json:"block,omitempty"`
}

type directiveItem struct {
	Name  string          `json:"name"`
	Forms []directiveForm `json:"forms"`
}

type directivesOut struct {
	Body struct {
		Source string          `json:"source" doc:"Fingerprint of the pinned web server sources the table was generated from"`
		Items  []directiveItem `json:"items"`
	}
}

type configCheckIn struct {
	Body struct {
		Text    string `json:"text" maxLength:"262144"`
		Context string `json:"context" enum:"main,http,server,location,stream,stream_server" doc:"Block the text is placed in"`
	}
}

type ConfigIssue struct {
	Line      int    `json:"line"`
	Col       int    `json:"col"`
	Directive string `json:"directive,omitempty"`
	Message   string `json:"message"`
	Severity  string `json:"severity,omitempty" enum:"warning" doc:"Set for issues that do not stop the configuration from being saved"`
}

type configCheckOut struct {
	Body struct {
		Issues []ConfigIssue `json:"issues"`
	}
}

func CheckConfig(text string, ctx nginxconf.Context) []ConfigIssue {
	f, err := nginxconf.ParseString(text)
	if err != nil {
		var se *nginxconf.SyntaxError
		if errors.As(err, &se) {
			return []ConfigIssue{{Line: se.Line, Col: se.Col, Message: se.Msg}}
		}
		return []ConfigIssue{{Line: 1, Col: 1, Message: err.Error()}}
	}
	out := []ConfigIssue{}
	for _, i := range nginxconf.Validate(f, ctx, nginxconf.Current()) {
		out = append(out, ConfigIssue{Line: i.Line, Col: i.Col, Directive: i.Directive, Message: i.Msg})
	}
	return out
}

func SocketIssues(text, dir string) []ConfigIssue {
	out := []ConfigIssue{}
	f, err := nginxconf.ParseString(text)
	if err != nil {
		return out
	}
	for _, s := range nginxconf.UnixSockets(f) {
		if filepath.Dir(s.Path) == dir {
			continue
		}
		out = append(out, ConfigIssue{
			Line: s.Line, Col: s.Col, Directive: s.Directive, Severity: "warning",
			Message: fmt.Sprintf("the web server runs in a container and cannot see %s: create the socket in %s, the panel gives the workers access to it", s.Path, dir),
		})
	}
	return out
}

func registerDirectives(r *api.Registry, tag, sockets string) {
	api.Register(r, api.Op{
		ID: "listWebServerDirectives", Method: http.MethodGet, Path: "/webserver/directives", Tag: tag, Scope: "webserver:read", ReadOnly: true,
		Summary: "Configuration directives the web server build understands",
	}, func(_ context.Context, _ *empty) (*directivesOut, error) {
		t := nginxconf.Current()
		out := &directivesOut{}
		out.Body.Source = t.Source
		for name, forms := range t.Directives {
			item := directiveItem{Name: name}
			for _, f := range forms {
				item.Forms = append(item.Forms, directiveForm{Contexts: f.Contexts, Usage: f.Usage(), Block: f.Block})
			}
			out.Body.Items = append(out.Body.Items, item)
		}
		sort.Slice(out.Body.Items, func(i, j int) bool { return out.Body.Items[i].Name < out.Body.Items[j].Name })
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "checkWebServerConfig", Method: http.MethodPost, Path: "/webserver/config/check", Tag: tag, Scope: "webserver:read", ReadOnly: true, NoAudit: true,
		Summary:     "Check configuration text against the directive table",
		Description: "Syntax, unknown directives, contexts and argument counts. The full test still runs on apply.",
	}, func(_ context.Context, in *configCheckIn) (*configCheckOut, error) {
		out := &configCheckOut{}
		out.Body.Issues = append(CheckConfig(in.Body.Text, nginxconf.Context(in.Body.Context)), SocketIssues(in.Body.Text, sockets)...)
		return out, nil
	})
}
