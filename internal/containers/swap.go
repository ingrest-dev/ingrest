package containers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	labelSwap = "dev.ingrest.swap"

	swapPending  = "pending"
	swapVerified = "verified"
	swapDone     = "done"

	cleanupLimit = 2 * time.Minute
	stopMargin   = 30 * time.Second
)

func (s *Service) beginSwap(ctx context.Context, kind string, old container.InspectResponse, newName string, running bool, spec *db.ContainerSpec) (db.ContainerSwap, error) {
	row := db.ContainerSwap{
		ID: uuid.Must(uuid.NewV7()).String(), NodeID: store.LocalNode, Runtime: kind, Name: trimName(old.Name), NewName: newName,
		OldID: old.ID, Phase: swapPending, CreatedAt: store.Now(),
	}
	if running {
		row.WasRunning = 1
	}
	if spec != nil {
		row.SpecID, row.Spec, row.Secrets = spec.ID, spec.Spec, spec.Secrets
	}
	if s.deps.Store == nil {
		return row, nil
	}
	return row, s.deps.Store.Q.InsertContainerSwap(ctx, db.InsertContainerSwapParams(row))
}

func (s *Service) endSwap(ctx context.Context, id string) error {
	if s.deps.Store == nil {
		return nil
	}
	return s.deps.Store.Q.DeleteContainerSwap(ctx, id)
}

func (s *Service) commitSwap(ctx context.Context, row db.ContainerSwap) error {
	if s.deps.Store == nil {
		return nil
	}
	return s.deps.Store.Tx(ctx, func(q *db.Queries) error {
		if row.SpecID != "" {
			if err := writeSpec(ctx, q, db.ContainerSpec{ID: row.SpecID, Runtime: row.Runtime, Name: row.NewName, Spec: row.Spec, Secrets: row.Secrets}); err != nil {
				return err
			}
		}
		if row.Name != row.NewName {
			if err := q.RenameUpdatePolicy(ctx, db.RenameUpdatePolicyParams{NewName: row.NewName, NodeID: row.NodeID, Runtime: row.Runtime, Name: row.Name}); err != nil {
				return err
			}
		}
		return q.SetContainerSwapPhase(ctx, db.SetContainerSwapPhaseParams{Phase: swapDone, ID: row.ID})
	})
}

func (s *Service) verifiedSwap(ctx context.Context, row db.ContainerSwap) error {
	if s.deps.Store == nil {
		return nil
	}
	return s.deps.Store.Q.SetContainerSwapPhase(ctx, db.SetContainerSwapPhaseParams{Phase: swapVerified, ID: row.ID})
}

func swapResults(ctx context.Context, h handle, id string) ([]container.Summary, error) {
	res, err := h.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: client.Filters{}.Add("label", labelSwap+"="+id)})
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func removeResults(ctx context.Context, h handle, id string) error {
	list, err := swapResults(ctx, h, id)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range list {
		if _, err := h.cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true}); err != nil {
			errs = append(errs, fmt.Errorf("remove the new container: %w", err))
		}
	}
	return errors.Join(errs...)
}
