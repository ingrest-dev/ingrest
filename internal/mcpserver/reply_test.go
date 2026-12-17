package mcpserver

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
)

func thingRows(n int, note string) []map[string]any {
	rows := make([]map[string]any, n)
	for i := range rows {
		rows[i] = map[string]any{
			"id": fmt.Sprintf("t%03d", i), "name": fmt.Sprintf("thing-%d", i), "enabled": i%2 == 0, "count": 0, "empty": "", "none": nil,
			"tags": []any{}, "note": note,
			"parts": []any{
				map[string]any{"host": "srv-1", "kind": "host", "pkg": fmt.Sprintf("a-%d", i), "status": "open"},
				map[string]any{"host": "srv-1", "kind": "host", "pkg": fmt.Sprintf("b-%d", i), "status": "open"},
			},
		}
	}
	return rows
}

func replyOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestCompactReplyListThings(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := fullPrincipal()
	long := strings.Repeat("A kernel commit text that nobody needs in a list. ", 20)

	exec.reply = replyOf(t, map[string]any{"items": thingRows(3, long)})
	if out, _ := call(t, s, p, "listThings", nil); out != exec.reply {
		t.Fatalf("a small reply changed:\n%s", out)
	}

	exec.reply = replyOf(t, map[string]any{"items": thingRows(40, long)})
	out, isErr := call(t, s, p, "listThings", nil)
	if isErr {
		t.Fatal(out)
	}
	var doc struct {
		Items   []map[string]any `json:"items"`
		Compact map[string]any   `json:"compact"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Compact == nil || doc.Compact["item"] != "getThing id=<id>" || len(out)*2 > len(exec.reply) {
		t.Fatalf("compact note %v, %d of %d bytes", doc.Compact, len(out), len(exec.reply))
	}
	if len(doc.Items) != 40 {
		t.Fatalf("%d items, want 40", len(doc.Items))
	}
	for i, it := range doc.Items {
		for _, k := range []string{"empty", "none", "tags"} {
			if _, ok := it[k]; ok {
				t.Fatalf("item %d keeps empty %s", i, k)
			}
		}
		if it["enabled"] != (i%2 == 0) || it["count"] != float64(0) {
			t.Fatalf("item %d lost false or 0: %v", i, it)
		}
		note, _ := it["note"].(string)
		if !strings.HasSuffix(note, "KB]") || len(note) > keepText+40 {
			t.Fatalf("item %d note %q", i, note)
		}
		common, _ := it["parts_common"].(map[string]any)
		parts, _ := it["parts"].([]any)
		if len(parts) != 2 || !reflect.DeepEqual(common, map[string]any{"host": "srv-1", "kind": "host", "status": "open"}) {
			t.Fatalf("item %d parts %v common %v", i, parts, common)
		}
		for j, part := range parts {
			row := map[string]any{}
			for k, v := range common {
				row[k] = v
			}
			for k, v := range part.(map[string]any) {
				row[k] = v
			}
			want := thingRows(40, long)[i]["parts"].([]any)[j]
			if !reflect.DeepEqual(row, want) {
				t.Fatalf("item %d part %d expands to %v, want %v", i, j, row, want)
			}
		}
	}

	full, _ := call(t, s, p, "listThings", map[string]any{"detail": "full"})
	if strings.Contains(full, `"compact"`) || !strings.Contains(full, long) {
		t.Fatal("detail=full must return every field")
	}

	exec.status = http.StatusConflict
	if out, _ := call(t, s, p, "listThings", nil); strings.Contains(out, `"compact"`) {
		t.Fatal("an error reply was compacted")
	}
}

func TestCompactReplyNeverWorse(t *testing.T) {
	s, exec, _ := newTestServer(t)
	rows := make([]map[string]any, 40)
	for i := range rows {
		rows[i] = map[string]any{"id": fmt.Sprintf("t%03d", i), "a": strings.Repeat(fmt.Sprint(i), 120), "b": i, "c": i%3 == 0}
	}
	exec.reply = replyOf(t, map[string]any{"items": rows})
	if out, _ := call(t, s, fullPrincipal(), "listThings", nil); out != exec.reply {
		t.Fatalf("a reply that cannot shrink must stay as it is:\n%.300s", out)
	}
}

func TestCompactReplyRecordsAndWritesStay(t *testing.T) {
	s, exec, _ := newTestServer(t)
	p := fullPrincipal()
	big := map[string]any{"id": "a", "content": strings.Repeat("line of a file\n", 1000), "empty": "", "list": []any{}}
	exec.reply = replyOf(t, big)
	if out, _ := call(t, s, p, "getThing", map[string]any{"id": "a"}); out != exec.reply {
		t.Fatal("a single record was compacted")
	}
	exec.reply = replyOf(t, map[string]any{"items": thingRows(40, strings.Repeat("x", 600))})
	if out, _ := call(t, s, p, "makeThing", nil); out != exec.reply {
		t.Fatal("a write reply was compacted")
	}
}

func compactWith(t *testing.T, id string, v any) map[string]any {
	t.Helper()
	tl := &tool{op: &api.Op{ID: id, Method: http.MethodGet}}
	raw := []byte(replyOf(t, v))
	out := tl.compactReply(raw, map[string]any{})
	if string(out) == string(raw) {
		t.Fatalf("%s: reply of %d bytes was not compacted", id, len(raw))
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func advisory(id string, pkgs int) map[string]any {
	var affected []any
	for i := range pkgs {
		affected = append(affected, map[string]any{
			"class": "os-pkgs", "dev": false, "direct": false, "ecosystem": "debian", "finding_id": fmt.Sprintf("f-%s-%d", id, i),
			"first_seen": "2026-12-02T19:40:18Z", "fixed_version": "6.12.117-1", "last_seen": "2026-12-13T19:29:04Z",
			"pkg": fmt.Sprintf("linux-headers-6.12.1%02d+deb13-amd64", i), "role": "runtime", "sites": []any{}, "status": "open",
			"target_id": "tg-1", "target_kind": "host", "target_name": "srv-1", "version": fmt.Sprintf("6.12.1%02d-1", i),
		})
	}
	affected = append(affected, map[string]any{
		"class": "os-pkgs", "ecosystem": "alpine", "pkg": "openssl", "version": "3.5.1-r0", "status": "ignored",
		"target_kind": "container", "target_name": "web-1", "fixed_version": "",
	})
	return map[string]any{
		"id": id, "severity": "critical", "cvss": 9.8, "cvss_vector": "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H", "source": "trivy", "title": "kernel: out-of-bounds write in nfsd",
		"description": strings.Repeat("In the Linux kernel, the following vulnerability has been resolved. ", 30),
		"url":         "https://avd.example.test/" + id, "first_seen": "2026-12-02T19:40:18Z", "fixable": true, "runtime": false,
		"intel": map[string]any{"kev": true, "epss": 0.12, "epss_percentile": 0.9}, "affected": affected,
	}
}

func TestCompactAdvisories(t *testing.T) {
	var items []any
	for i := range 6 {
		items = append(items, advisory(fmt.Sprintf("CVE-2026-%04d", i), 9))
	}
	doc := compactWith(t, "listVulnAdvisories", map[string]any{"items": items})
	rows := doc["items"].([]any)
	a := rows[0].(map[string]any)
	for _, k := range []string{"description", "affected", "intel", "url"} {
		if _, ok := a[k]; ok {
			t.Fatalf("row keeps %s", k)
		}
	}
	if a["cvss_vector"] != "CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H" {
		t.Fatalf("row drops the CVSS vector: %v", a)
	}
	if a["id"] != "CVE-2026-0000" || a["severity"] != "critical" || a["kev"] != true || a["epss"] != 0.12 || a["fixable"] != true || a["full_kb"] == nil {
		t.Fatalf("row %v", a)
	}
	targets := a["targets"].([]any)
	want := []any{
		"srv-1 (host): 9 pkgs: linux-headers-6.12.100+deb13-amd64, linux-headers-6.12.101+deb13-amd64, … 6.12.100-1…6.12.108-1 → 6.12.117-1",
		"web-1 (container): openssl 3.5.1-r0 → no fix (open 0, fixed 0, ignored 1)",
	}
	if !reflect.DeepEqual(targets, want) {
		t.Fatalf("targets\n%q\nwant\n%q", targets, want)
	}
}

func TestTargetLinesMergeEqualTargets(t *testing.T) {
	row := func(name, version string) any {
		return map[string]any{"target_kind": "container", "target_name": name, "pkg": "openssl", "version": version, "fixed_version": "3.5.4-r0", "status": "open"}
	}
	var affected []any
	for i := range 5 {
		affected = append(affected, row(fmt.Sprintf("shop-%d", i+1), "3.5.1-r0"))
	}
	affected = append(affected, row("admin", "3.5.2-r0"), row("api-1", "3.5.2-r0"), row("api-2", "3.5.2-r0"))
	affected = append(affected, map[string]any{"target_kind": "image", "target_name": "shop:old", "pkg": "openssl", "version": "3.5.1-r0", "fixed_version": "3.5.4-r0", "status": "open"})
	want := []string{
		"5 containers: shop-1, shop-2, …: openssl 3.5.1-r0 → 3.5.4-r0",
		"admin, api-1, api-2 (container): openssl 3.5.2-r0 → 3.5.4-r0",
		"shop:old (image): openssl 3.5.1-r0 → 3.5.4-r0",
	}
	if got := targetLines(affected); !reflect.DeepEqual(got, want) {
		t.Fatalf("targets\n%q\nwant\n%q", got, want)
	}
}

func TestCompactLogs(t *testing.T) {
	var lines []any
	for i := range 1500 {
		lines = append(lines, map[string]any{
			"id": fmt.Sprintf("n%d", i), "t": fmt.Sprintf("2026-12-13T21:%02d:%02d.123456789Z", i/60%60, i%60), "source": "container", "who": "chatter",
			"level": "info", "msg": fmt.Sprintf("request served id=%d in %dms from 10.0.%d.%d", i, i%97, i%7, i%250),
		})
		if i == 900 {
			lines = append(lines, map[string]any{
				"id": "needle", "t": "2026-12-13T21:15:00.000000001Z", "source": "container", "who": "chatter", "level": "error",
				"msg": "payment backend refused the charge: code ZX-4821",
			})
		}
	}
	var hist []any
	for i := range 60 {
		hist = append(hist, map[string]any{"t": fmt.Sprintf("b%d", i), "error": i / 59, "warn": 0, "info": 25})
	}
	reply := map[string]any{
		"lines": lines, "matched": len(lines), "histogram": hist, "backend": "local",
		"sources": []any{map[string]any{"source": "container", "count": len(lines)}, map[string]any{"source": "web", "count": 0}},
	}
	doc := compactWith(t, "searchLogs", reply)
	again := compactWith(t, "searchLogs", reply)
	if !reflect.DeepEqual(doc, again) {
		t.Fatal("log patterns must not depend on map order")
	}
	pats := doc["patterns"].([]any)
	if len(pats) != 2 {
		t.Fatalf("%d patterns, want the noise and the needle: %v", len(pats), pats)
	}
	needle := pats[0].(map[string]any)
	ex := needle["example"].(map[string]any)
	if needle["level"] != "error" || needle["count"] != float64(1) || ex["id"] != "needle" || ex["t"] != "2026-12-13T21:15:00.000000001Z" ||
		!strings.Contains(ex["msg"].(string), "ZX-4821") {
		t.Fatalf("needle %v", needle)
	}
	if noise := pats[1].(map[string]any); noise["count"] != float64(1500) || noise["pattern"] != "request served id=<n> in <n>ms from <ip>" {
		t.Fatalf("noise %v", noise)
	}
	if got := doc["lines"].([]any); len(got) != logTail {
		t.Fatalf("%d raw lines, want %d", len(got), logTail)
	}
	h := doc["histogram"].(map[string]any)
	if lv := h["levels"].(map[string]any); lv["error"] != float64(1) || lv["info"] != float64(1500) {
		t.Fatalf("histogram %v", h)
	}
	if src := doc["sources"].([]any); len(src) != 1 {
		t.Fatalf("zero sources stay: %v", src)
	}
}

func TestLogPatternMasks(t *testing.T) {
	for in, want := range map[string]string{
		"at 2026-12-13T21:49:01.044969Z took 12.5s":            "at <time> took <n>s",
		"conn 01a27163-8879-7368-ae69-42bad77ecd71 closed":     "conn <uuid> closed",
		"dial tcp 95.215.56.125:443: timeout":                  "dial tcp <ip>: timeout",
		"bootstrap 2604:a880:800:10::7fe:f001 failed":          "bootstrap <ip> failed",
		"container e4cdde42b88c90a61af626455113ecf3 restarted": "container <hex> restarted",
		"tick 21:49:01": "tick <n>:<n>:<n>",
	} {
		if got := logPattern(in); got != want {
			t.Errorf("%q → %q, want %q", in, got, want)
		}
	}
}

func TestCompactContainers(t *testing.T) {
	var items []any
	for i := range 30 {
		items = append(items, map[string]any{
			"id": fmt.Sprintf("%064d", i), "name": fmt.Sprintf("app-%d", i), "image": "ghcr.io/x/app@sha256:abc", "image_id": "sha256:abc",
			"state": "running", "exit_code": 0, "restart_count": 0, "recent_dies": 0, "restart_loop": false,
			"created_at": "2026-12-12T04:01:23.636175933Z", "networks": []any{map[string]any{"name": "n1", "ip": "172.18.0.2", "aliases": []any{"app"}}},
			"ports": []any{}, "sites": []any{},
		})
	}
	items[3].(map[string]any)["restart_loop"] = true
	items[3].(map[string]any)["restart_count"] = 7
	items[4].(map[string]any)["ports"] = []any{
		map[string]any{"ip": "127.0.0.1", "private": 5432, "protocol": "tcp", "public": 5433},
		map[string]any{"private": 80},
		map[string]any{"ip": "::", "private": 53, "protocol": "udp", "public": 53},
	}
	items[4].(map[string]any)["image"] = "postgres:18"
	items[4].(map[string]any)["image_id"] = "sha256:" + strings.Repeat("ab", 32)
	items[4].(map[string]any)["networks"] = []any{map[string]any{"name": "n1", "ip": "172.18.0.9"}, map[string]any{"name": "pg"}}
	doc := compactWith(t, "listContainers", map[string]any{"items": items, "warnings": []any{}})
	c4 := doc["items"].([]any)[4].(map[string]any)
	if !reflect.DeepEqual(c4["ports"], []any{"127.0.0.1:5433->5432/tcp", "80", ":::53->53/udp"}) ||
		c4["image_id"] != "sha256:"+strings.Repeat("ab", 32) || !reflect.DeepEqual(c4["networks"], []any{"n1 172.18.0.9", "pg"}) {
		t.Fatalf("container 4 %v", c4)
	}
	c0 := doc["items"].([]any)[0].(map[string]any)
	for _, k := range []string{"image_id", "exit_code", "restart_count", "restart_loop", "recent_dies", "ports", "sites"} {
		if _, ok := c0[k]; ok {
			t.Fatalf("container keeps %s: %v", k, c0)
		}
	}
	if c0["created_at"] != "2026-12-12T04:01:23Z" || !strings.Contains(replyOf(t, doc), `"n1 172.18.0.2"`) || strings.Contains(replyOf(t, doc), "aliases") {
		t.Fatalf("container %v", c0)
	}
	if c3 := doc["items"].([]any)[3].(map[string]any); c3["restart_loop"] != true || c3["restart_count"] != float64(7) {
		t.Fatalf("a restart loop must stay visible: %v", c3)
	}
}

func containerLog(lines int, needleAt int) string {
	var b strings.Builder
	for i := range lines {
		fmt.Fprintf(&b, "2026-12-13T21:%02d:%02d.%09dZ stdout info request served id=%d in %dms\n", i/60%60, i%60, i, i, i%97)
		if i == needleAt {
			b.WriteString("2026-12-13T21:15:00.000000001Z stderr payment backend refused the charge: code ZX-4821\n")
		}
	}
	return b.String()
}

func findPattern(t *testing.T, doc map[string]any, text string) map[string]any {
	t.Helper()
	for _, p := range doc["patterns"].([]any) {
		m := p.(map[string]any)
		if strings.Contains(m["example"].(map[string]any)["msg"].(string), text) {
			return m
		}
	}
	t.Fatalf("no pattern with %q in %v", text, doc["patterns"])
	return nil
}

func TestCompactContainerLogs(t *testing.T) {
	tl := &tool{op: &api.Op{ID: "getContainerLogs", Method: http.MethodGet, Path: "/containers/{id}/logs"}}
	raw := containerLog(1500, 900)
	var doc map[string]any
	if err := json.Unmarshal(tl.compactReply([]byte(raw), map[string]any{}), &doc); err != nil {
		t.Fatal(err)
	}
	needle := findPattern(t, doc, "ZX-4821")
	if _, ok := needle["example"].(map[string]any)["id"]; ok {
		t.Fatalf("text lines have no id: %v", needle)
	}
	if len(doc["patterns"].([]any)) != 2 || needle["count"] != float64(1) || needle["source"] != "stderr" ||
		needle["example"].(map[string]any)["t"] != "2026-12-13T21:15:00.000000001Z" {
		t.Fatalf("patterns %v", doc["patterns"])
	}
	if doc["lines_total"] != float64(1501) || len(doc["lines"].([]any)) != logTail || doc["compact"] == nil {
		t.Fatalf("doc %v", doc)
	}
	if out := tl.compactReply([]byte(raw), map[string]any{"detail": "full"}); string(out) != raw {
		t.Fatal("detail=full must return the text")
	}
	if small := containerLog(20, 5); string(tl.compactReply([]byte(small), map[string]any{})) != small {
		t.Fatal("a short log changed")
	}
	errLine := strings.Replace(raw, "payment backend refused", "error: payment backend refused", 1)
	if err := json.Unmarshal(tl.compactReply([]byte(errLine), map[string]any{}), &doc); err != nil {
		t.Fatal(err)
	}
	if first := doc["patterns"].([]any)[0].(map[string]any); first["level"] != "error" {
		t.Fatalf("an error line must come first: %v", first)
	}
	huge := containerLog(80000, 79990)
	if err := json.Unmarshal(tl.compactReply([]byte(huge), map[string]any{}), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["total_bytes"] != float64(len(huge)) || doc["scanned_bytes"].(float64) > textLogScan {
		t.Fatalf("huge log: scanned %v of %v", doc["scanned_bytes"], doc["total_bytes"])
	}
	findPattern(t, doc, "ZX-4821")
}

func TestRarePatternsStay(t *testing.T) {
	var b strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&b, "2026-12-13T21:00:00Z stdout job-%c step %d done\n", 'a'+rune(i%40)%26, i)
		if i%40 >= 26 {
			fmt.Fprintf(&b, "2026-12-13T21:00:00Z stdout task-%c tick %d\n", 'a'+rune(i%40-26), i)
		}
	}
	b.WriteString("2026-12-13T21:00:01Z stdout disk quota almost full on volume data\n")
	tl := &tool{op: &api.Op{ID: "getContainerLogs", Method: http.MethodGet}}
	var doc map[string]any
	if err := json.Unmarshal(tl.compactReply([]byte(b.String()), map[string]any{}), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc["patterns"].([]any)) != logTemplates || doc["patterns_more"] == nil {
		t.Fatalf("%d patterns, more %v", len(doc["patterns"].([]any)), doc["patterns_more"])
	}
	findPattern(t, doc, "disk quota")
}

func containerEvents(flaps, others int) []any {
	var items []any
	at := time.Date(2026, 12, 13, 22, 0, 0, 0, time.UTC)
	for i := range flaps {
		for _, action := range []string{"start", "die"} {
			e := map[string]any{
				"type": "container", "action": action, "name": "eval-flap", "id": fmt.Sprintf("%064x", 7), "image": "busybox:1.37.0",
				"runtime": "docker", "at": at.Add(-time.Duration(i)*time.Second - 300*time.Millisecond).Format(time.RFC3339Nano),
			}
			if action == "die" {
				e["exit_code"] = 1
			}
			items = append(items, e)
		}
	}
	for i := range others {
		items = append(items, map[string]any{
			"type": "container", "action": "stop", "name": fmt.Sprintf("calm-%d", i), "id": fmt.Sprintf("%064x", 100+i),
			"image": "busybox:1.37.0", "runtime": "docker", "at": at.Add(-time.Hour).Format(time.RFC3339Nano), "exit_code": 0,
		})
	}
	return items
}

func TestCompactEvents(t *testing.T) {
	items := containerEvents(60, 5)
	doc := compactWith(t, "listContainerEvents", map[string]any{"items": items})
	groups := doc["groups"].([]any)
	if len(groups) != 6 || doc["events_total"] != float64(len(items)) || len(doc["recent"].([]any)) != eventsRecent || doc["items"] != nil {
		t.Fatalf("doc %v", doc)
	}
	total := 0.0
	for _, g := range groups {
		total += g.(map[string]any)["events"].(float64)
	}
	if total != float64(len(items)) {
		t.Fatalf("groups count %v of %d events", total, len(items))
	}
	flap := groups[0].(map[string]any)
	if flap["name"] != "eval-flap" || flap["events"] != float64(120) ||
		!reflect.DeepEqual(flap["actions"], map[string]any{"start": float64(60), "die": float64(60)}) ||
		!reflect.DeepEqual(flap["exit_codes"], map[string]any{"1": float64(60)}) ||
		flap["first"] != "2026-12-13T21:59:00Z" || flap["last"] != "2026-12-13T21:59:59Z" {
		t.Fatalf("flapping group %v", flap)
	}
	if calm := groups[1].(map[string]any); !reflect.DeepEqual(calm["exit_codes"], map[string]any{"0": float64(1)}) {
		t.Fatalf("exit code 0 must stay: %v", calm)
	}
	if r0 := doc["recent"].([]any)[0].(map[string]any); r0["at"] != items[0].(map[string]any)["at"] {
		t.Fatalf("recent keeps raw events in order: %v", r0)
	}
	tl := &tool{op: &api.Op{ID: "listContainerEvents", Method: http.MethodGet}}
	small := []byte(replyOf(t, map[string]any{"items": containerEvents(5, 1)}))
	if out := tl.compactReply(small, map[string]any{}); string(out) != string(small) {
		t.Fatal("a short event list changed")
	}
}

func libraryApps(n int) []any {
	var items []any
	for i := range n {
		params := []any{
			map[string]any{"name": "APP_NAME", "type": "string", "title": "Site title", "default": "App", "secret": false, "required": false},
			map[string]any{"name": "ADMIN_PASSWORD", "type": "string", "title": "Admin password", "secret": true, "required": true, "generate": 24},
			map[string]any{"name": "MODE", "type": "string", "enum": []any{"small", "big"}, "default": "small", "required": false},
		}
		items = append(items, map[string]any{
			"catalog": "builtin", "catalog_name": "Ingrest", "installed": i % 2, "params": params,
			"manifest": map[string]any{
				"slug": fmt.Sprintf("app-%d", i), "name": fmt.Sprintf("App %d", i), "version": "1.2.3", "category": "productivity",
				"description": "Example app for tests.", "website": "https://example.com", "icon": "wallet", "license": "MIT",
				"requirements": map[string]any{"memory": 128}, "needs": []any{"postgres"}, "web": map[string]any{"service": "app", "port": 8080},
				"backup": map[string]any{"volumes": []any{"data"}}, "hooks": map[string]any{}, "params": params,
				"notes": strings.Repeat("Open the app and set the admin password. ", 4),
				"compose": "services:\n  app:\n    image: example/app:1.2.3@sha256:" + strings.Repeat("ab", 32) + "\n    restart: unless-stopped\n" +
					"    ports:\n      - 127.0.0.1:${INGREST_PORT}:8080\n    volumes:\n      - data:/data\nvolumes:\n  data:\n",
			},
		})
	}
	return items
}

func TestCompactLibraryApps(t *testing.T) {
	items := libraryApps(24)
	doc := compactWith(t, "listLibraryApps", map[string]any{"items": items, "categories": []any{"productivity"}})
	rows := doc["items"].([]any)
	if len(rows) != len(items) || doc["categories"] == nil {
		t.Fatalf("doc %v", doc)
	}
	r1 := rows[1].(map[string]any)
	for _, k := range []string{"compose", "notes", "hooks", "backup", "manifest", "website", "icon"} {
		if _, ok := r1[k]; ok {
			t.Fatalf("row keeps %s: %v", k, r1)
		}
	}
	want := []any{"APP_NAME: string = App (Site title)", "ADMIN_PASSWORD*: string, secret, random if empty (Admin password)", "MODE: string, one of [small big] = small"}
	if r1["slug"] != "app-1" || r1["installed"] != float64(1) || r1["catalog"] != "builtin" || !reflect.DeepEqual(r1["params"], want) ||
		!reflect.DeepEqual(r1["needs"], []any{"postgres"}) || r1["requirements"] == nil {
		t.Fatalf("row %v", r1)
	}
	if r0 := rows[0].(map[string]any); r0["installed"] != float64(0) {
		t.Fatalf("installed 0 must stay: %v", r0)
	}
}

func TestCompactLogsShortPage(t *testing.T) {
	var lines []any
	for i := range 49 {
		lines = append(lines, map[string]any{
			"id": fmt.Sprintf("l%d", i), "t": fmt.Sprintf("2026-12-13T23:22:%02d.123456789Z", i), "source": "web_err", "who": "status.test.lan", "level": "error",
			"msg": fmt.Sprintf(`connect() failed (111: Connection refused) while connecting to upstream, client: 192.168.1.%d, server: status.test.lan, request: "GET / HTTP/1.1", upstream: "http://127.0.0.1:24984/"`, i),
			"fields": map[string]any{
				"client": fmt.Sprintf("192.168.1.%d", i), "host": "status.test.lan", "request": "GET / HTTP/1.1", "server": "status.test.lan",
				"severity": "error", "upstream": "http://127.0.0.1:24984/", "ua": "Go-http-client/1.1", "pid": fmt.Sprint(1 + i%2),
			},
		})
	}
	lines = append(lines, map[string]any{
		"id": "l49", "t": "2026-12-13T23:23:00.000000001Z", "source": "web", "who": "other.test.lan", "level": "info", "msg": "GET /", "fields": map[string]any{"ua": "curl/8"},
	})
	var hist []any
	for i := range 60 {
		hist = append(hist, map[string]any{"t": fmt.Sprintf("2026-12-13T22:%02d:53.730254847Z", i), "error": i / 59, "warn": 0, "info": 0})
	}
	doc := compactWith(t, "searchLogs", map[string]any{
		"lines": lines, "matched": 50, "histogram": hist,
		"sources": []any{map[string]any{"source": "web_err", "count": 50}, map[string]any{"source": "web", "count": 0}},
	})
	got := doc["lines"].([]any)
	if len(got) != 50 || doc["patterns"] != nil || doc["lines_note"] != fieldsNote+"; "+whoFieldsNote {
		t.Fatalf("doc %v", doc)
	}
	if !reflect.DeepEqual(doc["who_fields"], map[string]any{"status.test.lan": map[string]any{"ua": "Go-http-client/1.1"}}) {
		t.Fatalf("who_fields %v", doc["who_fields"])
	}
	if last := got[49].(map[string]any); !reflect.DeepEqual(last["fields"], map[string]any{"ua": "curl/8"}) {
		t.Fatalf("a who with one line keeps its fields: %v", last)
	}
	for i, item := range got[:49] {
		l := item.(map[string]any)
		if !reflect.DeepEqual(l["fields"], map[string]any{"pid": fmt.Sprint(1 + i%2)}) || l["id"] != fmt.Sprintf("l%d", i) ||
			l["t"] != fmt.Sprintf("2026-12-13T23:22:%02d.123456789Z", i) {
			t.Fatalf("line %d: %v", i, l)
		}
	}
	if len(doc["sources"].([]any)) != 1 {
		t.Fatalf("zero sources stay: %v", doc["sources"])
	}
	bare := make([]any, 0, len(lines))
	for _, item := range lines {
		l := maps.Clone(item.(map[string]any))
		l["fields"] = map[string]any{"severity": "error", "host": "status.test.lan"}
		bare = append(bare, l)
	}
	if trimFields(bare); bare[0].(map[string]any)["fields"] != nil {
		t.Fatalf("empty fields stay: %v", bare[0])
	}
}

func TestHoistKeepsRowsWithOwnFields(t *testing.T) {
	rows := func() []any {
		var out []any
		for i := range 40 {
			out = append(out, map[string]any{"id": fmt.Sprintf("c%03d", i), "name": "x", "ports": []any{
				map[string]any{"private": 80, "type": "tcp", "note": strings.Repeat("p", 100)},
				map[string]any{"private": 80, "type": "tcp", "note": strings.Repeat("p", 100), "public": 8080, "ip": "0.0.0.0"},
			}, "mounts": []any{
				map[string]any{"type": "volume", "rw": true, "note": strings.Repeat("m", 100)},
				map[string]any{"type": "volume", "rw": true, "note": strings.Repeat("m", 100)},
			}})
		}
		return out
	}
	tl := &tool{op: &api.Op{ID: "listThings", Method: http.MethodGet}, paged: true, list: true}
	raw := []byte(replyOf(t, map[string]any{"items": rows()}))
	first := tl.compactReply(raw, map[string]any{})
	for range 20 {
		if again := tl.compactReply([]byte(replyOf(t, map[string]any{"items": rows()})), map[string]any{}); string(again) != string(first) {
			t.Fatal("compaction must not depend on map order")
		}
	}
	var doc map[string]any
	if err := json.Unmarshal(first, &doc); err != nil {
		t.Fatal(err)
	}
	item := doc["items"].([]any)[0].(map[string]any)
	ports, _ := item["ports"].([]any)
	if len(ports) != 2 || !reflect.DeepEqual(ports[1], map[string]any{"public": float64(8080), "ip": "0.0.0.0"}) ||
		!reflect.DeepEqual(item["ports_common"], map[string]any{"private": float64(80), "type": "tcp", "note": strings.Repeat("p", 100)}) {
		t.Fatalf("ports %v", item)
	}
	if item["mounts"] != nil || item["mounts_count"] != float64(2) {
		t.Fatalf("mounts %v", item)
	}
}

func TestLiveTailStaysWhole(t *testing.T) {
	var lines []any
	for i := range 200 {
		lines = append(lines, map[string]any{"id": fmt.Sprintf("l%d", i), "t": fmt.Sprintf("2026-12-13T21:00:%02d.%09dZ", i%60, i), "source": "container", "who": "x", "level": "info", "msg": fmt.Sprintf("tick %d", i)})
	}
	tl := &tool{op: &api.Op{ID: "searchLogs", Method: http.MethodGet}}
	raw := []byte(replyOf(t, map[string]any{"lines": lines}))
	if out := tl.compactReply(raw, map[string]any{"after": "2026-12-13T21:00:00Z"}); string(out) != string(raw) {
		t.Fatal("a live tail must get every line")
	}
	if out := tl.compactReply(raw, map[string]any{}); string(out) == string(raw) {
		t.Fatal("a search over 50 lines compacts")
	}
}

func TestTrimFieldsWholeTokens(t *testing.T) {
	line := func(msg, who string, fields map[string]any) []any {
		return []any{map[string]any{"msg": msg, "who": who, "level": "info", "fields": fields}}
	}
	for _, c := range []struct {
		name   string
		lines  []any
		remain map[string]any
	}{
		{"part of a number", line("upstream returned 12345 bytes", "web", map[string]any{"pid": "1234"}), map[string]any{"pid": "1234"}},
		{"part of a port", line("proxy to :80801", "web", map[string]any{"port": "8080"}), map[string]any{"port": "8080"}},
		{"later whole hit", line("id 12345 then 1234 done", "web", map[string]any{"pid": "1234"}), nil},
		{"quoted request", line(`request: "GET / HTTP/1.1", host: "a.test"`, "web", map[string]any{"request": "GET / HTTP/1.1", "host": "a.test"}), nil},
		{"empty values with no who", line("plain text here", "", map[string]any{"user": "", "referer": ""}), map[string]any{"user": "", "referer": ""}},
		{"who and level", line("x", "status-1", map[string]any{"container": "status-1", "severity": "info", "image": "img:1"}), map[string]any{"image": "img:1"}},
		{"inside a hostname", line("proxy to api.example.com failed", "web", map[string]any{"host": "example.com"}), map[string]any{"host": "example.com"}},
		{"inside a name", line("restart my-app-1 now", "web", map[string]any{"name": "app-1"}), map[string]any{"name": "app-1"}},
		{"inside a version", line("upgrade to 1.2.3", "web", map[string]any{"version": "1.2"}), map[string]any{"version": "1.2"}},
		{"inside a path", line("GET /srv/app/data", "web", map[string]any{"dir": "app/data"}), map[string]any{"dir": "app/data"}},
		{"inside an address", line("connect 127.0.0.1:8080", "web", map[string]any{"port": "8080"}), map[string]any{"port": "8080"}},
		{"non-ascii edge", line("ошибка узла ёлка-2 упала", "web", map[string]any{"node": "лка-2"}), map[string]any{"node": "лка-2"}},
		{"bracketed", line("client [10.0.0.7] gone", "web", map[string]any{"client": "10.0.0.7"}), nil},
		{"same value, other meaning", line("x", "web", map[string]any{"state": "info", "check": "web"}), map[string]any{"state": "info", "check": "web"}},
	} {
		trimFields(c.lines)
		got, _ := c.lines[0].(map[string]any)["fields"].(map[string]any)
		if !reflect.DeepEqual(got, c.remain) {
			t.Errorf("%s: fields %v, want %v", c.name, got, c.remain)
		}
	}
}

func alertsDoc(resolved, rules int) map[string]any {
	var res, rs []any
	for i := range resolved {
		day := fmt.Sprintf("2026-12-%02dT10:00:00Z", 1+i%28)
		res = append(res, map[string]any{
			"id": fmt.Sprintf("inc-%d", i), "rule_kind": "disk", "severity": "warning", "title": fmt.Sprintf("disk %d", i), "status": "resolved",
			"started_at": day, "resolved_at": day, "detail": strings.Repeat("d", 300), "notifications": []any{map[string]any{"channel": "c1", "ok": true}},
		})
	}
	for i := range rules {
		rs = append(rs, map[string]any{
			"id": fmt.Sprintf("rule-%d", i), "kind": "metric", "params": map[string]any{"metric": "cpu", "threshold": 90}, "severity": "warning",
			"channels": []any{}, "channels_only": false, "enabled": true, "expression": "cpu > 90% for 5m", "firing": 0,
			"created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z",
		})
	}
	return map[string]any{
		"firing": []any{map[string]any{
			"id": "inc-f", "title": "cpu high", "status": "firing", "severity": "critical", "detail": strings.Repeat("f", 300),
			"link": "/metrics", "pending": false, "notifications": 0, "value": 97,
		}},
		"resolved": res, "rules": rs,
		"channels": []any{map[string]any{"id": "c1", "name": "ops", "service": "generic", "host": "192.0.2.1", "min_severity": "critical"}},
		"settings": map[string]any{"language": "en", "repeat": 0}, "timezone": "UTC",
	}
}

func TestCompactAlertsCounts(t *testing.T) {
	src := alertsDoc(30, 40)
	var firing []any
	for i := range 22 {
		firing = append(firing, map[string]any{"id": fmt.Sprintf("f%d", i), "title": fmt.Sprintf("alert %d", i), "status": "firing", "pending": i < 3, "severity": "warning"})
	}
	src["firing"] = firing
	doc := compactWith(t, "getAlerts", src)
	if doc["firing_count"] != float64(22) || doc["pending_count"] != float64(3) || len(doc["firing"].([]any)) != 22 {
		t.Fatalf("counts: %v %v %d", doc["firing_count"], doc["pending_count"], len(doc["firing"].([]any)))
	}
}

func TestCompactAlerts(t *testing.T) {
	src := alertsDoc(30, 40)
	rules := src["rules"].([]any)
	rules[1].(map[string]any)["enabled"] = false
	rules[2].(map[string]any)["firing"] = 2
	rules[3].(map[string]any)["channels"] = []any{"c1"}
	rules[3].(map[string]any)["channels_only"] = true
	rules[4].(map[string]any)["name"] = "busy cpu"
	rules[5].(map[string]any)["channels_only"] = true
	rules[6].(map[string]any)["kind"] = "disk"
	rules[6].(map[string]any)["expression"] = "disk.used > 85%"
	full := replyOf(t, src)
	doc := compactWith(t, "getAlerts", src)

	if doc["firing_count"] != float64(1) || doc["pending_count"] != nil {
		t.Fatalf("firing count: %v %v", doc["firing_count"], doc["pending_count"])
	}
	firing := doc["firing"].([]any)[0].(map[string]any)
	if firing["status"] != nil || firing["link"] != nil || firing["notifications"] != nil || firing["pending"] != nil || firing["value"] != float64(97) {
		t.Fatalf("firing keeps noise or lost value: %v", firing)
	}
	if firing["detail"] != strings.Repeat("f", 300) || doc["channels"].([]any)[0].(map[string]any)["host"] != "192.0.2.1" || doc["settings"] == nil || doc["timezone"] != "UTC" {
		t.Fatalf("firing, channels and settings must stay whole: %v", doc)
	}
	resolved := doc["resolved"].([]any)
	var days []string
	for _, r := range resolved {
		row := r.(map[string]any)
		if row["detail"] != nil || row["notifications"] != nil || row["id"] == nil || row["title"] == nil {
			t.Fatalf("resolved row %v", row)
		}
		days = append(days, row["resolved_at"].(string))
	}
	if len(resolved) != resolvedKept || !slices.IsSortedFunc(days, func(a, b string) int { return strings.Compare(b, a) }) || days[0] != "2026-12-28T10:00:00Z" {
		t.Fatalf("resolved keeps the newest: %v", days)
	}
	if doc["resolved_more"] != "25 older resolved incidents left out" {
		t.Fatalf("resolved_more %v", doc["resolved_more"])
	}
	lines := doc["rules"].([]any)
	want := []any{
		"rule-1 metric warning: cpu > 90% for 5m; off",
		"rule-2 metric warning: cpu > 90% for 5m; firing 2",
		"rule-3 metric warning: cpu > 90% for 5m; channels c1 only",
		`rule-4 metric warning: cpu > 90% for 5m; name "busy cpu"`,
		"rule-5 metric warning: cpu > 90% for 5m; no channels: panel only",
	}
	if !reflect.DeepEqual(lines, want) || doc["plain_rules"] != "35: metric x34, disk" || doc["rules_format"] == nil {
		t.Fatalf("rules %v, plain %v", lines, doc["plain_rules"])
	}
	quiet := alertsDoc(30, 40)
	if doc := compactWith(t, "getAlerts", quiet); len(doc["rules"].([]any)) != 0 || doc["plain_rules"] != "40: metric x40" {
		t.Fatalf("all plain: %v %v", doc["rules"], doc["plain_rules"])
	}
	tl := &tool{op: &api.Op{ID: "getAlerts", Method: http.MethodGet}}
	if out := tl.compactReply([]byte(full), map[string]any{"detail": "full"}); string(out) != full {
		t.Fatal("detail=full must return the whole reply")
	}
	small := replyOf(t, alertsDoc(1, 1))
	if out := tl.compactReply([]byte(small), map[string]any{}); string(out) != small {
		t.Fatalf("a small reply stays whole: %s", out)
	}
}

func nodesDoc(n int) map[string]any {
	var items []any
	for i := range n {
		items = append(items, map[string]any{
			"id": fmt.Sprintf("01a2-%d", i), "name": fmt.Sprintf("node%d", i), "created_at": "2026-12-01T00:00:00Z",
			"host":     map[string]any{"hostname": fmt.Sprintf("node%d", i), "os": "linux", "platform": "debian", "cpus": 2, "addrs": []any{map[string]any{"iface": "eth0", "addr": "192.0.2.1", "v6": false}}},
			"runtimes": []any{map[string]any{"kind": "docker", "name": "docker", "socket": "/var/run/docker.sock", "version": "29.10.2", "containers": 3}},
			"version":  "0.2.5", "remote": true, "address": "192.0.2.1", "fingerprint": strings.Repeat("ab", 32), "online": true,
			"last_seen": "2026-12-17T18:00:00Z", "api_level": 1, "compat": "current",
		})
	}
	return map[string]any{"items": items}
}

func TestCompactNodes(t *testing.T) {
	src := nodesDoc(6)
	items := src["items"].([]any)
	local := items[0].(map[string]any)
	local["id"], local["name"], local["remote"] = "local", "local", false
	local["host"].(map[string]any)["hostname"] = "main"
	delete(local, "compat")
	off := items[1].(map[string]any)
	off["online"], off["compat"], off["error"] = false, "behind", "tunnel down"
	delete(items[2].(map[string]any), "version")
	items[3].(map[string]any)["online"] = false
	delete(items[3].(map[string]any), "last_seen")
	items[5].(map[string]any)["online"], items[5].(map[string]any)["version"] = false, "online"
	items[5].(map[string]any)["host"].(map[string]any)["hostname"] = "online"
	fake := items[4].(map[string]any)
	fake["online"], fake["version"], fake["error"] = false, "0.2.5 online; compat current", "down\"; ok"
	fake["host"].(map[string]any)["hostname"] = "x) 0.2.5 online; compat current"
	doc := compactWith(t, "listNodes", src)
	want := []any{
		"local local (host main) 0.2.5 online",
		`01a2-1 node1 0.2.5 offline, last seen 2026-12-17T18:00:00Z; compat behind; error "tunnel down"`,
		"01a2-2 node2 version unknown online",
		"01a2-3 node3 0.2.5 offline",
		`01a2-4 node4 version "0.2.5 online; compat current" offline, last seen 2026-12-17T18:00:00Z; error "down\"; ok"`,
		`01a2-5 node5 (host online) version "online" offline, last seen 2026-12-17T18:00:00Z`,
	}
	if !reflect.DeepEqual(doc["items"], want) || doc["items_format"] == nil {
		t.Fatalf("nodes %v", doc["items"])
	}
	tl := &tool{op: &api.Op{ID: "listNodes", Method: http.MethodGet}}
	full := replyOf(t, src)
	if out := tl.compactReply([]byte(full), map[string]any{"detail": "full"}); string(out) != full {
		t.Fatal("detail=full must return the whole reply")
	}
	one := replyOf(t, nodesDoc(1))
	if out := tl.compactReply([]byte(one), map[string]any{}); string(out) != one {
		t.Fatalf("a single node stays whole: %s", out)
	}
}

func TestCompactChannelServices(t *testing.T) {
	var services []any
	for i := range 30 {
		services = append(services, map[string]any{"scheme": fmt.Sprintf("svc%d", i), "fields": []any{
			map[string]any{"key": "token", "description": strings.Repeat("t", 200), "required": true, "secret": true, "type": "string", "endpoint": false},
			map[string]any{"key": "method", "description": "HTTP method", "required": false, "secret": false, "type": "string", "options": []any{"GET", "POST"}, "default": "POST", "endpoint": false},
			map[string]any{"key": "port", "description": "Port", "required": false, "secret": false, "type": "number", "endpoint": true},
			map[string]any{"key": "zone", "description": "Zone", "required": false, "secret": false, "type": "string", "options": []any{"a", "b", "c", "d", "e", "f", "g"}, "endpoint": false},
		}})
	}
	doc := compactWith(t, "listAlertChannelServices", map[string]any{"services": services})
	lines := doc["services"].([]any)
	if len(lines) != 30 || lines[3] != "svc3: token* (secret), method (GET|POST), port (number), zone" || doc["fields"] == nil {
		t.Fatalf("services %v", lines[:4])
	}
}

func TestCompactListCutsNestedText(t *testing.T) {
	raw := strings.Repeat("location /x { return 404; }\n", 100)
	var items []any
	for i := range 12 {
		items = append(items, map[string]any{
			"id": fmt.Sprintf("s%d", i), "name": fmt.Sprintf("site-%d", i),
			"spec": map[string]any{"raw": raw, "domains": []any{"a.example"}, "locations": []any{map[string]any{"path": "/", "raw": raw}}},
		})
	}
	tl := &tool{op: &api.Op{ID: "listSites", Method: http.MethodGet}, paged: true, list: true}
	out := tl.compactReply([]byte(replyOf(t, map[string]any{"items": items})), map[string]any{})
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), raw) || len(out) > 4<<10 {
		t.Fatalf("nested raw stays (%d bytes)", len(out))
	}
	spec := doc["items"].([]any)[3].(map[string]any)["spec"].(map[string]any)
	loc := spec["locations"].([]any)[0].(map[string]any)
	if !strings.HasSuffix(spec["raw"].(string), "KB]") || !strings.HasSuffix(loc["raw"].(string), "KB]") || loc["path"] != "/" {
		t.Fatalf("spec %v", spec)
	}
	if !strings.Contains(string(out), "a.example") || doc["compact"] == nil {
		t.Fatalf("short values lost or no footer: %s", out)
	}
}

func TestCompactEmptyLogSearch(t *testing.T) {
	var hist []any
	for i := range 120 {
		hist = append(hist, map[string]any{"t": fmt.Sprintf("2026-12-16T%02d:%02d:00Z", 10+i/60, i%60)})
	}
	doc := compactWith(t, "searchLogs", map[string]any{"histogram": hist, "lines": []any{}, "sources": []any{map[string]any{"name": "edge", "count": 0}}})
	h := doc["histogram"].(map[string]any)
	if h["buckets"] != float64(120) || h["peak"] != nil || len(doc["sources"].([]any)) != 0 {
		t.Fatalf("doc %v", doc)
	}
}
