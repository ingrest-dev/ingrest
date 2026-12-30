package replication

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const statePromoted = "promoted"

type inventory struct {
	nodes  []db.Node
	items  map[string][]postgres.PgInstance
	silent []string
}

func (s *Service) inventory(ctx context.Context) (*inventory, error) {
	nodes, err := s.st.Q.ListNodes(ctx)
	if err != nil {
		return nil, err
	}
	inv := &inventory{nodes: nodes, items: map[string][]postgres.PgInstance{}}
	for _, n := range nodes {
		var list struct {
			Items []postgres.PgInstance `json:"items"`
		}
		if err := s.call(ctx, n.ID, n.Name, http.MethodGet, "/postgres", nil, &list); err != nil {
			inv.silent = append(inv.silent, n.Name)
			continue
		}
		inv.items[n.ID] = list.Items
	}
	return inv, nil
}

func (inv *inventory) item(node, instance string) *postgres.PgInstance {
	i := slices.IndexFunc(inv.items[node], func(v postgres.PgInstance) bool { return v.ID == instance })
	if i < 0 {
		return nil
	}
	return &inv.items[node][i]
}

func (inv *inventory) claimant(instance string) (*db.Node, error) {
	var found *db.Node
	var names []string
	for i, n := range inv.nodes {
		if inv.item(n.ID, instance) != nil {
			found = &inv.nodes[i]
			names = append(names, n.Name)
		}
	}
	if len(names) > 1 {
		return nil, api.Conflict("instance_ambiguous", "instance "+instance+" is claimed by several nodes: "+strings.Join(names, ", ")+"; pass the node explicitly")
	}
	return found, nil
}

func (inv *inventory) owner(instance string) (string, string, error) {
	n, err := inv.claimant(instance)
	silent := strings.Join(inv.silent, ", ")
	switch {
	case err != nil:
		return "", "", err
	case n == nil && silent != "":
		return "", "", api.NewError(http.StatusBadGateway, "node_unreachable", "instance "+instance+" is on no reachable node; not answering: "+silent)
	case n == nil:
		return "", "", api.NewError(http.StatusNotFound, "instance_not_found", "instance "+instance+" is on no node")
	case silent != "":
		return n.ID, n.Name, api.Conflict("instance_unconfirmed", "node "+n.Name+" has instance "+instance+", but the panel cannot rule out a node that does not answer: "+silent+"; pass the node explicitly or bring that node back")
	}
	return n.ID, n.Name, nil
}

func (s *Service) locate(ctx context.Context, inv *inventory, node, recorded, instance string) (string, string, error) {
	if node != "" && recorded != "" && node != recorded {
		name, err := s.nodeName(ctx, recorded)
		if err != nil {
			return "", "", err
		}
		return "", "", api.Conflict("other_node", "instance "+instance+" is recorded on node "+name+": pass that node or leave the node out")
	}
	if node == "" {
		node = recorded
	}
	if node != "" {
		name, err := s.nodeName(ctx, node)
		return node, name, err
	}
	if inv == nil {
		var err error
		if inv, err = s.inventory(ctx); err != nil {
			return "", "", err
		}
	}
	return inv.owner(instance)
}

func (s *Service) pairOf(ctx context.Context, standby string) (db.PgPair, *inventory, error) {
	p, err := s.st.Q.GetPgPair(ctx, standby)
	if !errors.Is(err, sql.ErrNoRows) {
		return p, nil, err
	}
	inv, err := s.inventory(ctx)
	if err != nil {
		return db.PgPair{}, nil, err
	}
	n, _ := inv.claimant(standby)
	if n == nil {
		return db.PgPair{}, inv, nil
	}
	p, err = s.confirm(ctx, inv, *n, inv.item(n.ID, standby), db.PgPair{})
	if isCode(err, "instance_ambiguous") {
		err = nil
	}
	return p, inv, err
}

