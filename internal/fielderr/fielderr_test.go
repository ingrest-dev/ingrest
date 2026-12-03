package fielderr

import (
	"errors"
	"fmt"
	"testing"
)

func TestError(t *testing.T) {
	kind := errors.New("invalid site")
	err := fmt.Errorf("save: %w", New(kind, "spec.port", "use %d to %d", 1, 65535))
	fe, ok := errors.AsType[*Error](err)
	if !ok || fe.Field != "spec.port" || fe.Msg != "use 1 to 65535" || fe.Error() != "spec.port: use 1 to 65535" {
		t.Fatalf("got %#v", fe)
	}
	if !errors.Is(err, kind) {
		t.Fatal("kind is lost")
	}
	if errors.Is(New(nil, "a", "b"), kind) {
		t.Fatal("no kind matches")
	}
}
