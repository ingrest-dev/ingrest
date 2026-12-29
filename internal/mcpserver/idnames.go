package mcpserver

import (
	"cmp"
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
	"sites_list":              {resolve: true, also: []string{"spec", "domains"}},
	"apps_list":               {resolve: true},
	"nodes_list":              {resolve: true},
	"postgres_list_instances": {resolve: true},
	"stacks_list":             {resolve: true},
	"cron_list":               {resolve: true},
	"certs_list":              {resolve: true, also: []string{"spec", "domains"}},
	"processes_list":          {resolve: true},
	"library_list_installs":   {resolve: true},
	"registries_list":         {resolve: true},
	"dns_list_credentials":    {resolve: true},
	"terminal_list_users":     {resolve: true},
	"backups_get":             {resolve: true},
	"containers_list":         {},
}

const (
	nodesScope    = "nodes:read"
	nameHint      = "Id or name"
	nameCandidate = 10
)

var uuidRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type nameRef struct {
	list, path, node, items string
}

type argName struct {
	list, node, items string
}

var sharedLists = map[string]struct{ path, items string }{
	"/backups/sets":     {"/backups", "sets"},
	"/backups/storages": {"/backups", "storages"},
}

var (
	backupStorage  = argName{list: "backups_get", items: "storages"}
	backupStorages = map[string]argName{"storage": backupStorage}
	backupSpec     = map[string]argName{"spec.storages[]": backupStorage, "spec.sources[].instance": {list: "postgres_list_instances"}}
)

var argNameFields = map[string]map[string]argName{
	"listBackupSnapshots":       backupStorages,
	"getBackupSnapshotContents": backupStorages,
	"downloadBackupItem":        backupStorages,
	"listBackupSnapshotFiles":   backupStorages,
	"restoreBackup":             backupStorages,
	"planBackupRestore":         backupStorages,
	"stageSetPanelRestore":      backupStorages,
	"setPgPitr":                 backupStorages,
	"createBackupSet":           backupSpec,
	"updateBackupSet":           backupSpec,
	"addPgReplication": {
		"primary_node": {list: "nodes_list"}, "replica_node": {list: "nodes_list"},
		"primary_instance": {list: "postgres_list_instances", node: "primary_node"},
	},
	"removePgReplication": {
		"primary_node": {list: "nodes_list"}, "replica_node": {list: "nodes_list"},
		"primary_instance": {list: "postgres_list_instances", node: "primary_node"},
		"replica_instance": {list: "postgres_list_instances", node: "replica_node"},
	},
	"resyncPgReplication": {
		"primary_node": {list: "nodes_list"}, "replica_node": {list: "nodes_list"},
		"primary_instance": {list: "postgres_list_instances", node: "primary_node"},
		"replica_instance": {list: "postgres_list_instances", node: "replica_node"},
	},
	"promotePgReplication": {
		"primary_node": {list: "nodes_list"}, "replica_node": {list: "nodes_list"},
		"replica_instance": {list: "postgres_list_instances", node: "replica_node"},
	},
	"installLibraryApp":  {"postgres": {list: "postgres_list_instances"}},
	"planLibraryInstall": {"postgres": {list: "postgres_list_instances"}},
	"updatePanelAccess":  {"certificate": {list: "certs_list"}},
}

func (t *tool) nameArg(arg, list, path string) {
	if _, ok := nameLists[list]; !ok {
		return
	}
	if t.names == nil {
		t.names = map[string]nameRef{}
	}
	t.names[arg] = nameRef{list: list, path: path}
}

func (t *tool) argNames(props map[string]any, lists map[string]string) {
	for _, key := range slices.Sorted(maps.Keys(argNameFields[t.op.ID])) {
		an := argNameFields[t.op.ID][key]
		top, _, nested := strings.Cut(strings.TrimSuffix(key, "[]"), ".")
		nested = nested || strings.HasSuffix(key, "[]")
		if !t.fields[top] && !slices.ContainsFunc(t.params, func(p param) bool { return p.name == top }) {
			continue
		}
		path := "/nodes"
		if an.list != "nodes_list" {
			path = ""
			for p, ln := range lists {
				if ln == an.list {
					path = p
				}
			}
			if path == "" {
				continue
			}
		}
		t.nameArg(key, an.list, path)
		ref := t.names[key]
		ref.node, ref.items = an.node, an.items
		t.names[key] = ref
		if nested {
			t.nestedNames = append(t.nestedNames, key)
			continue
		}
		if m, ok := props[key].(map[string]any); ok {
			delete(m, "format")
		}
		describeParam(props[key], nameHint+". From "+an.list)
	}
}

func (r nameRef) nodes() bool { return r.list == "nodes_list" }

