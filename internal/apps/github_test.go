package apps

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
	"time"
)

func TestGitHubJWT(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	now := time.Unix(1_800_000_000, 0)
	tok, err := githubJWT(&githubSecrets{ID: 42, PEM: p}, now)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token %q", tok)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
		Iss string `json:"iss"`
	}
	if err := json.Unmarshal(raw, &c); err != nil || c.Iss != "42" || c.Iat != now.Unix()-60 || c.Exp != now.Unix()+540 {
		t.Fatalf("claims %+v %v", c, err)
	}
}

func TestGitHubAppSource(t *testing.T) {
	ok := AppSource{URL: "https://github.com/acme/shop.git", Auth: AuthGitHubApp}
	if err := ok.normalize(); err != nil || ok.Provider != "github" {
		t.Fatalf("%v %+v", err, ok)
	}
	for _, u := range []string{"git@github.com:acme/shop.git", "https://gitlab.com/acme/shop.git", "https://github.com/acme"} {
		s := AppSource{URL: u, Auth: AuthGitHubApp}
		if err := s.normalize(); err == nil {
			t.Fatalf("%s accepted", u)
		}
	}
	m, err := newTestService(t).GitHubManifest(t.Context(), "https://panel.acme.com/entry", "acme", "")
	if err != nil {
		t.Fatal(err)
	}
	hook := m.Manifest["hook_attributes"].(map[string]any)["url"]
	if !strings.HasPrefix(m.URL, "https://github.com/organizations/acme/settings/apps/new?state=") || hook != "https://panel.acme.com/hooks/git/github-app" || m.Manifest["hook_attributes"].(map[string]any)["active"] != true ||
		!strings.HasPrefix(m.Manifest["redirect_url"].(string), "https://panel.acme.com/entry/deploy?github_state=") {
		t.Fatalf("manifest %+v", m)
	}
}

func TestGitHubWebhookActive(t *testing.T) {
	for host, want := range map[string]bool{
		"panel.acme.com": true, "8.8.8.8": true, "192.168.1.230": false, "10.0.0.1": false, "100.64.0.2": false,
		"localhost": false, "ingrest.dev.lan": false, "box.local": false, "node.tail1234.ts.net": false, "panel": false, "::1": false, "2a01:4f8::1": true,
	} {
		if got := publicHost(host); got != want {
			t.Errorf("%s: %v", host, got)
		}
	}
	m, err := newTestService(t).GitHubManifest(t.Context(), "https://192.168.1.230:42003/entry", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if m.Manifest["hook_attributes"].(map[string]any)["active"] != false {
		t.Fatal("webhook active for a private panel")
	}
	m, err = newTestService(t).GitHubManifest(t.Context(), "https://192.168.1.230:42003/entry", "", "https://hooks.acme.com")
	if err != nil || m.Manifest["hook_attributes"].(map[string]any)["active"] != true {
		t.Fatalf("explicit webhook base: %v", err)
	}
}
