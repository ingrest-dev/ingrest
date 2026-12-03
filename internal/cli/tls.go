package cli

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/tlsutil"
)

func init() {
	register("tls renew", "replace the panel's self-signed certificate with a new one; the running panel picks it up", runTLSRenew)
}

func runTLSRenew(_ context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	if _, err := tlsutil.ParseFile(cfg.TLS.Cert); err == nil && !tlsutil.SelfSigned(cfg.TLS.Cert) {
		return fmt.Errorf("%s is not self-signed; replace it yourself", cfg.TLS.Cert)
	}
	if err := tlsutil.GenerateNeutral(cfg.TLS.Cert, cfg.TLS.Key); err != nil {
		return err
	}
	if t := cfg.PublicTLS; t.Cert != "" && (tlsutil.SelfSigned(t.Cert) || !fileExists(t.Cert)) {
		if err := tlsutil.GenerateNeutral(t.Cert, t.Key); err != nil {
			return err
		}
		fmt.Println("New public port certificate written.")
	}
	fmt.Println("New certificate written. Browsers ask to accept it again.")
	printFingerprint(cfg)
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
