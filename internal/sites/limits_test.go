package sites

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestHandEditsKeepSpecWithinLimits(t *testing.T) {
	c := newScene(t)
	id := c.create(proxySite("app", "example.com"))
	lines := func(n int, format string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, format, i)
		}
		return b.String()
	}
	names := lines(60, " n%d.example.com")
	check := func(step string, want ...string) {
		t.Helper()
		site, err := c.svc.Get(c.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(site.Spec)
		if errs := specErrors(raw); len(errs) > 0 {
			t.Fatalf("%s: the site no longer fits the API schema, so the editor cannot save it: %v", step, errs)
		}
		c.wantLines(id, want...)
	}
	pad := "    location /pad/ {\n" + lines(400, "        set $pad%03d \"0123456789012345678901234567890123456789\";\n") + "    }\n"
	steps := []struct {
		name string
		do   func()
		want []string
	}{
		{"long own directives", func() { c.hand(id, "    server_name example.com;\n", "    server_name example.com;\n"+pad) }, []string{"set $pad399"}},
		{"editor change", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Compression = true }) }, []string{"set $pad399", "gzip on;"}},
		{"many names", func() { c.hand(id, "    server_name example.com;\n", "    server_name example.com"+names+";\n") }, []string{"n59.example.com", "set $pad399"}},
		{"many headers", func() {
			c.hand(id, "    server_name example.com", lines(31, "    add_header X-H%d \"v\" always;\n")+"    server_name example.com")
		}, []string{"X-H30", "n59.example.com"}},
		{"long body size", func() {
			c.hand(id, "    server_name example.com", "    client_max_body_size 123456789;\n    server_name example.com")
		}, []string{"client_max_body_size 123456789;"}},
		{"editor change after all", func() { c.mustUpdate(id, func(s *Site) { s.Spec.Compression = false }) }, []string{"set $pad399", "n59.example.com", "X-H30", "client_max_body_size 123456789;"}},
	}
	for _, s := range steps {
		s.do()
		check(s.name, s.want...)
	}
	site, err := c.svc.Get(c.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(site.Spec.Raw) <= 16384 || !strings.Contains(site.Spec.Raw, "$pad399") {
		t.Fatalf("own directives over 16 KB were not read into spec.raw: %d bytes", len(site.Spec.Raw))
	}
}

func TestLongestRawFitsConfEditor(t *testing.T) {
	limit := func(typ reflect.Type, field string) int {
		f, _ := typ.FieldByName(field)
		n, err := strconv.Atoi(f.Tag.Get("maxLength"))
		if err != nil {
			t.Fatalf("%s.%s has no maxLength", typ, field)
		}
		return n
	}
	rawMax := limit(reflect.TypeFor[Spec](), "Raw")
	confBody, _ := reflect.TypeFor[siteConfIn]().FieldByName("Body")
	confMax := limit(confBody.Type, "Conf")
	var b strings.Builder
	b.WriteString("location /pad/ {\n")
	for i := 0; b.Len() < rawMax-80; i++ {
		fmt.Fprintf(&b, "    set $pad%05d \"0123456789012345678901234567890123456789\";\n", i)
	}
	b.WriteString("}")
	c := newScene(t)
	site := proxySite("app", "example.com")
	for i := range maxLocations {
		site.Spec.Domains = append(site.Spec.Domains, fmt.Sprintf("n%d.example.com", i))
		site.Spec.Locations = append(site.Spec.Locations, Location{Path: fmt.Sprintf("/r%d/", i), Action: "proxy", Upstream: "app"})
	}
	site.Spec.Raw = b.String()
	id := c.create(site)
	if n := len(c.config(id).Content); n > confMax {
		t.Fatalf("a site with %d bytes of raw renders %d bytes, over the %d the conf editor accepts", len(site.Spec.Raw), n, confMax)
	}
}
