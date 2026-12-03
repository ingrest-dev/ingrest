package logs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/accesslog"
)

const (
	maxLine   = 64 << 10
	chunkSize = 64 << 10
)

var (
	errScanBudget = errors.New("scan budget reached")
	errOlderFiles = errors.New("older rotated files are not read")
)

func scanBack(ctx context.Context, path string, skip os.FileInfo, budget *int64, fn func(line []byte) bool) (os.FileInfo, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if skip != nil && os.SameFile(skip, st) {
		return st, nil
	}
	pos := st.Size()
	buf := make([]byte, chunkSize+maxLine)
	carry := 0
	for pos > 0 {
		if err := ctx.Err(); err != nil {
			return st, err
		}
		n := int(min(int64(chunkSize), pos))
		if *budget < int64(n) {
			return st, errScanBudget
		}
		*budget -= int64(n)
		pos -= int64(n)
		copy(buf[n:], buf[:carry])
		if _, err := f.ReadAt(buf[:n], pos); err != nil {
			if errors.Is(err, io.EOF) {
				return st, nil
			}
			return st, err
		}
		end := n + carry
		for {
			i := bytes.LastIndexByte(buf[:end], '\n')
			if i < 0 {
				break
			}
			if line := buf[i+1 : end]; len(line) > 0 && !fn(line) {
				return st, nil
			}
			end = i
		}
		carry = end
		if carry > maxLine {
			carry = 0
		}
	}
	if carry > 0 {
		fn(buf[:carry])
	}
	return st, nil
}

func scanFiles(ctx context.Context, path string, budget *int64, fn func(line []byte) bool) error {
	stopped := false
	step := func(line []byte) bool {
		if !fn(line) {
			stopped = true
			return false
		}
		return true
	}
	first, err := scanBack(ctx, path, nil, budget, step)
	if err != nil || stopped {
		return err
	}
	if _, err := scanBack(ctx, path+".1", first, budget, step); err != nil || stopped {
		return err
	}
	for _, p := range []string{path + ".2", path + ".2.gz"} {
		if _, err := os.Stat(p); err == nil {
			return errOlderFiles
		}
	}
	return nil
}

type accessRec struct {
	Time           string  `json:"time"`
	RemoteAddr     string  `json:"remote_addr"`
	Host           string  `json:"host"`
	Method         string  `json:"method"`
	URI            string  `json:"uri"`
	Protocol       string  `json:"protocol"`
	Status         int     `json:"status"`
	Bytes          int64   `json:"bytes"`
	RequestTime    float64 `json:"request_time"`
	UpstreamAddr   string  `json:"upstream_addr"`
	UpstreamStatus string  `json:"upstream_status"`
	UpstreamTime   string  `json:"upstream_time"`
	Referer        string  `json:"referer"`
	UserAgent      string  `json:"user_agent"`
	Site           string  `json:"site"`
	Shield         string  `json:"shield"`
	BytesSent      int64   `json:"bytes_sent"`
	BytesReceived  int64   `json:"bytes_received"`
	SessionTime    float64 `json:"session_time"`
	SNI            string  `json:"sni"`
	Cache          string  `json:"cache"`
	RequestID      string  `json:"rid"`
	JA4            string  `json:"ja4"`
}

