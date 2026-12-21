package replication

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/postgres"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type Executor interface {
	Execute(ctx context.Context, p *auth.Principal, c api.Call) (int, []byte, error)
}

type Service struct {
	exec Executor
	st   *store.Store
}

func New(exec Executor, st *store.Store) *Service {
	return &Service{exec: exec, st: st}
}

type CallError struct {
	Node   string
	Status int
	Code   string
	Detail string
	Err    error
}

func (e *CallError) Unwrap() error { return e.Err }

var codeRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

func nodeCode(code string) string {
	if codeRe.MatchString(code) {
		return code
	}
	return ""
}

func (e *CallError) outdated() bool {
	return e.Status == http.StatusNotFound && strings.Contains(e.Detail, "404 page not found")
}

func (e *CallError) Error() string {
	if e.outdated() {
		return fmt.Sprintf("node %s does not know this operation: update the panel there", e.Node)
	}
	return fmt.Sprintf("node %s: %s", e.Node, e.Detail)
}

type ReplAddInput struct {
	PrimaryNode     string   `json:"primary_node" minLength:"1" doc:"Node id of the primary from listNodes, local for this server"`
	PrimaryInstance string   `json:"primary_instance" format:"uuid" doc:"Instance id from listPgInstances on the primary node"`
	ReplicaNode     string   `json:"replica_node" minLength:"1" doc:"Node id from listNodes that gets the standby"`
	Name            string   `json:"name" minLength:"1" maxLength:"31" pattern:"^[a-z][a-z0-9-]*$" patternDescription:"lowercase letters, digits and dashes, starting with a letter" doc:"Name of the standby instance on the replica node"`
	ExtraSources    []string `json:"extra_sources,omitempty" maxItems:"7" doc:"More addresses the replica node connects from, for NAT"`
}

type ReplAdded struct {
	Node     string `json:"node" doc:"Replica node: pass it as node to waitJob"`
	Instance string `json:"instance" doc:"Standby instance id on the replica node"`
	Replica  string `json:"replica" doc:"Id of the replica on the primary"`
	Source   string `json:"source"`
	JobID    string `json:"job_id" doc:"Job on the replica node that copies the data"`
}

type ReplRemoveInput struct {
	PrimaryNode     string `json:"primary_node,omitempty" doc:"Node of the primary; empty looks it up by the instance id"`
	PrimaryInstance string `json:"primary_instance" format:"uuid"`
	ReplicaInstance string `json:"replica_instance" format:"uuid" doc:"Standby instance id"`
	ReplicaNode     string `json:"replica_node,omitempty" doc:"Node of the standby; empty looks it up by the instance id"`
	KeepStandby     bool   `json:"keep_standby,omitempty" doc:"Remove only the replica on the primary and keep the standby instance"`
}

type ReplRemoved struct {
	Node     string   `json:"node,omitempty" doc:"Replica node: pass it as node to waitJob"`
	JobID    string   `json:"job_id,omitempty" doc:"Job on the replica node that deletes the standby"`
	Problems []string `json:"problems" doc:"Steps that failed; the rest was done"`
}

type ReplResyncInput struct {
	PrimaryNode     string `json:"primary_node,omitempty" doc:"Empty looks the node up by the instance id"`
	PrimaryInstance string `json:"primary_instance" format:"uuid"`
	ReplicaNode     string `json:"replica_node,omitempty" doc:"Empty looks the node up by the instance id"`
	ReplicaInstance string `json:"replica_instance" format:"uuid"`
}

func (s *Service) nodeName(ctx context.Context, id string) (string, error) {
	n, err := s.st.Q.GetNode(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", api.NewError(http.StatusNotFound, "node_not_found", "no node with id "+id)
	}
	return n.Name, err
}

