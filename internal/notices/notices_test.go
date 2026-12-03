package notices

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestCheck(t *testing.T) {
	for expr, ok := range map[string]bool{
		"MIT":                               true,
		"MIT OR GPL-2.0-only":               true,
		"(MIT OR Apache-2.0) AND ISC":       true,
		"MIT AND GPL-2.0-only":              false,
		"GPL-2.0-only":                      false,
		"SSPL-1.0":                          false,
		"":                                  false,
		"MIT AND":                           false,
		"(MIT":                              false,
		"MIT)":                              false,
		"mit or GPL-2.0-only":               false,
		"GPL-2.0-only or MIT":               true,
		"Apache-2.0 WITH LLVM-exception":    true,
		"GPL-2.0-only WITH LLVM-exception":  false,
		"Apache-2.0 WITH Unknown-exception": false,
		"Apache-2.0 WITH":                   false,
	} {
		if err := Check(expr); (err == nil) != ok {
			t.Errorf("Check(%q) = %v, want ok=%v", expr, err, ok)
		}
	}
}

func TestLoadAndText(t *testing.T) {
	web := NewSet()
	web.Components = []NoticeComponent{
		{Name: "a", Version: "1", SPDX: "MIT", License: web.Put("MIT text")},
		{Name: "b", Version: "2", SPDX: "MIT", License: web.Put("MIT text"), Notice: web.Put("B notice")},
	}
	raw := `{"components":[{"name":"a","version":"1","spdx":"MIT","license":"` + web.Components[0].License + `"},{"name":"b","version":"2","spdx":"MIT","license":"` + web.Components[1].License + `","notice":"` + web.Components[1].Notice + `"}],"texts":{"` + web.Components[0].License + `":"MIT text","` + web.Components[1].Notice + `":"B notice"}}`
	l, err := Load(fstest.MapFS{WebFile: {Data: []byte(raw)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Go.Components) < 100 || len(l.Web.Components) != 2 {
		t.Fatalf("go %d web %d", len(l.Go.Components), len(l.Web.Components))
	}
	txt := Text("1.2.3", l)
	for _, want := range []string{"Ingrest 1.2.3", "AGPL-3.0-only", "License of: a 1, b 2", "NOTICE of b 2\n\nB notice", "NOTICE of google.golang.org/grpc"} {
		if !strings.Contains(txt, want) {
			t.Errorf("text lacks %q", want)
		}
	}
	if strings.Count(txt, "MIT text") != 1 {
		t.Error("one license text is repeated")
	}
	if l, err := Load(fstest.MapFS{}); err != nil || len(l.Web.Components) != 0 {
		t.Fatalf("no web file: %v", err)
	}
	if _, err := Load(fstest.MapFS{WebFile: {Data: []byte(`{"components":[{"name":"a","version":"1","license":"x"}],"texts":{}}`)}}); err == nil {
		t.Fatal("a component without its text loads")
	}
}
