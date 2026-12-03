package edge

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/engine"
)

func TestStaticStatus(t *testing.T) {
	got := staticStatus(`a "b" \c $request_id $status $host $time_iso8601x $`, 502)
	want := `a "b" \c $request_id 502 $host $time_iso8601x $`
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestStubValidate(t *testing.T) {
	cases := []struct {
		code string
		st   EdgeStub
		ok   bool
	}{
		{"503", EdgeStub{Mode: StubModeSimple, Title: "Down", Refresh: true}, true},
		{"404", EdgeStub{Mode: StubModeSimple, Title: "x", Refresh: true}, false},
		{"404", EdgeStub{Mode: StubModeSimple, Title: "x", LinkURL: "/", LinkText: "Home"}, true},
		{"404", EdgeStub{Mode: StubModeSimple, Title: "x", LinkURL: "javascript:alert(1)", LinkText: "Home"}, false},
		{"404", EdgeStub{Mode: StubModeSimple, Title: "x", LinkURL: "//evil.example", LinkText: "Home"}, false},
		{"404", EdgeStub{Mode: StubModeSimple, Title: "x", LinkURL: "https://status.example.com"}, false},
		{"403", EdgeStub{Mode: StubModeHTML, HTML: "<h1>no</h1>"}, true},
		{"pow", EdgeStub{Mode: StubModeHTML, HTML: "<h1>no</h1>"}, false},
		{"pow", EdgeStub{Mode: StubModeSimple, Title: "Wait"}, true},
		{"500", EdgeStub{Mode: StubModeSimple, Title: "x"}, false},
		{"503", EdgeStub{Mode: StubModeSimple}, false},
	}
	for i, c := range cases {
		if err := c.st.Validate(c.code); (err == nil) != c.ok {
			t.Errorf("case %d (%s): err=%v", i, c.code, err)
		}
	}
}

func TestPreviewStub(t *testing.T) {
	html, _, err := PreviewStub("503", EdgeStub{Mode: StubModeHTML, HTML: "<p>$status $request_id $ $host</p>"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(html, "<p>503 a1f3") || !strings.HasSuffix(html, " $ $host</p>") {
		t.Fatalf("preview: %s", html)
	}
	html, _, err = PreviewStub("404", builtinStubs["404"]["ru"])
	if err != nil || !strings.Contains(html, `lang="ru"`) || !strings.Contains(html, `href="/"`) || !strings.Contains(html, "HTTP 404") {
		t.Fatalf("builtin preview: %v %s", err, html)
	}
}

func TestTuningValidate(t *testing.T) {
	if err := DefaultTuning().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := DefaultTuning()
	bad.RlimitNofile = 2048
	if bad.Validate() == nil {
		t.Error("rlimit below connections must fail")
	}
	bad = DefaultTuning()
	bad.DefaultServer = "drop"
	if bad.Validate() == nil {
		t.Error("unknown default server must fail")
	}
	if !reflect.DeepEqual((Settings{}).tuning(), DefaultTuning()) {
		t.Error("empty tuning must fall back to defaults")
	}
}

func TestRenderTuning(t *testing.T) {
	m, _ := newTestManager(t, newFakeRuntime(engine.Docker))
	tu := DefaultTuning()
	tu.Workers, tu.MultiAccept, tu.Reuseport, tu.Sendfile, tu.DefaultServer, tu.OpenFileCache = 4, true, true, false, DefaultStub, 5000
	files, _, err := m.render(t.Context(), Settings{Tuning: tu}, Bundle{})
	if err != nil {
		t.Fatal(err)
	}
	s := string(files[ConfFile])
	for _, want := range []string{
		"worker_processes 4;",
		"multi_accept on;",
		"open_file_cache max=5000 inactive=60s;",
		"listen 80 default_server reuseport;",
		"ssl_certificate " + m.paths.Certs + "/_default/cert.pem;",
		StubServe(421),
		`require("ingrest.stubs").load("` + m.paths.Conf + "/versions/" + versionToken + `/stubs")`,
		"include " + m.paths.Conf + "/versions/" + versionToken + "/stubs/http.conf;",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in\n%s", want, s)
		}
	}
	if strings.Contains(s, "sendfile") || strings.Contains(s, "ssl_reject_handshake") {
		t.Fatalf("unexpected directives:\n%s", s)
	}
	if files[StubsServerFile] == nil {
		t.Fatal("stub snippet missing")
	}
}

func TestStubLanguagesAreComplete(t *testing.T) {
	langs := StubLangs()
	if len(langs) < 2 || langs[0].Code != stubDefaultLang {
		t.Fatalf("languages: %+v", langs)
	}
	for _, l := range langs {
		src := stubLangs[l.Code]
		if l.Name == "" || !strings.Contains(src.Note, "{seconds}") || src.PowFail == "" || src.PowJS == "" {
			t.Errorf("%s: incomplete language file", l.Code)
		}
		for _, code := range StubCodes {
			if err := builtinStubs[code][l.Code].Validate(code); err != nil {
				t.Errorf("%s/%s: %v", l.Code, code, err)
			}
		}
		if len(src.Pages) != len(StubCodes) {
			t.Errorf("%s: %d pages, want %d", l.Code, len(src.Pages), len(StubCodes))
		}
	}
}

func TestStubEditSequence(t *testing.T) {
	var pages map[string]map[string]EdgeStub
	check := func(step string, want map[string]string) {
		t.Helper()
		files, err := renderStubs(Settings{StubPages: pages})
		if err != nil {
			t.Fatal(err)
		}
		for text, lang := range want {
			page := string(files[fmt.Sprintf(stubPageFile, lang, 404)])
			if !strings.Contains(page, text) || !strings.Contains(page, "<!doctype html>") {
				t.Errorf("%s: %s page lacks %q", step, lang, text)
			}
		}
		for _, name := range slices.Collect(maps.Keys(files)) {
			if strings.HasSuffix(name, ".conf") && strings.Contains(string(files[name]), "<!doctype") {
				t.Errorf("%s: %s holds a page", step, name)
			}
		}
	}
	builtinEN, builtinRU := builtinStubs["404"]["en"].Title, builtinStubs["404"]["ru"].Title
	set := func(lang, title string) {
		pages = withStub(pages, "404", func(p map[string]EdgeStub) {
			p[lang] = EdgeStub{Mode: StubModeSimple, Lang: lang, Title: title}
		})
	}
	reset := func(lang string) {
		pages = withStub(pages, "404", func(p map[string]EdgeStub) {
			if lang == "" {
				clear(p)
			}
			delete(p, lang)
		})
	}
	set("ru", "Нет такой")
	check("save ru", map[string]string{builtinEN: "en", "Нет такой": "ru"})
	set("en", "No such page")
	check("save en", map[string]string{"No such page": "en", "Нет такой": "ru"})
	reset("ru")
	check("reset ru", map[string]string{"No such page": "en", builtinRU: "ru"})
	reset("")
	check("reset all", map[string]string{builtinEN: "en", builtinRU: "ru"})
	if len(pages) != 0 {
		t.Fatalf("reset must leave nothing: %+v", pages)
	}
}

func stubIndexOf(t *testing.T, files map[string][]byte) stubIndex {
	t.Helper()
	var idx stubIndex
	if err := json.Unmarshal(files[stubManifest], &idx); err != nil {
		t.Fatal(err)
	}
	return idx
}

func TestStubCSPPerLanguage(t *testing.T) {
	files, err := renderStubs(Settings{StubPages: map[string]map[string]EdgeStub{"404": {"ru": {Mode: StubModeHTML, Lang: "ru", HTML: "<h1>no</h1>"}}}})
	if err != nil {
		t.Fatal(err)
	}
	html, err := stubPage("502", builtinStubs["502"]["en"])
	if err != nil {
		t.Fatal(err)
	}
	css := html[strings.Index(html, "<style>")+7 : strings.Index(html, "</style>")]
	sum := sha256.Sum256([]byte(css))
	want := "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; base-uri 'none'; form-action 'none'"
	idx := stubIndexOf(t, files)
	if idx.Pages["404"]["ru"] != "" {
		t.Fatalf("custom HTML must carry no CSP: %q", idx.Pages["404"]["ru"])
	}
	for status, lang := range map[string]string{"404": "en", "502": "ru", "504": "en"} {
		if idx.Pages[status][lang] != want {
			t.Fatalf("%s/%s: %q", status, lang, idx.Pages[status][lang])
		}
	}
}

func TestStubFiles(t *testing.T) {
	big := strings.Repeat("я", maxStubHTML/2) + "$"
	if len(big) > maxStubHTML+1 {
		t.Fatal("test page too large")
	}
	page := EdgeStub{Mode: StubModeHTML, Lang: "en", HTML: big[:maxStubHTML-len("<p>$status $request_id $host</p>")] + "<p>$status $request_id $host</p>"}
	page.HTML = strings.ToValidUTF8(page.HTML, "")
	if err := page.Validate("502"); err != nil {
		t.Fatal(err)
	}
	over := page
	over.HTML = strings.Repeat("x", maxStubHTML+1)
	if err := over.Validate("502"); err == nil {
		t.Fatal("over 64 KiB must be refused")
	}
	files, err := renderStubs(Settings{StubPages: map[string]map[string]EdgeStub{"502": {"en": page}}})
	if err != nil {
		t.Fatal(err)
	}
	for status, label := range map[int]string{502: "<p>502 $request_id $host</p>", 504: "<p>504 $request_id $host</p>"} {
		if got := string(files[fmt.Sprintf(stubPageFile, "en", status)]); !strings.HasSuffix(got, label) {
			t.Fatalf("%d: ends with %q", status, got[len(got)-40:])
		}
	}
	builtin := string(files[fmt.Sprintf(stubPageFile, "ru", 504)])
	if !strings.Contains(builtin, "HTTP 504") || strings.Contains(builtin, "$status") {
		t.Fatal("the built-in 504 page must name its own status")
	}
	h := string(files[StubsHTTPFile])
	if !strings.Contains(h, `"~*^ru([^a-z0-9]|$)" ru;`) || strings.Contains(h, "ingrest_stub_") || strings.Contains(h, "sh_pow") {
		t.Fatalf("http.conf:\n%s", h)
	}
	if srv := string(files[StubsServerFile]); !strings.Contains(srv, "error_page 502 @ingrest_502;") || !strings.Contains(srv, "location @ingrest_504 {") || !strings.Contains(srv, StubServe(404)) {
		t.Fatalf("server.conf:\n%s", srv)
	}
	re := regexp.MustCompile(`^ru([^a-z0-9]|$)`)
	for tag, want := range map[string]bool{"ru": true, "ru-RU": true, "ru;q=0.9": true, "ru,en": true, "rue": false, "run": false, "rup": false, "en-US,en;q=0.9,ru;q=0.8": false} {
		if re.MatchString(tag) != want {
			t.Fatalf("%s: want %v", tag, want)
		}
	}
	var legacy struct {
		Layout int            `json:"layout"`
		Langs  []string       `json:"langs"`
		Pages  map[string]any `json:"pages"`
		Locale []string       `json:"locales"`
	}
	if err := json.Unmarshal(files[stubManifest], &legacy); err != nil || legacy.Layout != 2 || legacy.Langs == nil || len(legacy.Langs) != 0 || legacy.Pages == nil || len(legacy.Pages) != 0 || len(legacy.Locale) < 2 {
		t.Fatalf("manifest must give Lua before layout 2 empty langs and pages: %v %+v", err, legacy)
	}
	for name := range files {
		if strings.HasPrefix(name, "stubs/pages/") || strings.HasPrefix(name, "stubs/pow.") {
			t.Fatalf("legacy stub file %s", name)
		}
	}
	var pow powTexts
	if err := json.Unmarshal(files[fmt.Sprintf(stubPowFile, "ru")], &pow); err != nil || pow.Title == "" || pow.JS == "" {
		t.Fatalf("pow texts: %v %+v", err, pow)
	}
}

func TestStubLimitsCountCharacters(t *testing.T) {
	ok := EdgeStub{Mode: StubModeSimple, Title: strings.Repeat("я", 200), Text: strings.Repeat("я", 2000)}
	if err := ok.Validate("404"); err != nil {
		t.Fatal(err)
	}
	long := ok
	long.Title += "я"
	if err := long.Validate("404"); err == nil || !strings.Contains(err.Error(), "200") {
		t.Fatalf("title: %v", err)
	}
	long = ok
	long.Text += "я"
	if err := long.Validate("404"); err == nil || !strings.Contains(err.Error(), "2000") {
		t.Fatalf("text: %v", err)
	}
}

func TestPreviewSource(t *testing.T) {
	html, source, err := PreviewStub("502", EdgeStub{Mode: StubModeSimple, Title: "Down"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(source, "HTTP $status") || !strings.Contains(html, "HTTP 502") {
		t.Fatalf("source keeps the variable, the preview shows the value")
	}
}
