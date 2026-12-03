package logs

import (
	"bufio"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	streamFields = "node,source,who"
	fieldPrefix  = "f_"
	vlQueryLimit = 64 << 20
	vlHitsLimit  = 8 << 20
	vlTimeout    = 60 * time.Second
	vlDial       = 5 * time.Second
	vlPause      = 30 * time.Second
	vlErrorText  = 512
)

var reservedFields = map[string]bool{"_time": true, "_msg": true, "_stream": true, "_stream_id": true, "source": true, "level": true, "who": true, "node": true}

var vlTransport = newVLTransport()

func newVLTransport() *http.Transport {
	t := httpx.DefaultTransport()
	t.DialContext = (&net.Dialer{Timeout: vlDial}).DialContext
	return t
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

type vlRejected struct {
	path   string
	code   int
	status string
	msg    string
}

func (e *vlRejected) badLines() bool {
	return e.code == http.StatusBadRequest || e.code == http.StatusRequestEntityTooLarge
}

func (e *vlRejected) Error() string {
	return fmt.Sprintf("victorialogs %s: %s: %s", e.path, e.status, e.msg)
}

type vlClient struct {
	base  string
	user  string
	pass  string
	token string
	http  *http.Client
	limit int64
}

func (c *vlClient) do(ctx context.Context, method, path string, q url.Values, body io.Reader, hdr map[string]string) (*http.Response, error) {
	u := strings.TrimRight(c.base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	switch {
	case c.token != "":
		req.Header.Set("Authorization", "Bearer "+c.token)
	case c.user != "":
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 != 2 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		_ = resp.Body.Close()
		e := &vlRejected{path: path, code: resp.StatusCode, status: resp.Status, msg: textx.Clip(textx.Printable(string(msg)), vlErrorText)}
		if resp.StatusCode >= 500 {
			return nil, errors.New(e.Error())
		}
		return nil, e
	}
	return resp, nil
}

func (c *vlClient) health(ctx context.Context) error {
	resp, err := c.do(ctx, http.MethodGet, "/health", nil, nil, nil)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	q := url.Values{"query": {"* | limit 1"}}
	resp, err = c.do(ctx, http.MethodPost, "/select/logsql/query", nil, strings.NewReader(q.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

func (c *vlClient) insert(ctx context.Context, lines []LogEntry, node string) error {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	var rec []byte
	for i := range lines {
		rec = appendVL(rec[:0], &lines[i], node)
		if _, err := gz.Write(rec); err != nil {
			return err
		}
	}
	if err := gz.Close(); err != nil {
		return err
	}
	q := url.Values{"_stream_fields": {streamFields}}
	resp, err := c.do(ctx, http.MethodPost, "/insert/jsonline", q, &buf, map[string]string{"Content-Type": "application/stream+json", "Content-Encoding": "gzip"})
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.Body.Close()
}

func appendVL(b []byte, l *LogEntry, node string) []byte {
	msg := l.Message
	if msg == "" {
		msg = "-"
	}
	field := func(k, v string) {
		b = append(b, ',')
		b, _ = jsontext.AppendQuote(b, k)
		b = append(b, ':')
		b, _ = jsontext.AppendQuote(b, v)
	}
	b = append(b, `{"_time":"`...)
	b = l.Time.UTC().AppendFormat(b, time.RFC3339Nano)
	b = append(b, '"')
	field("_msg", msg)
	field("source", l.Source)
	field("level", l.Level)
	field("who", l.Who)
	field("node", node)
	for k, v := range l.Fields {
		if reservedFields[k] || strings.HasPrefix(k, fieldPrefix) {
			k = fieldPrefix + k
		}
		field(k, v)
	}
	return append(b, '}', '\n')
}

func vlEntry(rec map[string]string) (LogEntry, bool) {
	t, err := time.Parse(time.RFC3339Nano, rec["_time"])
	if err != nil {
		return LogEntry{}, false
	}
	l := LogEntry{Time: t.UTC(), Source: rec["source"], Level: rec["level"], Who: rec["who"], Message: rec["_msg"]}
	if !slices.Contains(Sources, l.Source) {
		return LogEntry{}, false
	}
	if !slices.Contains(Levels, l.Level) {
		l.Level = LevelInfo
	}
	for k, v := range rec {
		if reservedFields[k] {
			continue
		}
		if l.Fields == nil {
			l.Fields = map[string]string{}
		}
		l.Fields[strings.TrimPrefix(k, fieldPrefix)] = v
	}
	return l.clipped(), true
}

func vlRange(from, to time.Time) url.Values {
	return url.Values{"start": {from.UTC().Format(time.RFC3339Nano)}, "end": {to.UTC().Add(time.Nanosecond).Format(time.RFC3339Nano)}}
}

func (c *vlClient) query(ctx context.Context, query string, from, to time.Time, limit int) ([]LogEntry, bool, error) {
	q := vlRange(from, to)
	q.Set("query", query)
	q.Set("limit", strconv.Itoa(limit))
	resp, err := c.do(ctx, http.MethodPost, "/select/logsql/query", nil, strings.NewReader(q.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = resp.Body.Close() }()
	body := &io.LimitedReader{R: resp.Body, N: cmp.Or(c.limit, vlQueryLimit) + 1}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	var out []LogEntry
	for sc.Scan() {
		var rec map[string]string
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		if l, ok := vlEntry(rec); ok {
			out = append(out, l)
		}
	}
	return out, body.N <= 0, sc.Err()
}

type vlHits struct {
	Hits []struct {
		Fields     map[string]string `json:"fields"`
		Timestamps []time.Time       `json:"timestamps"`
		Values     []int             `json:"values"`
		Total      int               `json:"total"`
	} `json:"hits"`
}

func (c *vlClient) hits(ctx context.Context, query string, from, to time.Time, step time.Duration, field string) (*vlHits, error) {
	q := vlRange(from, to)
	q.Set("query", query)
	q.Set("step", fmt.Sprintf("%dms", max(1, step.Milliseconds())))
	q.Set("field", field)
	resp, err := c.do(ctx, http.MethodPost, "/select/logsql/hits", nil, strings.NewReader(q.Encode()), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var h vlHits
	if err := json.NewDecoder(io.LimitReader(resp.Body, vlHitsLimit)).Decode(&h); err != nil {
		return nil, fmt.Errorf("victorialogs hits: %w", err)
	}
	return &h, nil
}

func quote(s string) string { return strconv.Quote(s) }

func fieldName(k string) string {
	switch k {
	case "msg", "message":
		return "_msg"
	case "who":
		return "who"
	}
	if reservedFields[k] || strings.HasPrefix(k, fieldPrefix) {
		k = fieldPrefix + k
	}
	return quote(k)
}

func ciContains(v string) string { return "~" + quote("(?i)"+regexp.QuoteMeta(v)) }

func ciExact(v string) string { return "~" + quote("(?i)^"+regexp.QuoteMeta(v)+"$") }

func inList(field string, vals []string) string {
	q := make([]string, len(vals))
	for i, v := range vals {
		q[i] = quote(v)
	}
	return field + ":in(" + strings.Join(q, ",") + ")"
}

func LogsQL(q Query, sources, levels []string) string {
	var parts []string
	if len(sources) > 0 {
		parts = append(parts, inList("source", sources))
	}
	if len(levels) > 0 {
		parts = append(parts, inList("level", levels))
	}
	for _, t := range q.terms {
		var f string
		switch {
		case t.key == "":
			f = fmt.Sprintf("(_msg:%s OR who:%s)", ciContains(t.val), ciContains(t.val))
		case t.key == "level" || t.key == "source":
			f = t.key + ":" + quote(t.val) + "*"
		case t.op == ":":
			f = fieldName(t.key) + ":" + ciContains(t.val)
		case t.op == "=":
			f = fieldName(t.key) + ":" + ciExact(t.val)
		default:
			f = fieldName(t.key) + ":" + t.op + strconv.FormatFloat(t.num, 'f', -1, 64)
		}
		if t.neg {
			f = "!(" + f + ")"
		}
		parts = append(parts, f)
	}
	if len(parts) == 0 {
		return "*"
	}
	return strings.Join(parts, " AND ")
}

func restrict(q string, p Params, node string) string {
	nodes := strconv.Quote(node)
	if node != store.LocalNode {
		nodes += "," + strconv.Quote(store.LocalNode)
	}
	parts := []string{"node:in(" + nodes + ")"}
	if p.NoSecurity {
		parts = append(parts, `!source:"security"`)
	}
	if p.NoAudit {
		parts = append(parts, `!(source:"panel" AND who:"audit")`)
	}
	if q != "*" {
		parts = append(parts, "("+q+")")
	}
	return strings.Join(parts, " AND ")
}

func (s *Service) searchVictoria(ctx context.Context, c *vlClient, p Params) (Result, error) {
	ctx, cancel := context.WithTimeout(ctx, vlTimeout)
	defer cancel()
	q := ParseQuery(p.Query)
	full := restrict(LogsQL(q, p.Sources, p.Levels), p, s.d.Node())
	noSource := restrict(LogsQL(q, nil, p.Levels), p, s.d.Node())
	span := p.To.Sub(p.From)
	step := max(span/histogramBuckets, time.Millisecond)
	var (
		wg               sync.WaitGroup
		lines            []LogEntry
		cut              bool
		hist, bySrc      *vlHits
		errL, errH, errS error
	)
	wg.Go(func() { lines, cut, errL = c.query(ctx, full, p.From, p.To, p.Limit) })
	wg.Go(func() { hist, errH = c.hits(ctx, full, p.From, p.To, step, "level") })
	wg.Go(func() { bySrc, errS = c.hits(ctx, noSource, p.From, p.To, step, "source") })
	wg.Wait()
	if err := errors.Join(errL, errH, errS); err != nil {
		return Result{}, err
	}
	res := Result{Histogram: make([]LogBucket, histogramBuckets)}
	for i := range res.Histogram {
		res.Histogram[i].Time = p.From.Add(time.Duration(i) * step)
	}
	for _, g := range hist.Hits {
		lvl := g.Fields["level"]
		for i, ts := range g.Timestamps {
			if i >= len(g.Values) {
				break
			}
			b := min(max(int(ts.Sub(p.From)/step), 0), histogramBuckets-1)
			switch lvl {
			case LevelError:
				res.Histogram[b].Error += g.Values[i]
			case LevelWarn:
				res.Histogram[b].Warn += g.Values[i]
			default:
				res.Histogram[b].Info += g.Values[i]
			}
		}
		res.Matched += g.Total
	}
	counts := map[string]int{}
	for _, g := range bySrc.Hits {
		counts[g.Fields["source"]] += g.Total
	}
	for _, src := range Sources {
		res.Sources = append(res.Sources, LogSourceCount{Source: src, Count: counts[src], Truncated: cut && counts[src] > 0})
	}
	slices.SortStableFunc(lines, func(x, y LogEntry) int { return x.Time.Compare(y.Time) })
	assignIDs(lines)
	res.Lines = lines
	return res, nil
}
