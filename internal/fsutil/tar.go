package fsutil

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

type TarOptions struct {
	MaxFile  int64
	MaxTotal int64
	DirMode  os.FileMode
	FileMode os.FileMode
}

func ExtractTarGz(r io.Reader, dir string, opts TarOptions) ([]string, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gz.Close() }()
	if err := os.MkdirAll(dir, opts.DirMode); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	tr := tar.NewReader(gz)
	var total int64
	var files []string
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return files, nil
		}
		if err != nil {
			return files, err
		}
		_, rel, ok := strings.Cut(hdr.Name, "/")
		rel = path.Clean(rel)
		if !ok || rel == "." || rel == "" || !fs.ValidPath(rel) {
			continue
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(rel, opts.DirMode); err != nil {
				return files, err
			}
		case tar.TypeReg:
			if hdr.Size > opts.MaxFile {
				continue
			}
			total += hdr.Size
			if total > opts.MaxTotal {
				return files, errors.New("archive expands too much")
			}
			if err := root.MkdirAll(path.Dir(rel), opts.DirMode); err != nil {
				return files, err
			}
			f, err := root.OpenFile(rel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, opts.FileMode)
			if err != nil {
				return files, err
			}
			_, err = io.Copy(f, io.LimitReader(tr, hdr.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return files, err
			}
			files = append(files, rel)
		}
	}
}
