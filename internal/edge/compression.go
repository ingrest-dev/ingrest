package edge

import (
	"fmt"
	"regexp"
	"slices"
)

type EdgeCompression struct {
	GzipLevel   int      `json:"gzip_level,omitempty" minimum:"0" maximum:"9" doc:"gzip_comp_level, 1 to 9; higher levels compress better and cost more CPU per response"`
	BrotliLevel int      `json:"brotli_level,omitempty" minimum:"0" maximum:"11" doc:"brotli_comp_level, 1 to 11"`
	ZstdLevel   int      `json:"zstd_level,omitempty" minimum:"0" maximum:"22" doc:"zstd_comp_level, 1 to 22"`
	MinLength   int      `json:"min_length,omitempty" minimum:"0" maximum:"10485760" doc:"Responses shorter than this many bytes are sent uncompressed"`
	Types       []string `json:"types,omitempty" maxItems:"100" doc:"MIME types compressed on the fly; text/html is always compressed. Ready .gz/.br/.zst files ignore this list"`
}

var defaultCompressTypes = []string{
	"text/plain", "text/css", "text/xml", "text/javascript",
	"application/javascript", "application/json", "application/xml", "application/rss+xml",
	"application/manifest+json", "application/ld+json", "application/xhtml+xml", "application/wasm",
	"image/svg+xml", "font/ttf", "font/otf",
}

var mimeType = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]*/[a-z0-9*][a-z0-9!#$&^_.+*-]*$`)

func DefaultCompression() EdgeCompression {
	return EdgeCompression{GzipLevel: 4, BrotliLevel: 4, ZstdLevel: 3, MinLength: 256, Types: slices.Clone(defaultCompressTypes)}
}

func (c EdgeCompression) Over(base EdgeCompression) EdgeCompression {
	if c.GzipLevel == 0 {
		c.GzipLevel = base.GzipLevel
	}
	if c.BrotliLevel == 0 {
		c.BrotliLevel = base.BrotliLevel
	}
	if c.ZstdLevel == 0 {
		c.ZstdLevel = base.ZstdLevel
	}
	if c.MinLength == 0 {
		c.MinLength = base.MinLength
	}
	if len(c.Types) == 0 {
		c.Types = slices.Clone(base.Types)
	}
	return c
}

func (c EdgeCompression) Zero() bool {
	return c.GzipLevel == 0 && c.BrotliLevel == 0 && c.ZstdLevel == 0 && c.MinLength == 0 && len(c.Types) == 0
}

func (c EdgeCompression) Validate() error {
	switch {
	case c.GzipLevel < 0 || c.GzipLevel > 9:
		return fmt.Errorf("%w: gzip_level must be 1 to 9", ErrInvalid)
	case c.BrotliLevel < 0 || c.BrotliLevel > 11:
		return fmt.Errorf("%w: brotli_level must be 1 to 11", ErrInvalid)
	case c.ZstdLevel < 0 || c.ZstdLevel > 22:
		return fmt.Errorf("%w: zstd_level must be 1 to 22", ErrInvalid)
	case c.MinLength < 0 || c.MinLength > 10<<20:
		return fmt.Errorf("%w: min_length must be 1 to 10485760 bytes", ErrInvalid)
	case len(c.Types) > 100:
		return fmt.Errorf("%w: at most 100 compressed types", ErrInvalid)
	}
	for i, t := range c.Types {
		switch {
		case t == "text/html":
			return fmt.Errorf("%w: text/html is always compressed, leave it out of types", ErrInvalid)
		case !mimeType.MatchString(t):
			return fmt.Errorf("%w: %q is not a MIME type like text/css", ErrInvalid, t)
		case slices.Contains(c.Types[:i], t):
			return fmt.Errorf("%w: %s is listed twice", ErrInvalid, t)
		}
	}
	return nil
}

func (s Settings) Compression() EdgeCompression {
	return s.tuning().Compression
}

func (c EdgeCompression) Minus(base EdgeCompression) EdgeCompression {
	if c.GzipLevel == base.GzipLevel {
		c.GzipLevel = 0
	}
	if c.BrotliLevel == base.BrotliLevel {
		c.BrotliLevel = 0
	}
	if c.ZstdLevel == base.ZstdLevel {
		c.ZstdLevel = 0
	}
	if c.MinLength == base.MinLength {
		c.MinLength = 0
	}
	if SameTypes(c.Types, base.Types) {
		c.Types = nil
	}
	return c
}

func SameTypes(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Sorted(slices.Values(b))) && len(a) == len(b)
}

func (s *Settings) setTuning(t EdgeTuning) {
	t.Compression = t.Compression.Minus(DefaultCompression())
	s.Tuning = t
}
