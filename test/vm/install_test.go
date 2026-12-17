//go:build vm

package vm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

type browser struct {
	base   string
	client *http.Client
	csrf   string
}

func newBrowser(t *testing.T, base string) *browser {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &browser{base: base, client: &http.Client{
		Jar:     jar,
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			DisableKeepAlives: true,
			TLSClientConfig:   &tls.Config{InsecureSkipVerify: true},
		},
	}}
}

func (b *browser) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, b.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", b.csrf)
	res, err := b.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, data
}

func (b *browser) want(t *testing.T, status int, method, path string, body, out any) {
	t.Helper()
	got, data := b.do(t, method, path, body)
	if got != status {
		t.Fatalf("%s %s: got %d, want %d\n%s", method, path, got, status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: %v\n%s", method, path, err, data)
		}
	}
}

func (b *browser) wantClosed(t *testing.T, path string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, b.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := b.client.Do(req)
	if err == nil {
		data, _ := io.ReadAll(res.Body)
		res.Body.Close()
		t.Fatalf("GET %s without the entry path: %d %s, want a silent close", path, res.StatusCode, data)
	}
	if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) && !strings.Contains(err.Error(), "reset") {
		t.Fatalf("GET %s without the entry path: %v, want a silent close", path, err)
	}
}

type step struct {
	Challenge string `json:"challenge"`
	Next      string `json:"next"`
}

type totpOn struct {
	secret string
	codes  []string
	step   int64
}

func (b *browser) enableTOTP(t *testing.T, challenge, password string) totpOn {
	t.Helper()
	var session struct {
		CSRF          string   `json:"csrf_token"`
		RecoveryCodes []string `json:"recovery_codes"`
	}
	b.want(t, http.StatusOK, "POST", "/api/v1/auth/login/totp", map[string]string{"challenge": challenge, "code": "-"}, &session)
	if len(session.RecoveryCodes) != 0 {
		t.Fatal("recovery codes without a second factor")
	}
	b.csrf = session.CSRF
	b.want(t, http.StatusOK, "POST", "/api/v1/account/sudo/password", map[string]string{"password": password}, nil)
	var begin struct {
		Challenge  string `json:"challenge"`
		TOTPSecret string `json:"totp_secret"`
	}
	b.want(t, http.StatusOK, "POST", "/api/v1/account/totp/begin", nil, &begin)
	now := time.Now()
	code, err := totp.GenerateCode(begin.TOTPSecret, now)
	if err != nil {
		t.Fatal(err)
	}
	var done struct {
		RecoveryCodes []string `json:"recovery_codes"`
	}
	b.want(t, http.StatusOK, "POST", "/api/v1/account/totp/finish", map[string]string{"challenge": begin.Challenge, "code": code}, &done)
	return totpOn{secret: begin.TOTPSecret, codes: done.RecoveryCodes, step: now.Unix() / 30}
}

