package guard

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func newRecorder(t *testing.T) *Service {
	return &Service{d: Deps{Store: storetest.Open(t)}, buf: map[string]*pending{}, set: defaultSettings()}
}

func manyWrites(s *Service, t *testing.T, container string, n int) {
	t.Helper()
	for i := range n {
		s.record(t.Context(), hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Container: container, Target: fmt.Sprintf("/app/x%d.php", i)}, time.Now())
	}
}

func hasRecent(s *Service, rule, target string) bool {
	return slices.ContainsFunc(s.Recent(rule), func(r Recent) bool { return r.Target == target })
}

func TestImportantFindingsStayRecent(t *testing.T) {
	s := newRecorder(t)
	s.record(t.Context(), hit{Rule: RuleWebShell, Severity: SeverityCritical, Target: "nginx → sh"}, time.Now())
	s.record(t.Context(), hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Container: "quiet", Target: "/app/one.php"}, time.Now())
	manyWrites(s, t, "busy", recentMax+100)
	manyWrites(s, t, "busy2", recentMax+100)
	if !hasRecent(s, RuleWebShell, "nginx → sh") {
		t.Fatal("a critical finding must not be pushed out by warnings")
	}
	if !hasRecent(s, RuleCodeWrite, "/app/one.php") {
		t.Fatal("a quiet workload must keep its finding")
	}
	if n := len(s.Recent("")); n != recentMax {
		t.Fatalf("%d recent findings", n)
	}
}

func TestFindingsOverTheLimitFoldIntoOne(t *testing.T) {
	s := newRecorder(t)
	for range 2 {
		manyWrites(s, t, "busy", groupMax+40)
		if err := s.flush(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(t.Context(), ListParams{Limit: 5000})
	if err != nil || len(list) != groupMax+1 {
		t.Fatalf("%v, %d findings", err, len(list))
	}
	i := slices.IndexFunc(list, func(f RuntimeFinding) bool { return f.Target == otherTargets })
	if i < 0 || list[i].Count != 80 {
		t.Fatalf("folded %d of 80", list[max(i, 0)].Count)
	}
	for _, f := range list {
		if f.Target != otherTargets && f.Count != 2 {
			t.Fatalf("a known finding must be counted by itself: %+v", f)
		}
	}
	s.limit.hour = s.limit.hour.Add(-time.Hour)
	s.record(t.Context(), hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Container: "busy", Target: "/app/later.php"}, time.Now())
	if !hasRecent(s, RuleCodeWrite, "/app/later.php") {
		t.Fatal("the next hour takes new findings again")
	}
}

func TestFullBufferTakesCriticalFindings(t *testing.T) {
	s := newRecorder(t)
	for i := range bufferMax/groupMax + 1 {
		manyWrites(s, t, fmt.Sprintf("busy%d", i), groupMax)
	}
	s.record(t.Context(), hit{Rule: RuleWebShell, Severity: SeverityCritical, Target: "nginx → sh"}, time.Now())
	if err := s.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(t.Context(), ListParams{Rule: RuleWebShell})
	if err != nil || len(list) != 1 || list[0].Target != "nginx → sh" {
		t.Fatalf("%v %+v", err, list)
	}
}

func TestTrimKeepsNewestOfEachSeverity(t *testing.T) {
	s := newRecorder(t)
	s.record(t.Context(), hit{Rule: RuleWebShell, Severity: SeverityCritical, Target: "nginx → sh"}, time.Now().Add(-time.Hour))
	for i := range 5 {
		s.record(t.Context(), hit{Rule: RuleCodeWrite, Severity: SeverityWarning, Target: fmt.Sprintf("/x%d.php", i)}, time.Now().Add(-time.Duration(i)*time.Minute))
	}
	if err := s.flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.trim(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	list, err := s.List(t.Context(), ListParams{})
	var got []string
	for _, f := range list {
		got = append(got, f.Target)
	}
	if want := []string{"/x0.php", "/x1.php", "nginx → sh"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("%v %v", err, got)
	}
}
