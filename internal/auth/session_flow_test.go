package auth

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/auth/authtest"

	"github.com/ingrest-dev/ingrest/internal/store"
)

func (s *Service) deviceLogin(t *testing.T, ip, device string) *NewSession {
	t.Helper()
	ctx := t.Context()
	st, err := s.Password(ctx, ip, "admin", guardPassword, device)
	if err != nil {
		t.Fatal(err)
	}
	if st.Next != StepNone {
		t.Fatalf("remembered browser asked for %s", st.Next)
	}
	res, err := s.TOTP(ctx, ip, "ua", st.Challenge, "", false)
	if err != nil {
		t.Fatal(err)
	}
	return res.Session
}

func TestSessionSequences(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip = "198.51.100.1"
	_, first := setupAdmin(t, s)
	tokens := map[string]string{}
	live := map[string]bool{}
	add := func(ns *NewSession) string {
		tokens[ns.Session.ID] = ns.Token
		live[ns.Session.ID] = true
		return ns.Session.ID
	}
	check := func(step string) {
		t.Helper()
		for id, tok := range tokens {
			if got := s.SessionActive(ctx, id); got != live[id] {
				t.Fatalf("%s: session %s active %v, want %v", step, id, got, live[id])
			}
			_, err := s.SessionPrincipal(ctx, tok, anySecret, ip)
			if live[id] != (err == nil) {
				t.Fatalf("%s: session %s principal %v, live %v", step, id, err, live[id])
			}
			if err != nil && !errors.Is(err, ErrSessionInvalid) {
				t.Fatalf("%s: dead session error %v", step, err)
			}
		}
		rows, err := s.ListSessions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var got, want []string
		for _, r := range rows {
			got = append(got, r.ID)
		}
		for id, ok := range live {
			if ok {
				want = append(want, id)
			}
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s: sessions %v, want %v", step, got, want)
		}
	}

	if err := s.RevokeOtherSessions(ctx, first.Session.Session.ID); err != nil {
		t.Fatal(err)
	}
	a := add(first.Session)
	b := add(s.deviceLogin(t, ip, first.DeviceToken))
	c := add(s.deviceLogin(t, ip, first.DeviceToken))
	check("three sessions")

	if err := s.RevokeSession(ctx, b); err != nil {
		t.Fatal(err)
	}
	live[b] = false
	check("one revoked")
	if err := s.RevokeSession(ctx, b); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke twice: %v", err)
	}
	if err := s.RevokeSession(ctx, uuid.Must(uuid.NewV7()).String()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke unknown: %v", err)
	}

	d := add(s.deviceLogin(t, ip, first.DeviceToken))
	if err := s.RevokeOtherSessions(ctx, c); err != nil {
		t.Fatal(err)
	}
	live[a], live[d] = false, false
	check("others revoked")

	e := add(s.deviceLogin(t, ip, first.DeviceToken))
	if err := s.RevokeSession(ctx, c); err != nil {
		t.Fatal(err)
	}
	live[c] = false
	check("own session revoked")
	if err := s.RevokeOtherSessions(ctx, e); err != nil {
		t.Fatal(err)
	}
	check("nothing else to revoke")
	if err := s.Logout(ctx, e); err != nil {
		t.Fatal(err)
	}
	live[e] = false
	check("logged out")
}

