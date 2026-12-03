package hostres

import (
	"strings"
	"testing"
)

func TestParseMeminfo(t *testing.T) {
	m := ParseMeminfo("MemTotal:        2021376 kB\nMemFree:          131072 kB\nMemAvailable:     656384 kB\nSwapTotal:             0 kB\nbroken\nHugePages_Total:      12\nHugepagesize:       2048 kB\n")
	if m["MemTotal"] != 2021376<<10 || m["MemAvailable"] != 656384<<10 || m["SwapTotal"] != 0 || m["HugePages_Total"] != 12 || m["Hugepagesize"] != 2048<<10 || len(m) != 6 {
		t.Fatalf("%+v", m)
	}
}

func TestShares(t *testing.T) {
	if v := CPUShare(1, 0.5, 0.5); v != 5e8 {
		t.Fatalf("1 core: %d", v)
	}
	if v := CPUShare(8, 0.5, 0.5); v != 4e9 {
		t.Fatalf("8 cores: %d", v)
	}
	if v := CPUShare(1, 0.5, 2); v != 1e9 {
		t.Fatalf("floor above cores: %d", v)
	}
}

func TestSmallServer(t *testing.T) {
	for _, total := range []int64{0, -1, 1024 * MiB, 8192 * MiB} {
		if _, _, ok := smallServer(total); ok {
			t.Fatalf("%d tuned", total)
		}
	}
	gc, limit, ok := smallServer(464 * MiB)
	if !ok || gc != 50 || limit != 120*MiB {
		t.Fatalf("%d %d %v", gc, limit, ok)
	}
}

func TestCheckFree(t *testing.T) {
	dir := t.TempDir()
	if err := CheckFree(dir+"/not/yet", "tool", 0); err != nil {
		t.Fatal(err)
	}
	err := CheckFree(dir, "tool", FreeBytes(dir))
	if err == nil || !strings.Contains(err.Error(), "tool: need") {
		t.Fatal(err)
	}
	if TotalBytes(dir) < FreeBytes(dir) || TotalBytes(dir+"/missing") != 0 {
		t.Fatal(TotalBytes(dir))
	}
}
