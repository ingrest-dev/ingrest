package edge

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	StubPoW         = "pow"
	StubModeSimple  = "simple"
	StubModeHTML    = "html"
	StubsHTTPFile   = "stubs/http.conf"
	StubsServerFile = "stubs/server.conf"
	StubsStateFile  = "stubs/settings.json"
	stubManifest    = "stubs/manifest.json"
	stubPageFile    = "stubs/%s/%d.html"
	stubPowFile     = "stubs/%s/pow.json"
	stubDefaultLang = "en"
	stubRefresh     = 30
	maxStubHTML     = 64 << 10
	maxStubTitle    = 200
	maxStubText     = 2000
)

//go:embed stubs
var stubFS embed.FS

var (
	StubCodes      = []string{"503", "502", "404", "421", "403", StubPoW}
	stubVars       = []string{"status", "request_id", "time_iso8601"}
	stubErrorPages = []int{403, 404, 502, 503, 504}
	stubSrc        = readStubFile("page.html")
	stubLangs      = loadStubLangs()
	builtinStubs   = stubPagesByCode()
)

type EdgeStub struct {
	Mode     string `json:"mode" enum:"simple,html"`
	Lang     string `json:"lang,omitempty" doc:"Language of this version, one of the languages in the stub list; default en"`
	Title    string `json:"title,omitempty" maxLength:"200"`
	Text     string `json:"text,omitempty" maxLength:"2000"`
	LinkText string `json:"link_text,omitempty" maxLength:"100"`
	LinkURL  string `json:"link_url,omitempty" maxLength:"2048" doc:"http(s) URL or a path starting with /"`
	Refresh  bool   `json:"refresh,omitempty" doc:"Reload the page every 30 seconds (502 and 503)"`
	HTML     string `json:"html,omitempty" maxLength:"65536" doc:"Whole page for mode html; not available for pow"`
}

type EdgeStubLang struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

type stubLang struct {
	Name    string              `json:"name"`
	Note    string              `json:"note"`
	PowFail string              `json:"pow_fail"`
	PowJS   string              `json:"pow_js"`
	Pages   map[string]EdgeStub `json:"pages"`
}

func readStubFile(name string) string {
	data, err := stubFS.ReadFile("stubs/" + name)
	if err != nil {
		panic(err)
	}
	return string(data)
}

func loadStubLangs() map[string]stubLang {
	entries, err := stubFS.ReadDir("stubs")
	if err != nil {
		panic(err)
	}
	out := map[string]stubLang{}
	for _, e := range entries {
		lang, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		var l stubLang
		if err := json.Unmarshal([]byte(readStubFile(e.Name())), &l); err != nil {
			panic(fmt.Errorf("stubs/%s: %w", e.Name(), err))
		}
		for code, st := range l.Pages {
			st.Mode, st.Lang = StubModeSimple, lang
			l.Pages[code] = st
		}
		out[lang] = l
	}
	return out
}

func stubPagesByCode() map[string]map[string]EdgeStub {
	out := map[string]map[string]EdgeStub{}
	for lang, l := range stubLangs {
		for code, st := range l.Pages {
			if out[code] == nil {
				out[code] = map[string]EdgeStub{}
			}
			out[code][lang] = st
		}
	}
	return out
}

func stubLangCodes() []string {
	out := []string{stubDefaultLang}
	for lang := range stubLangs {
		if lang != stubDefaultLang {
			out = append(out, lang)
		}
	}
	slices.Sort(out[1:])
	return out
}

func StubLangs() []EdgeStubLang {
	codes := stubLangCodes()
	out := make([]EdgeStubLang, 0, len(codes))
	for _, c := range codes {
		out = append(out, EdgeStubLang{Code: c, Name: stubLangs[c].Name})
	}
	return out
}

func ValidStubCode(code string) bool { return slices.Contains(StubCodes, code) }

