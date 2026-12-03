package postgres

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type fakeAutoConf struct {
	auto     map[string]string
	failSet  string
	reloads  []error
	reloaded int
}

var alterRe = regexp.MustCompile(`^ALTER SYSTEM (SET|RESET) "([^"]+)"(?: = '(.*)')?$`)

func (f *fakeAutoConf) exec(_ context.Context, q string) error {
	m := alterRe.FindStringSubmatch(q)
	if m == nil {
		return errors.New("unexpected " + q)
	}
	if m[1] == "SET" && m[2] == f.failSet {
		return errors.New("invalid value")
	}
	if m[1] == "RESET" {
		delete(f.auto, m[2])
		return nil
	}
	f.auto[m[2]] = strings.ReplaceAll(m[3], "''", "'")
	return nil
}

func (f *fakeAutoConf) reload(context.Context) error {
	f.reloaded++
	if len(f.reloads) == 0 {
		return nil
	}
	err := f.reloads[0]
	f.reloads = f.reloads[1:]
	return err
}

func TestAlterSettingsKeepsAutoConfOnFailure(t *testing.T) {
	timeout := errors.New("the server did not reload its configuration in time")
	f := &fakeAutoConf{auto: map[string]string{}}
	for _, step := range []struct {
		name    string
		values  map[string]string
		failSet string
		reloads []error
		applied bool
		reloadN int
	}{
		{"first values", map[string]string{"work_mem": "8MB", "max_connections": "50"}, "", nil, true, 1},
		{"reload times out", map[string]string{"work_mem": "16MB", "shared_buffers": "1GB"}, "", []error{timeout}, false, 2},
		{"a value is refused", map[string]string{"work_mem": "32MB", "wal_level": "bad"}, "wal_level", nil, false, 0},
		{"reload times out twice", map[string]string{"work_mem": "default", "temp_buffers": "16MB"}, "", []error{timeout, timeout}, false, 2},
		{"a reset applies", map[string]string{"max_connections": "default"}, "", nil, true, 1},
	} {
		before := maps.Clone(f.auto)
		f.failSet, f.reloads, f.reloaded = step.failSet, step.reloads, 0
		names := mapKeys(step.values)
		err := alterSettings(t.Context(), slices.Sorted(slices.Values(names)), step.values, maps.Clone(f.auto), true, f.exec, f.reload)
		if step.applied != (err == nil) {
			t.Fatalf("%s: %v", step.name, err)
		}
		want := before
		if step.applied {
			want = maps.Clone(before)
			for k, v := range step.values {
				if v == "default" {
					delete(want, k)
				} else {
					want[k] = v
				}
			}
		}
		if !maps.Equal(f.auto, want) {
			t.Fatalf("%s: auto.conf %v, want %v", step.name, f.auto, want)
		}
		if f.reloaded != step.reloadN {
			t.Fatalf("%s: %d reloads, want %d", step.name, f.reloaded, step.reloadN)
		}
	}
}
