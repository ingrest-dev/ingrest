package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/tools"
)

const sumsFile = "internal/tools/sums.json"

var (
	specs  = []tools.Spec{backups.Rclone, backups.Restic, postgres.WalG}
	arches = []string{"amd64", "arm64"}
)

func main() {
	version := flag.String("version", "", "print the pinned version of this tool and exit")
	flag.Parse()
	if *version != "" {
		for _, s := range specs {
			if s.Name == *version {
				fmt.Println(s.Version)
				return
			}
		}
		fail(fmt.Errorf("unknown tool %q", *version))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	pins, err := collect(ctx, &http.Client{Timeout: time.Minute})
	if err != nil {
		fail(err)
	}
	out, err := json.MarshalIndent(pins, "", "\t")
	if err != nil {
		fail(err)
	}
	if err := os.WriteFile(sumsFile, append(out, '\n'), 0o600); err != nil {
		fail(err)
	}
	for _, s := range specs {
		fmt.Printf("%s %s\n", s.Name, s.Version)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

func collect(ctx context.Context, client *http.Client) (map[string]tools.Pin, error) {
	pins := map[string]tools.Pin{}
	for _, s := range specs {
		sums, err := tools.SpecSums(ctx, client, s, arches)
		if err != nil {
			return nil, err
		}
		pins[s.Name] = tools.Pin{Version: s.Version, SHA256: sums}
	}
	return pins, nil
}