func (st EdgeStub) Validate(code string) error {
	if !ValidStubCode(code) {
		return fmt.Errorf("%w: unknown stub %q", ErrInvalid, code)
	}
	for _, s := range []string{st.Title, st.Text, st.LinkText, st.LinkURL, st.HTML} {
		if strings.ContainsRune(s, 0) {
			return fmt.Errorf("%w: stub text must not contain NUL", ErrInvalid)
		}
	}
	if _, ok := stubLangs[st.Lang]; !ok && st.Lang != "" {
		return fmt.Errorf("%w: unknown stub language %q", ErrInvalid, st.Lang)
	}
	switch st.Mode {
	case StubModeSimple:
		if strings.TrimSpace(st.Title) == "" {
			return fmt.Errorf("%w: title is required", ErrInvalid)
		}
		if utf8.RuneCountInString(st.Title) > maxStubTitle {
			return fmt.Errorf("%w: title is over %d characters", ErrInvalid, maxStubTitle)
		}
		if utf8.RuneCountInString(st.Text) > maxStubText {
			return fmt.Errorf("%w: text is over %d characters", ErrInvalid, maxStubText)
		}
		if st.LinkURL != "" {
			if code == StubPoW {
				return fmt.Errorf("%w: the challenge page has no link", ErrInvalid)
			}
			if !validLink(st.LinkURL) {
				return fmt.Errorf("%w: link must be an http(s) URL or a path starting with /", ErrInvalid)
			}
			if strings.TrimSpace(st.LinkText) == "" {
				return fmt.Errorf("%w: link text is required", ErrInvalid)
			}
		}
		if st.Refresh && code != "502" && code != "503" {
			return fmt.Errorf("%w: auto refresh is only for 502 and 503", ErrInvalid)
		}
	case StubModeHTML:
		if code == StubPoW {
			return fmt.Errorf("%w: the challenge page only takes a title and text", ErrInvalid)
		}
		if strings.TrimSpace(st.HTML) == "" {
			return fmt.Errorf("%w: html is required", ErrInvalid)
		}
		if len(st.HTML) > maxStubHTML {
			return fmt.Errorf("%w: html is over 64 KiB", ErrInvalid)
		}
	default:
		return fmt.Errorf("%w: mode must be simple or html", ErrInvalid)
	}
	return nil
}

func validLink(s string) bool {
	if strings.HasPrefix(s, "/") && !strings.HasPrefix(s, "//") {
		return true
	}
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}

func (st EdgeStub) normalize() EdgeStub {
	if st.Lang == "" {
		st.Lang = stubDefaultLang
	}
	if st.Mode == StubModeHTML {
		return EdgeStub{Mode: StubModeHTML, Lang: st.Lang, HTML: st.HTML}
	}
	st.HTML = ""
	st.Title, st.Text = strings.TrimSpace(st.Title), strings.TrimSpace(st.Text)
	st.LinkText, st.LinkURL = strings.TrimSpace(st.LinkText), strings.TrimSpace(st.LinkURL)
	if st.LinkURL == "" {
		st.LinkText = ""
	}
	return st
}

var stubTmpl = template.Must(template.New("stub").Parse(stubSrc))

var stubCSP = func() string {
	css := stubSrc[strings.Index(stubSrc, "<style>")+len("<style>") : strings.Index(stubSrc, "</style>")]
	sum := sha256.Sum256([]byte(css))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'; base-uri 'none'; form-action 'none'"
}()

func stubTone(code string) string {
	switch code {
	case "503", StubPoW:
		return "warn"
	case "502", "504", "403":
		return "err"
	}
	return "muted"
}

func stubPage(code string, st EdgeStub) (string, error) {
	lang := st.Lang
	if _, ok := stubLangs[lang]; !ok {
		lang = stubDefaultLang
	}
	if st.Mode == StubModeHTML {
		return st.HTML, nil
	}
	label := "HTTP $status"
	if code == StubPoW {
		label = "Shield"
	}
	refresh := 0
	if st.Refresh {
		refresh = stubRefresh
	}
	note := strings.ReplaceAll(stubLangs[lang].Note, "{seconds}", strconv.Itoa(stubRefresh))
	link := ""
	if validLink(st.LinkURL) {
		link = st.LinkURL
	}
	var b bytes.Buffer
	err := stubTmpl.Execute(&b, map[string]any{
		"Lang": lang, "Refresh": refresh, "Note": note, "Title": st.Title, "Text": st.Text, "LinkURL": link, "LinkText": st.LinkText,
		"Label": label, "Tone": stubTone(code), "Spinner": code == StubPoW,
	})
	return b.String(), err
}