func (s *Service) confirm(ctx context.Context, inv *inventory, n db.Node, standby *postgres.PgInstance, p db.PgPair) (db.PgPair, error) {
	if standby.Standby == nil {
		return p, nil
	}
	known := p.PrimaryNode.Valid
	primary := standby.Standby.PrimaryInstance
	if p.StandbyInstance != "" {
		primary = p.PrimaryInstance
	}
	var from *db.Node
	if known {
		i := slices.IndexFunc(inv.nodes, func(v db.Node) bool { return v.ID == p.PrimaryNode.String })
		if i < 0 || inv.items[p.PrimaryNode.String] == nil {
			return p, nil
		}
		from = &inv.nodes[i]
	} else {
		var err error
		if from, err = inv.claimant(primary); err != nil {
			return p, err
		}
		if p.StandbyInstance == "" {
			if _, err := inv.claimant(standby.ID); err != nil {
				return p, err
			}
		}
	}
	if from == nil || from.ID == n.ID {
		return p, nil
	}
	rep, _ := s.replicaOn(ctx, from.ID, from.Name, primary, standby.ID)
	if rep == nil {
		return p, nil
	}
	named := labelNames(rep.Label, n.Name) && labelNames(standby.Standby.PrimaryLabel, from.Name)
	if !known && len(inv.silent) > 0 && !named {
		return p, nil
	}
	now := store.Now()
	promoted := p.PromotedAt
	if standby.Standby.State == statePromoted && !promoted.Valid {
		promoted = store.NullTime(now)
		if at := standby.Standby.PromotedAt; at != nil && at.Before(now) {
			promoted.Time = *at
		}
	}
	if p.StandbyInstance == "" {
		p = db.PgPair{StandbyInstance: standby.ID, StandbyNode: n.ID, PrimaryInstance: primary, PrimaryNode: nodeRef(from.ID), CreatedAt: now, PromotedAt: promoted}
		if err := s.insertPair(ctx, p); err != nil {
			return db.PgPair{}, err
		}
		return p, nil
	}
	if !known {
		p.PrimaryNode = nodeRef(from.ID)
		if err := s.st.Q.SetPgPairPrimaryNode(ctx, db.SetPgPairPrimaryNodeParams{PrimaryNode: p.PrimaryNode, StandbyInstance: p.StandbyInstance}); err != nil {
			return p, err
		}
	}
	if promoted.Valid && !p.PromotedAt.Valid {
		p.PromotedAt = promoted
		return p, s.st.Q.SetPgPairPromoted(ctx, db.SetPgPairPromotedParams{Now: store.NullTime(store.Now()), PromotedAt: promoted, StandbyInstance: p.StandbyInstance})
	}
	return p, nil
}

func labelNames(label, node string) bool { return strings.HasPrefix(label, node+" / ") }

func (s *Service) insertPair(ctx context.Context, p db.PgPair) error {
	n, err := s.st.Q.InsertPgPair(ctx, db.InsertPgPairParams(p))
	if err != nil || n > 0 {
		return err
	}
	old, err := s.st.Q.GetPgPair(ctx, p.StandbyInstance)
	if err != nil {
		return err
	}
	if old.StandbyNode != p.StandbyNode || old.PrimaryInstance != p.PrimaryInstance {
		return api.Conflict("other_node", "standby "+p.StandbyInstance+" is already recorded with another node or primary")
	}
	return nil
}

func (s *Service) savePair(ctx context.Context, p db.PgPair, recorded bool) error {
	if !recorded {
		p.CreatedAt = store.Now()
		if err := s.insertPair(ctx, p); err != nil {
			return err
		}
	}
	return s.st.Q.SetPgPairPrimaryNode(ctx, db.SetPgPairPrimaryNodeParams{PrimaryNode: p.PrimaryNode, StandbyInstance: p.StandbyInstance})
}

func (s *Service) savePromoted(ctx context.Context, standby string) {
	store.LogErr("record a promotion", s.st.Q.SetPgPairPromoted(context.WithoutCancel(ctx), db.SetPgPairPromotedParams{Now: store.NullTime(store.Now()), PromotedAt: store.NullTime(store.Now()), StandbyInstance: standby}))
}

func (s *Service) dropPair(ctx context.Context, standby string) {
	store.LogErr("forget a replication pair", s.st.Q.DeleteUnpromotedPgPair(context.WithoutCancel(ctx), standby))
}

