package osuser

import (
	"os"
	"os/user"
	"slices"
	"strconv"
	"testing"
)

func TestLookup(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	a, err := Lookup(me.Username)
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != me.Username || strconv.Itoa(int(a.UID)) != me.Uid || strconv.Itoa(int(a.GID)) != me.Gid || a.Home != me.HomeDir {
		t.Fatalf("got %+v for %+v", a, me)
	}
	if c := a.Credential(); c.Uid != a.UID || c.Gid != a.GID {
		t.Fatalf("credential %+v", c)
	}
	if int(a.UID) == os.Getuid() && !slices.Contains(a.Groups(), a.GID) {
		t.Fatalf("groups %v miss the primary group %d", a.Groups(), a.GID)
	}
	if _, err := Lookup("ingrest-no-such-user"); err == nil {
		t.Fatal("unknown user found")
	}
}
