package library

import (
	"maps"
	"testing"

	"github.com/compose-spec/compose-go/v2/dotenv"
)

func FuzzRenderEnv(f *testing.F) {
	for _, s := range [][2]string{
		{"plain", "with space"},
		{"it's", "a\nb\rc"},
		{`back\slash`, `"quoted" $HOME ${X} #hash`},
		{"'", `\'`},
		{"\x00", "tab\there"},
		{"#", " lead and trail "},
	} {
		f.Add(s[0], s[1])
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		want := map[string]string{"INGREST_A": a, "PARAM_B": b, "Z_LAST": "end"}
		text := renderEnv(want)
		got, err := dotenv.UnmarshalBytesWithLookup([]byte(text), func(string) (string, bool) { return "", false })
		if err != nil {
			t.Fatalf("compose refuses the env file: %v\n%s", err, text)
		}
		if !maps.Equal(got, want) {
			t.Fatalf("compose reads %q from\n%s\nwant %q", got, text, want)
		}
	})
}
