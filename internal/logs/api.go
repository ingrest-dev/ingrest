package logs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	tag           = "Logs"
	defaultLimit  = 500
	maxLimit      = 2000
	downloadLimit = 50_000
)

var ranges = map[string]time.Duration{
	"15m": 15 * time.Minute, "1h": time.Hour, "6h": 6 * time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour,
	"30d": 30 * 24 * time.Hour, "90d": 90 * 24 * time.Hour,
}

type LogsQueryParams struct {
	Range   string    `query:"range" enum:"15m,1h,6h,24h,7d,30d,90d" default:"1h" doc:"Window ending now; ignored when from is set. 30d and 90d need VictoriaLogs to be useful"`
	From    time.Time `query:"from" doc:"Window start (RFC 3339)"`
	To      time.Time `query:"to" doc:"Window end (RFC 3339), now by default"`
	After   time.Time `query:"after" doc:"Live tail: only lines at or after this time (RFC 3339 with nanoseconds); overrides range and from"`
	Sources []string  `query:"sources" enum:"web,web_err,container,system,panel,security" doc:"Sources to show; all by default"`
	Levels  []string  `query:"levels" enum:"error,warn,info,debug" doc:"Levels to show; all by default"`
	Only    bool      `query:"only" doc:"Read only the listed sources; the counts of the others stay zero. Live tail always does"`
	Q       string    `query:"q" maxLength:"1000" doc:"Words match the message; key:value matches a field (contains), key:=value exact, key:>=N, key:>N, key:<=N, key:<N compare numbers; level: and source: are prefixes; -term negates; \"quoted phrases\" keep spaces"`
}

type logsSearchIn struct {
	LogsQueryParams
	Limit int `query:"limit" minimum:"1" maximum:"2000" default:"500" doc:"Newest matching lines to return"`
}

type logsDownloadIn struct {
	LogsQueryParams
	Format string `query:"format" enum:"text,ndjson" default:"text"`
}

type logsOut struct {
	Body struct {
		From         time.Time        `json:"from"`
		To           time.Time        `json:"to"`
		Lines        []LogEntry       `json:"lines" doc:"Newest matching lines, oldest first"`
		Matched      int              `json:"matched" doc:"All matching lines in the window"`
		Sources      []LogSourceCount `json:"sources"`
		Histogram    []LogBucket      `json:"histogram" doc:"60 buckets over the window; empty for live tail requests"`
		Backend      string           `json:"backend" enum:"local,victorialogs" doc:"Where the lines came from; live tail always reads local sources"`
		BackendError string           `json:"backend_error,omitempty" doc:"Why VictoriaLogs was not used"`
	}
}

type storageOut struct {
	Body *LogStorage
}

type storageIn struct {
	Body LogStorageInput
}

func (in LogsQueryParams) params(ctx context.Context, now time.Time, limit int) Params {
	p := Params{To: in.To, Sources: in.Sources, Levels: in.Levels, Query: in.Q, Limit: limit, Only: in.Only || !in.After.IsZero()}
	if pr := auth.PrincipalFrom(ctx); pr != nil {
		p.NoAudit, p.NoSecurity = !pr.Allows("audit:read"), !pr.Allows("shield:read")
	}
	if p.To.IsZero() || p.To.After(now) {
		p.To = now
	}
	switch {
	case !in.After.IsZero():
		p.From = in.After
	case !in.From.IsZero():
		p.From = in.From
	default:
		d, ok := ranges[in.Range]
		if !ok {
			d = time.Hour
		}
		p.From = p.To.Add(-d)
	}
	epoch := time.Unix(0, 0).UTC()
	if p.From.Before(epoch) {
		p.From = epoch
	}
	if p.To.Before(epoch) {
		p.To = epoch
	}
	if !in.After.IsZero() && p.From.After(p.To) {
		p.From = p.To
	}
	return p
}