func TestPurgeExpiredSessions(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip = "198.51.100.1"
	_, first := setupAdmin(t, s)
	tm := s.Timeouts(ctx)
	now := store.Now()
	set := func(table, column, id string, at time.Time) {
		t.Helper()
		if _, err := s.st.DB.ExecContext(ctx, "UPDATE "+table+" SET "+column+" = ? WHERE id = ?", at, id); err != nil {
			t.Fatal(err)
		}
	}
	margin := 5 * time.Second
	cases := []struct {
		name, column string
		at           time.Time
		purged       bool
	}{
		{"fresh", "", time.Time{}, false},
		{"expired", "expires_at", now.Add(-margin), true},
		{"expires soon", "expires_at", now.Add(margin), false},
		{"idle", "last_seen_at", now.Add(-tm.Idle - margin), true},
		{"almost idle", "last_seen_at", now.Add(-tm.Idle + margin), false},
		{"too old", "created_at", now.Add(-tm.Absolute - margin), true},
		{"almost too old", "created_at", now.Add(-tm.Absolute + margin), false},
	}
	ids := map[string]string{}
	for _, c := range cases {
		ns := s.deviceLogin(t, ip, first.DeviceToken)
		ids[c.name] = ns.Session.ID
		if c.column != "" {
			set("sessions", c.column, ns.Session.ID, c.at)
		}
	}
	devices := map[string]bool{}
	for i, expired := range []bool{true, false, true} {
		raw, err := s.rememberDevice(ctx, ip, "device "+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		id := s.TrustedDeviceID(ctx, raw)
		if id == "" {
			t.Fatal("new device has no id")
		}
		if expired {
			set("trusted_devices", "expires_at", id, now.Add(-margin))
			if got := s.TrustedDeviceID(ctx, raw); got != "" {
				t.Fatalf("expired device still answers as %s", got)
			}
		}
		devices[id] = !expired
	}
	listed := func() []string {
		t.Helper()
		rows, err := s.ListTrustedDevices(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.ID)
		}
		slices.Sort(out)
		return out
	}
	before := listed()

	if err := s.PurgeExpiredSessions(ctx); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		_, err := s.st.Q.GetSession(ctx, ids[c.name])
		if gone := err != nil; gone != c.purged {
			t.Errorf("%s: purged %v, want %v", c.name, gone, c.purged)
		}
	}
	var want []string
	for id, keep := range devices {
		if keep {
			want = append(want, id)
		}
	}
	want = append(want, s.TrustedDeviceID(ctx, first.DeviceToken))
	slices.Sort(want)
	if after := listed(); !slices.Equal(after, before) || !slices.Equal(after, want) {
		t.Fatalf("devices before purge %v, after %v, want %v: the list must hide expired devices", before, after, want)
	}
}

