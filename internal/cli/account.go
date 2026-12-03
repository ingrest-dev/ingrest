package cli

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/store"
)

func init() {
	register("setup-token", "issue a one-time link to create the administrator", withEnv(issueSetupLink))
	register("reset-2fa", "remove TOTP, passkeys, recovery codes and sessions of the administrator", withEnv(runReset2FA))
	register("reset-password", "set a new random administrator password and end all sessions", withEnv(runResetPassword))
	register("url", "print panel login URLs", runURL)
}

func printSetupLink(ctx context.Context, cfg *config.Config, st *store.Store) error {
	e := &env{cfg: cfg, st: st}
	svc, err := auth.NewService(cfg, st, nil)
	if err != nil {
		return err
	}
	e.auth = svc
	needs, err := svc.NeedsSetup(ctx)
	if err != nil || !needs {
		if err == nil {
			printURLs(cfg)
		}
		return err
	}
	return issueSetupLink(ctx, e)
}

func issueSetupLink(ctx context.Context, e *env) error {
	tok, err := e.auth.IssueSetupToken(ctx)
	if err != nil {
		return err
	}
	fmt.Println("Open one of these links within 24 hours to create the administrator:")
	for _, u := range panelURLs(e.cfg) {
		fmt.Printf("  %s#setup=%s\n", u, tok)
	}
	printFingerprint(e.cfg)
	return nil
}

func printFingerprint(cfg *config.Config) {
	raw, err := os.ReadFile(cfg.TLS.Cert)
	if err != nil {
		return
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature) != nil {
		return
	}
	sum := sha256.Sum256(block.Bytes)
	parts := make([]string, len(sum))
	for i, b := range sum {
		parts[i] = fmt.Sprintf("%02X", b)
	}
	fmt.Println("The browser warns about the self-signed certificate; check that its SHA-256 fingerprint is")
	fmt.Println("  " + strings.Join(parts, " "))
}

func printURLs(cfg *config.Config) {
	fmt.Println("Panel URLs:")
	for _, u := range panelURLs(cfg) {
		fmt.Printf("  %s\n", u)
	}
	if cfg.ListenEdgeOnly {
		fmt.Println("The panel port is closed: the panel answers only through the web server. ingrest panel listen-reset opens it again.")
		return
	}
	printFingerprint(cfg)
}

func runReset2FA(ctx context.Context, e *env) error {
	if err := e.auth.ResetSecondFactors(ctx); err != nil {
		return err
	}
	recordConsole(ctx, e.st, "reset2FA")
	fmt.Println("Second factors removed: TOTP is off, passkeys, trusted browsers and sessions are gone. Sign in with the password and turn TOTP on again in Settings, Security.")
	printLiveAccess(ctx, e)
	return nil
}

func runResetPassword(ctx context.Context, e *env) error {
	user, pw, err := e.auth.ResetPassword(ctx)
	if err != nil {
		return err
	}
	recordConsole(ctx, e.st, "resetPassword")
	fmt.Printf("username: %s\npassword: %s\n", user, pw)
	printLiveAccess(ctx, e)
	return nil
}

func printLiveAccess(ctx context.Context, e *env) {
	tokens, grants, err := e.auth.LiveAccess(ctx)
	if err == nil {
		if note := liveAccessNote(tokens, grants); note != "" {
			fmt.Println(note)
		}
	}
}

func liveAccessNote(tokens, grants int) string {
	if tokens == 0 && grants == 0 {
		return ""
	}
	return fmt.Sprintf("Still valid: %d API tokens and %d MCP connections. If someone else may have had access, revoke the ones you do not know on the Tokens page.", tokens, grants)
}

func runURL(_ context.Context, fs *flag.FlagSet, args []string) error {
	cfgPath := configFlag(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return err
	}
	printURLs(cfg)
	return nil
}
