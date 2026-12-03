package certs

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/ingrest-dev/ingrest/internal/drift"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	filesEvery   = time.Minute
	driftNote    = time.Hour
	missingRetry = 10 * time.Minute
)

func (s *Service) SetDrift(b *drift.Board) { s.drift = b }

func (s *Service) WatchFiles(ctx context.Context) {
	t := time.NewTicker(filesEvery)
	defer t.Stop()
	for {
		s.checkFiles(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) checkFiles(ctx context.Context) {
	rows, err := s.st.Q.ListCertificates(ctx, store.LocalNode)
	if err != nil {
		return
	}
	for _, row := range rows {
		c, err := fromRow(row)
		if err != nil || c.Status != StatusValid && c.Status != StatusExpired {
			continue
		}
		key := "cert." + c.ID
		if _, _, ok := s.Files(c.ID); ok {
			if c.Source == SourceUpload {
				s.drift.Clear(key)
			}
			delete(s.lost, c.ID)
			continue
		}
		first := !s.lost[c.ID]
		s.lost[c.ID] = true
		if first {
			slog.Warn("certificate files were removed outside the panel", "certificate", c.Name)
		}
		switch c.Source {
		case SourceACME:
			s.drift.Note(drift.Item{Key: key, Code: "cert_missing", Args: []string{c.Name}, Link: "/certificates"}, driftNote)
			if c.Spec.ManualRenew {
				continue
			}
			if !first && row.LastAttemptAt.Valid && s.now().Sub(row.LastAttemptAt.Time) < min(backoff(row.Failures), missingRetry) {
				continue
			}
			if _, err := s.Submit(ctx, c.ID, "system"); err != nil {
				slog.Error("reissue certificate", "certificate", c.Name, "err", err)
			}
		case SourceSelfSigned:
			if !first {
				continue
			}
			s.drift.Note(drift.Item{Key: key, Code: "cert_missing", Args: []string{c.Name}, Link: "/certificates"}, driftNote)
			chain, pkey, err := selfSigned(c.Spec.Domains, c.Spec.KeyType)
			if err == nil {
				s.mu.Lock()
				err = s.install(ctx, c.ID, chain, pkey, io.Discard)
				s.mu.Unlock()
			}
			if err != nil {
				slog.Error("recreate self-signed certificate", "certificate", c.Name, "err", err)
			}
		default:
			s.drift.Set(drift.Item{Key: key, Code: "cert_lost", Args: []string{c.Name}, Link: "/certificates"})
		}
	}
}
