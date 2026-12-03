package postgres

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store"
)

const stopTimeout = 60

var recoveryLines = []string{"database system was not properly shut down", "database system was interrupted", "automatic recovery in progress"}

func (s *Service) Unsafe(ctx context.Context) []string {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range rows {
		if r.Kind != KindManaged {
			continue
		}
		_ = s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
			var fsync, fpw string
			if err := conn.QueryRow(ctx, "SELECT current_setting('fsync'), current_setting('full_page_writes')").Scan(&fsync, &fpw); err != nil {
				return err
			}
			if fsync == "off" || fpw == "off" {
				out = append(out, r.Name)
			}
			return nil
		})
	}
	return out
}

func (s *Service) Recovered(ctx context.Context, since time.Time) []string {
	rows, err := s.deps.Store.Q.ListPgInstances(ctx, store.LocalNode)
	if err != nil {
		return nil
	}
	var out []string
	for _, r := range rows {
		if r.Kind != KindManaged {
			continue
		}
		cli, err := s.client(ctx, r)
		if err != nil {
			continue
		}
		logs := s.readLogs(ctx, cli, ContainerName(r.Name), client.ContainerLogsOptions{ShowStdout: true, ShowStderr: true, Tail: "2000", Since: strconv.FormatInt(since.Unix(), 10)})
		if recovering(logs) {
			out = append(out, r.Name)
		}
	}
	return out
}

func recovering(logs string) bool {
	for _, l := range recoveryLines {
		if strings.Contains(logs, l) {
			return true
		}
	}
	return false
}