func primaryNode(p db.PgPair, primary string) string {
	if p.PrimaryInstance != primary {
		return ""
	}
	return p.PrimaryNode.String
}

func nodeRef(id string) sql.NullString { return sql.NullString{String: id, Valid: true} }

func (s *Service) replicaOn(ctx context.Context, node, name, primary, standby string) (*postgres.PgReplica, error) {
	var rep postgres.PgReplication
	if err := s.call(ctx, node, name, http.MethodGet, "/postgres/"+primary+"/replication", nil, &rep); err != nil {
		return nil, err
	}
	i := slices.IndexFunc(rep.Replicas, func(r postgres.PgReplica) bool { return r.ReplicaInstance == standby })
	if i < 0 {
		return nil, nil
	}
	return &rep.Replicas[i], nil
}

func (s *Service) listed(ctx context.Context, node, name, primary, standby string) error {
	rep, err := s.replicaOn(ctx, node, name, primary, standby)
	if err == nil && rep == nil {
		return api.Conflict("not_replica", "the primary on "+name+" does not list "+standby+" as its replica")
	}
	return err
}

func (s *Service) Reconcile(ctx context.Context, _ bool) error {
	ctx = System(ctx)
	rows, err := s.st.Q.ListPgPairs(ctx)
	if err != nil {
		return err
	}
	pairs := make(map[string]db.PgPair, len(rows))
	for _, p := range rows {
		pairs[p.StandbyInstance] = p
	}
	seen := store.Now()
	inv, err := s.inventory(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range inv.nodes {
		for i := range inv.items[n.ID] {
			it := &inv.items[n.ID][i]
			p, ok := pairs[it.ID]
			if it.Standby == nil || ok && p.StandbyNode != n.ID {
				continue
			}
			promoted := it.Standby.State == statePromoted
			by := n.Name + " / " + it.Name
			if !ok || !p.PrimaryNode.Valid || promoted && !p.PromotedAt.Valid {
				if p, err = s.confirm(ctx, inv, n, it, p); err != nil {
					if promoted {
						errs = append(errs, fmt.Errorf("fence the old primary of %s: %w", by, err))
					}
					continue
				}
			}
			if at, ok := promotionTime(p, it.Standby, seen); ok {
				p.PromotedAt = store.NullTime(at)
				if err := s.st.Q.SetPgPairPromoted(ctx, db.SetPgPairPromotedParams{Now: store.NullTime(store.Now()), PromotedAt: p.PromotedAt, StandbyInstance: p.StandbyInstance}); err != nil {
					errs = append(errs, err)
				}
			}
			if promoted && p.PromotedAt.Valid && p.PrimaryNode.Valid {
				if err := s.fenceOld(ctx, by, p); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return errors.Join(errs...)
}

func promotionTime(p db.PgPair, standby *postgres.PgStandbyInfo, seen time.Time) (time.Time, bool) {
	at := seen
	if standby.State == statePromoted {
		if standby.PromotedAt == nil || !standby.PromotedAt.Before(store.Now()) {
			return at, false
		}
		at = *standby.PromotedAt
	}
	return at, p.PromotedAt.Valid && at.After(p.PromotedAt.Time)
}

func (s *Service) fenceOld(ctx context.Context, by string, p db.PgPair) error {
	node, path := p.PrimaryNode.String, "/postgres/"+p.PrimaryInstance
	name, err := s.nodeName(ctx, node)
	if err != nil {
		return err
	}
	var old postgres.PgInstance
	err = s.call(ctx, node, name, http.MethodGet, path, nil, &old)
	running := err == nil && old.Fenced == nil && (old.Standby == nil || old.Standby.State == statePromoted)
	if !running || old.UnfencedAt != nil && old.UnfencedAt.After(p.PromotedAt.Time) {
		return nil
	}
	return s.call(ctx, node, name, http.MethodPost, path+"/fence", map[string]string{"reason": "found running after the failover to " + by}, nil)
}

func isCode(err error, code string) bool {
	e, ok := errors.AsType[*api.Error](err)
	return ok && e.Code == code
}