func (s *Service) call(ctx context.Context, node, name, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	status, data, err := s.exec.Execute(ctx, auth.PrincipalFrom(ctx), api.Call{Method: method, Target: path, Body: body, Node: node})
	if err != nil {
		detail := err.Error()
		if _, ok := errors.AsType[*api.NotRunError](err); ok {
			detail = "not connected"
		}
		return &CallError{Node: name, Detail: detail, Err: err}
	}
	if status >= 300 {
		var p struct {
			Detail string `json:"detail"`
			Code   string `json:"code"`
		}
		if json.Unmarshal(data, &p) != nil || p.Detail == "" {
			p.Detail = strings.TrimSpace(string(data))
		}
		return &CallError{Node: name, Status: status, Code: nodeCode(p.Code), Detail: textx.Clip(p.Detail, 300)}
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return &CallError{Node: name, Status: status, Detail: "unreadable reply: " + err.Error(), Err: err}
		}
	}
	return nil
}

func (s *Service) Add(ctx context.Context, in ReplAddInput) (*ReplAdded, error) {
	if in.PrimaryNode == in.ReplicaNode {
		return nil, api.BadRequest("same_node", "the replica must run on another node")
	}
	for _, v := range in.ExtraSources {
		if a, err := netip.ParseAddr(v); err != nil || !a.Is4() {
			return nil, api.BadRequest("extra_sources", "IPv4 addresses expected")
		}
	}
	pName, err := s.nodeName(ctx, in.PrimaryNode)
	if err != nil {
		return nil, err
	}
	rName, err := s.nodeName(ctx, in.ReplicaNode)
	if err != nil {
		return nil, err
	}
	var prim postgres.PgInstance
	if err := s.call(ctx, in.PrimaryNode, pName, http.MethodGet, "/postgres/"+in.PrimaryInstance, nil, &prim); err != nil {
		return nil, err
	}
	if prim.Standby != nil && prim.Standby.State != "promoted" {
		return nil, api.Conflict("standby", "the instance is a standby itself: add replicas on its primary")
	}
	var rep postgres.PgReplication
	if err := s.call(ctx, in.PrimaryNode, pName, http.MethodGet, "/postgres/"+in.PrimaryInstance+"/replication", nil, &rep); err != nil {
		return nil, err
	}
	if rep.Endpoint == nil || !rep.Endpoint.Applied {
		return nil, api.Conflict("endpoint", "turn on the replication endpoint of "+prim.Name+" first")
	}
	var prep postgres.PgStandbyPrepared
	if err := s.call(ctx, in.ReplicaNode, rName, http.MethodPost, "/postgres/standbys", postgres.PgStandbyInput{
		Name: in.Name, Major: prim.Major, PrimaryInstance: in.PrimaryInstance, PrimaryLabel: pName + " / " + prim.Name, Host: rep.Endpoint.Advertise, Port: rep.Endpoint.Port,
	}, &prep); err != nil {
		return nil, err
	}
	forget := func(err error) (*ReplAdded, error) {
		if derr := s.call(context.WithoutCancel(ctx), in.ReplicaNode, rName, http.MethodDelete, "/postgres/"+prep.Instance+"?volume=true", nil, nil); derr != nil {
			err = errors.Join(err, fmt.Errorf("the empty standby %s stays on %s: %w", in.Name, rName, derr))
		}
		return nil, err
	}
	sources := []string{}
	if prep.Source != "" {
		sources = append(sources, prep.Source)
	}
	for _, v := range in.ExtraSources {
		if a := netip.MustParseAddr(v).String(); !slices.Contains(sources, a) {
			sources = append(sources, a)
		}
	}
	if len(sources) == 0 {
		return forget(api.BadRequest("extra_sources", rName+" has no route to "+rep.Endpoint.Advertise+": give the address it connects from"))
	}
	var grant postgres.PgReplicaGrant
	if err := s.call(ctx, in.PrimaryNode, pName, http.MethodPost, "/postgres/"+in.PrimaryInstance+"/replicas", postgres.PgReplicaInput{
		ReplicaInstance: prep.Instance, Label: rName + " / " + in.Name, CSR: prep.CSR, Sources: sources,
	}, &grant); err != nil {
		return forget(err)
	}
	var job api.Accepted
	if err := s.call(ctx, in.ReplicaNode, rName, http.MethodPost, "/postgres/"+prep.Instance+"/standby/seed", postgres.PgStandbySeedInput{
		Cert: grant.Cert, CA: grant.CA, Host: grant.Host, Port: grant.Port, Slot: grant.Slot, User: grant.User, Password: grant.Password,
		DBName: grant.DBName, Major: grant.Major, StandbyParams: grant.StandbyParams,
	}, &job.Body); err != nil {
		if derr := s.call(context.WithoutCancel(ctx), in.PrimaryNode, pName, http.MethodDelete, "/postgres/"+in.PrimaryInstance+"/replicas/"+grant.Replica.ID, nil, nil); derr != nil {
			err = errors.Join(err, derr)
		}
		return forget(err)
	}
	return &ReplAdded{Node: in.ReplicaNode, Instance: prep.Instance, Replica: grant.Replica.ID, Source: prep.Source, JobID: job.Body.JobID}, nil
}

