package mcpserver

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
)

const (
	compactMin   = 8 << 10
	compactOpMin = 2 << 10
	compactGain  = 80
	longText     = 512
	keepText     = 160
	detailArg    = "detail"
	detailFull   = "full"
	commonSuffix = "_common"
	countSuffix  = "_count"
)

var textCompactors = map[string]func(text string) map[string]any{
	"getContainerLogs": compactTextLogs,
}

var wholeWith = map[string]string{"searchLogs": "after"}

var compactors = map[string]func(doc map[string]any){
	"listVulnAdvisories":       compactAdvisories,
	"searchLogs":               compactLogs,
	"listContainers":           compactContainers,
	"listContainerEvents":      compactEvents,
	"listLibraryApps":          compactLibraryApps,
	"getAlerts":                compactAlerts,
	"listAlertChannelServices": compactChannelServices,
	"listNodes":                compactNodes,
}

func (t *tool) compacts() bool {
	return t.op.Method == http.MethodGet && (t.paged && t.list || compactors[t.op.ID] != nil || textCompactors[t.op.ID] != nil)
}

func (t *tool) compactFrom() int {
	if compactors[t.op.ID] != nil || textCompactors[t.op.ID] != nil {
		return compactOpMin
	}
	return compactMin
}

func (t *tool) compactReply(raw []byte, args map[string]any) []byte {
	if !t.compacts() || len(raw) <= t.compactFrom() {
		return raw
	}
	if d, _ := args[detailArg].(string); d == detailFull {
		return raw
	}
	if arg := wholeWith[t.op.ID]; arg != "" && args[arg] != nil && args[arg] != "" {
		return raw
	}
	if fn := textCompactors[t.op.ID]; fn != nil {
		return t.noted(raw, fn(string(raw)))
	}
	v, ok := decodeJSON(raw)
	doc, isObj := v.(map[string]any)
	if !ok || !isObj {
		return raw
	}
	if fn := compactors[t.op.ID]; fn != nil {
		fn(doc)
	} else if t.paged {
		cutLongText(doc)
	}
	for k, val := range doc {
		if list, ok := val.([]any); ok {
			doc[k] = compactList(list)
		}
	}
	return t.noted(raw, doc)
}

func (t *tool) noted(raw []byte, doc map[string]any) []byte {
	out, err := marshal(doc)
	if err != nil || len(out)*100 > len(raw)*compactGain {
		return raw
	}
	note := map[string]any{"bytes": len(out), "full_bytes": len(raw), "full": "call again with detail=full"}
	if t.item != "" {
		note["item"] = t.item
	}
	doc["compact"] = note
	if out, err = marshal(doc); err != nil {
		return raw
	}
	return out
}

func compactList(list []any) []any {
	for i, item := range list {
		if m, ok := item.(map[string]any); ok {
			list[i] = compactItem(m)
		}
	}
	return list
}

func compactItem(m map[string]any) map[string]any {
	added := map[string]any{}
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			delete(m, k)
		case string:
			if x == "" {
				delete(m, k)
			}
		case map[string]any:
			if len(compactItem(x)) == 0 {
				delete(m, k)
			}
		case []any:
			if len(x) == 0 {
				delete(m, k)
				continue
			}
			list := compactList(x)
			m[k] = list
			common, allEmpty := hoist(list)
			if common == nil {
				continue
			}
			added[k+commonSuffix] = common
			if allEmpty {
				delete(m, k)
				added[k+countSuffix] = len(list)
			}
		}
	}
	maps.Copy(m, added)
	return m
}

func hoist(list []any) (map[string]any, bool) {
	if len(list) < 2 {
		return nil, false
	}
	rows := make([]map[string]any, len(list))
	for i, item := range list {
		r, ok := item.(map[string]any)
		if !ok {
			return nil, false
		}
		rows[i] = r
	}
	common := map[string]any{}
	for k, v := range rows[0] {
		enc := string(mustJSON(v))
		if !slices.ContainsFunc(rows[1:], func(r map[string]any) bool {
			w, ok := r[k]
			return !ok || string(mustJSON(w)) != enc
		}) {
			common[k] = v
		}
	}
	if len(common) == 0 {
		return nil, false
	}
	for _, r := range rows {
		for k := range common {
			delete(r, k)
		}
	}
	return common, !slices.ContainsFunc(rows, func(r map[string]any) bool { return len(r) > 0 })
}

func cutLongText(doc map[string]any) {
	items, _ := doc["items"].([]any)
	for _, item := range items {
		cutStrings(item)
	}
}

func cutStrings(v any) any {
	switch x := v.(type) {
	case string:
		if len(x) > longText {
			return shortText(x)
		}
	case map[string]any:
		for k, item := range x {
			x[k] = cutStrings(item)
		}
	case []any:
		for i, item := range x {
			x[i] = cutStrings(item)
		}
	}
	return v
}

func shortText(s string) string {
	head, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	if len(head) > keepText {
		head = strings.ToValidUTF8(head[:keepText], "")
	}
	return fmt.Sprintf("%s… [+%.1f KB]", head, float64(len(s)-len(head))/1024)
}

func itemTools(tools []*tool) {
	gets := map[string]*tool{}
	for _, t := range tools {
		if t.op.Method == http.MethodGet && strings.HasSuffix(t.op.Path, "}") {
			gets[t.op.Path[:strings.LastIndexByte(t.op.Path, '/')]] = t
		}
	}
	for _, t := range tools {
		if !t.compacts() {
			continue
		}
		if g := gets[t.op.Path]; g != nil {
			p := g.op.Path[strings.LastIndexByte(g.op.Path, '{')+1 : len(g.op.Path)-1]
			t.item = fmt.Sprintf("%s %s=<%s>", g.def.Name, p, p)
		}
	}
}
