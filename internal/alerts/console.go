package alerts

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const consoleSeenKey = "alerts.console_seen"

var consoleOps = []string{"resetPassword", "reset2FA", "panelListenReset", "firewallReset"}

type auditFeed struct {
	seenKey string
	kind    string
	op      string
	prime   bool
	list    func(ctx context.Context, q *db.Queries, after string) ([]db.AuditLog, error)
	text    func(lang string, r db.AuditLog) (title, detail, link string, ok bool)
}

var consoleFeed = auditFeed{
	seenKey: consoleSeenKey, kind: KindConsole, op: "consoleAlert",
	list: func(ctx context.Context, q *db.Queries, after string) ([]db.AuditLog, error) {
		return q.ListConsoleResets(ctx, after)
	},
	text: func(lang string, r db.AuditLog) (string, string, string, bool) {
		title, detail := consoleText(lang, r)
		return title, detail, "/audit", true
	},
}

func (s *Service) consoleResets(ctx context.Context) { s.auditPoll(ctx, consoleFeed) }

func (s *Service) auditPoll(ctx context.Context, f auditFeed) {
	q := s.deps.Store.Q
	seen, err := q.GetSetting(ctx, f.seenKey)
	if errors.Is(err, sql.ErrNoRows) && f.prime {
		last, err := q.LastAuditID(ctx)
		if err == nil {
			_ = q.SetSetting(ctx, db.SetSettingParams{Key: f.seenKey, Value: last, UpdatedAt: store.Now()})
		}
		return
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	rows, err := f.list(ctx, q, seen)
	if err != nil || len(rows) == 0 {
		return
	}
	last := seen
	for _, r := range rows {
		if _, _, link, ok := f.text("en", r); ok {
			left, err := s.recordEvent(ctx, f.kind, r.ID, link, func(lang string) (string, string) {
				title, detail, _, _ := f.text(lang, r)
				return title, detail
			})
			if err != nil {
				slog.Warn("audit alert", "kind", f.kind, "audit", r.ID, "err", err)
				break
			}
			if len(left) > 0 {
				go s.resend(ctx, left)
			}
		}
		last = r.ID
	}
	if last == seen {
		return
	}
	if err := q.SetSetting(ctx, db.SetSettingParams{Key: f.seenKey, Value: last, UpdatedAt: store.Now()}); err != nil {
		return
	}
	s.changed(f.op, last)
}

func consoleText(lang string, r db.AuditLog) (string, string) {
	op := strings.TrimPrefix(r.Operation, "console.")
	title := tr(lang, "console.other", op)
	for _, known := range consoleOps {
		if op == known {
			title = tr(lang, "console."+op)
		}
	}
	actor := r.Actor
	if actor == "" {
		actor = "?"
	}
	by := tr(lang, "console.by", actor)
	if r.IP != "" {
		by = tr(lang, "console.from", actor, r.IP)
	}
	return title, by + " " + tr(lang, "console.unexpected")
}
