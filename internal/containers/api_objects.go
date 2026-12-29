package containers

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

type imagesOut struct {
	Body struct {
		Items    []ImageItem `json:"items"`
		Warnings []string    `json:"warnings" doc:"Runtimes that could not be read"`
	}
}

type networksOut struct {
	Body struct {
		Items    []NetworkItem `json:"items"`
		Warnings []string      `json:"warnings" doc:"Runtimes that could not be read"`
	}
}

type networkOut struct {
	Body NetworkItem
}

type volumesOut struct {
	Body struct {
		Items    []VolumeItem `json:"items"`
		Warnings []string     `json:"warnings" doc:"Runtimes that could not be read"`
	}
}

type volumeOut struct {
	Body VolumeItem
}

type diskUsageOut struct {
	Body struct {
		Items []DiskUsageItem `json:"items"`
	}
}

type prunePreviewOut struct {
	Body struct {
		Categories []PruneCategory `json:"categories"`
		Warnings   []string        `json:"warnings" doc:"Runtimes or data that could not be read"`
	}
}

type ageHours struct {
	Value int
	set   bool
}

func (a *ageHours) Receiver() reflect.Value { return reflect.ValueOf(&a.Value).Elem() }

func (a *ageHours) OnParamSet(set bool, _ any) { a.set = set }

func (ageHours) Schema(r huma.Registry) *huma.Schema {
	return huma.SchemaFromType(r, reflect.TypeFor[int]())
}

func (a ageHours) hours() int {
	if !a.set {
		return -1
	}
	return a.Value
}

func pruneOptions(hours int) PruneOptions {
	if hours < 0 {
		return PruneOptions{}
	}
	d := time.Duration(hours) * time.Hour
	return PruneOptions{MinAge: &d}
}

type PrunePreviewIn struct {
	MinAgeHours ageHours `query:"min_age_hours" minimum:"-1" maximum:"8760" doc:"Keep objects younger than this; -1 or no value uses the age guard from the container settings"`
}

type pruneIn struct {
	PrunePreviewIn
	Body struct {
		Categories []string `json:"categories" minItems:"1" maxItems:"6" uniqueItems:"true" enum:"containers,dangling,images,networks,build_cache,volumes"`
	}
}

type imageRemoveIn struct {
	ID      string `path:"id" minLength:"1" maxLength:"512" doc:"Image id or tag"`
	Runtime string `query:"runtime" required:"true" pattern:"^docker(@[a-z_][a-z0-9_-]{0,31})?$" doc:"docker or docker@<user> for rootless Docker"`
	Force   bool   `query:"force" doc:"Remove even when stopped containers use the image"`
}

type pullIn struct {
	Body struct {
		Image      string `json:"image" minLength:"1" maxLength:"512" doc:"Image reference; the tag defaults to latest"`
		Runtime    string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
		RegistryID string `json:"registry_id,omitempty" doc:"Registry credentials; by default the registry matching the image host is used"`
	}
}

type networkCreateIn struct {
	Body struct {
		Runtime  string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
		Name     string `json:"name" minLength:"1" maxLength:"128"`
		Subnet   string `json:"subnet,omitempty" doc:"CIDR; picked by the runtime when empty"`
		Gateway  string `json:"gateway,omitempty"`
		Internal bool   `json:"internal,omitempty" doc:"No outbound connectivity"`
		IPv6     bool   `json:"ipv6,omitempty"`
	}
}

type objectRemoveIn struct {
	ID      string `path:"id" minLength:"1" maxLength:"128" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_.-]*$"`
	Runtime string `query:"runtime" required:"true" pattern:"^docker(@[a-z_][a-z0-9_-]{0,31})?$" doc:"docker or docker@<user> for rootless Docker"`
}

type volumeCreateIn struct {
	Body struct {
		Runtime string `json:"runtime" doc:"docker or docker@<user> for rootless Docker"`
		Name    string `json:"name" minLength:"1" maxLength:"128"`
	}
}

