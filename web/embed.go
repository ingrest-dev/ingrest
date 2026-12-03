package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

//go:embed all:notices
var notices embed.FS

func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}

func Notices() fs.FS {
	sub, err := fs.Sub(notices, "notices")
	if err != nil {
		panic(err)
	}
	return sub
}