func parseAccess(raw []byte) (LogEntry, bool) {
	var r accessRec
	ok := accesslog.Each(raw, func(k, v []byte) {
		switch string(k) {
		case "time":
			r.Time = string(v)
		case "remote_addr":
			r.RemoteAddr = string(v)
		case "host":
			r.Host = string(v)
		case "method":
			r.Method = string(v)
		case "uri":
			r.URI = string(v)
		case "protocol":
			r.Protocol = string(v)
		case "status":
			r.Status = int(accesslog.Int(v))
		case "bytes":
			r.Bytes = accesslog.Int(v)
		case "request_time":
			r.RequestTime = accesslog.Float(v)
		case "upstream_addr":
			r.UpstreamAddr = string(v)
		case "upstream_status":
			r.UpstreamStatus = string(v)
		case "upstream_time":
			r.UpstreamTime = string(v)
		case "referer":
			r.Referer = string(v)
		case "user_agent":
			r.UserAgent = string(v)
		case "site":
			r.Site = string(v)
		case "shield":
			r.Shield = string(v)
		case "bytes_sent":
			r.BytesSent = accesslog.Int(v)
		case "bytes_received":
			r.BytesReceived = accesslog.Int(v)
		case "session_time":
			r.SessionTime = accesslog.Float(v)
		case "sni":
			r.SNI = string(v)
		case "cache":
			r.Cache = string(v)
		case "rid":
			r.RequestID = string(v)
		case "ja4":
			r.JA4 = string(v)
		}
	})
	if !ok {
		return LogEntry{}, false
	}
	t, err := time.Parse(time.RFC3339, r.Time)
	if err != nil {
		return LogEntry{}, false
	}
	l := LogEntry{Time: t.UTC(), Source: SourceWeb, Level: statusLevel(r.Status), Fields: map[string]string{}}
	set := func(k, v string) {
		if v != "" && v != "-" {
			l.Fields[k] = v
		}
	}
	set("remote_addr", r.RemoteAddr)
	set("status", strconv.Itoa(r.Status))
	set("upstream", r.UpstreamAddr)
	if r.Method == "" {
		l.Who = "stream"
		set("protocol", r.Protocol)
		set("sni", r.SNI)
		set("session_time", strconv.FormatFloat(r.SessionTime, 'f', 3, 64))
		set("bytes_sent", strconv.FormatInt(r.BytesSent, 10))
		set("bytes_received", strconv.FormatInt(r.BytesReceived, 10))
		l.Message = fmt.Sprintf("%s %s %d sent=%d received=%d time=%.3f", r.RemoteAddr, r.Protocol, r.Status, r.BytesSent, r.BytesReceived, r.SessionTime)
		return l, true
	}
	l.Who = r.Site
	if l.Who == "" {
		l.Who = r.Host
	}
	set("site", r.Site)
	set("host", r.Host)
	set("method", r.Method)
	set("path", r.URI)
	set("request_time", strconv.FormatFloat(r.RequestTime, 'f', 3, 64))
	set("bytes", strconv.FormatInt(r.Bytes, 10))
	set("upstream_status", r.UpstreamStatus)
	set("upstream_time", r.UpstreamTime)
	set("referer", r.Referer)
	set("ua", r.UserAgent)
	set("shield", r.Shield)
	set("cache", r.Cache)
	set("request_id", r.RequestID)
	set("ja4", r.JA4)
	l.Message = fmt.Sprintf("%s \"%s %s %s\" %d %d rt=%.3f", r.RemoteAddr, r.Method, r.URI, r.Protocol, r.Status, r.Bytes, r.RequestTime)
	return l, true
}

func statusLevel(status int) string {
	switch {
	case status >= 500:
		return LevelError
	case status >= 400:
		return LevelWarn
	}
	return LevelInfo
}

var (
	errorLineRe  = regexp.MustCompile(`^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}) \[(\w+)\] \d+#\d+: (?:\*\d+ )?(.*)$`)
	errorFieldRe = regexp.MustCompile(`, (client|server|upstream|host|request): ("[^"]*"|[^,]*)`)
)

func parseError(raw []byte, loc *time.Location) (LogEntry, bool) {
	m := errorLineRe.FindSubmatch(bytes.TrimRight(raw, "\r"))
	if m == nil {
		return LogEntry{}, false
	}
	t, err := time.ParseInLocation("2006/01/02 15:04:05", string(m[1]), loc)
	if err != nil {
		return LogEntry{}, false
	}
	msg := string(m[3])
	l := LogEntry{Time: t.UTC(), Source: SourceWebError, Who: "web", Level: errorLevel(string(m[2])), Message: msg, Fields: map[string]string{"severity": string(m[2])}}
	for _, f := range errorFieldRe.FindAllStringSubmatch(msg, -1) {
		l.Fields[f[1]] = strings.Trim(f[2], `"`)
	}
	if s := l.Fields["server"]; s != "" {
		l.Who = s
	}
	return l, true
}

func errorLevel(s string) string {
	switch s {
	case "emerg", "alert", "crit", "error":
		return LevelError
	case "warn":
		return LevelWarn
	case "debug":
		return LevelDebug
	}
	return LevelInfo
}