func substitute(s string, fn func(name string) string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '$')
		if i < 0 {
			b.WriteString(s)
			return b.String()
		}
		b.WriteString(s[:i])
		s = s[i+1:]
		name := ""
		for _, v := range stubVars {
			if strings.HasPrefix(s, v) && (len(s) == len(v) || !isVarChar(s[len(v)])) {
				name = v
				break
			}
		}
		b.WriteString(fn(name))
		s = s[len(name):]
	}
}

func isVarChar(c byte) bool {
	return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func staticStatus(s string, status int) string {
	return substitute(s, func(name string) string {
		switch name {
		case "":
			return "$"
		case "status":
			return strconv.Itoa(status)
		}
		return "$" + name
	})
}

func PreviewStub(code string, st EdgeStub) (string, string, error) {
	if err := st.Validate(code); err != nil {
		return "", "", err
	}
	status := stubStatus(code)
	page, err := stubPage(code, st.normalize())
	if err != nil {
		return "", "", err
	}
	now := time.Now().UTC().Format("2006-01-02T15:04:05+00:00")
	preview := substitute(page, func(name string) string {
		switch name {
		case "status":
			return strconv.Itoa(status)
		case "request_id":
			return "a1f3c9e2b7d04e8f9c1b2a3d4e5f6a7b"
		case "time_iso8601":
			return now
		}
		return "$"
	})
	return preview, page, nil
}

func stubStatus(code string) int {
	if code == StubPoW {
		return 403
	}
	n, _ := strconv.Atoi(code)
	return n
}

func stubFor(s Settings, code, lang string) EdgeStub {
	if st, ok := s.StubPages[code][lang]; ok {
		return st
	}
	return builtinStubs[code][lang]
}

type stubIndex struct {
	Layout   int                          `json:"layout"`
	Default  string                       `json:"default"`
	Langs    []string                     `json:"locales"`
	Pages    map[string]map[string]string `json:"statuses"`
	OldLangs []string                     `json:"langs"`
	OldPages map[string]struct{}          `json:"pages"`
}

type stubState struct {
	StubPages map[string]map[string]EdgeStub `json:"stub_pages"`
}

type powTexts struct {
	Title string `json:"title"`
	Text  string `json:"text"`
	Fail  string `json:"fail"`
	JS    string `json:"js"`
}

func renderStubs(s Settings) (map[string][]byte, error) {
	var h, srv bytes.Buffer
	files := map[string][]byte{}
	index := stubIndex{
		Layout: 2, Default: stubDefaultLang, Langs: stubLangCodes(), Pages: map[string]map[string]string{},
		OldLangs: []string{}, OldPages: map[string]struct{}{},
	}
	fmt.Fprintf(&h, "map $http_accept_language $ingrest_lang {\n    default %s;\n", stubDefaultLang)
	for _, lang := range index.Langs[1:] {
		fmt.Fprintf(&h, "    \"~*^%s([^a-z0-9]|$)\" %s;\n", lang, lang)
	}
	h.WriteString("}\n")
	page := func(code string, status int) error {
		langs := map[string]string{}
		for _, lang := range index.Langs {
			st := stubFor(s, code, lang)
			html, err := stubPage(code, st)
			if err != nil {
				return err
			}
			langs[lang] = stubCSP
			if st.Mode == StubModeHTML {
				langs[lang] = ""
			}
			files[fmt.Sprintf(stubPageFile, lang, status)] = []byte(staticStatus(html, status))
		}
		index.Pages[strconv.Itoa(status)] = langs
		return nil
	}
	for _, code := range []string{"403", "404", "421", "502", "503"} {
		if err := page(code, stubStatus(code)); err != nil {
			return nil, err
		}
	}
	if err := page("502", 504); err != nil {
		return nil, err
	}
	for _, lang := range index.Langs {
		st := stubFor(s, StubPoW, lang)
		raw, err := json.Marshal(powTexts{
			Title: staticStatus(st.Title, http.StatusForbidden), Text: staticStatus(st.Text, http.StatusForbidden),
			Fail: staticStatus(stubLangs[lang].PowFail, http.StatusForbidden), JS: staticStatus(stubLangs[lang].PowJS, http.StatusForbidden),
		})
		if err != nil {
			return nil, err
		}
		files[fmt.Sprintf(stubPowFile, lang)] = raw
	}
	for _, status := range stubErrorPages {
		fmt.Fprintf(&srv, "error_page %d @ingrest_%d;\n", status, status)
	}
	for _, status := range stubErrorPages {
		fmt.Fprintf(&srv, "location @ingrest_%d {\n    default_type text/html;\n    set $ingrest_csp \"\";\n    set $ingrest_csp_ro \"\";\n    %s\n}\n", status, StubServe(status))
	}
	var err error
	if files[stubManifest], err = json.Marshal(index); err != nil {
		return nil, err
	}
	if files[StubsStateFile], err = json.Marshal(stubState{StubPages: s.StubPages}); err != nil {
		return nil, err
	}
	files[StubsHTTPFile], files[StubsServerFile] = h.Bytes(), srv.Bytes()
	return files, nil
}

func StubServe(status int) string {
	return fmt.Sprintf(`rewrite_by_lua_block { require("ingrest.stubs").serve(%d) }`, status)
}

type EdgeStubItem struct {
	Code    string              `json:"code"`
	Status  int                 `json:"status"`
	Custom  map[string]EdgeStub `json:"custom,omitempty" doc:"Saved versions by language; a language without one uses its built-in text"`
	Builtin map[string]EdgeStub `json:"builtin" doc:"Built-in texts by language, chosen by Accept-Language"`
}

func (m *Manager) Stubs(ctx context.Context) ([]EdgeStubItem, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]EdgeStubItem, 0, len(StubCodes))
	for _, code := range StubCodes {
		out = append(out, EdgeStubItem{Code: code, Status: stubStatus(code), Custom: s.StubPages[code], Builtin: builtinStubs[code]})
	}
	return out, nil
}

