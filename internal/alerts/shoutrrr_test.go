package alerts

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type tgServer struct {
	mu    sync.Mutex
	paths []string
	body  []string
	fail  bool
}

func (h *tgServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data, _ := io.ReadAll(r.Body)
	h.mu.Lock()
	h.paths = append(h.paths, r.URL.Path)
	h.body = append(h.body, string(data))
	fail := h.fail
	h.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if fail {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`)
		return
	}
	_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"group"}}}`)
}

func (h *tgServer) last() (string, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.paths) == 0 {
		return "", ""
	}
	return h.paths[len(h.paths)-1], h.body[len(h.body)-1]
}

func TestShoutrrrChannelSequence(t *testing.T) {
	tg := &tgServer{}
	srv := httptest.NewServer(tg)
	defer srv.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	noSecret := func(step string, ch *AlertChannel) {
		t.Helper()
		data, _ := json.Marshal(ch)
		list, _ := s.ChannelList(ctx)
		all, _ := json.Marshal(list)
		for _, secret := range []string{"SECRET", "OTHER"} {
			if strings.Contains(string(data), secret) || strings.Contains(string(all), secret) {
				t.Fatalf("%s: secret in the view %s", step, all)
			}
		}
	}
	in := func(fields map[string]string) AlertChannelInput {
		return AlertChannelInput{Name: "tg", Service: "telegram", Fields: fields}
	}

	if _, err := s.CreateChannel(ctx, in(map[string]string{"chats": "42"})); fieldOf(err) != "fields.token" {
		t.Fatalf("telegram without a token: %v", err)
	}
	if _, err := s.CreateChannel(ctx, in(map[string]string{"token": "1:SECRET", "chats": "42", "parsemode": "HTML"})); fieldOf(err) != "fields.parsemode" {
		t.Fatalf("a field the panel sets per message: %v", err)
	}
	if _, err := s.CreateChannel(ctx, AlertChannelInput{Name: "x", Service: "nope"}); fieldOf(err) != "service" {
		t.Fatalf("unknown service: %v", err)
	}
	if _, err := s.CreateChannel(ctx, AlertChannelInput{Name: strings.Repeat("ш", 65), Service: "nope"}); fieldOf(err) != "name" {
		t.Fatalf("a 65-letter name: %v", err)
	}
	if _, err := s.CreateChannel(ctx, AlertChannelInput{Name: strings.Repeat("ш", 64), Service: "nope"}); fieldOf(err) != "service" {
		t.Fatalf("a 64-letter name: %v", err)
	}
	ch, err := s.CreateChannel(ctx, in(map[string]string{"token": "123456:SECRET", "chats": "42:7", "apiurl": srv.URL}))
	if err != nil {
		t.Fatal(err)
	}
	if ch.Service != "telegram" || ch.Fields["chats"] != "42:7" || ch.Fields["apiurl"] != srv.URL || !slices.Equal(ch.SecretFields, []string{"token"}) || !ch.HasSecret {
		t.Fatalf("created %+v", ch)
	}
	noSecret("create", ch)

	if err := s.TestChannel(ctx, ch.ID, nil); err != nil {
		t.Fatal(err)
	}
	path, body := tg.last()
	if path != "/bot123456:SECRET/sendMessage" || !strings.Contains(body, `"parse_mode":"HTML"`) || !strings.Contains(body, `"message_thread_id":7`) || !strings.Contains(body, "<b>") {
		t.Fatalf("stored test %s %s", path, body)
	}

	if ch, err = s.UpdateChannel(ctx, ch.ID, in(map[string]string{"chats": "43"})); err != nil || ch.Fields["chats"] != "43" || ch.Fields["apiurl"] != srv.URL {
		t.Fatalf("edit the chat without the token: %+v %v", ch, err)
	}
	noSecret("edit chat", ch)
	if err := s.TestChannel(ctx, ch.ID, nil); err != nil {
		t.Fatal(err)
	}
	if path, _ = tg.last(); path != "/bot123456:SECRET/sendMessage" {
		t.Fatalf("token kept: %s", path)
	}

	moved := in(map[string]string{"apiurl": "https://evil.example.com"})
	if err := s.TestChannel(ctx, ch.ID, &moved); fieldOf(err) != "fields.token" {
		t.Fatalf("draft test with a new address: %v", err)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, moved); fieldOf(err) != "fields.token" {
		t.Fatalf("update with a new address: %v", err)
	}
	same := in(map[string]string{"apiurl": srv.URL, "chats": "44"})
	if err := s.TestChannel(ctx, ch.ID, &same); err != nil {
		t.Fatalf("draft test at the stored address: %v", err)
	}
	if path, body = tg.last(); path != "/bot123456:SECRET/sendMessage" || !strings.Contains(body, `"chat_id":"44"`) {
		t.Fatalf("draft test %s %s", path, body)
	}

	tg.mu.Lock()
	tg.fail = true
	tg.mu.Unlock()
	err = s.TestChannel(ctx, ch.ID, nil)
	if err == nil || strings.Contains(err.Error(), "SECRET") || !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("failed send: %v", err)
	}
	if ch, _ = s.Channel(ctx, ch.ID); ch.LastError == "" || strings.Contains(ch.LastError, "SECRET") {
		t.Fatalf("last error %q", ch.LastError)
	}
	tg.mu.Lock()
	tg.fail = false
	tg.mu.Unlock()

	pasted := AlertChannelInput{Name: "tg", URL: "telegram://654321:OTHER@telegram?chats=55&apiurl=" + url.QueryEscape(srv.URL)}
	if ch, err = s.UpdateChannel(ctx, ch.ID, pasted); err != nil || ch.Fields["chats"] != "55" || ch.Service != "telegram" {
		t.Fatalf("paste a URL: %+v %v", ch, err)
	}
	noSecret("paste", ch)
	if err := s.TestChannel(ctx, ch.ID, nil); err != nil {
		t.Fatal(err)
	}
	if path, _ = tg.last(); path != "/bot654321:OTHER/sendMessage" {
		t.Fatalf("pasted token %s", path)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "tg", URL: "nope://x"}); fieldOf(err) != "url" {
		t.Fatalf("bad URL: %v", err)
	}

	if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "tg", Service: "discord", Fields: map[string]string{"webhookid": "123"}}); fieldOf(err) != "fields.token" {
		t.Fatalf("another service asks for its secrets: %v", err)
	}

	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning, Channels: []string{ch.ID}})
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ChannelList(ctx); len(list) != 1 || list[0].Rules != 1 {
		t.Fatalf("list %+v", list)
	}
	if _, err := s.DeleteChannel(ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	if rule, _ = s.Rule(ctx, rule.ID); len(rule.Channels) != 0 {
		t.Fatalf("channel left in the rule: %v", rule.Channels)
	}
}

