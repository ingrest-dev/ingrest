package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/ingrest-dev/ingrest/internal/library"
)

func init() {
	register("library index", "validate apps/<slug>/app.yaml of a catalog repository and write index.json", runLibraryIndex)
}

func runLibraryIndex(_ context.Context, fs *flag.FlagSet, args []string) error {
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: ingrest library index DIR")
		fmt.Fprintln(fs.Output(), "\nWrites DIR/index.json. Sign it with: minisign -S -m DIR/index.json")
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return errors.New("a catalog directory is required")
	}
	dir := fs.Arg(0)
	idx, err := library.BuildIndex(dir)
	if err != nil {
		return err
	}
	out := filepath.Join(dir, library.IndexFile)
	if err := os.WriteFile(out, append(idx, '\n'), 0o600); err != nil {
		return err
	}
	fmt.Printf("Wrote %s. Sign it: minisign -S -m %s\n", out, out)
	return nil
}
