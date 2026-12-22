package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	maxOutput   = 48 << 10
	roomLeft    = 512
	replyBudget = maxOutput - 4<<10
)

func decodeJSON(raw []byte) (any, bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) != nil || dec.More() {
		return nil, false
	}
	return v, true
}

func argInt(args map[string]any, name string) int {
	if n, ok := args[name].(json.Number); ok {
		if v, err := strconv.Atoi(n.String()); err == nil && v > 0 {
			return v
		}
	}
	return 0
}

const pageDefault = 50

var shortPages = map[string]int{"listJobs": 20, "listAudit": 20, "listUpdateHistory": 20, "listCronRuns": 20, "listBackupRuns": 20}

func (t *tool) shortPage(raw []byte, args map[string]any) []byte {
	n := shortPages[t.op.ID]
	if n == 0 || args[limitArg] != nil {
		return raw
	}
	v, ok := decodeJSON(raw)
	doc, isObj := v.(map[string]any)
	items, _ := doc["items"].([]any)
	if !ok || !isObj || len(items) <= n {
		return raw
	}
	doc["items"] = items[:n]
	doc["truncated"] = map[string]any{
		"field": "items", "returned": n, "fetched": len(items),
		"hint": fmt.Sprintf("the newest %d are shown: pass limit for more, before for older ones", n),
	}
	out, err := marshal(doc)
	if err != nil {
		return raw
	}
	return out
}

func pageItems(raw []byte, args map[string]any) ([]byte, int) {
	offset, limit := argInt(args, offsetArg), argInt(args, limitArg)
	if limit == 0 {
		limit = pageDefault
	}
	v, ok := decodeJSON(raw)
	doc, isObj := v.(map[string]any)
	if !ok || !isObj {
		return raw, 0
	}
	items, ok := doc["items"].([]any)
	if !ok {
		return raw, 0
	}
	total := len(items)
	start := min(offset, total)
	end := min(start+limit, total)
	if start == 0 && end == total {
		return raw, 0
	}
	doc["items"] = items[start:end]
	if end < total {
		doc["truncated"] = map[string]any{
			"field": "items", "returned": end - start, "offset": start, "total": total,
			"next_offset": end, "hint": fmt.Sprintf("call again with offset=%d", end),
		}
	} else {
		doc["page"] = map[string]any{"offset": start, "returned": end - start, "total": total}
	}
	out, err := marshal(doc)
	if err != nil {
		return raw, 0
	}
	return out, start
}

func pageHint(t *tool, next int) string {
	switch {
	case t.paged:
		return fmt.Sprintf("call again with offset=%d", next)
	case t.known["before"]:
		return "call again with limit and before set to the last item"
	case t.known["after"]:
		return "call again with limit and after set to the last item"
	case t.known[limitArg]:
		return "call again with a smaller limit or a narrower filter"
	}
	return "narrow the request"
}

func shape(t *tool, raw []byte, offset int) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) <= maxOutput {
		return string(raw)
	}
	if v, ok := decodeJSON(raw); ok {
		if out := trimJSON(t, v, offset, len(raw)); out != "" {
			return out
		}
		return cutText(t, string(raw), true)
	}
	return cutText(t, string(raw), false)
}

func trimJSON(t *tool, v any, offset, size int) string {
	doc, isObj := v.(map[string]any)
	if !isObj {
		list, isList := v.([]any)
		if !isList {
			return ""
		}
		doc = map[string]any{"items": list}
	}
	if !fit(t, doc, offset, size, maxOutput) {
		return ""
	}
	out := string(mustJSON(doc))
	if len(out) > maxOutput {
		return ""
	}
	return out
}

func fit(t *tool, doc map[string]any, offset, size, limit int) bool {
	if key, list := largestArray(doc); key != "" && fitArray(t, doc, key, list, offset, size, limit) {
		return true
	}
	return fitString(t, doc, size, limit)
}

func largestArray(doc map[string]any) (string, []any) {
	if list, ok := doc["items"].([]any); ok {
		return "items", list
	}
	best, bestSize := "", 0
	var bestList []any
	for _, k := range slices.Sorted(maps.Keys(doc)) {
		if list, ok := doc[k].([]any); ok {
			b, _ := marshal(list)
			if len(b) > bestSize {
				best, bestSize, bestList = k, len(b), list
			}
		}
	}
	return best, bestList
}

func fitArray(t *tool, doc map[string]any, key string, list []any, offset, size, limit int) bool {
	room := limit - roomLeft - len(mustJSON(without(doc, key)))
	if room <= 0 {
		return false
	}
	used, keep := 0, 0
	for _, item := range list {
		n := len(mustJSON(item)) + 1
		if used+n > room {
			break
		}
		used += n
		keep++
	}
	if keep == len(list) {
		return false
	}
	if keep == 0 {
		item, ok := list[0].(map[string]any)
		if ok && fit(t, item, 0, size, room) {
			keep = 1
		}
	}
	next := offset + keep
	total := offset + len(list)
	if t.paged {
		for _, k := range []string{"truncated", "page"} {
			if m, ok := doc[k].(map[string]any); ok && (k == "page" || m["field"] == key) {
				if n, err := strconv.Atoi(fmt.Sprint(m["total"])); err == nil && n > total {
					total = n
				}
			}
		}
		delete(doc, "page")
	}
	doc[key] = list[:keep]
	doc["truncated"] = map[string]any{
		"field": key, "returned": keep, "offset": offset, "total": total,
		"next_offset": next, "bytes": size, "hint": pageHint(t, next),
	}
	return true
}

func fitString(t *tool, doc map[string]any, size, limit int) bool {
	best, text := "", ""
	for _, k := range slices.Sorted(maps.Keys(doc)) {
		if s, ok := doc[k].(string); ok && len(s) > len(text) {
			best, text = k, s
		}
	}
	if best == "" {
		return false
	}
	room := limit - roomLeft - len(mustJSON(without(doc, best)))
	if room <= 0 {
		return false
	}
	doc[best] = lastFitting(text, room)
	doc["truncated"] = map[string]any{"field": best, "bytes": size, "kept": "end", "hint": pageHint(t, 0)}
	return true
}

func lastFitting(s string, room int) string {
	keep := min(room, len(s))
	for keep > 0 {
		out := strings.ToValidUTF8(s[len(s)-keep:], "")
		n := len(mustJSON(out))
		if n <= room {
			return out
		}
		keep = min(keep-1, keep*room/n)
	}
	return ""
}

func without(doc map[string]any, key string) map[string]any {
	out := make(map[string]any, len(doc))
	for k, v := range doc {
		if k != key {
			out[k] = v
		}
	}
	return out
}

func mustJSON(v any) []byte {
	b, _ := marshal(v)
	return b
}

func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func cutText(t *tool, s string, head bool) string {
	marker := fmt.Sprintf("[truncated: %d of %d bytes kept; %s]", maxOutput, len(s), pageHint(t, 0))
	if head {
		return strings.ToValidUTF8(s[:maxOutput], "") + "\n" + marker
	}
	return marker + "\n" + strings.ToValidUTF8(s[len(s)-maxOutput:], "")
}
