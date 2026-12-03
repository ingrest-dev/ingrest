package firewall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

const ACMEWindow = 10 * time.Minute

func (s *Service) acmeWindow() time.Time {
	s.acmeMu.Lock()
	defer s.acmeMu.Unlock()
	if s.acmeOpen == 0 || !s.now().Before(s.acmeUntil) {
		return time.Time{}
	}
	return s.acmeUntil
}

func (s *Service) DropsSources(ctx context.Context) bool {
	s.mu.Lock()
	confirmed, pending, err := s.load(ctx)
	s.mu.Unlock()
	cfg := effective(confirmed, pending)
	return err == nil && cfg.Enabled && cfg.gatesACME()
}

func (s *Service) OpenACME(ctx context.Context) (func(), bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	confirmed, pending, err := s.load(ctx)
	if err != nil {
		return func() {}, false, err
	}
	cfg := effective(confirmed, pending)
	if !cfg.Enabled || !cfg.gatesACME() || !s.active(ctx) {
		return func() {}, false, nil
	}
	until := s.now().Add(ACMEWindow).Truncate(time.Second)
	elem := fmt.Sprintf("{ 80 timeout %ds }", int(ACMEWindow.Seconds()))
	if err := s.deleteElement(ctx, setACME, "80"); err != nil {
		return func() {}, false, err
	}
	if _, err := s.nft.Run(ctx, "", "add", "element", "inet", Table, setACME, elem); err != nil {
		if left := int(s.acmeUntil.Sub(s.now()).Seconds()); s.acmeOpen > 0 && left > 0 {
			if _, rerr := s.nft.Run(ctx, "", "add", "element", "inet", Table, setACME, fmt.Sprintf("{ 80 timeout %ds }", left)); rerr != nil {
				err = errors.Join(err, rerr)
			}
		}
		return func() {}, false, err
	}
	s.acmeMu.Lock()
	s.acmeOpen++
	s.acmeUntil = until
	s.acmeMu.Unlock()
	slog.Info("firewall: tcp/80 opened for certificate validation", "until", until)
	var once sync.Once
	return func() { once.Do(func() { s.closeACME(context.WithoutCancel(ctx)) }) }, true, nil
}

func (s *Service) closeACME(ctx context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.acmeMu.Lock()
	s.acmeOpen--
	left := s.acmeOpen
	if left == 0 {
		s.acmeUntil = time.Time{}
	}
	s.acmeMu.Unlock()
	if left > 0 {
		return
	}
	if !s.active(ctx) {
		return
	}
	if err := s.deleteElement(ctx, setACME, "80"); err != nil {
		slog.Warn("firewall: close the certificate validation window", "err", err)
		return
	}
	slog.Info("firewall: certificate validation window closed")
}
