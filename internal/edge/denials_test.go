package edge

import (
	"encoding/hex"
	"fmt"
	"slices"
	"testing"
	"time"
)

func avcLine(serial int, profile, name string, pid int) string {
	return fmt.Sprintf(`audit(1796147141.%d:%d): apparmor="DENIED" operation="open" class="file" profile=%q name=%q pid=%d comm="nginx" requested_mask="r" denied_mask="r" fsuid=999 ouid=0`, serial/2, serial, profile, name, pid)
}

func TestDenialsSequence(t *testing.T) {
	d := newDenials("/srv/sites")
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	d.now = func() time.Time { return now }
	check := func(step string, site string, want ...string) []EdgeDenial {
		t.Helper()
		got := d.list(site, 0)
		if len(got) != len(want) {
			t.Fatalf("%s: %d items, want %d: %+v", step, len(got), len(want), got)
		}
		for i, p := range want {
			if got[i].Path != p {
				t.Fatalf("%s: item %d is %s, want %s", step, i, got[i].Path, p)
			}
		}
		return got
	}

	d.add(avcLine(182, "ingrest-edge", "/srv/sites/st1/public/.env", 8533))
	d.add(avcLine(183, "ingrest-edge-worker", "/srv/sites/st1/public/.env", 8533))
	got := check("stacked pair", "", "/srv/sites/st1/public/.env")
	if got[0].Count != 1 || got[0].Profile != WorkerProfileName || got[0].Site != "st1" || got[0].Mask != "r" || got[0].Command != "nginx" {
		t.Fatalf("stacked pair counted as %+v", got[0])
	}

	now = now.Add(time.Minute)
	d.add(avcLine(190, "ingrest-edge", "/srv/sites/st1/public/.env", 8533))
	if got := check("repeat", "", "/srv/sites/st1/public/.env"); got[0].Count != 2 || !got[0].Last.Equal(now) {
		t.Fatalf("repeat %+v", got[0])
	}

	now = now.Add(time.Minute)
	d.add(avcLine(191, "ingrest-edge-worker", "/opt/ingrest/edge/certs/a.key", 8534))
	d.add(avcLine(192, "docker-default", "/srv/sites/st1/x", 1))
	d.add(`audit(1796147141.560:193): apparmor="ALLOWED" operation="open" profile="ingrest-edge" name="/srv/sites/st1/y"`)
	d.add(`audit(1796147141.560:194): apparmor="STATUS" operation="profile_load" profile="unconfined" name="ingrest-edge"`)
	d.add("garbage")
	check("other profiles and records", "", "/opt/ingrest/edge/certs/a.key", "/srv/sites/st1/public/.env")
	check("one site", "st1", "/srv/sites/st1/public/.env")

	now = now.Add(time.Minute)
	spaced := "/srv/sites/my site/.env"
	d.add(fmt.Sprintf(`audit(1796147141.560:195): apparmor="DENIED" operation="open" profile="ingrest-edge-worker" name=%s pid=7 comm="nginx" requested_mask="r" denied_mask="r"`, hex.EncodeToString([]byte(spaced))))
	if got := d.list("my site", 0); len(got) != 1 || got[0].Path != spaced {
		t.Fatalf("hex name: %+v", got)
	}

	now = now.Add(denialsKeep)
	check("older than a day", "", spaced)

	for i := range denialsMax + 10 {
		now = now.Add(time.Second)
		d.add(avcLine(1000+i, "ingrest-edge-worker", fmt.Sprintf("/srv/sites/s/%d", i), 9))
	}
	if got := d.list("", 0); len(got) != denialsMax || got[0].Path != fmt.Sprintf("/srv/sites/s/%d", denialsMax+9) {
		t.Fatalf("cap: %d items, newest %s", len(got), got[0].Path)
	}
	if got := d.list("", 5); len(got) != 5 {
		t.Fatalf("limit: %d", len(got))
	}
}

func TestParseAVCNumbersStayText(t *testing.T) {
	a, ok := parseAVC(avcLine(1, "ingrest-edge", "/a", 8533))
	if !ok || a.fields["pid"] != "8533" || a.fields["fsuid"] != "999" || a.fields["name"] != "/a" {
		t.Fatalf("%+v", a)
	}
}

func TestDenialsInterleavedStacks(t *testing.T) {
	d := newDenials("/srv/sites")
	line := func(stamp, profile string, pid int) string {
		return fmt.Sprintf(`audit(%s:1): apparmor="DENIED" operation="open" profile=%q name="/srv/sites/a/x" pid=%d comm="nginx" requested_mask="r" denied_mask="r"`, stamp, profile, pid)
	}
	d.add(line("1.001", "ingrest-edge", 10))
	d.add(line("1.001", "ingrest-edge", 11))
	d.add(line("1.001", "ingrest-edge-worker", 10))
	d.add(line("1.001", "ingrest-edge-worker", 11))
	d.add(line("1.002", "ingrest-edge", 10))
	if got := d.list("", 0); len(got) != 1 || got[0].Count != 3 || got[0].Profile != WorkerProfileName {
		t.Fatalf("interleaved stacked pairs: %+v", got)
	}
}

