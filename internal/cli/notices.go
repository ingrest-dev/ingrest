package cli

import (
	"context"
	"flag"
	"fmt"

	"github.com/ingrest-dev/ingrest/internal/notices"
	"github.com/ingrest-dev/ingrest/internal/version"
	"github.com/ingrest-dev/ingrest/web"
)

func init() {
	register("notices", "print the license and third-party notices", func(_ context.Context, fs *flag.FlagSet, args []string) error {
		if err := fs.Parse(args); err != nil {
			return err
		}
		l, err := notices.Load(web.Notices())
		if err != nil {
			return err
		}
		fmt.Print(notices.Text(version.Version, l))
		return nil
	})
}