func Register(r *api.Registry, svc *Service) {
	registerStorage(r, svc)
	api.Register(r, api.Op{
		ID: "searchLogs", Method: http.MethodGet, Path: "/logs", Tag: tag, Scope: "logs:read", ReadOnly: true,
		Summary:     "Search logs",
		Description: "Access and stream logs (JSON), the error log, container logs, journald, panel logs with the audit trail and Shield events in one time-ordered stream. The audit trail needs audit:read and Shield events need shield:read. Poll with after=<time of the newest line> for a live tail and drop lines whose id you already have.",
	}, func(ctx context.Context, in *logsSearchIn) (*logsOut, error) {
		p := in.params(ctx, svc.d.Now().UTC(), clampLimit(in.Limit))
		if err := in.check(p); err != nil {
			return nil, err
		}
		res, backend, berr := svc.Query(ctx, p, !in.After.IsZero())
		if res.Busy {
			return nil, errBusy()
		}
		out := &logsOut{}
		out.Body.Backend, out.Body.BackendError = backend, berr
		out.Body.From, out.Body.To = p.From.UTC(), p.To.UTC()
		out.Body.Lines, out.Body.Matched, out.Body.Sources = res.Lines, res.Matched, res.Sources
		if in.After.IsZero() {
			out.Body.Histogram = res.Histogram
		}
		if out.Body.Lines == nil {
			out.Body.Lines = []LogEntry{}
		}
		if out.Body.Histogram == nil {
			out.Body.Histogram = []LogBucket{}
		}
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "downloadLogs", Produces: []string{"text/plain"}, Method: http.MethodGet, Path: "/logs/download", Tag: tag, Scope: "logs:read", ReadOnly: true, NoMCP: true,
		Summary: "Download matching log lines",
	}, func(ctx context.Context, in *logsDownloadIn) (*huma.StreamResponse, error) {
		now := svc.d.Now().UTC()
		p := in.params(ctx, now, downloadLimit)
		p.Only = true
		if err := in.check(p); err != nil {
			return nil, err
		}
		select {
		case svc.downloads <- struct{}{}:
		default:
			return nil, errBusy()
		}
		res, _, berr := svc.Query(ctx, p, !in.After.IsZero())
		if res.Busy {
			<-svc.downloads
			return nil, errBusy()
		}
		notes := partialNotes(res, berr)
		ext := "log"
		if in.Format == "ndjson" {
			ext = "ndjson"
		}
		name := fmt.Sprintf("ingrest-logs-%s.%s", now.Format("20060102-150405"), ext)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			defer func() { <-svc.downloads }()
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
			hc.SetHeader("Content-Type", "text/plain; charset=utf-8")
			if len(notes) > 0 {
				hc.SetHeader("X-Ingrest-Partial", strings.Join(notes, "; "))
			}
			writeDownload(hc.BodyWriter(), res.Lines, in.Format, notes)
		}}, nil
	})
}

func (in LogsQueryParams) check(p Params) error {
	if !p.From.Before(p.To) && in.After.IsZero() {
		return api.Invalid("logs_range", "query.from", "must be before to", "from must be before to")
	}
	if err := ParseQuery(in.Q).Err(); err != nil {
		return api.Invalid("logs_query", "query.q", err.Error(), err.Error())
	}
	return nil
}

func errBusy() error {
	return api.NewError(http.StatusTooManyRequests, "logs_busy", "too many log searches are running, try again in a moment")
}

func partialNotes(res Result, berr string) []string {
	var out []string
	if berr != "" {
		out = append(out, "victorialogs: "+berr)
	}
	for _, c := range res.Sources {
		switch {
		case c.Error != "":
			out = append(out, c.Source+": "+c.Error)
		case c.Truncated:
			out = append(out, c.Source+": the scan limit was reached")
		}
	}
	if res.Matched > len(res.Lines) {
		out = append(out, fmt.Sprintf("%d of %d matching lines", len(res.Lines), res.Matched))
	}
	return out
}

func writeDownload(dst io.Writer, lines []LogEntry, format string, notes []string) {
	w := bufio.NewWriter(dst)
	enc := json.NewEncoder(w)
	if len(notes) > 0 {
		if format == "ndjson" {
			_ = enc.Encode(map[string][]string{"partial": notes})
		} else {
			_, _ = fmt.Fprintf(w, "# partial result: %s\n", strings.Join(notes, "; "))
		}
	}
	for _, l := range lines {
		if format == "ndjson" {
			_ = enc.Encode(l)
			continue
		}
		_, _ = fmt.Fprintf(w, "%s %-9s %-5s %s %s\n", l.Time.Format(time.RFC3339Nano), l.Source, strings.ToUpper(l.Level), l.Who, l.Message)
	}
	_ = w.Flush()
}

func registerStorage(r *api.Registry, svc *Service) {
	api.Register(r, api.Op{
		ID: "getLogStorage", Method: http.MethodGet, Path: "/logs/storage", Tag: tag, Scope: "logs:read", ReadOnly: true,
		Summary: "VictoriaLogs storage and shipping state",
	}, func(ctx context.Context, _ *struct{}) (*storageOut, error) {
		st, err := svc.Storage(ctx)
		if err != nil {
			return nil, err
		}
		return &storageOut{Body: st}, nil
	})

	api.Register(r, api.Op{
		ID: "setLogStorage", Method: http.MethodPut, Path: "/logs/storage", Tag: tag, Scope: "logs:write", Sudo: true, External: true,
		Summary:     "Configure VictoriaLogs",
		Description: "Ships web server, container, journald, panel and Shield logs to VictoriaLogs (a library install of the victorialogs app or an external URL) and runs searches through it; live tail keeps reading local sources. The connection is checked before saving. A new target receives the last 24 hours first.",
	}, func(ctx context.Context, in *storageIn) (*storageOut, error) {
		st, err := svc.SetStorage(ctx, in.Body)
		if errors.Is(err, ErrStorage) {
			e := api.NewError(http.StatusUnprocessableEntity, "log_storage", err.Error())
			if fe, ok := errors.AsType[*fielderr.Error](err); ok {
				e.Errors = []*huma.ErrorDetail{{Location: "body." + fe.Field, Message: fe.Msg}}
			}
			return nil, e
		}
		if err != nil {
			return nil, err
		}
		return &storageOut{Body: st}, nil
	})
}

func clampLimit(n int) int {
	if n <= 0 {
		return defaultLimit
	}
	return min(n, maxLimit)
}