func (s *Service) locate(ctx context.Context, node, instance string) (string, string, error) {
	if node != "" {
		name, err := s.nodeName(ctx, node)
		return node, name, err
	}
	nodes, err := s.st.Q.ListNodes(ctx)
	if err != nil {
		return "", "", err
	}
	var down, claims []string
	var found db.Node
	for _, n := range nodes {
		err := s.call(ctx, n.ID, n.Name, http.MethodGet, "/postgres/"+instance, nil, nil)
		var ce *CallError
		switch {
		case err == nil:
			found = n
			claims = append(claims, n.Name)
		case errors.As(err, &ce) && ce.Status == http.StatusNotFound:
		default:
			down = append(down, n.Name)
		}
	}
	if len(claims) > 1 {
		return "", "", api.Conflict("instance_ambiguous", "instance "+instance+" is claimed by several nodes: "+strings.Join(claims, ", ")+"; pass the node explicitly")
	}
	if len(claims) == 1 {
		return found.ID, found.Name, nil
	}
	if len(down) > 0 {
		return "", "", api.NewError(http.StatusBadGateway, "node_unreachable", "instance "+instance+" is on no reachable node; not answering: "+strings.Join(down, ", "))
	}
	return "", "", api.NewError(http.StatusNotFound, "instance_not_found", "instance "+instance+" is on no node")
}

func (s *Service) Remove(ctx context.Context, in ReplRemoveInput) (*ReplRemoved, error) {
	out := &ReplRemoved{Problems: []string{}}
	pNode, pName, perr := s.locate(ctx, in.PrimaryNode, in.PrimaryInstance)
	var rNode, rName string
	var rerr error
	if !in.KeepStandby {
		rNode, rName, rerr = s.locate(ctx, in.ReplicaNode, in.ReplicaInstance)
		if rerr == nil {
			if err := s.standbyOnly(ctx, rNode, rName, in.ReplicaInstance, in.PrimaryInstance); err != nil {
				return nil, err
			}
		}
	}
	if perr != nil && (in.KeepStandby || rerr != nil) {
		return nil, perr
	}
	if perr != nil {
		out.Problems = append(out.Problems, perr.Error())
	} else if err := s.removeReplica(ctx, pNode, pName, in.PrimaryInstance, in.ReplicaInstance); err != nil {
		out.Problems = append(out.Problems, err.Error())
	}
	if in.KeepStandby {
		return out, nil
	}
	if rerr != nil {
		out.Problems = append(out.Problems, rerr.Error())
		return out, nil
	}
	var job api.Accepted
	if err := s.call(ctx, rNode, rName, http.MethodDelete, "/postgres/"+in.ReplicaInstance+"?volume=true", nil, &job.Body); err != nil {
		out.Problems = append(out.Problems, err.Error())
		return out, nil
	}
	out.Node, out.JobID = rNode, job.Body.JobID
	return out, nil
}

