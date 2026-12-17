package apps

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/store/db"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

type AppDeployPlan struct {
	Builder        string          `json:"builder"`
	Runtime        string          `json:"runtime,omitempty"`
	Strategy       string          `json:"strategy,omitempty" doc:"zero: the new release starts next to the live one; recreate: the live one stops first (compose apps restart the services that changed)"`
	Downtime       bool            `json:"downtime" doc:"The live release stops before the new one passes its health check"`
	Port           int             `json:"port,omitempty"`
	Health         string          `json:"health,omitempty" doc:"HTTP path checked before the switch, or tcp when the port only has to accept connections"`
	HealthTimeout  int             `json:"health_timeout,omitempty"`
	ReleaseCommand string          `json:"release_command,omitempty" doc:"Runs once in the new image before traffic switches, such as database migrations"`
	AutoRollback   bool            `json:"auto_rollback,omitempty"`
	Domain         string          `json:"domain,omitempty"`
	Current        *AppDeployPoint `json:"current,omitempty" doc:"Live release; absent on the first deploy"`
	Target         AppDeployPoint  `json:"target"`
	Same           bool            `json:"same,omitempty" doc:"The target commit, or an image pinned by digest, is live already; the deploy builds and rolls it out again. A tag of an image app may point to a new image: not marked"`
	Pending        *AppDeployPoint `json:"pending,omitempty" doc:"A release queued or building now; this deploy waits for it"`
}

type AppDeployPoint struct {
	Seq     int    `json:"seq,omitempty"`
	Ref     string `json:"ref,omitempty"`
	Commit  string `json:"commit,omitempty"`
	Message string `json:"message,omitempty"`
	Image   string `json:"image,omitempty"`
	Error   string `json:"error,omitempty" doc:"Why the target commit is not known"`
}

func (s *Service) DeployPlan(ctx context.Context, id, ref string) (*AppDeployPlan, error) {
	r, err := s.row(ctx, id)
	if err != nil {
		return nil, err
	}
	a, err := s.view(ctx, r)
	if err != nil {
		return nil, err
	}
	sp, run := a.Spec, a.Spec.Run
	p := &AppDeployPlan{
		Builder: sp.Build.Builder, Runtime: run.Runtime, Strategy: run.Strategy, Port: run.Port, Health: run.Health,
		HealthTimeout: run.HealthTimeout, ReleaseCommand: run.Release, AutoRollback: run.AutoRollback, Domain: run.Domain,
	}
	if p.Port > 0 {
		p.Health = cmp.Or(p.Health, "tcp")
		p.HealthTimeout = cmp.Or(p.HealthTimeout, defaultHealthTimeout)
	} else {
		p.HealthTimeout = 0
	}
	if c := a.Current; c != nil {
		p.Current = &AppDeployPoint{Seq: c.Seq, Ref: c.Ref, Commit: c.Commit, Message: textx.Cut(c.Message, 120), Image: c.Image}
		p.Downtime = run.Strategy == "recreate" && a.ContainerState == ""
	}
	if l := a.Latest; l != nil && (l.Status == "queued" || l.Status == "building" || l.Status == "deploying") {
		p.Pending = &AppDeployPoint{Seq: l.Seq, Ref: l.Ref, Commit: l.Commit}
	}
	if sp.Prebuilt() {
		p.Target = AppDeployPoint{Ref: sp.Build.Image, Image: sp.Build.Image}
		p.Same = p.Current != nil && p.Current.Ref == sp.Build.Image && strings.Contains(sp.Build.Image, "@sha256:")
		return p, nil
	}
	p.Target = s.target(ctx, r, sp, ref)
	p.Same = p.Current != nil && p.Target.Commit != "" && p.Target.Commit == p.Current.Commit
	return p, nil
}

func (s *Service) target(ctx context.Context, r db.App, sp AppSpec, ref string) AppDeployPoint {
	t := AppDeployPoint{Ref: ref}
	if t.Ref == "" {
		t.Ref = sp.Source.Branch
	}
	cred, err := s.credentials(ctx, r)
	if err != nil {
		t.Error = textx.Cut(err.Error(), 200)
		return t
	}
	refs, err := RemoteHashes(ctx, sp.Source, cred)
	if err != nil {
		t.Error = textx.Cut(err.Error(), 200)
		return t
	}
	if ref == "" && sp.Source.Trigger == "tag" {
		var tags []string
		for name := range refs {
			if tag, ok := strings.CutPrefix(name, "refs/tags/"); ok {
				tags = append(tags, tag)
			}
		}
		if t.Ref = latestTag(tags, sp.Source.Branch); t.Ref == "" {
			t.Ref, t.Error = sp.Source.Branch, "no tag matches "+sp.Source.Branch
			return t
		}
		t.Commit = refs["refs/tags/"+t.Ref]
		return t
	}
	names := []string{"refs/heads/" + t.Ref, "refs/tags/" + t.Ref}
	if sp.Source.Trigger == "tag" {
		slices.Reverse(names)
	}
	if strings.HasPrefix(t.Ref, "refs/") {
		names = []string{t.Ref}
	}
	for _, name := range names {
		if sha, ok := refs[name]; ok {
			t.Commit = sha
			return t
		}
	}
	t.Error = fmt.Sprintf("%s is not in the repository", t.Ref)
	return t
}
