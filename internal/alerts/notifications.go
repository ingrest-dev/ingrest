package alerts

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	notifyWindow = 7 * 24 * time.Hour
	maxNotes     = 50
)

type AlertNotification struct {
	AlertIncident
	Read bool `json:"read"`
}

type AlertNotifications struct {
	Items    []AlertNotification `json:"items"`
	Unread   int                 `json:"unread"`
	Channels []string            `json:"channels" doc:"Names of enabled channels"`
	Quiet    AlertQuietHours     `json:"quiet"`
}

func (s *Service) Notifications(ctx context.Context, actor string) (*AlertNotifications, error) {
	firing, resolved, err := s.Incidents(ctx, maxNotes)
	if err != nil {
		return nil, err
	}
	ids, err := s.deps.Store.Q.ListAlertReads(ctx, actor)
	if err != nil {
		return nil, err
	}
	read := make(map[string]bool, len(ids))
	for _, id := range ids {
		read[id] = true
	}
	out := &AlertNotifications{Items: []AlertNotification{}, Channels: []string{}}
	since := s.now().Add(-notifyWindow)
	for _, inc := range append(firing, resolved...) {
		if inc.Status != StatusFiring && inc.StartedAt.Before(since) || len(out.Items) >= maxNotes {
			continue
		}
		n := AlertNotification{AlertIncident: inc, Read: read[inc.ID]}
		if !n.Read {
			out.Unread++
		}
		out.Items = append(out.Items, n)
	}
	channels, err := s.ChannelList(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range channels {
		if c.Enabled {
			out.Channels = append(out.Channels, c.Name)
		}
	}
	settings, _ := s.Settings(ctx)
	out.Quiet = settings.Quiet
	return out, nil
}

func (s *Service) MarkRead(ctx context.Context, actor string, ids []string, all bool) error {
	if all {
		n, err := s.Notifications(ctx, actor)
		if err != nil {
			return err
		}
		ids = ids[:0]
		for _, it := range n.Items {
			if !it.Read {
				ids = append(ids, it.ID)
			}
		}
	}
	now := store.Now()
	return s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		for _, id := range ids {
			if err := q.MarkAlertRead(ctx, db.MarkAlertReadParams{Actor: actor, ReadAt: now, ID: id}); err != nil {
				return err
			}
		}
		return nil
	})
}