func (s *Service) standbyOnly(ctx context.Context, node, name, id, primary string) error {
	var inst postgres.PgInstance
	if err := s.call(ctx, node, name, http.MethodGet, "/postgres/"+id, nil, &inst); err != nil {
		return err
	}
	if inst.Standby == nil || inst.Standby.State == "promoted" {
		return api.Conflict("not_standby", inst.Name+" on "+name+" is not a standby any more: remove only the replica on the primary")
	}
	if inst.Standby.PrimaryInstance != primary {
		return api.Conflict("other_primary", inst.Name+" on "+name+" is a standby of another primary")
	}
	return nil
}

func (s *Service) removeReplica(ctx context.Context, node, name, primary, standby string) error {
	var rep postgres.PgReplication
	if err := s.call(ctx, node, name, http.MethodGet, "/postgres/"+primary+"/replication", nil, &rep); err != nil {
		return err
	}
	i := slices.IndexFunc(rep.Replicas, func(r postgres.PgReplica) bool { return r.ReplicaInstance == standby })
	if i < 0 {
		return nil
	}
	err := s.call(ctx, node, name, http.MethodDelete, "/postgres/"+primary+"/replicas/"+rep.Replicas[i].ID, nil, nil)
	var ce *CallError
	if errors.As(err, &ce) && ce.Status == http.StatusNotFound {
		return nil
	}
	return err
}

func (s *Service) Resync(ctx context.Context, in ReplResyncInput) error {
	pNode, pName, err := s.locate(ctx, in.PrimaryNode, in.PrimaryInstance)
	if err != nil {
		return err
	}
	rNode, rName, err := s.locate(ctx, in.ReplicaNode, in.ReplicaInstance)
	if err != nil {
		return err
	}
	if err := s.standbyOnly(ctx, rNode, rName, in.ReplicaInstance, in.PrimaryInstance); err != nil {
		return err
	}
	var prim postgres.PgInstance
	if err := s.call(ctx, pNode, pName, http.MethodGet, "/postgres/"+in.PrimaryInstance, nil, &prim); err != nil {
		return err
	}
	var pw struct {
		Password string `json:"password"`
	}
	if err := s.call(ctx, pNode, pName, http.MethodGet, "/postgres/"+in.PrimaryInstance+"/roles/"+prim.User+"/password", nil, &pw); err != nil {
		return err
	}
	return s.call(ctx, rNode, rName, http.MethodPut, "/postgres/"+in.ReplicaInstance+"/standby/login", map[string]string{"password": pw.Password}, nil)
}

type ReplPromoteInput struct {
	ReplicaNode     string `json:"replica_node,omitempty" doc:"Node of the standby; empty looks it up by the instance id"`
	ReplicaInstance string `json:"replica_instance" format:"uuid"`
	PrimaryDead     bool   `json:"primary_dead,omitempty" doc:"The primary is gone: promote without waiting for its last changes. The panel still fences it if it answers"`
}

type ReplPromoted struct {
	Node   string `json:"node" doc:"Standby node: pass it as node to waitJob"`
	JobID  string `json:"job_id" doc:"Promote job on the standby's node"`
	Fenced bool   `json:"fenced" doc:"The old primary was stopped and fenced"`
	LSN    string `json:"lsn,omitempty" doc:"Shutdown checkpoint the standby replays up to before it takes over"`
}

