package notices

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

type NoticeComponent struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	SPDX    string `json:"spdx"`
	License string `json:"license" doc:"Key in texts"`
	Notice  string `json:"notice,omitempty" doc:"Key in texts: the NOTICE file shipped with the component"`
}

type NoticeSet struct {
	Components []NoticeComponent `json:"components"`
	Texts      map[string]string `json:"texts"`
}

type PanelLicenses struct {
	License string    `json:"license" example:"AGPL-3.0-only"`
	Source  string    `json:"source" doc:"Source code of the panel"`
	Go      NoticeSet `json:"go"`
	Web     NoticeSet `json:"web"`
}

const (
	License  = "AGPL-3.0-only"
	Source   = "https://github.com/ingrest-dev/ingrest"
	WebFile  = "web.json"
	GoFile   = "go.json"
	keyBytes = 6
)

//go:embed go.json
var goJSON []byte

func NewSet() NoticeSet { return NoticeSet{Texts: map[string]string{}} }

func (s *NoticeSet) Put(text string) string {
	if text == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(text))
	key := hex.EncodeToString(sum[:keyBytes])
	s.Texts[key] = text
	return key
}

func (s *NoticeSet) Sort() {
	slices.SortFunc(s.Components, func(a, b NoticeComponent) int {
		return strings.Compare(a.Name+"@"+a.Version, b.Name+"@"+b.Version)
	})
}

func Parse(raw []byte) (NoticeSet, error) {
	s := NewSet()
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, err
	}
	if s.Texts == nil {
		s.Texts = map[string]string{}
	}
	for _, c := range s.Components {
		if c.License == "" || s.Texts[c.License] == "" {
			return s, fmt.Errorf("%s %s: no license text", c.Name, c.Version)
		}
		if c.Notice != "" && s.Texts[c.Notice] == "" {
			return s, fmt.Errorf("%s %s: notice %s is missing", c.Name, c.Version, c.Notice)
		}
	}
	return s, nil
}

func Go() (NoticeSet, error) { return Parse(goJSON) }

func Web(files fs.FS) (NoticeSet, error) {
	raw, err := fs.ReadFile(files, WebFile)
	if errors.Is(err, fs.ErrNotExist) {
		return NewSet(), nil
	}
	if err != nil {
		return NoticeSet{}, err
	}
	return Parse(raw)
}

func Load(files fs.FS) (PanelLicenses, error) {
	g, err := Go()
	if err != nil {
		return PanelLicenses{}, fmt.Errorf("go notices: %w", err)
	}
	w, err := Web(files)
	if err != nil {
		return PanelLicenses{}, fmt.Errorf("web notices: %w", err)
	}
	return PanelLicenses{License: License, Source: Source, Go: g, Web: w}, nil
}

func Text(version string, l PanelLicenses) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Third-party software in Ingrest %s\n\nIngrest is licensed under %s, source: %s\n", version, l.License, l.Source)
	section(&b, "Go modules", l.Go)
	section(&b, "Web interface packages", l.Web)
	return b.String()
}

func section(b *strings.Builder, title string, s NoticeSet) {
	if len(s.Components) == 0 {
		return
	}
	fmt.Fprintf(b, "\n\n%s\n%s\n\n", title, strings.Repeat("=", len(title)))
	users := map[string][]string{}
	var order []string
	for _, c := range s.Components {
		fmt.Fprintf(b, "%s %s (%s)\n", c.Name, c.Version, c.SPDX)
		if users[c.License] == nil {
			order = append(order, c.License)
		}
		users[c.License] = append(users[c.License], c.Name+" "+c.Version)
	}
	for _, key := range order {
		fmt.Fprintf(b, "\n%s\nLicense of: %s\n\n%s\n", strings.Repeat("-", 72), strings.Join(users[key], ", "), s.Texts[key])
	}
	for _, c := range s.Components {
		if c.Notice != "" {
			fmt.Fprintf(b, "\n%s\nNOTICE of %s %s\n\n%s\n", strings.Repeat("-", 72), c.Name, c.Version, s.Texts[c.Notice])
		}
	}
}
