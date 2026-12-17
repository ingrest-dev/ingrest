package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
)

type nameList struct {
	resolve bool
	also    []string
}

var nameLists = map[string]nameList{
	"sites_list":      {resolve: true, also: []string{"spec", "domains"}},
	"apps_list":       {resolve: true},
	"nodes_list":      {resolve: true},
	"containers_list": {},
}

const (
	nameHint      = "Id or name"
	nameCandidate = 10
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type nameRef struct {
	list, path string
}

func (t *tool) nameArg(arg, list, path string) {
	if !nameLists[list].resolve {
		return
	}
	if t.names == nil {
		t.names = map[string]nameRef{}
	}
	t.names[arg] = nameRef{list: list, path: path}
}

func (s *Server) resolveNames(ctx context.Context, t *tool, p *auth.Principal, args map[string]any) error {
	keys := slices.Sorted(maps.Keys(t.names))
	if i := slices.Index(keys, nodeArg); i > 0 {
		keys = append([]string{nodeArg}, slices.Delete(keys, i, i+1)...)
	}
	for _, arg := range keys {
		v, ok := args[arg].(string)
		if !ok || v == "" || uuidRe.MatchString(v) || arg == nodeArg && v == "local" {
			continue
		}
		ref := t.names[arg]
		var out []byte
		if arg == nodeArg {
			out = s.nodeItems(ctx)
		} else if status, raw, err := s.exec.Execute(ctx, p, api.Call{Method: http.MethodGet, Target: ref.path, Node: argNode(args)}); err == nil && status < http.StatusBadRequest {
			out = raw
		}
		id, msg := pickByName(out, v, ref.list)
		if msg != "" {
			return fmt.Errorf("%s %s", arg, msg)
		}
		if id != "" {
			args[arg] = id
		}
	}
	return nil
}

func (s *Server) nodeItems(ctx context.Context) []byte {
	if s.deps.Store == nil {
		return nil
	}
	rows, err := s.deps.Store.Q.ListNodes(ctx)
	if err != nil {
		return nil
	}
	items := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		items = append(items, map[string]any{"id": r.ID, "name": r.Name})
	}
	return mustJSON(map[string]any{"items": items})
}

func pickByName(out []byte, v, list string) (string, string) {
	also := nameLists[list].also
	var doc struct {
		Items []map[string]any `json:"items"`
	}
	if json.Unmarshal(out, &doc) != nil || doc.Items == nil {
		return "", ""
	}
	type hit struct{ id, name string }
	var hits []hit
	var names []string
	for _, it := range doc.Items {
		id, _ := it["id"].(string)
		name, _ := it["name"].(string)
		if id == v {
			return "", ""
		}
		names = append(names, name)
		if name == v || slices.Contains(stringsAt(it, also), v) {
			hits = append(hits, hit{id, name})
		}
	}
	switch len(hits) {
	case 0:
		if len(names) > nameCandidate {
			names = append(names[:nameCandidate], fmt.Sprintf("+%d more", len(names)-nameCandidate))
		}
		if len(names) == 0 {
			names = []string{"none"}
		}
		return "", fmt.Sprintf("%q is no id or name; names: %s; %s shows them", v, strings.Join(names, ", "), list)
	case 1:
		return hits[0].id, ""
	}
	parts := make([]string, 0, len(hits))
	for _, h := range hits {
		parts = append(parts, fmt.Sprintf("%s (%s)", h.name, h.id))
	}
	return "", fmt.Sprintf("%q matches %d: %s; pass the id", v, len(hits), strings.Join(parts, ", "))
}

func stringsAt(it map[string]any, path []string) []string {
	if len(path) == 0 {
		return nil
	}
	var cur any = it
	for _, k := range path {
		m, _ := cur.(map[string]any)
		cur = m[k]
	}
	list, _ := cur.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