func (s *Service) Promote(ctx context.Context, in ReplPromoteInput) (*ReplPromoted, error) {
	rNode, rName, err := s.locate(ctx, in.ReplicaNode, in.ReplicaInstance)
	if err != nil {
		return nil, err
	}
	var standby postgres.PgInstance
	if err := s.call(ctx, rNode, rName, http.MethodGet, "/postgres/"+in.ReplicaInstance, nil, &standby); err != nil {
		return nil, err
	}
	if standby.Standby == nil || standby.Standby.State == "promoted" {
		return nil, api.Conflict("not_standby", standby.Name+" is not a standby")
	}
	if standby.Standby.State != "streaming" {
		return nil, api.Conflict("not_ready", "the data copy of "+standby.Name+" did not finish: there is nothing to promote")
	}
	out := &ReplPromoted{Node: rNode}
	pNode, pName, perr := s.locate(ctx, "", standby.Standby.PrimaryInstance)
	if ambiguous(perr) {
		return nil, perr
	}
	if perr == nil {
		var f postgres.PgFence
		ferr := s.call(ctx, pNode, pName, http.MethodPost, "/postgres/"+standby.Standby.PrimaryInstance+"/fence", map[string]string{"reason": "failover to " + rName + " / " + standby.Name}, &f)
		switch {
		case ferr == nil:
			out.Fenced = true
			if f.Clean && !in.PrimaryDead {
				out.LSN = f.LSN
			}
		case !in.PrimaryDead:
			return nil, fmt.Errorf("fence the primary on %s: %w", pName, ferr)
		}
	} else if !in.PrimaryDead {
		return nil, api.Conflict("primary_unreachable", perr.Error()+": promote with primary_dead if it is gone")
	}
	if out.LSN == "" && !in.PrimaryDead {
		return nil, api.Conflict("unclean_stop", "the primary did not stop cleanly, so its last changes are unknown: it stays fenced; promote with primary_dead to accept the loss, or unfence it")
	}
	body := postgres.PgPromoteInput{WaitLSN: out.LSN, PrimaryStopped: out.LSN == ""}
	var job api.Accepted
	if err := s.call(ctx, rNode, rName, http.MethodPost, "/postgres/"+in.ReplicaInstance+"/promote", body, &job.Body); err != nil {
		return nil, err
	}
	out.Node, out.JobID = rNode, job.Body.JobID
	return out, nil
}

func System(ctx context.Context) context.Context {
	return auth.WithPrincipal(ctx, &auth.Principal{Source: auth.SourceCLI, Actor: "system", Scopes: []string{"postgres:read", "postgres:write", auth.ScopeSudo}})
}

func (s *Service) Reconcile(ctx context.Context, _ bool) error {
	ctx = System(ctx)
	nodes, err := s.st.Q.ListNodes(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, n := range nodes {
		var list struct {
			Items []postgres.PgInstance `json:"items"`
		}
		if err := s.call(ctx, n.ID, n.Name, http.MethodGet, "/postgres", nil, &list); err != nil {
			continue
		}
		for _, i := range list.Items {
			if i.Standby == nil || i.Standby.State != "promoted" {
				continue
			}
			if err := s.fenceOld(ctx, n.Name+" / "+i.Name, i.Standby); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (s *Service) fenceOld(ctx context.Context, by string, sb *postgres.PgStandbyInfo) error {
	id := sb.PrimaryInstance
	node, name, old, err := s.find(ctx, id)
	if ambiguous(err) {
		return fmt.Errorf("fence the old primary of %s: %w", by, err)
	}
	running := err == nil && old.Fenced == nil && (old.Standby == nil || old.Standby.State == "promoted")
	unfenced := old.UnfencedAt != nil && sb.PromotedAt != nil && old.UnfencedAt.After(*sb.PromotedAt)
	if !running || unfenced {
		return nil
	}
	return s.call(ctx, node, name, http.MethodPost, "/postgres/"+id+"/fence", map[string]string{"reason": "found running after the failover to " + by}, nil)
}

func (s *Service) find(ctx context.Context, id string) (string, string, postgres.PgInstance, error) {
	var inst postgres.PgInstance
	node, name, err := s.locate(ctx, "", id)
	if err == nil {
		err = s.call(ctx, node, name, http.MethodGet, "/postgres/"+id, nil, &inst)
	}
	return node, name, inst, err
}

func ambiguous(err error) bool {
	var e *api.Error
	return errors.As(err, &e) && e.Code == "instance_ambiguous"
}
