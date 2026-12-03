package logs

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	sshLoginsKeep   = 400 * 24 * time.Hour
	sshFailuresKeep = 30 * 24 * time.Hour
	sshFailuresMax  = 200_000
	sshTop          = 5
)

type sshLoginKey struct {
	hour             time.Time
	user, ip, method string
}

type sshFailKey struct {
	hour time.Time
	ip   string
}

type sshCounts struct {
	logins   map[sshLoginKey]int64
	failures map[sshFailKey]int64
}

func newSSHCounts() *sshCounts {
	return &sshCounts{logins: map[sshLoginKey]int64{}, failures: map[sshFailKey]int64{}}
}

func (c *sshCounts) add(e journalEntry) {
	if l, ok := loginOf(e); ok {
		c.logins[sshLoginKey{hour: l.At.UTC().Truncate(time.Hour), user: l.User, ip: l.IP, method: l.Method}]++
		return
	}
	if !isSSHD(e) {
		return
	}
	if l, ok := sshdLine(e); ok && l.Fields["action"] == "fail" {
		c.failures[sshFailKey{hour: l.Time.UTC().Truncate(time.Hour), ip: l.Fields["ip"]}]++
	}
}

func (c *sshCounts) flush(ctx context.Context, q *db.Queries) error {
	for k, n := range c.logins {
		if err := q.AddSSHLoginStat(ctx, db.AddSSHLoginStatParams{Hour: k.hour, Username: k.user, IP: k.ip, Method: k.method, Count: n}); err != nil {
			return err
		}
	}
	for k, n := range c.failures {
		if err := q.AddSSHFailureStat(ctx, db.AddSSHFailureStatParams{Hour: k.hour, IP: k.ip, Count: n}); err != nil {
			return err
		}
	}
	return nil
}

func (c *sshCounts) reset() {
	clear(c.logins)
	clear(c.failures)
}

type SSHCount struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
}

type SSHSummary struct {
	Logins      int64            `json:"logins"`
	Users       []SSHCount       `json:"users"`
	IPs         int64            `json:"ips"`
	Methods     map[string]int64 `json:"methods"`
	Failed      int64            `json:"failed"`
	FailedIPs   int64            `json:"failed_ips"`
	TopFailures []SSHCount       `json:"top_failures"`
}

func (s *Service) SSHSummary(ctx context.Context, from time.Time) (SSHSummary, error) {
	q := s.d.Store.Q
	from = from.UTC().Truncate(time.Hour)
	rows, err := q.SSHLoginStatsSince(ctx, from)
	if err != nil {
		return SSHSummary{}, err
	}
	out := SSHSummary{Methods: map[string]int64{}, Users: []SSHCount{}, TopFailures: []SSHCount{}}
	users := map[string]int64{}
	ips := map[string]bool{}
	for _, r := range rows {
		out.Logins += r.Total
		users[r.Username] += r.Total
		out.Methods[r.Method] += r.Total
		if r.IP != "" {
			ips[r.IP] = true
		}
	}
	out.IPs = int64(len(ips))
	for u, n := range users {
		out.Users = append(out.Users, SSHCount{Name: u, Count: n})
	}
	slices.SortFunc(out.Users, func(a, b SSHCount) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.Name, b.Name))
	})
	out.Users = out.Users[:min(len(out.Users), sshTop)]
	tot, err := q.SSHFailureTotalsSince(ctx, from)
	if err != nil {
		return SSHSummary{}, err
	}
	out.Failed, out.FailedIPs = tot.Total, tot.Ips
	top, err := q.TopSSHFailuresSince(ctx, db.TopSSHFailuresSinceParams{Hour: from, Limit: sshTop})
	if err != nil {
		return SSHSummary{}, err
	}
	for _, r := range top {
		out.TopFailures = append(out.TopFailures, SSHCount{Name: r.IP, Count: r.Total})
	}
	return out, nil
}

func (s *Service) PruneSSHStats(ctx context.Context) error {
	q := s.d.Store.Q
	now := s.d.Now().UTC()
	_, err := q.TrimSSHFailureStats(ctx, sshFailuresMax)
	return errors.Join(
		q.PurgeSSHLoginStats(ctx, now.Add(-sshLoginsKeep)),
		q.PurgeSSHFailureStats(ctx, now.Add(-sshFailuresKeep)),
		err,
	)
}