func TestNtfySend(t *testing.T) {
	var mu sync.Mutex
	var got []*http.Request
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		mu.Lock()
		got, bodies = append(got, r), append(bodies, string(data))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","time":1,"event":"message","topic":"alerts"}`)
	}))
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "push", Service: "ntfy", Fields: map[string]string{"host": host, "topic": "alerts", "disabletls": "yes", "token": "tk_SECRET"}})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := s.channelRow(ctx, ch.ID)
	for _, m := range []Message{
		{Event: "firing", Severity: SeverityCrit, Title: "Disk full", Text: "93%", Host: "h", Link: "https://panel.example.com/metrics"},
		{Event: "resolved", Severity: SeverityCrit, Title: "Disk full", Host: "h"},
	} {
		if err := s.deliver(ctx, row, m); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("requests %d", len(got))
	}
	want := [][4]string{{"Disk full", "Max", "rotating_light", "https://panel.example.com/metrics"}, {"Disk full", "Default", "white_check_mark", ""}}
	for i, r := range got {
		h := r.Header
		if [4]string{h.Get("Title"), h.Get("Priority"), h.Get("Tags"), h.Get("Click")} != want[i] {
			t.Fatalf("message %d headers %v", i, h)
		}
	}
	if bodies[0] != "93%\nh" || bodies[1] != "Disk full\nh" {
		t.Fatalf("bodies %q", bodies)
	}
	if got[0].Header.Get("Authorization") != "Bearer tk_SECRET" || got[0].Header.Get("User-Agent") != "Ingrest" {
		t.Fatalf("headers %v", got[0].Header)
	}
}