func TestDenialClass(t *testing.T) {
	d := newDenials("/srv/sites")
	var in *armorInput
	d.profile = func() []byte {
		if in == nil {
			return nil
		}
		p := testProfileInput(in.reads...)
		p.hidden = in.hidden
		return []byte(p.render())
	}
	blog := SiteRead{Site: "blog", Dirs: []string{"/srv/sites/blog/public", "/srv/sites/blog/data"}}
	class := func(op, mask, path string) string {
		t.Helper()
		return d.class(EdgeDenial{Operation: op, Mask: mask, Path: path, Site: d.siteOf(path)})
	}
	type probe struct{ op, mask, path, want string }
	base := []probe{
		{"exec", "x", "/tmp/x", DenialExec},
		{"exec", "x", "/srv/sites/blog/public/run.sh", DenialExec},
		{"mknod", "c", "/srv/sites/blog/public/x.php", DenialWrite},
		{"open", "w", "/srv/sites/blog/data/a.txt", DenialWrite},
		{"signal", "receive", "", DenialRead},
		{"ptrace", "read", "", DenialRead},
		{"ptrace", "trace", "", DenialRead},
		{"unlink", "d", "/srv/sites/blog/public/index.html", DenialWrite},
		{"open", "r", "/srv/sites/blog/data/report.txt", DenialRead},
		{"open", "r", "/srv/sites/seed/public/index.html", DenialRead},
		{"open", "r", "/etc/shadow", DenialRead},
		{"open", "r", "/root/.ssh/id_rsa", DenialRead},
		{"open", "r", "/srv/sites/blog/public/.well-known/security.txt", DenialRead},
		{"open", "r", "/srv/sites/blog/data/exports/backup.zip", DenialRead},
	}
	hiddenReads := []probe{
		{"open", "r", "/srv/sites/blog/.env", DenialHidden},
		{"open", "r", "/srv/sites/blog/public/.git/config", DenialHidden},
		{"open", "r", "/srv/sites/blog/public/KEYS/Server.PEM", DenialHidden},
		{"open", "r", "/srv/sites/blog/current/wp-config.php.bak", DenialHidden},
		{"open", "r", "/srv/sites/blog/public/backup.zip", DenialHidden},
		{"open", "r", "/srv/sites/blog/public/composer.lock", DenialHidden},
		{"open", "r", "/srv/sites/other/.env", DenialHidden},
	}
	steps := []struct {
		name   string
		in     *armorInput
		hidden []string
	}{
		{"before the rules load", nil, nil},
		{"default hidden set", &armorInput{reads: []SiteRead{blog}}, []string{"*"}},
		{"hidden files off everywhere", &armorInput{hidden: EdgeHidden{Off: true}, reads: []SiteRead{blog}}, nil},
		{"hidden files off on blog only", &armorInput{reads: []SiteRead{{Site: "blog", Dirs: blog.Dirs, Hidden: HiddenSite{Name: "blog", Off: true}}}}, nil},
		{"blog allows lock files", &armorInput{reads: []SiteRead{{Site: "blog", Dirs: blog.Dirs, Hidden: HiddenSite{Name: "blog", Allow: []string{"composer.lock"}}}}}, []string{"*", "-/srv/sites/blog/public/composer.lock"}},
		{"default again", &armorInput{reads: []SiteRead{blog}}, []string{"*"}},
	}
	for _, st := range steps {
		in = st.in
		d.savedAt = time.Time{}
		for _, p := range base {
			want := p.want
			if in == nil && want == DenialRead && d.siteOf(p.path) != "" {
				want = ""
			}
			if got := class(p.op, p.mask, p.path); got != want {
				t.Fatalf("%s: %s %s %s is %s, want %s", st.name, p.op, p.mask, p.path, got, p.want)
			}
		}
		for _, p := range hiddenReads {
			want := DenialRead
			if in == nil {
				want = ""
			} else if p.path == "/srv/sites/other/.env" {
				want = DenialRead
			} else if (slices.Contains(st.hidden, "*") && !slices.Contains(st.hidden, "-"+p.path)) || slices.Contains(st.hidden, p.path) {
				want = DenialHidden
			}
			if got := class(p.op, p.mask, p.path); got != want {
				t.Fatalf("%s: %s is %s, want %s", st.name, p.path, got, want)
			}
		}
	}

	in = nil
	d.savedAt = time.Time{}
	d.add(avcLine(300, "ingrest-edge-worker", "/srv/sites/blog/public/.env", 9))
	stored := func(step, want string) {
		t.Helper()
		if got := d.list("blog", 0); len(got) != 1 || got[0].Class != want {
			t.Fatalf("%s: %+v", step, got)
		}
	}
	stored("before the rules load", DenialRead)
	in = &armorInput{reads: []SiteRead{blog}}
	d.savedAt = time.Time{}
	stored("once the rules load", DenialHidden)
	in = nil
	d.savedAt = time.Time{}
	stored("rules turned off keep the class", DenialHidden)
	in = &armorInput{hidden: EdgeHidden{Off: true}, reads: []SiteRead{blog}}
	d.savedAt = time.Time{}
	d.add(avcLine(310, "ingrest-edge-worker", "/srv/sites/blog/public/.env", 10))
	stored("a repeat under other settings keeps the class", DenialHidden)
}

