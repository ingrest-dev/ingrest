package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/config"
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

func init() {
	register("restore", "restore the panel (config, keys, certificates, database) from a restic repository or an archive snapshot", runRestore)
}

func runRestore(ctx context.Context, fs *flag.FlagSet, args []string) error {
	repo := fs.String("repo", os.Getenv("RESTIC_REPOSITORY"), "restic repository, e.g. /srv/backups/<set id> or s3:https://host/bucket/<set id> (RESTIC_REPOSITORY)")
	passwordFile := fs.String("password-file", "", "file with the repository password; default RESTIC_PASSWORD or RESTIC_PASSWORD_FILE")
	snapshot := fs.String("snapshot", "latest", "snapshot id; latest picks the newest snapshot that contains the panel")
	target := fs.String("target", "/", "restore below this directory instead of in place")
	bin := fs.String("restic", "", "restic binary; default restic from PATH or a verified download")
	toolsDir := fs.String("tools", config.Default().Paths.Data+"/tools", "where to download restic and rclone")
	force := fs.Bool("force", false, "restore in place even if the ingrest service is running")
	archive := fs.String("archive", "", "snapshot folder of an archive set, e.g. /srv/backups/<set id>/20261108T030000Z or remote:<set id>/<snapshot> with --rclone-config; no restic and no password needed")
	bucketLookup := fs.String("s3-bucket-lookup", "", "auto, dns or path: dns for S3 storages with the bucket in the host name")
	rcloneConfig := fs.String("rclone-config", "", "rclone.conf from Backups → Download storage access, for rclone: repositories and remote archive folders")
	cfgPath := configFlag(fs)
	swap := fs.Bool("swap", false, "put a panel restore prepared on the Backups page in place (run by the panel through systemd-run)")
	confirmTimeout := fs.Duration("confirm-timeout", 10*time.Minute, "with --swap: how long the restored panel has to run cleanly before the previous one is put back")
	undo := fs.Bool("undo", false, "put back the panel files that the last restore from the Backups page replaced")
	forgetUndo := fs.Bool("forget-undo", false, "restore in place even though the last restore from the Backups page can still be undone; that undo is dropped")
	acceptUnsigned := fs.Bool("accept-unsigned", false, "with --archive: restore a snapshot whose list is not signed by the master key of this server, e.g. from another server or an older version; only when you trust the storage")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: ingrest restore --repo REPO [--password-file FILE] [--snapshot ID] [--target DIR]")
		fmt.Fprintln(fs.Output(), "       ingrest restore --archive SNAPSHOT_DIR [--target DIR] [--accept-unsigned]")
		fmt.Fprintln(fs.Output(), "       ingrest restore --rclone-config FILE --repo rclone:REMOTE:PATH | --archive REMOTE:PATH")
		fmt.Fprintln(fs.Output(), "       ingrest restore --undo")
		fmt.Fprintln(fs.Output(), "\nStorage credentials are read from the environment like restic does: AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY, RESTIC_REST_USERNAME, RESTIC_REST_PASSWORD.")
		fmt.Fprintln(fs.Output(), "Stop the panel first (systemctl stop ingrest) and start it after the restore.")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *swap {
		if *confirmTimeout < time.Minute {
			return errors.New("--confirm-timeout must be at least 1m: the restored panel confirms itself 30 s after it starts")
		}
		cfg, err := config.Load(*cfgPath)
		if err != nil {
			return err
		}
		return backups.RunSwap(ctx, cfg.Paths.Data, unitHost{}, *confirmTimeout, os.Stderr)
	}
	if *undo {
		if err := panelDown(ctx, *force); err != nil {
			return err
		}
		j, err := backups.UndoInterruptedSwap(ctx, dataDir(*cfgPath))
		if err != nil {
			return err
		}
		fmt.Printf("The panel files replaced by the restore of snapshot %s of set %q are back\n", j.Snapshot, j.Set)
		if j.Confirmed != nil {
			fmt.Printf("What the restored panel held is kept as %s.post-restore", j.Database)
			for _, d := range j.Dirs {
				fmt.Printf(", %s.post-restore", d.Path)
			}
			fmt.Println(" until the next panel restore")
		}
		fmt.Println("Start the panel with: systemctl start ingrest")
		return nil
	}
	inPlace := filepath.Clean(*target) == "/"
	if inPlace {
		if err := panelDown(ctx, *force); err != nil {
			return err
		}
	}
	logf := func(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }
	env := os.Environ()
	var rcloneBin string
	if *rcloneConfig != "" {
		cfg, err := filepath.Abs(*rcloneConfig)
		if err != nil {
			return err
		}
		if _, err := os.Stat(cfg); err != nil {
			return err
		}
		rcloneBin, err = findTool(ctx, "rclone", backups.Rclone, *toolsDir, logf)
		if err != nil {
			return err
		}
		env = append(env, "RCLONE_CONFIG="+cfg)
	}
	if *archive != "" {
		dir, noSet := *archive, false
		if remoteArchive(dir) {
			_, rest, _ := strings.Cut(dir, ":")
			noSet = !strings.Contains(strings.Trim(rest, "/"), "/")
			if rcloneBin == "" {
				return errors.New("a remote archive folder needs --rclone-config")
			}
			tmp, err := os.MkdirTemp(diskTemp(), "ingrest-archive-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			local := archiveStage(tmp, dir)
			logf("Downloading %s", dir)
			cmd := exec.CommandContext(ctx, rcloneBin, "copy", dir, local)
			cmd.Env, cmd.Stdout, cmd.Stderr = env, os.Stderr, os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("rclone copy %s: %w", dir, err)
			}
			dir = local
		}
		box, err := secrets.LoadKey(filepath.Join(filepath.Dir(*cfgPath), "master.key"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		res, err := backups.RestorePanelArchive(ctx, backups.PanelRestore{Actor: "cli", ForgetUndo: *forgetUndo, Unsigned: *acceptUnsigned, NoSetName: noSet, Archive: dir, Target: *target, Box: box, Carry: panel.CarryRevoked, Out: os.Stderr})
		if errors.Is(err, backups.ErrUnsignedArchive) {
			return fmt.Errorf("%w; if you trust the storage, repeat with --accept-unsigned", err)
		}
		if err != nil {
			return err
		}
		printRestored(res, *target, inPlace)
		return nil
	}
	if *repo == "" {
		return errors.New("--repo or --archive is required")
	}
	if *passwordFile != "" {
		env = append(env, "RESTIC_PASSWORD_FILE="+*passwordFile)
	} else if os.Getenv("RESTIC_PASSWORD") == "" && os.Getenv("RESTIC_PASSWORD_FILE") == "" {
		return errors.New("set --password-file or RESTIC_PASSWORD")
	}
	path := *bin
	if path == "" {
		p, err := findTool(ctx, "restic", backups.Restic, *toolsDir, logf)
		if err != nil {
			return err
		}
		path = p
	}
	if strings.HasPrefix(*repo, "rclone:") && rcloneBin == "" {
		if os.Getenv("RCLONE_CONFIG") == "" {
			return errors.New("an rclone: repository needs --rclone-config")
		}
		p, err := findTool(ctx, "rclone", backups.Rclone, *toolsDir, logf)
		if err != nil {
			return err
		}
		rcloneBin = p
	}
	var opts []string
	switch *bucketLookup {
	case "":
	case "auto", "dns", "path":
		opts = append(opts, "s3.bucket-lookup="+*bucketLookup)
	default:
		return errors.New("--s3-bucket-lookup is auto, dns or path")
	}
	res, err := backups.RestorePanel(ctx, backups.PanelRestore{Actor: "cli", ForgetUndo: *forgetUndo, Restic: path, Repo: *repo, Snapshot: *snapshot, Target: *target, Env: env, Rclone: rcloneBin, Options: opts, Carry: panel.CarryRevoked, Out: os.Stderr})
	if err != nil {
		return err
	}
	printRestored(res, *target, inPlace)
	return nil
}

func printRestored(res *backups.PanelRestored, target string, inPlace bool) {
	fmt.Printf("Restored snapshot %s of set %q\n", res.Snapshot, res.Set)
	for _, p := range res.Paths {
		fmt.Println("  " + filepath.Join(target, p))
	}
	fmt.Println("  " + res.Database)
	if len(res.Other) > 0 {
		fmt.Println("Also in this snapshot, not restored by this command (restore them on the Backups page once the panel runs):")
		for _, p := range res.Other {
			fmt.Println("  " + p)
		}
	}
	if len(res.Access.Tokens) > 0 {
		fmt.Println("API tokens that work again: " + strings.Join(res.Access.Tokens, ", "))
	}
	if len(res.Access.Grants) > 0 {
		fmt.Println("Applications with OAuth access again: " + strings.Join(res.Access.Grants, ", "))
	}
	if len(res.Access.Tokens)+len(res.Access.Grants) > 0 {
		fmt.Println("Revoke the ones you do not know once the panel runs. Every browser session has ended.")
	}
	if inPlace {
		if _, err := os.Stat(unitPath); err == nil {
			fmt.Println("Start the panel with: systemctl start ingrest")
		} else {
			fmt.Println("Install and start the service with: ingrest service install")
		}
	}
}

func panelDown(ctx context.Context, force bool) error {
	if st := unitState(ctx, "ingrest"); !force && st != "inactive" && st != "failed" && st != "" {
		return fmt.Errorf("the ingrest service is %s; stop it with systemctl stop ingrest or pass --force", st)
	}
	if st := unitState(ctx, "ingrest-restore"); st == "active" || st == "activating" || st == "deactivating" {
		return errors.New("the restore helper still runs; wait for it (journalctl -u ingrest-restore) or stop it with systemctl stop ingrest-restore")
	}
	return nil
}

var unitState = func(ctx context.Context, unit string) string {
	out, err := exec.CommandContext(ctx, "systemctl", "show", "-p", "ActiveState", "--value", unit).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

type unitHost struct{}

func (unitHost) Stop(ctx context.Context) error {
	if out, err := exec.CommandContext(ctx, "systemctl", "stop", panel.ServiceName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl stop: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (unitHost) Start(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", panel.ServiceName).Run()
	if out, err := exec.CommandContext(ctx, "systemctl", "start", panel.ServiceName).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl start: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func findTool(ctx context.Context, name string, spec tools.Spec, dir string, logf func(string, ...any)) (string, error) {
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return tools.New(dir).Ensure(ctx, spec, logf)
}

func diskTemp() string {
	if os.Getenv("TMPDIR") != "" {
		return ""
	}
	if fi, err := os.Stat("/var/tmp"); err == nil && fi.IsDir() {
		return "/var/tmp"
	}
	return ""
}

func remoteArchive(p string) bool {
	i := strings.IndexByte(p, ':')
	return i > 0 && !strings.ContainsRune(p[:i], '/')
}

func archiveStage(tmp, remote string) string {
	_, rest, _ := strings.Cut(strings.TrimRight(remote, "/"), ":")
	rest = "/" + rest
	return filepath.Join(tmp, filepath.Base(filepath.Dir(rest)), filepath.Base(rest))
}