func objectErr(err error) error {
	switch {
	case errors.Is(err, ErrProtected):
		return api.Forbidden("protected", "the object is a runtime default or used by a panel system container")
	case errors.Is(err, ErrInUse):
		return api.Conflict("in_use", "the object is used by containers")
	}
	return apiErr(err)
}

func registerObjects(r *api.Registry, svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobPrune, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p PruneParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return svc.RunPrune(ctx, run, p)
	}})
	runner.Register(jobs.Kind{Name: JobPull, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p PullParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return svc.Pull(ctx, run, p)
	}})

	api.Register(r, api.Op{
		ID: "listImages", Method: http.MethodGet, Path: "/images", Tag: "Images", Scope: "containers:read", ReadOnly: true,
		Summary: "Images of every runtime with tags, size and the containers using them",
	}, func(ctx context.Context, _ *ctrEmpty) (*imagesOut, error) {
		items, warns, err := svc.listImages(ctx)
		if err != nil {
			return nil, err
		}
		out := &imagesOut{}
		out.Body.Items, out.Body.Warnings = items, warns
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "pullImage", Method: http.MethodPost, Path: "/images/pull", Tag: "Images", Scope: "containers:write", Status: http.StatusAccepted, External: true,
		Summary:     "Pull an image",
		Description: "Runs as a job; the log reports per-layer progress as `<layer>: <status> <current>/<total>`.",
	}, func(ctx context.Context, in *pullIn) (*api.Accepted, error) {
		p := PullParams{Image: in.Body.Image, Runtime: in.Body.Runtime, RegistryID: in.Body.RegistryID}
		if err := svc.CheckPull(ctx, &p); err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobPull, Target: p.Image, LockKey: "pull:" + p.Runtime + ":" + p.Image, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, p.Image)
		audit.Detail(ctx, "runtime", p.Runtime)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "deleteImage", Method: http.MethodDelete, Path: "/images/{id}", Tag: "Images", Scope: "containers:write", Destructive: true, Idempotent: true,
		Summary:     "Remove an image",
		Description: "Images used by containers need force; images of panel system containers cannot be removed.",
	}, func(ctx context.Context, in *imageRemoveIn) (*ctrEmpty, error) {
		audit.SetTarget(ctx, in.ID)
		it, err := svc.RemoveImage(ctx, in.Runtime, in.ID, in.Force)
		if err != nil {
			return nil, objectErr(err)
		}
		audit.Detail(ctx, "runtime", in.Runtime)
		audit.Detail(ctx, "tags", it.Tags)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listNetworks", Method: http.MethodGet, Path: "/networks", Tag: "Networks", Scope: "containers:read", ReadOnly: true,
		Summary: "Networks of every runtime with subnets and attached containers",
	}, func(ctx context.Context, _ *ctrEmpty) (*networksOut, error) {
		items, warns, err := svc.listNetworks(ctx)
		if err != nil {
			return nil, err
		}
		out := &networksOut{}
		out.Body.Items, out.Body.Warnings = items, warns
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createNetwork", Method: http.MethodPost, Path: "/networks", Tag: "Networks", Scope: "containers:write", Status: http.StatusCreated,
		Summary: "Create a bridge network",
	}, func(ctx context.Context, in *networkCreateIn) (*networkOut, error) {
		b := in.Body
		it, err := svc.CreateNetwork(ctx, NetworkSpec{Runtime: b.Runtime, Name: b.Name, Subnet: b.Subnet, Gateway: b.Gateway, Internal: b.Internal, IPv6: b.IPv6})
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, it.Name)
		audit.Detail(ctx, "runtime", it.Runtime)
		return &networkOut{Body: it}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteNetwork", Method: http.MethodDelete, Path: "/networks/{id}", Tag: "Networks", Scope: "containers:write", Destructive: true, Idempotent: true,
		Summary:     "Remove a network",
		Description: "Default networks, networks of panel system containers and networks with containers cannot be removed.",
	}, func(ctx context.Context, in *objectRemoveIn) (*ctrEmpty, error) {
		audit.SetTarget(ctx, in.ID)
		it, err := svc.RemoveNetwork(ctx, in.Runtime, in.ID)
		if err != nil {
			return nil, objectErr(err)
		}
		audit.Detail(ctx, "runtime", in.Runtime)
		audit.Detail(ctx, "name", it.Name)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "listVolumes", Method: http.MethodGet, Path: "/volumes", Tag: "Volumes", Scope: "containers:read", ReadOnly: true,
		Summary: "Volumes of every runtime with size and the containers mounting them",
	}, func(ctx context.Context, _ *ctrEmpty) (*volumesOut, error) {
		items, warns, err := svc.listVolumes(ctx)
		if err != nil {
			return nil, err
		}
		out := &volumesOut{}
		out.Body.Items, out.Body.Warnings = items, warns
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createVolume", Method: http.MethodPost, Path: "/volumes", Tag: "Volumes", Scope: "containers:write", Status: http.StatusCreated,
		Summary: "Create a local volume",
	}, func(ctx context.Context, in *volumeCreateIn) (*volumeOut, error) {
		it, err := svc.CreateVolume(ctx, in.Body.Runtime, in.Body.Name)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, it.Name)
		audit.Detail(ctx, "runtime", it.Runtime)
		return &volumeOut{Body: it}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteVolume", Method: http.MethodDelete, Path: "/volumes/{id}", Tag: "Volumes", Scope: "containers:write", Sudo: true, Destructive: true, Idempotent: true,
		Summary:     "Remove a volume and its data",
		Description: "Volumes mounted by containers (running or stopped) cannot be removed.",
	}, func(ctx context.Context, in *objectRemoveIn) (*ctrEmpty, error) {
		audit.SetTarget(ctx, in.ID)
		if _, err := svc.RemoveVolume(ctx, in.Runtime, in.ID); err != nil {
			return nil, objectErr(err)
		}
		audit.Detail(ctx, "runtime", in.Runtime)
		return nil, nil
	})

	api.Register(r, api.Op{
		ID: "getDiskUsage", Method: http.MethodGet, Path: "/disk-usage", Tag: "Images", Scope: "containers:read", ReadOnly: true,
		Summary: "Disk used by images, build cache, volumes and containers per runtime",
	}, func(ctx context.Context, _ *ctrEmpty) (*diskUsageOut, error) {
		items, err := svc.DiskUsage(ctx)
		if err != nil {
			return nil, err
		}
		out := &diskUsageOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "previewPrune", Method: http.MethodGet, Path: "/prune", Tag: "Images", Scope: "containers:read", ReadOnly: true,
		Summary:     "What a prune would remove, per category",
		Description: "Panel system containers, their images, networks and volumes, runtime default networks and volumes included in a backup set are never included. Objects younger than the age guard are kept and counted in `young`.",
	}, func(ctx context.Context, in *PrunePreviewIn) (*prunePreviewOut, error) {
		cats, warns, err := svc.prunePreview(ctx, pruneOptions(in.MinAgeHours.hours()))
		if err != nil {
			return nil, err
		}
		out := &prunePreviewOut{}
		out.Body.Categories, out.Body.Warnings = cats, warns
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "prune", Method: http.MethodPost, Path: "/prune", Tag: "Images", Scope: "containers:write", Destructive: true, SudoIf: "categories includes volumes", Status: http.StatusAccepted,
		Summary:     "Remove unused objects of the selected categories",
		Description: "Runs as a job: removes exactly what the preview lists when the job starts; the log reports failures per object and the result holds the totals.",
	}, func(ctx context.Context, in *pruneIn) (*api.Accepted, error) {
		if slices.Contains(in.Body.Categories, PruneVolumes) {
			if !auth.Elevated(ctx) {
				return nil, api.Forbidden("sudo_required", "removing volumes needs sudo")
			}
		}
		audit.Detail(ctx, "categories", in.Body.Categories)
		return svc.submitPrune(ctx, runner, PruneParams{Categories: in.Body.Categories, MinAgeHours: in.MinAgeHours.hours()})
	})
}
