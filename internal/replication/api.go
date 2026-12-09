package replication

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type addIn struct {
	Body ReplAddInput
}

type addOut struct {
	Body ReplAdded
}

type removeIn struct {
	Body ReplRemoveInput
}

type removeOut struct {
	Body ReplRemoved
}

type promoteIn struct {
	Body ReplPromoteInput
}

type promoteOut struct {
	Body ReplPromoted
}

type resyncIn struct {
	Body ReplResyncInput
}

func Register(r *api.Registry, svc *Service) {
	const tag = "PostgreSQL"
	api.Register(r, api.Op{
		ID: "addPgReplication", Method: http.MethodPost, Path: "/replication", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary:     "Add a standby of an instance on another node",
		Description: "Runs on the controller: creates an empty standby on the replica node, registers it on the primary (role, slot, client certificate, firewall and pg_hba for the replica's address) and starts the data copy on the replica node. A failure undoes the earlier steps. Data goes directly between the servers with TLS, not over the private network. The primary needs its replication endpoint first (setPgReplEndpoint). Follow job_id with waitJob on the returned node.",
	}, func(ctx context.Context, in *addIn) (*addOut, error) {
		audit.SetTarget(ctx, in.Body.Name)
		out, err := svc.Add(ctx, in.Body)
		if err != nil {
			return nil, replyErr(err)
		}
		audit.Detail(ctx, "primary", in.Body.PrimaryInstance)
		audit.Detail(ctx, "node", in.Body.ReplicaNode)
		audit.Detail(ctx, "job", out.JobID)
		return &addOut{Body: *out}, nil
	})

	api.Register(r, api.Op{
		ID: "removePgReplication", Method: http.MethodPost, Path: "/replication/remove", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true,
		Summary:     "Remove a standby",
		Description: "Runs on the controller: removes the replica on the primary first (slot, role, firewall), then deletes the standby instance with its volume. A node that does not answer is reported in problems; the other side is still cleaned. Follow job_id with waitJob on the returned node.",
	}, func(ctx context.Context, in *removeIn) (*removeOut, error) {
		audit.SetTarget(ctx, in.Body.ReplicaInstance)
		out, err := svc.Remove(ctx, in.Body)
		if err != nil {
			return nil, replyErr(err)
		}
		return &removeOut{Body: *out}, nil
	})

	api.Register(r, api.Op{
		ID: "resyncPgReplication", Method: http.MethodPost, Path: "/replication/resync", Tag: tag, Scope: "postgres:write", Sudo: true, Idempotent: true, Status: http.StatusNoContent,
		Summary:     "Copy the primary's admin password to the standby",
		Description: "Runs on the controller after the admin password of the primary changed: the standby has the same catalog and needs it.",
	}, func(ctx context.Context, in *resyncIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.Body.ReplicaInstance)
		return nil, replyErr(svc.Resync(ctx, in.Body))
	})

	api.Register(r, api.Op{
		ID: "promotePgReplication", Method: http.MethodPost, Path: "/replication/promote", Tag: tag, Scope: "postgres:write", Sudo: true, Destructive: true, ProxyTimeout: 2 * time.Minute,
		Summary:     "Make a standby the primary",
		Description: "Runs on the controller: fences the primary (clean stop, no restarts) and promotes the standby once it replayed the primary's last WAL, so nothing is lost. When the primary does not answer, primary_dead promotes at once and the changes it did not send are lost; the controller fences the old primary when it shows up again. Point the apps at the new primary after. Follow job_id with waitJob on the returned node.",
	}, func(ctx context.Context, in *promoteIn) (*promoteOut, error) {
		audit.SetTarget(ctx, in.Body.ReplicaInstance)
		out, err := svc.Promote(ctx, in.Body)
		if err != nil {
			return nil, replyErr(err)
		}
		audit.Detail(ctx, "job", out.JobID)
		audit.Detail(ctx, "lsn", out.LSN)
		return &promoteOut{Body: *out}, nil
	})
}

func replyErr(err error) error {
	var se huma.StatusError
	var ce *CallError
	if err == nil || errors.As(err, &se) || !errors.As(err, &ce) {
		return err
	}
	msg := textx.Clip(err.Error(), 1000)
	switch {
	case ce.outdated():
		return api.NewError(http.StatusBadGateway, "node_outdated", msg)
	case slices.Contains([]int{http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity}, ce.Status):
		return api.NewError(ce.Status, cmp.Or(ce.Code, "node_refused"), msg)
	case slices.Contains([]int{0, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout}, ce.Status):
		return api.NewError(http.StatusBadGateway, "node_unreachable", msg)
	}
	return api.NewError(http.StatusBadGateway, "node_failed", msg)
}
