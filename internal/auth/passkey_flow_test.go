package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth/authtest"
)

func passwordAdmin(t *testing.T, s *Service, ip string) *LoginResult {
	t.Helper()
	ctx := t.Context()
	tok, err := s.IssueSetupToken(ctx)
	if err != nil {
		t.Fatal(err)
	}
	step, err := s.Setup(ctx, ip, tok, "admin", guardPassword)
	if err != nil {
		t.Fatal(err)
	}
	res, err := s.TOTP(ctx, ip, "ua", step.Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func (s *Service) adminHandle(t *testing.T) []byte {
	t.Helper()
	a, err := s.st.Q.GetAdmin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return a.WebAuthnUserID
}

func TestPasskeySequences(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip, other = "198.51.100.30", "203.0.113.30"
	first := passwordAdmin(t, s, ip)
	sess := s.mustSession(t, first.Session.Token, ip)
	second, err := s.TOTP(ctx, ip, "ua", s.mustPassword(t, ip).Challenge, "-", false)
	if err != nil {
		t.Fatal(err)
	}
	otherSess := s.mustSession(t, second.Session.Token, ip)

	if _, _, err := s.BeginPasskeyRegistration(ctx, sess, ip); !errors.Is(err, ErrPasskeysDisabled) {
		t.Fatalf("registration without a passkey domain: %v", err)
	}
	s.SetPasskeyOrigins(func(context.Context) []string { return []string{authtest.Origin} })

	handle := s.adminHandle(t)
	want := map[string]string{}
	keys := map[string]*authtest.Key{}
	check := func(step string) {
		t.Helper()
		list, err := s.ListPasskeys(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, pk := range list {
			got[pk.ID] = pk.Name
		}
		if !maps.Equal(got, want) {
			t.Fatalf("%s: passkeys %v, want %v", step, got, want)
		}
		acc, err := s.Account(ctx)
		if err != nil || acc.Passkeys != len(want) {
			t.Fatalf("%s: account shows %d passkeys (%v), want %d", step, acc.Passkeys, err, len(want))
		}
		required, err := s.PasskeyRequired(ctx)
		if err != nil || required != (len(want) > 0) {
			t.Fatalf("%s: passkey required %v %v", step, required, err)
		}
		st, err := s.Password(ctx, ip, "admin", guardPassword, "")
		if err != nil {
			t.Fatalf("%s: password: %v", step, err)
		}
		if wantStep := map[bool]string{true: StepPasskey, false: StepNone}[len(want) > 0]; st.Next != wantStep {
			t.Fatalf("%s: login step %s, want %s", step, st.Next, wantStep)
		}
		for id, k := range keys {
			_, err := s.passkeyLogin(ip, k)
			if _, live := want[id]; live != (err == nil) {
				t.Fatalf("%s: login with key %s: %v, registered %v", step, want[id], err, live)
			}
		}
	}
	register := func(step, name string) (*authtest.Key, string) {
		t.Helper()
		k := authtest.NewKey(t, handle)
		creation, id, err := s.BeginPasskeyRegistration(ctx, sess, ip)
		if err != nil {
			t.Fatal(err)
		}
		var excluded []string
		for _, d := range creation.Response.CredentialExcludeList {
			excluded = append(excluded, string(d.CredentialID))
		}
		var registered []string
		for _, k := range keys {
			registered = append(registered, string(k.ID))
		}
		slices.Sort(excluded)
		slices.Sort(registered)
		if !slices.Equal(excluded, registered) {
			t.Fatalf("%s: exclude list has %d keys, want the %d registered", step, len(excluded), len(registered))
		}
		resp := k.Create(creation.Response.Challenge)
		if _, err := s.FinishPasskeyRegistration(ctx, otherSess, ip, id, name, resp); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("%s: another session finished the registration: %v", step, err)
		}
		if _, err := s.FinishPasskeyRegistration(ctx, sess, other, id, name, resp); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("%s: another address finished the registration: %v", step, err)
		}
		pk, err := s.FinishPasskeyRegistration(ctx, sess, ip, id, name, resp)
		if err != nil {
			t.Fatalf("%s: register: %v", step, err)
		}
		if _, err := s.FinishPasskeyRegistration(ctx, sess, ip, id, name, resp); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("%s: a registration challenge worked twice: %v", step, err)
		}
		want[pk.ID] = pk.Name
		keys[pk.ID] = k
		return k, pk.ID
	}

	check("no passkey")

	creation, id, err := s.BeginPasskeyRegistration(ctx, sess, ip)
	if err != nil {
		t.Fatal(err)
	}
	evil := authtest.NewKey(t, handle)
	evil.Origin = "https://panel.example.com.evil.test"
	if _, err := s.FinishPasskeyRegistration(ctx, sess, ip, id, "evil", evil.Create(creation.Response.Challenge)); !errors.Is(err, ErrPasskeyOrigin) {
		t.Fatalf("registration from a foreign origin: %v", err)
	}
	if _, err := s.FinishPasskeyRegistration(ctx, sess, ip, id, "evil", authtest.NewKey(t, handle).Create(creation.Response.Challenge)); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a refused registration left its challenge usable: %v", err)
	}
	_, id, _ = s.BeginPasskeyRegistration(ctx, sess, ip)
	if _, err := s.FinishPasskeyRegistration(ctx, sess, ip, id, "stale", authtest.NewKey(t, handle).Create([]byte("another challenge"))); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("registration signed for another challenge: %v", err)
	}
	check("refused registrations")

	laptop, laptopID := register("first key", "  Laptop  ")
	if want[laptopID] != "Laptop" {
		t.Fatalf("name not trimmed: %q", want[laptopID])
	}
	check("first key")

	if _, err := s.SudoPassword(ctx, sess, ip, guardPassword); !errors.Is(err, ErrPasskeyRequired) {
		t.Fatalf("sudo by password with a passkey: %v", err)
	}
	res, err := s.passkeyLogin(ip, laptop)
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListPasskeys(ctx); list[0].LastUsedAt == nil {
		t.Fatal("login did not record the key as used")
	}
	keySess := s.mustSession(t, res.Session.Token, ip)

	assertion, cid, err := s.BeginPasskeyLogin(ctx, ip)
	if err != nil {
		t.Fatal(err)
	}
	signed := laptop.Get(assertion.Response.Challenge)
	if _, err := s.FinishPasskeyLogin(ctx, other, "ua", cid, signed); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("login challenge from another address: %v", err)
	}
	if _, err := s.FinishPasskeyLogin(ctx, ip, "ua", cid, signed); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishPasskeyLogin(ctx, ip, "ua", cid, signed); !errors.Is(err, ErrInvalidChallenge) {
		t.Fatalf("a login challenge worked twice: %v", err)
	}
	_, cid, _ = s.BeginPasskeyLogin(ctx, ip)
	if _, err := s.FinishPasskeyLogin(ctx, ip, "ua", cid, signed); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("an old assertion opened a new challenge: %v", err)
	}
	stranger := *laptop
	stranger.Handle = []byte("someone else")
	if _, err := s.passkeyLogin(ip, &stranger); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login with a foreign user handle: %v", err)
	}
	if _, err := s.passkeyLogin(ip, authtest.NewKey(t, handle)); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login with an unregistered key: %v", err)
	}

	sudo := func(step string, k *authtest.Key, allowed int) {
		t.Helper()
		assertion, id, err := s.BeginPasskeySudo(ctx, keySess, ip)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if n := len(assertion.Response.AllowedCredentials); n != allowed {
			t.Fatalf("%s: sudo allows %d keys, want %d", step, n, allowed)
		}
		signed := k.Get(assertion.Response.Challenge)
		if _, err := s.FinishPasskeySudo(ctx, otherSess, ip, id, signed); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("%s: another session took the sudo challenge: %v", step, err)
		}
		until, err := s.FinishPasskeySudo(ctx, keySess, ip, id, signed)
		if err != nil {
			t.Fatalf("%s: sudo by passkey: %v", step, err)
		}
		p, err := s.SessionPrincipal(ctx, res.Session.Token, anySecret, ip)
		if err != nil || !p.SudoUntil.Equal(until) || !until.After(time.Now()) {
			t.Fatalf("%s: sudo until %v, session %v %v", step, until, p, err)
		}
		if p, _ := s.SessionPrincipal(ctx, second.Session.Token, anySecret, ip); !p.SudoUntil.IsZero() {
			t.Fatalf("%s: sudo leaked to another session", step)
		}
	}
	sudo("sudo with one key", laptop, 1)

	phone, phoneID := register("second key", " \t ")
	if want[phoneID] != "Passkey" {
		t.Fatalf("blank name stored as %q", want[phoneID])
	}
	check("second key")
	sudo("sudo with the second key", phone, 2)

	long := strings.Repeat("ключ", 20)
	if err := s.RenamePasskey(ctx, phoneID, long); err != nil {
		t.Fatal(err)
	}
	list, _ := s.ListPasskeys(ctx)
	for _, pk := range list {
		if pk.ID == phoneID {
			want[phoneID] = pk.Name
		}
	}
	if n := len(want[phoneID]); n > 64 || !utf8.ValidString(want[phoneID]) || !strings.HasPrefix(long, want[phoneID]) {
		t.Fatalf("long name stored as %q (%d bytes)", want[phoneID], n)
	}
	if err := s.RenamePasskey(ctx, phoneID, "Phone"); err != nil {
		t.Fatal(err)
	}
	want[phoneID] = "Phone"
	if err := s.RenamePasskey(ctx, phoneID, "Phone"); err != nil {
		t.Fatalf("rename to the same name: %v", err)
	}
	if err := s.RenamePasskey(ctx, phoneID, "   "); !errors.Is(err, ErrInvalidName) {
		t.Fatalf("blank rename: %v", err)
	}
	if err := s.RenamePasskey(ctx, uuid.Must(uuid.NewV7()).String(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("rename of an unknown key: %v", err)
	}
	check("renamed")

	clone := *laptop
	cloneLogin := func(step string, k *authtest.Key, warned bool) {
		t.Helper()
		actx := audit.WithCollector(ctx)
		assertion, id, err := s.BeginPasskeyLogin(actx, ip)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.FinishPasskeyLogin(actx, ip, "ua", id, k.Get(assertion.Response.Challenge)); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got := audit.Collected(actx).Details["clone_warning"] == true; got != warned {
			t.Fatalf("%s: clone warning %v, want %v", step, got, warned)
		}
		var data []byte
		if err := s.st.DB.QueryRowContext(ctx, "SELECT data FROM webauthn_credentials WHERE id = ?", laptopID).Scan(&data); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte("cloneWarning")) {
			t.Fatalf("%s: the clone warning stuck to the stored key: %s", step, data)
		}
	}
	cloneLogin("original key", laptop, false)
	cloneLogin("original key again", laptop, false)
	cloneLogin("copy with an older counter", &clone, true)
	cloneLogin("original key after the copy", laptop, false)
	check("after a clone warning")

	if err := s.DeletePasskey(ctx, laptopID); err != nil {
		t.Fatal(err)
	}
	delete(want, laptopID)
	check("first key deleted")
	if _, _, err := s.BeginPasskeySudo(ctx, keySess, ip); err != nil {
		t.Fatal(err)
	}
	sudo("sudo after delete", phone, 1)
	if err := s.DeletePasskey(ctx, laptopID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice: %v", err)
	}

	if err := s.DeletePasskey(ctx, phoneID); err != nil {
		t.Fatal(err)
	}
	delete(want, phoneID)
	check("last key deleted")
	if _, _, err := s.BeginPasskeySudo(ctx, keySess, ip); !errors.Is(err, ErrNotFound) {
		t.Fatalf("sudo by passkey without keys: %v", err)
	}
	if _, err := s.SudoPassword(ctx, sess, ip, guardPassword); err != nil {
		t.Fatalf("sudo by password after the last key: %v", err)
	}
}