func fakeSMTP(t *testing.T) (string, func() string) {
	t.Helper()
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	var mu sync.Mutex
	var data strings.Builder
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				r := bufio.NewReader(conn)
				say := func(s string) { _, _ = io.WriteString(conn, s+"\r\n") }
				say("220 fake")
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					cmd := strings.ToUpper(strings.TrimSpace(line))
					switch {
					case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
						say("250 fake")
					case cmd == "DATA":
						say("354 go")
						for {
							l, err := r.ReadString('\n')
							if err != nil || l == ".\r\n" {
								break
							}
							mu.Lock()
							data.WriteString(l)
							mu.Unlock()
						}
						say("250 ok")
					case cmd == "QUIT":
						say("221 bye")
						return
					default:
						say("250 ok")
					}
				}
			}()
		}
	}()
	return ln.Addr().String(), func() string {
		mu.Lock()
		defer mu.Unlock()
		return data.String()
	}
}

func TestEmailSend(t *testing.T) {
	addr, mail := fakeSMTP(t)
	host, port, _ := net.SplitHostPort(addr)
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "mail", Service: "smtp", Fields: map[string]string{
		"host": host, "port": port, "encryption": "None", "usestarttls": "no", "auth": "None", "fromaddress": "panel@example.com", "toaddresses": "ops@example.com",
	}})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := s.channelRow(ctx, ch.ID)
	if err := s.deliver(ctx, row, Message{Event: "firing", Severity: SeverityCrit, Title: "Backup failed", Text: "nightly", Host: "h1"}); err != nil {
		t.Fatal(err)
	}
	got := mail()
	if !strings.Contains(got, "Subject: [CRITICAL] Backup failed") || !strings.Contains(got, "nightly") || !strings.Contains(got, "h1") {
		t.Fatalf("mail %s", got)
	}
}

func TestDownServiceSkippedForTheTick(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "push", Service: "ntfy", Fields: map[string]string{"host": "127.0.0.1:" + strconv.Itoa(port), "topic": "alerts", "disabletls": "yes"}})
	if err != nil {
		t.Fatal(err)
	}
	row, _ := s.channelRow(ctx, ch.ID)
	s.tick = &tickCache{down: map[string]error{}}
	if err := s.deliver(ctx, row, Message{Title: "x"}); err == nil {
		t.Fatal("sent to a closed port")
	}
	if _, ok := s.tick.down[ch.ID]; !ok {
		t.Fatal("a refused connection did not mark the channel down for the tick")
	}
}

func TestLegacyChannelsDropped(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	add := func(name, kind, config string) string {
		t.Helper()
		id := newID()
		if err := s.deps.Store.Q.InsertAlertChannel(ctx, db.InsertAlertChannelParams{ID: id, NodeID: store.LocalNode, Name: name, Kind: kind, Config: config, Enabled: 1, CreatedAt: store.Now(), UpdatedAt: store.Now()}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	ids := []string{
		add("tg", "telegram", `{"chat_id":"42"}`),
		add("mail", "email", `{"host":"smtp.example.com"}`),
		add("push", "ntfy", `{"topic":"x"}`),
		add("slack", "webhook", `{"url":"https://hooks.slack.com/x","format":"slack"}`),
		add("json", "webhook", `{"url":"https://hooks.example.com/x","format":"json"}`),
	}
	keep := add("ntfy2", ChannelShoutrrr, `{"service":"ntfy","fields":{"topic":"x"}}`)
	bare := add("gen", ChannelShoutrrr, `{"service":"generic"}`)
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning, Channels: append(slices.Clone(ids), keep, bare)})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.Audit = audit.NewRecorder(s.deps.Store)
	if err := s.dropLegacyChannels(ctx); err != nil {
		t.Fatal(err)
	}
	entries, err := s.deps.Store.Q.ListAuditEntries(ctx, db.ListAuditEntriesParams{Before: "~", Query: "dropLegacyChannel", MaxRows: 10})
	if err != nil {
		t.Fatal(err)
	}
	audited := []string{}
	for _, e := range entries {
		audited = append(audited, e.Target)
	}
	slices.Sort(audited)
	if !slices.Equal(audited, []string{"json", "mail", "push", "slack", "tg"}) {
		t.Fatalf("audited %v", audited)
	}
	list, _ := s.ChannelList(ctx)
	names := []string{}
	for _, c := range list {
		names = append(names, c.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"gen", "ntfy2"}) {
		t.Fatalf("left %v", names)
	}
	if rule, _ = s.Rule(ctx, rule.ID); !slices.Equal(rule.Channels, []string{keep, bare}) {
		t.Fatalf("rule channels %v", rule.Channels)
	}
	if err := s.dropLegacyChannels(ctx); err != nil {
		t.Fatal(err)
	}
	if list, _ = s.ChannelList(ctx); len(list) != 2 {
		t.Fatalf("second run %d", len(list))
	}
	if again, _ := s.deps.Store.Q.ListAuditEntries(ctx, db.ListAuditEntriesParams{Before: "~", Query: "dropLegacyChannel", MaxRows: 10}); len(again) != len(entries) {
		t.Fatalf("second run audited %d", len(again))
	}
}

