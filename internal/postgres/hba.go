package postgres

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	hbaMarker     = "# ingrest preset: "
	hbaExtraBegin = "# ingrest extra begin"
	hbaExtraEnd   = "# ingrest extra end"
	maxHbaExtra   = 50
	hbaPresetOpen = "open"
	hbaPresetOwn  = "own"
	hbaScript     = `cd "$PGDATA" && (umask 077 && printf '%s' "$HBA" > .ingrest-hba.new) && mv .ingrest-hba.new pg_hba.conf`
)

var hbaLineRe = regexp.MustCompile(`^(host|hostssl|hostnossl|local)\s+\S+\s+\S+(\s+\S+)?\s+(scram-sha-256|md5|reject|trust|password|cert|peer)(\s+.*)?$`)

type PgHbaRule struct {
	Line     int    `json:"line"`
	Type     string `json:"type"`
	Database string `json:"database"`
	User     string `json:"user"`
	Address  string `json:"address,omitempty"`
	Method   string `json:"method"`
	Error    string `json:"error,omitempty"`
}

type PgHba struct {
	Preset  string      `json:"preset" enum:"open,private,own,unknown" doc:"open: any address with a password (image default); private: only the instance network and the server; own: like private, and each role only reaches the database named like it (the instance user reaches all)"`
	Extra   []string    `json:"extra" doc:"Lines added before the preset rules"`
	Content string      `json:"content"`
	Rules   []PgHbaRule `json:"rules" doc:"Rules as PostgreSQL parsed them"`
}

type PgHbaInput struct {
	Preset string   `json:"preset" enum:"open,private,own"`
	Extra  []string `json:"extra,omitempty" maxItems:"50" doc:"Extra pg_hba.conf lines, e.g. host shop shop 10.0.0.0/8 scram-sha-256"`
}

type replicaHba struct {
	Role    string
	Sources []string
}

func replicaLines(replicas []replicaHba) string {
	var b strings.Builder
	var srcs []string
	for _, r := range replicas {
		for _, src := range r.Sources {
			fmt.Fprintf(&b, "hostssl replication %s %s/32 cert\n", r.Role, src)
			if !slices.Contains(srcs, src) {
				srcs = append(srcs, src)
			}
		}
	}
	for _, src := range srcs {
		fmt.Fprintf(&b, "host replication all %s/32 reject\nhost all all %s/32 reject\n", src, src)
	}
	return b.String()
}

func hbaContent(preset, admin, maintenance string, extra []string, replication bool, replicas []replicaHba) string {
	var b strings.Builder
	b.WriteString(hbaMarker + preset + "\n")
	fmt.Fprintf(&b, "local all %s peer\nhost all all 127.0.0.1/32 trust\nhost all all ::1/128 trust\n", admin)
	fmt.Fprintf(&b, "local replication %s peer\nhost replication all 127.0.0.1/32 trust\nhost replication all ::1/128 trust\n", admin)
	b.WriteString(replicaLines(replicas))
	b.WriteString(poolerHba(maintenance))
	b.WriteString(hbaExtraBegin + "\n")
	for _, l := range extra {
		b.WriteString(l + "\n")
	}
	b.WriteString(hbaExtraEnd + "\n")
	from := "samenet"
	if preset == hbaPresetOpen {
		from = "all"
	}
	if replication {
		fmt.Fprintf(&b, "host replication all %s scram-sha-256\n", from)
	}
	if preset == hbaPresetOwn {
		fmt.Fprintf(&b, "host all %s,%s,%s samenet scram-sha-256\nhost sameuser all samenet scram-sha-256\n", admin, readerRole, runHbaUser)
		b.WriteString("local sameuser all scram-sha-256\n")
	} else {
		fmt.Fprintf(&b, "host all all %s scram-sha-256\n", from)
		b.WriteString("local all all scram-sha-256\n")
	}
	return b.String()
}

func parseHba(content string) (string, []string) {
	preset := "unknown"
	extra := []string{}
	in := false
	for _, l := range strings.Split(content, "\n") {
		switch {
		case strings.HasPrefix(l, hbaMarker):
			preset = strings.TrimPrefix(l, hbaMarker)
		case l == hbaExtraBegin:
			in = true
		case l == hbaExtraEnd:
			in = false
		case in && strings.TrimSpace(l) != "":
			extra = append(extra, l)
		}
	}
	return preset, extra
}

