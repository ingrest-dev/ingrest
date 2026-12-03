package osupdates

import (
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/storetest"
)

func TestTaskChecksOnceADay(t *testing.T) {
	s := NewService(storetest.Open(t), &fakeRunner{}, nil)
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	ctx := t.Context()
	for _, step := range []struct {
		name    string
		checked *time.Duration
		first   time.Duration
	}{
		{"fresh install", nil, firstCheck},
		{"checked 2 h ago", new(2 * time.Hour), 22 * time.Hour},
		{"checked 13 h ago", new(13 * time.Hour), 11 * time.Hour},
		{"checked 30 h ago", new(30 * time.Hour), time.Minute},
	} {
		if step.checked != nil {
			at := now.Add(-*step.checked)
			if err := store.SaveJSON(ctx, s.st.Q, settingsKey, &OSUpdates{CheckedAt: &at}); err != nil {
				t.Fatal(err)
			}
		}
		task := s.Task(ctx)
		if task.Key != "os.updates" || task.Every != 24*time.Hour || task.First != step.first || !task.Pausable {
			t.Fatalf("%s: every %v first %v", step.name, task.Every, task.First)
		}
	}
}
