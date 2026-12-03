package lazyre

import "testing"

func TestNewCompilesOnce(t *testing.T) {
	re := New(`^a{1,3}$`)
	first, second := re(), re()
	if first != second || !first.MatchString("aa") || first.MatchString("b") {
		t.Fatal("wrong regexp")
	}
}

func TestNewRejectsBadExpression(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic at declaration")
		}
	}()
	New(`(`)
}
