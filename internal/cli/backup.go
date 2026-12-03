package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func init() {
	register("backup", "write config, keys, TLS files and a database snapshot to a tar.gz", runBackup)
}

func runBackup(ctx context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	out := fs.String("out", "", "output file, default <data>/backups/ingrest-<time>.tar.gz")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	dest := *out
	if dest == "" {
		dest = filepath.Join(cfg.Paths.Data, "backups", "ingrest-"+time.Now().UTC().Format("20060102-150405")+".tar.gz")
	}
	if err := writeBackup(ctx, cfg, dest); err != nil {
		return err
	}
	fmt.Println(dest)
	return nil
}

func writeBackup(ctx context.Context, cfg *config.Config, dest string) error {
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	snapshot, err := os.CreateTemp(cfg.Paths.Data, ".backup-*.db")
	if err != nil {
		return err
	}
	snapshot.Close()
	os.Remove(snapshot.Name())
	defer os.Remove(snapshot.Name())
	st, err := store.Open(ctx, cfg.DatabasePath())
	if err != nil {
		return err
	}
	err = st.Backup(ctx, snapshot.Name())
	st.Close()
	if err != nil {
		return fmt.Errorf("database snapshot: %w", err)
	}

	files := []struct{ name, path string }{
		{"config.yaml", cfg.Path()},
		{"master.key", cfg.MasterKeyPath()},
		{"tls/cert.pem", cfg.TLS.Cert},
		{"tls/key.pem", cfg.TLS.Key},
		{"ingrest.db", snapshot.Name()},
	}
	part := dest + ".part"
	f, err := os.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer os.Remove(part)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, file := range files {
		if err := addFile(tw, file.name, file.path); err != nil {
			f.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := gz.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(part, dest)
}

func addFile(tw *tar.Writer, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: "ingrest/" + name, Mode: 0o600, Size: info.Size(), ModTime: info.ModTime(), Typeflag: tar.TypeReg}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err = io.Copy(tw, f)
	return err
}
