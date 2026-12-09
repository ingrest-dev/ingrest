package coreapi

import (
	"bufio"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type auditIn struct {
	Before string `query:"before" format:"uuid" doc:"Return entries older than this id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"500" default:"100"`
	Target string `query:"target" maxLength:"255" doc:"Only entries for this target id"`
	Actor  string `query:"actor" maxLength:"128"`
	Source string `query:"source" maxLength:"16" doc:"Only entries from this source: ui, token, mcp, cli"`
	Q      string `query:"q" maxLength:"128" doc:"Case-insensitive search in operation, target and actor"`
}

type auditItem struct {
	ID        string         `json:"id"`
	CreatedAt time.Time      `json:"created_at"`
	Source    string         `json:"source"`
	Actor     string         `json:"actor"`
	IP        string         `json:"ip"`
	Operation string         `json:"operation"`
	Target    string         `json:"target"`
	Status    int64          `json:"status"`
	Details   map[string]any `json:"details"`
}

type auditExportIn struct {
	Format string    `query:"format" enum:"jsonl,csv" default:"jsonl"`
	From   time.Time `query:"from" doc:"Only entries at or after this time"`
	To     time.Time `query:"to" doc:"Only entries at or before this time"`
}

type auditVerifyOut struct {
	Body audit.Verification
}

type auditOut struct {
	Body struct {
		Items []auditItem `json:"items"`
	}
}

func auditRecord(e db.AuditLog) map[string]any {
	var details map[string]any
	_ = json.Unmarshal([]byte(e.Details), &details)
	return map[string]any{
		"id": e.ID, "created_at": e.CreatedAt.UTC(), "source": e.Source, "actor": e.Actor, "ip": e.IP, "operation": e.Operation,
		"target": e.Target, "status": e.Status, "details": details, "prev_hash": e.PrevHash, "hash": e.Hash,
	}
}

func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func registerAudit(r *api.Registry, d Deps) {
	api.Register(r, api.Op{
		ID: "verifyAudit", Method: http.MethodGet, Path: "/audit/verify", Tag: "Audit", Scope: "audit:read", ReadOnly: true,
		Summary:     "Check the audit log hash chain",
		Description: "Every entry stores the SHA-256 of the previous entry's hash and its own fields; editing or deleting an entry in the middle breaks the chain.",
	}, func(ctx context.Context, _ *struct{}) (*auditVerifyOut, error) {
		v, err := audit.Verify(ctx, d.Store)
		if err != nil {
			return nil, err
		}
		return &auditVerifyOut{Body: v}, nil
	})
	api.Register(r, api.Op{
		ID: "exportAudit", Produces: []string{"text/csv", "application/jsonl"}, Method: http.MethodGet, Path: "/audit/export", Tag: "Audit", Scope: "audit:read", ReadOnly: true, NoMCP: true,
		Summary: "Download the audit log with its hash chain",
	}, func(ctx context.Context, in *auditExportIn) (*huma.StreamResponse, error) {
		from, to := in.From, in.To
		if to.IsZero() {
			to = time.Now().UTC().Add(time.Minute)
		}
		name := fmt.Sprintf("ingrest-audit-%s.%s", time.Now().UTC().Format("20060102-150405"), in.Format)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
			w := bufio.NewWriter(hc.BodyWriter())
			var cw *csv.Writer
			if in.Format == "csv" {
				hc.SetHeader("Content-Type", "text/csv; charset=utf-8")
				cw = csv.NewWriter(w)
				_ = cw.Write([]string{"id", "created_at", "source", "actor", "ip", "operation", "target", "status", "details", "prev_hash", "hash"})
			} else {
				hc.SetHeader("Content-Type", "application/jsonl; charset=utf-8")
			}
			enc := json.NewEncoder(w)
			after := ""
			for {
				rows, err := d.Store.Q.ListAuditRange(ctx, db.ListAuditRangeParams{AfterID: after, FromAt: from, ToAt: to, Lim: 1000})
				if err != nil {
					return
				}
				for _, e := range rows {
					after = e.ID
					if cw != nil {
						_ = cw.Write([]string{e.ID, e.CreatedAt.UTC().Format(time.RFC3339), cell(e.Source), cell(e.Actor), e.IP, cell(e.Operation), cell(e.Target), strconv.FormatInt(e.Status, 10), cell(e.Details), e.PrevHash, e.Hash})
						continue
					}
					_ = enc.Encode(auditRecord(e))
				}
				if len(rows) < 1000 {
					break
				}
			}
			if cw != nil {
				cw.Flush()
			}
			_ = w.Flush()
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "listAudit", Method: http.MethodGet, Path: "/audit", Tag: "Audit", Scope: "audit:read", ReadOnly: true,
		Summary: "List audit log entries, newest first",
	},
		func(ctx context.Context, in *auditIn) (*auditOut, error) {
			before := in.Before
			if before == "" {
				before = "~"
			}
			rows, err := d.Store.Q.ListAuditEntries(ctx, db.ListAuditEntriesParams{
				Before: before, Target: in.Target, Actor: in.Actor, Source: in.Source, Query: in.Q, MaxRows: int64(in.Limit),
			})
			if err != nil {
				return nil, err
			}
			out := &auditOut{}
			out.Body.Items = make([]auditItem, 0, len(rows))
			for _, e := range rows {
				it := auditItem{
					ID: e.ID, CreatedAt: e.CreatedAt, Source: e.Source, Actor: e.Actor, IP: e.IP,
					Operation: e.Operation, Target: e.Target, Status: e.Status,
				}
				_ = json.Unmarshal([]byte(e.Details), &it.Details)
				out.Body.Items = append(out.Body.Items, it)
			}
			return out, nil
		})
}