func (s *Service) mustPassword(t *testing.T, ip string) *LoginStep {
	t.Helper()
	st, err := s.Password(t.Context(), ip, "admin", guardPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (s *Service) passkeyLogin(ip string, k *authtest.Key) (*LoginResult, error) {
	ctx := context.Background()
	assertion, id, err := s.BeginPasskeyLogin(ctx, ip)
	if err != nil {
		return nil, err
	}
	return s.FinishPasskeyLogin(ctx, ip, "ua", id, k.Get(assertion.Response.Challenge))
}

func TestPasskeyStepOutlastsAnonymousFloods(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip, other = "198.51.100.40", "203.0.113.40"
	first := passwordAdmin(t, s, ip)
	sess := s.mustSession(t, first.Session.Token, ip)
	s.SetPasskeyOrigins(func(context.Context) []string { return []string{authtest.Origin} })
	k := authtest.NewKey(t, s.adminHandle(t))
	creation, cid, err := s.BeginPasskeyRegistration(ctx, sess, ip)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishPasskeyRegistration(ctx, sess, ip, cid, "key", k.Create(creation.Response.Challenge)); err != nil {
		t.Fatal(err)
	}
	flood := func() {
		for i := range maxAnonChallenges + 50 {
			if _, _, err := s.BeginPasskeyLogin(ctx, fmt.Sprintf("2001:db8:%d::%d", i%25, i)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for round := range 3 {
		st, err := s.Password(ctx, ip, "admin", guardPassword, "")
		if err != nil || st.Next != StepPasskey || st.Challenge != "" {
			t.Fatalf("round %d: password step %+v %v", round, st, err)
		}
		flood()
		assertion, id, err := s.BeginPasskeyLogin(ctx, ip)
		if err != nil {
			t.Fatal(err)
		}
		stray, strayID, err := s.BeginPasskeyLogin(ctx, other)
		if err != nil {
			t.Fatal(err)
		}
		for range round + 1 {
			flood()
		}
		if _, err := s.FinishPasskeyLogin(ctx, other, "ua", strayID, k.Get(stray.Response.Challenge)); !errors.Is(err, ErrInvalidChallenge) {
			t.Fatalf("round %d: an address without the password step kept its challenge: %v", round, err)
		}
		res, err := s.FinishPasskeyLogin(ctx, ip, "ua", id, k.Get(assertion.Response.Challenge))
		if err != nil || res.Session == nil {
			t.Fatalf("round %d: the flood evicted the owner's passkey step: %v", round, err)
		}
		anon := 0
		for _, c := range s.pending {
			if c.kind == kindPasskeyLogin && !c.bound {
				anon++
			}
		}
		if anon > maxAnonChallenges {
			t.Fatalf("round %d: %d anonymous challenges", round, anon)
		}
	}
}

func TestPasskeyAfterPasswordOffersOnlyRegisteredKeys(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip, other = "198.51.100.41", "203.0.113.41"
	sess := s.mustSession(t, passwordAdmin(t, s, ip).Session.Token, ip)
	s.SetPasskeyOrigins(func(context.Context) []string { return []string{authtest.Origin} })
	register := func() (*authtest.Key, string) {
		t.Helper()
		k := authtest.NewKey(t, s.adminHandle(t))
		creation, id, err := s.BeginPasskeyRegistration(ctx, sess, ip)
		if err != nil {
			t.Fatal(err)
		}
		pk, err := s.FinishPasskeyRegistration(ctx, sess, ip, id, "key", k.Create(creation.Response.Challenge))
		if err != nil {
			t.Fatal(err)
		}
		return k, pk.ID
	}
	offered := func(from string) []string {
		t.Helper()
		assertion, _, err := s.BeginPasskeyLogin(ctx, from)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, d := range assertion.Response.AllowedCredentials {
			ids = append(ids, string(d.CredentialID))
		}
		return ids
	}
	old, oldID := register()
	if err := s.DeletePasskey(ctx, oldID); err != nil {
		t.Fatal(err)
	}
	key, _ := register()
	if got := offered(ip); len(got) != 0 {
		t.Fatalf("keys offered before the password: %d", len(got))
	}
	if step := s.mustPassword(t, ip); step.Next != StepPasskey {
		t.Fatalf("login step %s", step.Next)
	}
	if got := offered(ip); !slices.Equal(got, []string{string(key.ID)}) {
		t.Fatalf("%d keys offered after the password, want only the registered one", len(got))
	}
	if got := offered(other); len(got) != 0 {
		t.Fatalf("keys offered to another address: %d", len(got))
	}
	if _, err := s.passkeyLogin(ip, old); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login with the deleted key: %v", err)
	}
	key.Handle = nil
	if _, err := s.passkeyLogin(ip, key); err != nil {
		t.Fatalf("login with a key that sends no user handle: %v", err)
	}
	key.Handle = []byte("someone else")
	if _, err := s.passkeyLogin(ip, key); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login with a foreign user handle: %v", err)
	}
}
