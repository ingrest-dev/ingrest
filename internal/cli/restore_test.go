package cli

import "testing"

func TestRemoteArchive(t *testing.T) {
	for p, want := range map[string]bool{
		"/srv/backups/set/20261108T030000Z":        false,
		"./set/20261108T030000Z":                   false,
		"igabc:set/20261108T030000Z":               true,
		"igabcc:set/20261108T030000Z":              true,
		"dir/with:colon/20261108T030000Z":          false,
		"":                                         false,
		":local:/srv/backups/set/20261108T030000Z": false,
	} {
		if got := remoteArchive(p); got != want {
			t.Errorf("remoteArchive(%q) = %v", p, got)
		}
	}
}

func TestArchiveStage(t *testing.T) {
	for remote, want := range map[string]string{
		"igc:set/20261108T030000Z":        "/t/set/20261108T030000Z",
		"igc:a/b/set/20261108T030000Z/":   "/t/set/20261108T030000Z",
		"ig:path/to/set/20261108T030000Z": "/t/set/20261108T030000Z",
	} {
		if got := archiveStage("/t", remote); got != want {
			t.Errorf("archiveStage(%q) = %q", remote, got)
		}
	}
}
