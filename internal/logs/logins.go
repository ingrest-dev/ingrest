package logs

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	loginsKey      = "logs.logins"
	loginsBackfill = 30 * 24 * time.Hour
	loginsReplay   = 24 * time.Hour
	loginsSave     = 30 * time.Second
)

var (
	loginIdents  = []string{"sshd", "sshd-session", "login"}
	consoleLogin = regexp.MustCompile(`^(?:ROOT LOGIN ON (\S+)|LOGIN ON (\S+) BY (\S+))`)
)

type Login struct {
	At          time.Time
	User        string
	IP          string
	Method      string
	KeyType     string
	Fingerprint string
	TTY         string
	Prime       bool
}

func loginOf(e journalEntry) (Login, bool) {
	if e.str("SYSLOG_IDENTIFIER") == "login" {
		if !sentBy(e, []string{"login"}) {
			return Login{}, false
		}
		m := consoleLogin.FindStringSubmatch(strings.TrimSpace(e.str("MESSAGE")))
		if m == nil {
			return Login{}, false
		}
		l := Login{At: journalTime(e), Method: "console", TTY: m[1] + m[2], User: m[3]}
		if l.User == "" {
			l.User = "root"
		}
		return l, true
	}
	if !isSSHD(e) {
		return Login{}, false
	}
	l, ok := sshdLine(e)
	if !ok || l.Fields["action"] != "login" {
		return Login{}, false
	}
	return Login{At: l.Time, User: l.Fields["user"], IP: l.Fields["ip"], Method: l.Fields["method"], KeyType: l.Fields["key_type"], Fingerprint: l.Fields["fingerprint"]}, true
}

func (s *Service) WatchLogins(ctx context.Context, fn func(context.Context, Login) error) {
	if s.journal == "" || s.d.Store == nil {
		return
	}
	delay := 2 * time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := s.loginSession(ctx, fn)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Debug("login watch", "err", err)
		}
		if time.Since(start) > time.Minute {
			delay = 2 * time.Second
		} else {
			delay = min(delay*2, shipMaxDelay)
		}
		if !sleepCtx(ctx, delay) {
			return
		}
	}
}

func (s *Service) loginSession(ctx context.Context, fn func(context.Context, Login) error) error {
	q := s.d.Store.Q
	pos, err := q.GetSetting(ctx, loginsKey)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	now := s.d.Now().UTC()
	args := []string{"--follow", "--lines=all", "--output=json", "--no-pager"}
	primeBefore := now.Add(-loginsReplay)
	switch {
	case pos == "":
		args = append(args, "--since=@"+strconv.FormatInt(now.Add(-loginsBackfill).Unix(), 10))
		primeBefore = now
		pos = "@" + strconv.FormatInt(now.Unix(), 10)
		if err := q.SetSetting(ctx, db.SetSettingParams{Key: loginsKey, Value: pos, UpdatedAt: store.Now()}); err != nil {
			return err
		}
	case strings.HasPrefix(pos, "@"):
		args = append(args, "--since="+pos)
	default:
		args = append(args, "--after-cursor="+pos)
	}
	for _, id := range loginIdents {
		args = append(args, "SYSLOG_IDENTIFIER="+id)
	}
	saved, last := pos, pos
	savedAt := time.Now()
	counts := newSSHCounts()
	save := func(ctx context.Context) error {
		if last == saved {
			return nil
		}
		err := s.d.Store.Tx(ctx, func(q *db.Queries) error {
			if err := counts.flush(ctx, q); err != nil {
				return err
			}
			return q.SetSetting(ctx, db.SetSettingParams{Key: loginsKey, Value: last, UpdatedAt: store.Now()})
		})
		if err != nil {
			return err
		}
		counts.reset()
		saved, savedAt = last, time.Now()
		return nil
	}
	var fnErr error
	err = runJournal(ctx, s.journal, args, func(e journalEntry) bool {
		cursor := e.str("__CURSOR")
		if l, ok := loginOf(e); ok {
			l.Prime = l.At.Before(primeBefore)
			if fnErr = fn(ctx, l); fnErr != nil {
				return false
			}
			counts.add(e)
			if cursor != "" {
				last = cursor
			}
			if fnErr = save(ctx); fnErr != nil {
				return false
			}
			return true
		}
		counts.add(e)
		if cursor != "" {
			last = cursor
		}
		if time.Since(savedAt) > loginsSave {
			if fnErr = save(ctx); fnErr != nil {
				return false
			}
		}
		return true
	})
	return errors.Join(fnErr, err, save(context.WithoutCancel(ctx)))
}
