package certs

import (
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

func TestManualRenewEditSequence(t *testing.T) {
	s := newService(t)
	s.SetDrift(drift.New())
	ctx := t.Context()
	issues := func() int {
		t.Helper()
		l, err := s.runner.List(ctx, jobs.ListFilter{Kind: JobIssue, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	setStatus := func(id, st string) {
		t.Helper()
		if err := s.st.Q.SetCertificateStatus(ctx, db.SetCertificateStatusParams{Status: st, UpdatedAt: store.Now(), ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	spec := CertSpec{Domains: []string{"a.example.com"}, ManualRenew: true}
	c, _, err := s.Create(ctx, Input{Name: "a", Source: SourceACME, Spec: spec}, "test")
	if err != nil {
		t.Fatal(err)
	}
	want := 1
	step := func(name string) {
		t.Helper()
		if n := issues(); n != want {
			t.Fatalf("%s: %d issue jobs, want %d", name, n, want)
		}
		got, err := s.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.ManualRenew != spec.ManualRenew {
			t.Fatalf("%s: manual_renew %v, want %v", name, got.Spec.ManualRenew, spec.ManualRenew)
		}
	}
	step("create issues once")
	stale := func() {
		t.Helper()
		if err := s.st.Q.SetCertificateAttempt(ctx, db.SetCertificateAttemptParams{LastAttemptAt: store.NullTime(time.Now().Add(-48 * time.Hour)), ID: c.ID}); err != nil {
			t.Fatal(err)
		}
	}

	setStatus(c.ID, StatusFailed)
	stale()
	if err := s.CheckRenewals(ctx); err != nil {
		t.Fatal(err)
	}
	step("failed manual certificate is not retried")

	setStatus(c.ID, StatusValid)
	stale()
	s.checkFiles(ctx)
	s.checkFiles(ctx)
	step("missing files of a manual certificate are not reissued")

	spec.ManualRenew = false
	if _, job, err := s.Update(ctx, c.ID, Input{Spec: spec}, "test"); err != nil || job != "" {
		t.Fatalf("toggle off: job %q err %v", job, err)
	}
	step("toggle off does not reissue")

	stale()
	s.checkFiles(ctx)
	want++
	step("automatic certificate reissues missing files")

	setStatus(c.ID, StatusFailed)
	spec.ManualRenew = true
	if _, job, err := s.Update(ctx, c.ID, Input{Spec: spec}, "test"); err != nil || job != "" {
		t.Fatalf("toggle on: job %q err %v", job, err)
	}
	step("toggle on does not reissue")
	stale()
	if err := s.CheckRenewals(ctx); err != nil {
		t.Fatal(err)
	}
	step("still no retry")

	spec.Domains = []string{"a.example.com", "b.example.com"}
	if _, job, err := s.Update(ctx, c.ID, Input{Spec: spec}, "test"); err != nil || job == "" {
		t.Fatalf("domains change: job %q err %v", job, err)
	}
	want++
	step("an explicit domain change reissues")

	if _, err := s.Submit(ctx, c.ID, "test"); err != nil {
		t.Fatal(err)
	}
	want++
	step("renew button works")

	spec.ManualRenew = false
	if _, _, err := s.Update(ctx, c.ID, Input{Spec: spec}, "test"); err != nil {
		t.Fatal(err)
	}
	stale()
	if err := s.CheckRenewals(ctx); err != nil {
		t.Fatal(err)
	}
	want++
	step("automatic failed certificate is retried")
}

func TestManualRenewOnlyForACME(t *testing.T) {
	sp := CertSpec{Domains: []string{"db.internal"}, ManualRenew: true}
	if err := normalize(SourceSelfSigned, &sp); err != nil || sp.ManualRenew {
		t.Fatalf("self-signed kept manual_renew: %v %+v", err, sp)
	}
}

func TestNextRenewalMatchesCheck(t *testing.T) {
	s := newService(t)
	ctx := t.Context()
	issues := func() int {
		t.Helper()
		l, err := s.runner.List(ctx, jobs.ListFilter{Kind: JobIssue, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	c, _, err := s.Create(ctx, Input{Name: "a", Source: SourceACME, Spec: CertSpec{Domains: []string{"a.example.com"}}}, "test")
	if err != nil {
		t.Fatal(err)
	}
	attempt := func(at time.Time) {
		t.Helper()
		if err := s.st.Q.SetCertificateAttempt(ctx, db.SetCertificateAttemptParams{LastAttemptAt: store.NullTime(at), ID: c.ID}); err != nil {
			t.Fatal(err)
		}
	}
	agree := func(step string) {
		t.Helper()
		next := s.nextRenewal(ctx)
		before := issues()
		if err := s.CheckRenewals(ctx); err != nil {
			t.Fatal(err)
		}
		submitted := issues() > before
		if due := next != nil && !next.After(s.now()); due != submitted {
			t.Fatalf("%s: next %v, submitted %v", step, next, submitted)
		}
	}
	if err := s.st.Q.SetCertificateFailed(ctx, db.SetCertificateFailedParams{Status: StatusFailed, LastError: "x", UpdatedAt: store.Now(), ID: c.ID}); err != nil {
		t.Fatal(err)
	}
	attempt(time.Now())
	agree("failed in backoff")
	if next := s.nextRenewal(ctx); next == nil || next.Before(time.Now().Add(30*time.Minute)) {
		t.Fatalf("failed in backoff: next %v", next)
	}
	attempt(time.Now().Add(-48 * time.Hour))
	agree("failed after backoff")
	attempt(time.Now())
	agree("resubmitted, backoff again")
}