func (m *Manager) SetStub(ctx context.Context, code string, st EdgeStub, meta Meta, dryRun bool) (string, error) {
	if err := st.Validate(code); err != nil {
		return "", err
	}
	n := st.normalize()
	return m.change(ctx, func(s *Settings) {
		s.StubPages = withStub(s.StubPages, code, func(pages map[string]EdgeStub) { pages[n.Lang] = n })
	}, meta, dryRun)
}

func (m *Manager) ResetStub(ctx context.Context, code, lang string, all bool, meta Meta) error {
	if !ValidStubCode(code) {
		return fmt.Errorf("%w: unknown stub %q", ErrInvalid, code)
	}
	if _, ok := stubLangs[lang]; !ok && !all {
		return fmt.Errorf("%w: name a stub language, or reset them all", ErrInvalid)
	}
	_, err := m.change(ctx, func(s *Settings) {
		s.StubPages = withStub(s.StubPages, code, func(pages map[string]EdgeStub) {
			if all {
				clear(pages)
			}
			delete(pages, lang)
		})
	}, meta, false)
	return err
}

func withStub(all map[string]map[string]EdgeStub, code string, edit func(map[string]EdgeStub)) map[string]map[string]EdgeStub {
	out := maps.Clone(all)
	if out == nil {
		out = map[string]map[string]EdgeStub{}
	}
	pages := maps.Clone(out[code])
	if pages == nil {
		pages = map[string]EdgeStub{}
	}
	edit(pages)
	if len(pages) == 0 {
		delete(out, code)
	} else {
		out[code] = pages
	}
	return out
}
