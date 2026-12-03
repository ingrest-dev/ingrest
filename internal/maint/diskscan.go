package maint

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
)

const diskScanKey = "disk.last_scan"

type DiskScanPart struct {
	Key     string `json:"key"`
	Size    int64  `json:"size"`
	Partial bool   `json:"partial,omitempty"`
}

type DiskScan struct {
	At    time.Time      `json:"at"`
	Parts []DiskScanPart `json:"parts"`
}

func (s *Service) saveScan(ctx context.Context, parts []DiskPart) error {
	if s.d.Store == nil {
		return nil
	}
	scan := DiskScan{At: s.d.Now().UTC(), Parts: make([]DiskScanPart, 0, len(parts))}
	for _, p := range parts {
		if p.Error == "" {
			scan.Parts = append(scan.Parts, DiskScanPart{Key: p.Key, Size: p.Size, Partial: p.Partial})
		}
	}
	return store.SaveJSON(ctx, s.d.Store.Q, diskScanKey, scan)
}

func (s *Service) LastScan(ctx context.Context) (DiskScan, bool, error) {
	var scan DiskScan
	ok, err := store.LoadJSON(ctx, s.d.Store.Q, diskScanKey, &scan)
	return scan, ok, err
}

func (s *Service) Scan(ctx context.Context, _ bool) error {
	_, _, err := s.Overview(ctx)
	return err
}