func TestTrustedDeviceSequences(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip = "198.51.100.1"
	_, first := setupAdmin(t, s)
	devices := map[string]string{}
	trusted := map[string]bool{}
	firstID := s.TrustedDeviceID(ctx, first.DeviceToken)
	devices[firstID], trusted[firstID] = first.DeviceToken, true
	for i := range 2 {
		raw, err := s.rememberDevice(ctx, ip, "browser "+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		id := s.TrustedDeviceID(ctx, raw)
		devices[id], trusted[id] = raw, true
	}
	check := func(step string) {
		t.Helper()
		for id, raw := range devices {
			st, err := s.Password(ctx, ip, "admin", guardPassword, raw)
			if err != nil {
				t.Fatalf("%s: %v", step, err)
			}
			wantNext := map[bool]string{true: StepNone, false: StepTOTP}[trusted[id]]
			if st.Next != wantNext {
				t.Fatalf("%s: device %s asked for %q, want %q", step, id, st.Next, wantNext)
			}
			if got := s.TrustedDeviceID(ctx, raw); (got == id) != trusted[id] || got != "" && got != id {
				t.Fatalf("%s: device %s answers as %q", step, id, got)
			}
		}
		rows, _ := s.ListTrustedDevices(ctx)
		n := 0
		for _, ok := range trusted {
			if ok {
				n++
			}
		}
		if len(rows) != n {
			t.Fatalf("%s: %d devices listed, want %d", step, len(rows), n)
		}
	}
	check("three devices")
	if err := s.ForgetTrustedDevice(ctx, firstID); err != nil {
		t.Fatal(err)
	}
	trusted[firstID] = false
	check("one forgotten")
	if err := s.ForgetTrustedDevice(ctx, firstID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("forget twice: %v", err)
	}
	if err := s.ForgetAllTrustedDevices(ctx); err != nil {
		t.Fatal(err)
	}
	for id := range trusted {
		trusted[id] = false
	}
	check("all forgotten")
	if got := s.TrustedDeviceID(ctx, ""); got != "" {
		t.Fatalf("empty cookie answers as %q", got)
	}
}

func TestChangeUsername(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip = "198.51.100.40"
	first := passwordAdmin(t, s, ip)
	s.SetPasskeyOrigins(func(context.Context) []string { return []string{authtest.Origin} })
	key := authtest.NewKey(t, s.adminHandle(t))
	sess := s.mustSession(t, first.Session.Token, ip)
	creation, cid, err := s.BeginPasskeyRegistration(ctx, sess, ip)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishPasskeyRegistration(ctx, sess, ip, cid, "key", key.Create(creation.Response.Challenge)); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.CreateToken(ctx, TokenSpec{Name: "ci", Scopes: []string{"sites:read"}})
	if err != nil {
		t.Fatal(err)
	}

	for _, bad := range []string{"ab", strings.Repeat("a", 65), "ad min", "ad\tmin", "admin\n", "ad\u00a0min", "ad\u2003min", "ad\x00min", "ad\u200bmin", "ad\x1bmin"} {
		if err := s.ChangeUsername(ctx, bad); !errors.Is(err, ErrInvalidUsername) {
			t.Errorf("username %q: %v", bad, err)
		}
	}
	name := "admin"
	check := func(step string) {
		t.Helper()
		acc, err := s.Account(ctx)
		if err != nil || acc.Username != name {
			t.Fatalf("%s: account name %v %v, want %s", step, acc, err, name)
		}
		for _, n := range []string{"admin", "ops-ёлка", "root.admin"} {
			_, err := s.Password(ctx, ip, n, guardPassword, "")
			if (n == name) != (err == nil) {
				t.Fatalf("%s: password login as %q: %v", step, n, err)
			}
		}
		if _, err := s.SessionPrincipal(ctx, first.Session.Token, anySecret, ip); err != nil {
			t.Fatalf("%s: session lost: %v", step, err)
		}
		if _, err := s.TokenPrincipal(ctx, raw, netip.MustParseAddr(ip)); err != nil {
			t.Fatalf("%s: token lost: %v", step, err)
		}
		if _, err := s.passkeyLogin(ip, key); err != nil {
			t.Fatalf("%s: passkey lost: %v", step, err)
		}
		u, err := s.loadAdminUser(ctx)
		if err != nil || u.WebAuthnName() != name || u.WebAuthnDisplayName() != name {
			t.Fatalf("%s: webauthn name %q %v", step, u.WebAuthnName(), err)
		}
		creation, _, err := s.BeginPasskeyRegistration(ctx, sess, ip)
		if err != nil || creation.Response.User.Name != name {
			t.Fatalf("%s: registration offers user %q %v", step, creation.Response.User.Name, err)
		}
	}
	check("before")
	for _, n := range []string{"ops-ёлка", "root.admin", "admin"} {
		if err := s.ChangeUsername(ctx, n); err != nil {
			t.Fatal(err)
		}
		name = n
		check("renamed to " + n)
	}
}

func TestSudoTOTP(t *testing.T) {
	ctx := t.Context()
	s := newTestService(t)
	const ip = "198.51.100.1"
	secret, res := setupAdmin(t, s)
	sess := res.Session.Session.ID
	sudoUntil := func() time.Time {
		t.Helper()
		p, err := s.SessionPrincipal(ctx, res.Session.Token, anySecret, ip)
		if err != nil {
			t.Fatal(err)
		}
		return p.SudoUntil
	}
	if on, err := s.TOTPEnabled(ctx); err != nil || !on {
		t.Fatalf("totp enabled %v %v", on, err)
	}
	if _, err := s.SudoTOTP(ctx, sess, ip, "000000"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("wrong code: %v", err)
	}
	if failures(s, ip) != 1 {
		t.Fatalf("wrong code counted %d failures", failures(s, ip))
	}
	if _, err := s.SudoTOTP(ctx, sess, ip, codeAt(t, secret, time.Now().Add(30*time.Second))); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("the login code worked again: %v", err)
	}
	if failures(s, ip) != 1 {
		t.Fatalf("a replayed code counted as a failure: %d", failures(s, ip))
	}
	if !sudoUntil().IsZero() {
		t.Fatal("refused codes granted sudo")
	}
	if _, err := s.st.DB.ExecContext(ctx, "UPDATE admin SET totp_last_step = 0"); err != nil {
		t.Fatal(err)
	}
	until, err := s.SudoTOTP(ctx, sess, ip, codeAt(t, secret, time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if got := sudoUntil(); !got.Equal(until) || !until.After(time.Now()) {
		t.Fatalf("sudo until %v, session shows %v", until, got)
	}

	for i := range accountFreeFailures {
		_, _ = s.Password(ctx, "203.0.113."+strconv.Itoa(i+1), "admin", "wrong password here", "")
	}
	var locked *LockedError
	if _, err := s.SudoTOTP(ctx, sess, "192.0.2.80", codeAt(t, secret, time.Now())); errors.As(err, &locked) || err != nil && !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("sudo by totp during an anonymous account lock must reach the code check: %v", err)
	}

	if err := s.DisableTOTP(ctx); err != nil {
		t.Fatal(err)
	}
	if on, err := s.TOTPEnabled(ctx); err != nil || on {
		t.Fatalf("totp enabled after disable %v %v", on, err)
	}
	s.account.Reset(accountKey)
	if _, err := s.SudoTOTP(ctx, sess, "192.0.2.81", codeAt(t, secret, time.Now())); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("sudo by totp after disable: %v", err)
	}
}

func TestTOTPEnabledWithoutAdmin(t *testing.T) {
	if _, err := newTestService(t).TOTPEnabled(context.Background()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no admin: %v", err)
	}
}