func (s *Server) resolveNames(ctx context.Context, t *tool, p *auth.Principal, args map[string]any) error {
	keys := slices.SortedFunc(maps.Keys(t.names), func(a, b string) int {
		if na, nb := t.names[a].nodes(), t.names[b].nodes(); na != nb {
			if na {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	for _, arg := range keys {
		ref := t.names[arg]
		if !nameLists[ref.list].resolve {
			continue
		}
		var out []byte
		fetched := false
		for _, lf := range nameLeaves(args, arg) {
			v := lf.value
			if v == "" || uuidRe.MatchString(v) || ref.nodes() && v == "local" {
				continue
			}
			if !fetched {
				fetched = true
				var err error
				if out, err = s.nameSource(ctx, ref, p, args, arg, v); err != nil {
					return err
				}
			}
			if out == nil {
				break
			}
			id, msg := pickByName(out, v, ref.list, ref.items)
			if msg != "" {
				if far := s.elsewhere(ctx, t, p, args); far != "" && ref.node == "" && !ref.nodes() {
					msg += "; " + far
				}
				return fmt.Errorf("%s %s", arg, msg)
			}
			if id != "" {
				lf.set(id)
			}
		}
	}
	return nil
}

func (s *Server) nameSource(ctx context.Context, ref nameRef, p *auth.Principal, args map[string]any, arg, v string) ([]byte, error) {
	if ref.nodes() {
		if !p.Allows(nodesScope) {
			return nil, nil
		}
		return s.nodeItems(ctx), nil
	}
	node := argNode(args)
	if ref.node != "" {
		if node, _ = args[ref.node].(string); node == "" {
			return nil, fmt.Errorf("%s %q: a name needs %s too, else pass the id", arg, v, ref.node)
		}
	}
	status, raw, err := s.exec.Execute(ctx, p, api.Call{Method: http.MethodGet, Target: ref.path, Node: node})
	switch {
	case status == http.StatusForbidden:
		return nil, fmt.Errorf("%s %q: names come from %s, which this caller cannot read; pass the id", arg, v, ref.list)
	case err != nil || status >= http.StatusBadRequest:
		return nil, fmt.Errorf("%s %q: names come from %s, which failed (%s); pass the id", arg, v, ref.list, listFailure(status, err))
	}
	return raw, nil
}

type nameLeaf struct {
	value string
	set   func(string)
}

func nameLeaves(args map[string]any, key string) []nameLeaf {
	var out []nameLeaf
	var walk func(cur map[string]any, segs []string)
	walk = func(cur map[string]any, segs []string) {
		name, many := strings.CutSuffix(segs[0], "[]")
		last := len(segs) == 1
		switch v := cur[name].(type) {
		case string:
			if last && !many {
				out = append(out, nameLeaf{v, func(id string) { cur[name] = id }})
			}
		case map[string]any:
			if !last && !many {
				walk(v, segs[1:])
			}
		case []any:
			if !many {
				return
			}
			for i, x := range v {
				switch e := x.(type) {
				case string:
					if last {
						out = append(out, nameLeaf{e, func(id string) { v[i] = id }})
					}
				case map[string]any:
					if !last {
						walk(e, segs[1:])
					}
				}
			}
		}
	}
	walk(args, strings.Split(key, "."))
	return out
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

func listFailure(status int, err error) string {
	if err != nil {
		return err.Error()
	}
	return fmt.Sprintf("status %d", status)
}

func listItems(out []byte, key string) []map[string]any {
	var doc map[string]json.RawMessage
	if json.Unmarshal(out, &doc) != nil {
		return nil
	}
	var items []map[string]any
	if json.Unmarshal(doc[cmp.Or(key, "items")], &items) != nil {
		return nil
	}
	return items
}

func pickByName(out []byte, v, list, key string) (string, string) {
	also := nameLists[list].also
	var doc struct{ Items []map[string]any }
	if doc.Items = listItems(out, key); doc.Items == nil {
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

func (s *Server) notFoundHint(ctx context.Context, t *tool, p *auth.Principal, args map[string]any, out []byte) []byte {
	var doc map[string]any
	if json.Unmarshal(out, &doc) != nil {
		return out
	}
	for _, arg := range slices.Sorted(maps.Keys(t.names)) {
		v, ok := args[arg].(string)
		if !ok || v == "" || uuidRe.MatchString(v) || arg == nodeArg {
			continue
		}
		ref := t.names[arg]
		status, raw, err := s.exec.Execute(ctx, p, api.Call{Method: http.MethodGet, Target: ref.path, Node: argNode(args)})
		if err != nil || status >= http.StatusBadRequest {
			continue
		}
		if hint := similarNames(raw, v, ref.items); hint != "" {
			doc["hint"] = fmt.Sprintf("%s %q is not there; %s; %s shows them", arg, v, hint, ref.list)
			return mustJSON(doc)
		}
	}
	if far := s.elsewhere(ctx, t, p, args); far != "" {
		doc["hint"] = "not found: " + far
		return mustJSON(doc)
	}
	return out
}

func similarNames(raw []byte, v, key string) string {
	var list struct{ Items []map[string]any }
	if list.Items = listItems(raw, key); list.Items == nil {
		return ""
	}
	low := strings.ToLower(v)
	var near, all []string
	for _, it := range list.Items {
		name, _ := it["name"].(string)
		id, _ := it["id"].(string)
		if name == "" {
			continue
		}
		all = append(all, name)
		if l := strings.ToLower(name); strings.Contains(l, low) || strings.Contains(low, l) {
			near = append(near, fmt.Sprintf("%s (%s)", name, cut(id, 13)))
		}
	}
	switch {
	case len(near) > 0:
		return "names that contain it: " + strings.Join(near[:min(len(near), nameCandidate)], ", ")
	case len(all) > 0:
		if len(all) > nameCandidate {
			all = append(all[:nameCandidate], fmt.Sprintf("+%d more", len(all)-nameCandidate))
		}
		return "names: " + strings.Join(all, ", ")
	}
	return ""
}
