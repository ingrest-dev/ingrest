package containers

import "testing"

func TestCustomBridge(t *testing.T) {
	for name, want := range map[string]bool{"lan0": true, "my.bridge-1": true, "": false, "docker0": false, "br-abc": false, "toolongname-12345": false, `x" accept`: false} {
		if customBridge(name) != want {
			t.Errorf("%q", name)
		}
	}
}
