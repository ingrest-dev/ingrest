package engine

import "testing"

func TestMapSubID(t *testing.T) {
	ranges := []SubRange{{100000, 10}, {200000, 10}}
	for _, tc := range []struct {
		id, want int
		ok       bool
	}{
		{0, 0, false},
		{-1, 0, false},
		{1, 100000, true},
		{10, 100009, true},
		{11, 200000, true},
		{20, 200009, true},
		{21, 0, false},
	} {
		if got, ok := MapSubID(tc.id, ranges); got != tc.want || ok != tc.ok {
			t.Fatalf("%d: %d %v", tc.id, got, ok)
		}
	}
}