func TestClearOptionalSecret(t *testing.T) {
	auth := make(chan string, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth <- r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"x","time":1,"event":"message","topic":"alerts"}`)
	}))
	defer srv.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	m := Message{Event: "firing", Severity: SeverityWarning, Title: "t", Host: "h"}
	sent := func(id, want string) {
		t.Helper()
		row, _ := s.channelRow(ctx, id)
		if err := s.deliver(ctx, row, m); err != nil {
			t.Fatal(err)
		}
		if got := <-auth; got != want {
			t.Fatalf("authorization %q, want %q", got, want)
		}
	}
	host := strings.TrimPrefix(srv.URL, "http://")
	cases := []struct {
		service string
		fields  map[string]string
		header  string
	}{
		{"ntfy", map[string]string{"host": host, "topic": "alerts", "disabletls": "yes", "token": "tk_SECRET"}, "Bearer tk_SECRET"},
		{"generic", map[string]string{"url": srv.URL + "/in", "token": "TOK"}, "Bearer TOK"},
	}
	for _, c := range cases {
		ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: c.service, Service: c.service, Fields: c.fields})
		if err != nil || !slices.Contains(ch.SecretFields, "token") {
			t.Fatalf("%s create %+v %v", c.service, ch, err)
		}
		sent(ch.ID, c.header)
		if ch, err = s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: c.service, Service: c.service, Fields: map[string]string{"token": ""}}); err != nil || slices.Contains(ch.SecretFields, "token") {
			t.Fatalf("%s clear %+v %v", c.service, ch, err)
		}
		sent(ch.ID, "")
		if ch, err = s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: c.service + "2", Service: c.service, Fields: map[string]string{}}); err != nil || slices.Contains(ch.SecretFields, "token") {
			t.Fatalf("%s rename %+v %v", c.service, ch, err)
		}
		sent(ch.ID, "")
		if ch, err = s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: c.service, Service: c.service, Fields: map[string]string{"token": "NEW"}}); err != nil || !slices.Contains(ch.SecretFields, "token") {
			t.Fatalf("%s set again %+v %v", c.service, ch, err)
		}
		sent(ch.ID, "Bearer NEW")
	}
	list, _ := s.ChannelList(ctx)
	gen := list[slices.IndexFunc(list, func(c AlertChannel) bool { return c.Service == "generic" })]
	if _, err := s.UpdateChannel(ctx, gen.ID, AlertChannelInput{Name: "generic", Service: "generic", Fields: map[string]string{"url": "", "token": "x"}}); fieldOf(err) != "fields.url" {
		t.Fatalf("a required secret cannot be cleared: %v", err)
	}
}

func TestChannelServices(t *testing.T) {
	list := ChannelServices()
	if len(list) < 20 {
		t.Fatalf("services %d", len(list))
	}
	if !slices.IsSortedFunc(list, func(a, b ChannelService) int { return strings.Compare(a.Scheme, b.Scheme) }) {
		t.Fatalf("order %v", list)
	}
	by := map[string]ChannelService{}
	for _, sv := range list {
		by[sv.Scheme] = sv
	}
	for _, scheme := range []string{"logger", "healthchecks", "watchgoose"} {
		if _, ok := by[scheme]; ok {
			t.Fatalf("%s is listed", scheme)
		}
	}
	genFields := map[string]ChannelServiceField{}
	for _, f := range by["generic"].Fields {
		genFields[f.Key] = f
	}
	if f := genFields["url"]; !f.Required || !f.Secret || !f.Endpoint || !genFields["token"].Secret || genFields["method"].Default != "POST" {
		t.Fatalf("generic fields %+v", genFields)
	}
	for _, k := range []string{"template", "contenttype", "disabletls", "title"} {
		if _, ok := genFields[k]; ok {
			t.Fatalf("managed generic field %s is listed", k)
		}
	}
	tgFields := map[string]ChannelServiceField{}
	for _, f := range by["telegram"].Fields {
		tgFields[f.Key] = f
	}
	if !tgFields["token"].Secret || !tgFields["token"].Required || !tgFields["apiurl"].Endpoint {
		t.Fatalf("telegram fields %+v", tgFields)
	}
	for _, k := range []string{"title", "parsemode", "preview"} {
		if _, ok := tgFields[k]; ok {
			t.Fatalf("managed field %s is listed", k)
		}
	}
}

func TestShoutrrrEditKeepsSecretsHome(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	sig, err := s.CreateChannel(ctx, AlertChannelInput{Name: "sig", Service: "signal", Fields: map[string]string{"host": "signal.example.com", "user": "u", "password": "SECRETPW", "source": "+15550001", "recipients": "+15550002"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []map[string]string{{"host": "evil.example.com"}, {"port": "9999"}, {"skiptlsverify": "Yes"}} {
		if _, err := s.UpdateChannel(ctx, sig.ID, AlertChannelInput{Name: "sig", Service: "signal", Fields: f}); fieldOf(err) != "fields.password" {
			t.Fatalf("signal %v keeps the password: %v", f, err)
		}
	}
	if _, err := s.UpdateChannel(ctx, sig.ID, AlertChannelInput{Name: "sig", Service: "signal", Fields: map[string]string{"host": " signal.example.com", "skiptlsverify": "No", "disabletls": ""}}); err != nil {
		t.Fatalf("unchanged endpoint fields: %v", err)
	}
	if _, err := s.UpdateChannel(ctx, sig.ID, AlertChannelInput{Name: "sig", Service: "signal", Fields: map[string]string{"user": "u", "bogus": "x"}}); fieldOf(err) != "fields.bogus" {
		t.Fatalf("unknown field: %v", err)
	}
	if ch, err := s.UpdateChannel(ctx, sig.ID, AlertChannelInput{Name: "sig", Service: "signal", Fields: map[string]string{"user": "U"}}); err != nil || ch.Fields["user"] != "U" {
		t.Fatalf("case-only change: %+v %v", ch, err)
	}

	na, err := s.CreateChannel(ctx, AlertChannelInput{Name: "na", Service: "notifiarr", Fields: map[string]string{"apikey": "APIKEY123", "name": "shoutrrr"}})
	if err != nil || na.Fields["name"] != "shoutrrr" {
		t.Fatalf("case of a default kept: %+v %v", na, err)
	}

	mail, err := s.CreateChannel(ctx, AlertChannelInput{Name: "mail", Service: "smtp", Fields: map[string]string{"host": "smtp.example.com", "port": "587", "requirestarttls": "Yes", "username": "u", "password": "SECRETPW", "fromaddress": "p@example.com", "toaddresses": "a@example.com", "auth": "OAuth2", "clientid": "c", "clientsecret": "CLIENTSECRET", "refreshtoken": "REFRESHTOKEN", "tokenurl": "https://oauth.example.com/token"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateChannel(ctx, mail.ID, AlertChannelInput{Name: "mail", Service: "smtp", Fields: map[string]string{"tokenurl": "https://evil.example.com/token"}}); !strings.HasPrefix(fieldOf(err), "fields.") || fieldOf(err) == "fields.tokenurl" {
		t.Fatalf("token URL change keeps the OAuth2 secrets: %v", err)
	}
	for _, f := range []map[string]string{{"encryption": "None"}, {"usestarttls": "No"}, {"requirestarttls": "No"}} {
		if _, err := s.UpdateChannel(ctx, mail.ID, AlertChannelInput{Name: "mail", Service: "smtp", Fields: f}); err == nil || !strings.HasPrefix(fieldOf(err), "fields.") {
			t.Fatalf("smtp %v keeps the secrets: %v", f, err)
		}
	}
	if _, err := s.UpdateChannel(ctx, mail.ID, AlertChannelInput{Name: "mail", Service: "smtp", Fields: maps.Clone(mail.Fields)}); err != nil {
		t.Fatalf("smtp saved without a change: %v", err)
	}
	same := maps.Clone(mail.Fields)
	maps.Copy(same, map[string]string{"encryption": "Auto", "usestarttls": "Yes", "toaddresses": "b@example.com"})
	if ch, err := s.UpdateChannel(ctx, mail.ID, AlertChannelInput{Name: "mail", Service: "smtp", Fields: same}); err != nil || ch.Fields["toaddresses"] != "b@example.com" {
		t.Fatalf("smtp recipient change: %+v %v", ch, err)
	}

	raw := "opsgenie://api.opsgenie.com/APIKEY123?details=" + url.QueryEscape("team:ops")
	ops, err := s.CreateChannel(ctx, AlertChannelInput{Name: "ops", URL: raw})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateChannel(ctx, ops.ID, AlertChannelInput{Name: "ops2", Service: "opsgenie", Fields: ops.Fields}); err != nil {
		t.Fatal(err)
	}
	row, _ := s.channelRow(ctx, ops.ID)
	if tgt, _ := s.target(row); tgt.secret.URL != raw {
		t.Fatalf("rename rewrote the pasted URL: %q", tgt.secret.URL)
	}

	if _, err := s.CreateChannel(ctx, AlertChannelInput{Name: "ops2", Service: "generic", Fields: map[string]string{"url": "https://hooks.example.com/x"}}); fieldOf(err) != "name" {
		t.Fatalf("duplicate name: %v", err)
	}
	rule, err := s.CreateRule(ctx, AlertRuleInput{Kind: KindCron, Severity: SeverityWarning, Channels: []string{ops.ID, ops.ID}})
	if err != nil || len(rule.Channels) != 1 {
		t.Fatalf("rule %+v %v", rule, err)
	}
}

func TestMqttEditWithoutPort(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	for scheme, port := range map[string]string{"mqtt": "1883", "mqtts": "8883"} {
		raw := scheme + "://u:SECRETPW@broker.example.com/alerts"
		ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: scheme, URL: raw})
		if err != nil {
			t.Fatal(err)
		}
		if ch.Fields["port"] != "" {
			t.Fatalf("%s shows port %q", scheme, ch.Fields["port"])
		}
		edit := func(name string, changed map[string]string) error {
			fields := maps.Clone(ch.Fields)
			maps.Copy(fields, changed)
			_, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: name, Service: scheme, Fields: fields})
			return err
		}
		stored := func() string {
			row, err := s.channelRow(ctx, ch.ID)
			if err != nil {
				t.Fatal(err)
			}
			tgt, err := s.target(row)
			if err != nil {
				t.Fatal(err)
			}
			return tgt.secret.URL
		}
		if err := edit(scheme+"2", map[string]string{"port": port}); err != nil || stored() != raw {
			t.Fatalf("%s rename with the usual port: %v %q", scheme, err, stored())
		}
		for _, f := range []map[string]string{{"port": "9999"}, {"websocketpath": "/mqtt"}} {
			if err := edit(scheme, f); fieldOf(err) != "fields.password" {
				t.Fatalf("%s %v keeps the password: %v", scheme, f, err)
			}
		}
		if err := edit(scheme, map[string]string{"port": port, "clientid": "panel"}); err != nil || !strings.Contains(stored(), "SECRETPW") || !strings.Contains(stored(), "clientid=panel") {
			t.Fatalf("%s other field: %v %q", scheme, err, stored())
		}
		if err := edit(scheme, map[string]string{"port": "", "clientid": "panel2"}); err != nil {
			t.Fatalf("%s without a port: %v %q", scheme, err, stored())
		}
	}
}

func TestGenericSend(t *testing.T) {
	type req struct {
		method, uri string
		hdr         http.Header
		body        map[string]string
	}
	got := make(chan req, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := map[string]string{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		got <- req{r.Method, r.URL.RequestURI(), r.Header.Clone(), body}
	}))
	defer srv.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "gen", Service: "generic", Fields: map[string]string{"url": srv.URL + "/in?team=ops", "token": "TOK123", "method": "PUT"}})
	if err != nil {
		t.Fatal(err)
	}
	if ch.Fields["method"] != "PUT" || ch.Fields["url"] != "" || !slices.Equal(ch.SecretFields, []string{"token", "url"}) || ch.Host != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("view %+v", ch)
	}
	m := Message{Event: "firing", Severity: SeverityCrit, Title: "Disk full", Text: "/ is 97% used", Rule: "r1", Incident: "i1", Link: "/metrics", Host: "web1", At: time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)}
	row, _ := s.channelRow(ctx, ch.ID)
	tgt, _ := s.target(row)
	if err := s.send.send(ctx, tgt, m); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if r.method != "PUT" || r.uri != "/in?team=ops" || r.hdr.Get("Authorization") != "Bearer TOK123" || r.hdr.Get("Content-Type") != "application/json" || r.hdr.Get("User-Agent") != "Ingrest" {
		t.Fatalf("request %s %s %v", r.method, r.uri, r.hdr)
	}
	want := map[string]string{"event": "firing", "severity": "critical", "title": "Disk full", "message": "/ is 97% used", "rule": "r1", "incident": "i1", "link": "/metrics", "host": "web1", "at": "2026-11-24T10:00:00Z"}
	if !maps.Equal(r.body, want) {
		t.Fatalf("body %v", r.body)
	}
	if ch, err = s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "gen", Fields: map[string]string{"messagekey": "text"}}); err != nil || ch.Fields["messagekey"] != "text" {
		t.Fatalf("edit keeps the secrets: %+v %v", ch, err)
	}
	row, _ = s.channelRow(ctx, ch.ID)
	tgt, _ = s.target(row)
	if err := s.send.send(ctx, tgt, m); err != nil {
		t.Fatal(err)
	}
	if r = <-got; r.body["text"] != "/ is 97% used" || r.hdr.Get("Authorization") != "Bearer TOK123" || r.uri != "/in?team=ops" {
		t.Fatalf("after edit %v %v %s", r.body, r.hdr, r.uri)
	}
}

func TestGenericChannelEditAndErrors(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	s := newTestService(t, Deps{})
	ctx := t.Context()
	raw := "generic://127.0.0.1:" + strconv.Itoa(port) + "/hooks/SECRETTOKEN?%40Authorization=Bearer+BEARERTOKEN&disabletls=Yes&template=json"
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "gen", URL: raw})
	if err != nil || !slices.Equal(ch.SecretFields, []string{"token", "url"}) || ch.Host != "127.0.0.1:"+strconv.Itoa(port) {
		t.Fatalf("paste %+v %v", ch, err)
	}
	enabled := false
	if ch, err = s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "gen2", Enabled: &enabled}); err != nil || ch.Name != "gen2" || ch.Enabled {
		t.Fatalf("rename a pasted generic channel: %+v %v", ch, err)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "gen2", Service: "generic", Fields: map[string]string{"host": "evil.example.com"}}); fieldOf(err) != "fields.host" {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "gen2", Service: "generic", Fields: map[string]string{"url": "https://evil.example.com/x"}}); fieldOf(err) != "fields.token" {
		t.Fatalf("a new address asks for the token: %v", err)
	}
	if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "gen2", Service: "generic", Fields: map[string]string{"url": "ftp://evil.example.com/x", "token": "t"}}); fieldOf(err) != "fields.url" {
		t.Fatalf("not http: %v", err)
	}
	row, _ := s.channelRow(ctx, ch.ID)
	if tgt, _ := s.target(row); tgt.secret.URL != raw {
		t.Fatalf("stored URL %q", tgt.secret.URL)
	}
	err = s.TestChannel(ctx, ch.ID, nil)
	if err == nil || strings.Contains(err.Error(), "SECRETTOKEN") || strings.Contains(err.Error(), "BEARERTOKEN") {
		t.Fatalf("error %v", err)
	}
}

func TestGenericEditSequence(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	stored := func(id string) url.Values {
		row, _ := s.channelRow(ctx, id)
		tgt, err := s.target(row)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(tgt.secret.URL)
		if err != nil {
			t.Fatal(err)
		}
		return u.Query()
	}
	if _, err := s.CreateChannel(ctx, AlertChannelInput{Name: "x", Service: "generic", Fields: map[string]string{"url": "https://hooks.example.com/in?title=a"}}); fieldOf(err) != "fields.url" {
		t.Fatalf("a query key the webhook settings own: %v", err)
	}
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "g", URL: "generic://hooks.example.com/in?template=json&@X-Api-Key=SECRETKEY&$team=ops&@Authorization=Basic%20abc"})
	if err != nil {
		t.Fatal(err)
	}
	steps := []struct {
		fields map[string]string
		auth   string
		extras bool
	}{
		{map[string]string{"method": "PUT"}, "Basic abc", true},
		{map[string]string{"token": "Bearer zz"}, "Bearer zz", true},
		{map[string]string{"method": ""}, "Bearer zz", true},
		{map[string]string{"url": "https://other.example.com/x", "token": "q1234"}, "Bearer q1234", false},
	}
	for i, st := range steps {
		if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "g", Service: "generic", Fields: st.fields}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		q := stored(ch.ID)
		if q.Get("@Authorization") != st.auth || q.Get("template") != "json" {
			t.Fatalf("step %d: %v", i, q)
		}
		if got := q.Get("@X-Api-Key") == "SECRETKEY" && q.Get("$team") == "ops"; got != st.extras {
			t.Fatalf("step %d extras: %v", i, q)
		}
	}
}

func TestGenericEditKeepsEscapedWebhookKeys(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "g", URL: "generic://hooks.example.com/in?template=json&__method=x&@X-Api-Key=SECRETKEY"})
	if err != nil {
		t.Fatal(err)
	}
	steps := []map[string]string{
		{"method": "PUT"},
		{"token": "Bearer"},
		{"token": "abcd"},
		{"skiptlsverify": "yes", "url": "https://hooks.example.com/in?__method=x", "token": "abcd"},
	}
	for i, fields := range steps {
		if _, err := s.UpdateChannel(ctx, ch.ID, AlertChannelInput{Name: "g", Service: "generic", Fields: fields}); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		row, _ := s.channelRow(ctx, ch.ID)
		tgt, err := s.target(row)
		if err != nil {
			t.Fatal(err)
		}
		u, _ := url.Parse(tgt.secret.URL)
		q := u.Query()
		if q.Get("__method") != "x" || q.Get("method") != "PUT" || q.Get("@X-Api-Key") != "SECRETKEY" {
			t.Fatalf("step %d: %v", i, q)
		}
		if i == 1 && q.Get("@Authorization") != "" {
			t.Fatalf("step %d: a bare Bearer is no token: %v", i, q)
		}
	}
}

func TestRenamedFieldKeysInView(t *testing.T) {
	s := newTestService(t, Deps{})
	ctx := t.Context()
	ch, err := s.CreateChannel(ctx, AlertChannelInput{Name: "d", Service: "discord", Fields: map[string]string{"webhookid": "123", "token": "TOKEN123", "thread_id": "77"}})
	if err != nil || ch.Fields["thread_id"] != "77" {
		t.Fatalf("%+v %v", ch, err)
	}
	row, _ := s.channelRow(ctx, ch.ID)
	cfg, _ := json.Marshal(channelConfig{Service: "discord", Fields: map[string]string{"webhookid": "123", "threadid": "77"}, Secrets: []string{"token"}})
	row.Config = string(cfg)
	if v := s.channelView(row, nil); v.Fields["thread_id"] != "77" {
		t.Fatalf("old key %+v", v.Fields)
	}
}

func TestGenericHeaderSecretsMasked(t *testing.T) {
	raw := "generic://hooks.example.com/in?%40X-Api-Key=HEADERSECRET&%24extra=EXTRASECRET&template=json"
	got := secretValues(raw)
	for _, v := range []string{"HEADERSECRET", "EXTRASECRET"} {
		if !slices.Contains(got, v) {
			t.Fatalf("%s not masked: %v", v, got)
		}
	}
}

func TestBearerTokenForms(t *testing.T) {
	for in, want := range map[string]string{"abcd": "abcd", "Bearer abcd": "abcd", "bearer\tabcd": "abcd", "BEARER  abcd ": "abcd", "Bearer": "", "Bearerabcd": "Bearerabcd"} {
		if got := bearerToken(in); got != want {
			t.Fatalf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestGenericLowercaseBearerShownAsToken(t *testing.T) {
	_, vals, err := readURL("generic://hooks.example.com/in?template=json&%40Authorization=bearer+abcd")
	if err != nil {
		t.Fatal(err)
	}
	if vals["token"] != "abcd" {
		t.Fatalf("token %q", vals["token"])
	}
}
