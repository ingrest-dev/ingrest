package sites

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ingrest-dev/ingrest/internal/edge"
)

func (c *confScene) setLogBuffer(v string) {
	c.t.Helper()
	tun, err := c.svc.edge.Tuning(c.ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	tun.LogBuffer = v
	if _, err := c.svc.edge.SetTuning(c.ctx, tun, edge.Meta{Actor: "test"}, false, false); err != nil {
		c.t.Fatal(err)
	}
}

func TestAccessLogBufferSequence(t *testing.T) {
	c := newScene(t)
	id := c.create(backendSite("a"))
	args := map[string]string{edge.LogBufferOff: "", edge.LogBuffer1s: " buffer=32k flush=1s", edge.LogBuffer5s: " buffer=32k flush=5s", edge.LogBuffer60s: " buffer=256k flush=60s"}
	check := func(step, global string, file bool, own string) {
		t.Helper()
		main, err := c.svc.edge.Conf(c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		logs := c.svc.edge.Paths().Logs
		for _, want := range []string{
			"access_log " + filepath.Join(logs, "access.log") + " ingrest" + args[global] + ";",
			"access_log " + filepath.Join(logs, "stream.log") + " ingrest_stream" + args[global] + ";",
		} {
			if !strings.Contains(main.Content, want) {
				t.Fatalf("%s: main conf lacks %q", step, want)
			}
		}
		if tun, _ := c.svc.edge.Tuning(c.ctx); tun.LogBuffer != global {
			t.Fatalf("%s: log_buffer %q", step, tun.LogBuffer)
		}
		var site []string
		for l := range strings.SplitSeq(c.config(id).Content, "\n") {
			if l = strings.TrimSpace(l); strings.HasPrefix(l, "access_log") {
				site = append(site, l)
			}
		}
		if !file {
			if len(site) != 0 {
				t.Fatalf("%s: site access_log lines %v", step, site)
			}
			return
		}
		shared := "access_log " + filepath.Join(logs, "access.log") + " ingrest;"
		ownLine := "access_log " + filepath.Join(logs, "sites", "a.access.log") + " ingrest" + own + ";"
		if len(site) != 2 || site[0] != shared || site[1] != ownLine {
			t.Fatalf("%s: site lines %q, want %q and %q", step, site, shared, ownLine)
		}
	}
	check("defaults", edge.LogBuffer1s, false, "")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs = &SiteLogs{File: "json"} })
	check("own file follows the web server buffer", edge.LogBuffer1s, true, args[edge.LogBuffer1s])
	c.setLogBuffer(edge.LogBufferOff)
	check("buffer off everywhere", edge.LogBufferOff, true, "")
	if l := c.spec(id).Logs; l == nil || l.Unbuffered {
		t.Fatalf("buffer off: spec %+v", l)
	}
	c.setLogBuffer(edge.LogBuffer60s)
	check("60 s", edge.LogBuffer60s, true, args[edge.LogBuffer60s])
	c.setLogBuffer(edge.LogBuffer5s)
	check("5 s", edge.LogBuffer5s, true, args[edge.LogBuffer5s])
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs.Unbuffered = true })
	check("own file unbuffered, shared log untouched", edge.LogBuffer5s, true, "")
	c.fileEdit(id, func(conf string) string {
		return strings.ReplaceAll(conf, "a.access.log ingrest;", "a.access.log ingrest buffer=32k flush=5s;")
	})
	check("buffer added by hand is read back", edge.LogBuffer5s, true, args[edge.LogBuffer5s])
	if l := c.spec(id).Logs; l == nil || l.Unbuffered {
		t.Fatalf("read back: spec %+v", l)
	}
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs.Unbuffered = true })
	c.setLogBuffer(edge.LogBufferOff)
	check("unbuffered with buffer off", edge.LogBufferOff, true, "")
	c.fileEdit(id, func(conf string) string { return conf + "\n" })
	if l := c.spec(id).Logs; l == nil || !l.Unbuffered {
		t.Fatalf("hand edit with buffer off dropped unbuffered: spec %+v", l)
	}
	c.setLogBuffer(edge.LogBuffer60s)
	check("unbuffered survives buffer off", edge.LogBuffer60s, true, "")
	c.mustUpdate(id, func(s *Site) { s.Spec.Logs = &SiteLogs{Unbuffered: true} })
	check("unbuffered without own file means nothing", edge.LogBuffer60s, false, "")
	if l := c.spec(id).Logs; l != nil {
		t.Fatalf("unbuffered alone: spec %+v", l)
	}
	c.setLogBuffer(edge.LogBuffer1s)
	check("back to defaults", edge.LogBuffer1s, false, "")
}