func TestInstallLifecycle(t *testing.T) {
	const user, password = "admin", "a very long vm test password"
	h := Ready(t)
	h.Install(t)

	link := regexp.MustCompile(`https://` + regexp.QuoteMeta(h.IP) + `:\d+/\S+#setup=\S+`).FindString(h.Run(t, "ingrest setup-token"))
	if link == "" {
		t.Fatal("no setup link for the host address")
	}
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(u.Fragment, "setup=")
	base := u.Scheme + "://" + u.Host

	stranger := newBrowser(t, base)
	stranger.wantClosed(t, "/api/v1/auth/status")

	b := newBrowser(t, base)
	b.want(t, http.StatusOK, "GET", u.Path, nil, nil)
	var status struct {
		SetupRequired bool `json:"setup_required"`
		Authenticated bool `json:"authenticated"`
	}
	b.want(t, http.StatusOK, "GET", "/api/v1/auth/status", nil, &status)
	if !status.SetupRequired || status.Authenticated {
		t.Fatalf("before setup: %+v", status)
	}

	setup := map[string]string{"token": "wrong", "username": user, "password": password}
	if got, data := b.do(t, "POST", "/api/v1/auth/setup", setup); got < 400 {
		t.Fatalf("wrong token accepted: %d %s", got, data)
	}
	setup["token"] = token
	var enroll step
	b.want(t, http.StatusOK, "POST", "/api/v1/auth/setup", setup, &enroll)
	if enroll.Next != "none" {
		t.Fatalf("setup step: %+v", enroll)
	}
	on := b.enableTOTP(t, enroll.Challenge, password)
	if len(on.codes) == 0 {
		t.Fatal("no recovery codes")
	}
	code := func(at time.Time) string {
		t.Helper()
		c, err := totp.GenerateCode(on.secret, at)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	b.want(t, http.StatusOK, "GET", "/api/v1/auth/status", nil, &status)
	if status.SetupRequired || !status.Authenticated {
		t.Fatalf("after setup: %+v", status)
	}

	second := newBrowser(t, base)
	second.want(t, http.StatusOK, "GET", u.Path, nil, nil)
	if got, data := second.do(t, "POST", "/api/v1/auth/login", map[string]string{"username": user, "password": "wrong password here"}); got < 400 {
		t.Fatalf("wrong password accepted: %d %s", got, data)
	}
	var login step
	second.want(t, http.StatusOK, "POST", "/api/v1/auth/login", map[string]string{"username": user, "password": password}, &login)
	if login.Next != "totp" {
		t.Fatalf("login step: %+v", login)
	}
	second.want(t, http.StatusOK, "POST", "/api/v1/auth/login/totp", map[string]string{"challenge": login.Challenge, "code": code(time.Now().Add(30 * time.Second))}, nil)

	h.Run(t, "ingrest doctor")
	h.Run(t, "systemctl kill -s KILL ingrest; sleep 1; systemctl reset-failed ingrest; systemctl restart ingrest")
	h.waitAPI(t, time.Minute)
	b.want(t, http.StatusOK, "GET", "/api/v1/auth/status", nil, &status)
	if !status.Authenticated {
		t.Fatal("session lost after a panel crash")
	}

	h.Run(t, "ingrest uninstall --yes")
	if out, err := h.Try("systemctl is-active ingrest"); err == nil {
		t.Fatalf("panel still active after uninstall: %s", out)
	}
	h.Run(t, "ingrest service install")
	h.waitAPI(t, time.Minute)
	if h.setupRequired(t) {
		t.Fatal("uninstall without --purge lost the administrator")
	}

	h.Run(t, "ingrest uninstall --purge --yes")
	for _, path := range []string{"/usr/local/bin/ingrest", "/opt/ingrest/data", "/opt/ingrest/etc"} {
		if _, err := h.Try("test -e " + path); err == nil {
			t.Fatalf("%s left after purge", path)
		}
	}
	h.Run(t, "ls -d /root/ingrest-*")

	h.Run(t, "INGREST_UPGRADE=0 INGREST_RUNTIME=none INGREST_BINARY=/root/ingrest sh /root/install.sh")
	h.waitAPI(t, 2*time.Minute)
	if !h.setupRequired(t) {
		t.Fatal("reinstall after purge kept the administrator")
	}
	h.Run(t, "ingrest doctor")
}

const adminPassword = "a very long vm test password"

type adminLogin struct {
	browser *browser
	base    string
	entry   string
	secret  string
	step    int64
}

func (h *Host) adminEnroll(t *testing.T) adminLogin {
	t.Helper()
	link := regexp.MustCompile(`https://` + regexp.QuoteMeta(h.IP) + `:\d+/\S+#setup=\S+`).FindString(h.Run(t, "ingrest setup-token"))
	u, err := url.Parse(link)
	if err != nil || link == "" {
		t.Fatalf("setup link %q: %v", link, err)
	}
	base := u.Scheme + "://" + u.Host
	b := newBrowser(t, base)
	b.want(t, http.StatusOK, "GET", u.Path, nil, nil)
	var enroll step
	b.want(t, http.StatusOK, "POST", "/api/v1/auth/setup", map[string]string{
		"token": strings.TrimPrefix(u.Fragment, "setup="), "username": "admin", "password": adminPassword,
	}, &enroll)
	on := b.enableTOTP(t, enroll.Challenge, adminPassword)
	return adminLogin{browser: b, base: base, entry: u.Path, secret: on.secret, step: on.step}
}

func (h *Host) adminSession(t *testing.T) *browser {
	t.Helper()
	if h.admin == nil {
		login := h.adminEnroll(t)
		h.admin = &login
	}
	h.admin.browser.want(t, http.StatusOK, "POST", "/api/v1/account/sudo/totp", map[string]string{"code": h.admin.nextCode(t)}, nil)
	return h.admin.browser
}

func (a *adminLogin) nextCode(t *testing.T) string {
	t.Helper()
	now := time.Now()
	for now.Unix()/30+1 <= a.step || now.Unix()%30 < 3 {
		time.Sleep(time.Second)
		now = time.Now()
	}
	at := now.Add(30 * time.Second)
	code, err := totp.GenerateCode(a.secret, at)
	if err != nil {
		t.Fatal(err)
	}
	a.step = at.Unix() / 30
	return code
}

func (h *Host) setupRequired(t *testing.T) bool {
	t.Helper()
	var status struct {
		SetupRequired bool `json:"setup_required"`
	}
	h.API(t, "GET", "/auth/status", nil, &status)
	return status.SetupRequired
}
