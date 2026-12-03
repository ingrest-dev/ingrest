package notices

import (
	"context"
	"io/fs"
	"net/http"
	"sync"

	"github.com/ingrest-dev/ingrest/internal/api"
)

type licensesOut struct {
	Body PanelLicenses
}

func Register(r *api.Registry, files fs.FS) {
	load := sync.OnceValues(func() (PanelLicenses, error) { return Load(files) })
	api.Register(r, api.Op{
		ID: "getPanelLicenses", Method: http.MethodGet, Path: "/panel/licenses", Tag: "Panel", Scope: "panel:read", ReadOnly: true, NoMCP: true,
		Summary:     "Panel license and third-party notices",
		Description: "The panel's own license and source, and every Go module and web package built into this binary with its SPDX id, license text and NOTICE file. Texts are shared by key in texts.",
	}, func(context.Context, *struct{}) (*licensesOut, error) {
		l, err := load()
		if err != nil {
			return nil, err
		}
		return &licensesOut{Body: l}, nil
	})
}