func TestDenialClassFollowsReleases(t *testing.T) {
	d := newDenials("/srv/sites")
	var text []byte
	d.profile = func() []byte { return text }
	path := func(p string) EdgeDenial {
		return EdgeDenial{Operation: "open", Mask: "r", Path: p, Site: d.siteOf(p)}
	}
	text = []byte(testProfileInput(SiteRead{Site: "app", Dirs: []string{"/srv/sites/app/current"}}).render())
	d.savedAt = time.Time{}
	for p, want := range map[string]string{
		"/srv/sites/app/releases/12-abc/backup.zip":         DenialHidden,
		"/srv/sites/app/releases/11-old/backup.zip":         DenialHidden,
		"/srv/sites/app/releases/11-old/.env":               DenialHidden,
		"/srv/sites/app/current/.git/HEAD":                  DenialHidden,
		"/srv/sites/app/releases/12-abc/exports/backup.zip": DenialRead,
		"/srv/sites/app/releases/12-abc/.well-known/a.txt":  DenialRead,
		"/srv/sites/app/shared/report.txt":                  DenialRead,
		"/srv/sites/lara/storage/app/public/.env":           DenialRead,
	} {
		if got := d.class(path(p)); got != want {
			t.Fatalf("%s is %s, want %s", p, got, want)
		}
	}

	text = nil
	d.savedAt = time.Time{}
	d.add(avcLine(400, "ingrest-edge-worker", "/srv/sites/app/releases/11-old/.env", 9))
	if got := d.list("app", 0); len(got) != 1 || got[0].Class != DenialRead {
		t.Fatalf("no profile yet: %+v", got)
	}
	text = []byte(testProfileInput(SiteRead{Site: "app", Dirs: []string{"/srv/sites/app/current"}}).render())
	d.savedAt = time.Time{}
	if got := d.list("app", 0); len(got) != 1 || got[0].Class != DenialHidden {
		t.Fatalf("profile saved later: %+v", got)
	}
}

func TestAuditDeniesSkipsBadGlobs(t *testing.T) {
	var a auditDenies
	text := []byte("audit deny \"/srv/sites/a/{x\" rw,\naudit deny \"/srv/sites/a/[x\" rw,\naudit deny \"/srv/sites/a/x\\\" rw,\naudit deny \"/srv/sites/b/.env\" rw,\n")
	if a.match(text, "/srv/sites/a/x") || !a.match(text, "/srv/sites/b/.env") || len(a.res) != 1 {
		t.Fatalf("rules %v", a.res)
	}
}

func TestDenialProfileReadOncePerWindow(t *testing.T) {
	d := newDenials("/srv/sites")
	now := time.Unix(1_800_000_000, 0)
	d.now = func() time.Time { return now }
	reads := 0
	var text []byte
	d.profile = func() []byte {
		reads++
		return text
	}
	for i := range 50 {
		d.add(avcLine(500+i, "ingrest-edge", fmt.Sprintf("/srv/sites/app/releases/%d/.env", i), 7))
	}
	if got := d.list("", 0); reads != 1 || len(got) != 50 || got[0].Class != DenialRead {
		t.Fatalf("no profile: %d reads, %+v", reads, got[0])
	}
	text = []byte(testProfileInput(SiteRead{Site: "app", Dirs: []string{"/srv/sites/app/current"}}).render())
	d.list("", 0)
	if reads != 1 {
		t.Fatalf("reread inside the window: %d", reads)
	}
	now = now.Add(profileRefresh)
	if got := d.list("app", 1); reads != 2 || got[0].Class != DenialHidden {
		t.Fatalf("after the window: %d reads, %+v", reads, got)
	}
}

func TestAuditDeniesOddNames(t *testing.T) {
	var a auditDenies
	p := testProfileInput(
		SiteRead{Site: "shop", Dirs: []string{"/srv/sites/shop/публичный"}},
		SiteRead{Site: `we"ird`, Dirs: []string{`/srv/sites/we"ird/public`}},
		SiteRead{Site: "blog", Dirs: []string{"/srv/sites/blog/public"}},
	)
	text := []byte(p.render())
	for path, want := range map[string]bool{
		"/srv/sites/blog/.env":                      true,
		`/srv/sites/we"ird/public/.env`:             true,
		"/srv/sites/shop/публичный/.env":            true,
		"/srv/sites/shop/публичный/backup.zip":      true,
		"/srv/sites/shop/публичный/docs/backup.zip": false,
		"/srv/sites/blog/public/index.html":         false,
	} {
		if got := a.match(text, path); got != want {
			t.Fatalf("%s: %v, want %v", path, got, want)
		}
	}
}
