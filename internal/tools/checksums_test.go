package tools

import (
	"strings"
	"testing"
)

func TestParseFormats(t *testing.T) {
	sum := strings.Repeat("a", 64)
	cases := map[string]string{
		"plain":       sum + "  restic_1_linux_amd64.bz2\n",
		"binary mark": sum + " *docker-compose-linux-x86_64\n",
		"clearsigned": "-----BEGIN PGP SIGNED MESSAGE-----\nHash: SHA1\n\n" + sum + "  rclone-v1-linux-amd64.zip\n-----BEGIN PGP SIGNATURE-----\nxyz\n",
	}
	names := map[string]string{"plain": "restic_1_linux_amd64.bz2", "binary mark": "docker-compose-linux-x86_64", "clearsigned": "rclone-v1-linux-amd64.zip"}
	for name, body := range cases {
		got, err := ParseSums(strings.NewReader(body))
		if err != nil || got[names[name]] != sum || len(got) != 1 {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if _, err := ParseSums(strings.NewReader("nothing here\n")); err == nil {
		t.Error("empty file accepted")
	}
}