func normalizeHba(in *PgHbaInput) error {
	var out []string
	for i, l := range in.Extra {
		l = strings.Join(strings.Fields(l), " ")
		if l == "" {
			continue
		}
		if !hbaLineRe.MatchString(l) || strings.ContainsAny(l, "\"'\\$`") {
			return invalid(fmt.Sprintf("extra[%d]", i), "use: host <database> <user> <address> <method>")
		}
		out = append(out, l)
	}
	if len(out) > maxHbaExtra {
		return invalid("extra", "at most %d lines", maxHbaExtra)
	}
	in.Extra = out
	return nil
}

func (s *Service) Hba(ctx context.Context, id string) (*PgHba, error) {
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	return s.hbaOf(ctx, r)
}

func (s *Service) hbaOf(ctx context.Context, r db.PgInstance) (*PgHba, error) {
	out := &PgHba{Rules: []PgHbaRule{}}
	err := s.withRow(ctx, r, "", func(conn *pgx.Conn) error {
		var err error
		if out.Content, err = hbaFile(ctx, conn); err != nil {
			return err
		}
		rows, err := conn.Query(ctx, `SELECT line_number, coalesce(type, ''), coalesce(array_to_string(database, ','), ''), coalesce(array_to_string(user_name, ','), ''),
			coalesce(address, ''), coalesce(auth_method, ''), coalesce(error, '') FROM pg_hba_file_rules ORDER BY line_number`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var h PgHbaRule
			if err := rows.Scan(&h.Line, &h.Type, &h.Database, &h.User, &h.Address, &h.Method, &h.Error); err != nil {
				return err
			}
			out.Rules = append(out.Rules, h)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	out.Preset, out.Extra = parseHba(out.Content)
	return out, nil
}

func (s *Service) SetHba(ctx context.Context, id string, in PgHbaInput) (*PgHba, error) {
	if err := normalizeHba(&in); err != nil {
		return nil, err
	}
	release, err := s.exclusive(id)
	if err != nil {
		return nil, err
	}
	defer release()
	r, err := s.managedRow(ctx, id)
	if err != nil {
		return nil, err
	}
	if in.Preset == hbaPresetOpen {
		ep, err := s.endpointRow(ctx, id)
		if err != nil {
			return nil, err
		}
		if ep != nil {
			return nil, invalid("preset", "the replication endpoint is on: the open preset would let any address reaching it log in")
		}
	}
	return s.setHba(ctx, r, in)
}

func (s *Service) setHba(ctx context.Context, r db.PgInstance, in PgHbaInput) (*PgHba, error) {
	defer s.confLock(r.ID)()
	cur, err := s.hbaOf(ctx, r)
	if err != nil {
		return nil, err
	}
	cli, err := s.client(ctx, r)
	if err != nil {
		return nil, err
	}
	conn, err := s.connect(ctx, r, "")
	if err != nil {
		return nil, err
	}
	defer closeConn(conn)
	replication := false
	for _, h := range cur.Rules {
		if h.Database == "replication" && h.Type != "local" && h.Address != "127.0.0.1" && h.Address != "::1" && h.Method != "cert" && h.Method != "reject" {
			replication = true
		}
	}
	replicas, err := s.replicaHba(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	content := hbaContent(in.Preset, r.Username, r.Dbname, in.Extra, replication, replicas)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), confWait)
	defer cancel()
	write := func(text string) error { return execPG(ctx, cli, r, hbaScript, "HBA="+text) }
	reload := func() error { return sqlErr(waitReload(ctx, conn)) }
	return replaceHba(content, cur.Content, write, reload, func() (*PgHba, error) { return s.hbaOf(ctx, r) })
}

func replaceHba(content, old string, write func(string) error, reload func() error, read func() (*PgHba, error)) (*PgHba, error) {
	if err := write(content); err != nil {
		return nil, err
	}
	var got *PgHba
	err := reload()
	if err == nil {
		got, err = read()
	}
	if err == nil {
		for _, h := range got.Rules {
			if h.Error != "" {
				err = invalid("extra", "line %d: %s", h.Line, h.Error)
				break
			}
		}
	}
	if err != nil {
		rerr := write(old)
		if rerr == nil {
			rerr = reload()
		}
		if rerr != nil {
			return nil, errors.Join(err, fmt.Errorf("restore pg_hba.conf: %w", rerr))
		}
		return nil, err
	}
	return got, nil
}

func hbaFile(ctx context.Context, conn *pgx.Conn) (string, error) {
	var content string
	err := conn.QueryRow(ctx, "SELECT pg_read_file(current_setting('hba_file'))").Scan(&content)
	return content, err
}
