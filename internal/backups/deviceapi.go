package backups

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
)

const (
	StorageKeyHeader  = "X-Ingrest-Storage-Key"
	DeviceChannelPath = api.Prefix + "/backups/device/{id}/channel"
)

type deviceIn struct {
	ID  string `path:"id" format:"uuid"`
	Key string `header:"X-Ingrest-Storage-Key" maxLength:"128" doc:"storage_key from createBackupDevice"`
}

type deviceCreateIn struct {
	Body BackupDeviceInput
}

type deviceCreateOut struct {
	Body *BackupDeviceCreated
}

type deviceUpdateIn struct {
	ID   string `path:"id" format:"uuid"`
	Key  string `header:"X-Ingrest-Storage-Key" maxLength:"128"`
	Body BackupDeviceUpdate
}

type deviceOut struct {
	Body *BackupDevice
}

type deviceSourcesOut struct {
	Body struct {
		Items []BackupDeviceSource `json:"items"`
	}
}

func deviceErr(err error) error {
	var fe *fielderr.Error
	switch {
	case errors.Is(err, ErrDeviceKey):
		return api.Forbidden("storage_key", err.Error())
	case errors.Is(err, ErrDeviceLimit), errors.Is(err, ErrOfferLimit):
		return api.Conflict("device_limit", err.Error())
	case errors.Is(err, ErrBusy):
		return api.Conflict("busy", err.Error())
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+strings.TrimPrefix(fe.Field, "spec."), fe.Msg, fe.Error())
	}
	return apiErr(err)
}

func (s *Service) databaseSources(ctx context.Context) []BackupDeviceSource {
	if s.deps.Databases == nil {
		return nil
	}
	var out []BackupDeviceSource
	list, err := s.deps.Databases.List(ctx)
	if err != nil {
		slog.Warn("backup sources: PostgreSQL", "err", err)
	}
	for _, inst := range list {
		if inst.State != "running" {
			continue
		}
		dbs, err := s.deps.Databases.Databases(ctx, inst.ID)
		if err != nil {
			slog.Warn("backup sources: databases", "instance", inst.Name, "err", err)
			continue
		}
		for _, d := range dbs {
			if !d.System {
				out = append(out, BackupDeviceSource{Source: BackupSource{Kind: SourcePG, Instance: inst.ID, Database: d.Name}, Name: inst.Name + "/" + d.Name, Size: &d.Size, Default: true})
			}
		}
	}
	return out
}

func (s *Service) volumeSources(ctx context.Context) []BackupDeviceSource {
	if s.deps.Containers == nil {
		return nil
	}
	var out []BackupDeviceSource
	list, err := s.deps.Containers.ListVolumes(ctx)
	if err != nil {
		slog.Warn("backup sources: volumes", "err", err)
	}
	for _, v := range list {
		if v.System || strings.Contains(v.Runtime, "@") || v.Anonymous && len(v.Containers) == 0 {
			continue
		}
		names := make([]string, 0, len(v.Containers))
		for _, c := range v.Containers {
			names = append(names, c.Name)
		}
		it := BackupDeviceSource{Source: BackupSource{Kind: SourceVolume, Runtime: "docker", Volume: v.Name}, Name: v.Name, Note: strings.Join(names, ", "), Default: true}
		if v.Size >= 0 {
			it.Size = &v.Size
		}
		out = append(out, it)
	}
	return out
}

func (s *Service) DeviceSources(ctx context.Context) []BackupDeviceSource {
	out := slices.Concat(s.databaseSources(ctx), s.volumeSources(ctx))
	for _, dir := range s.deps.ForeignRoots {
		if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
			out = append(out, BackupDeviceSource{Source: BackupSource{Kind: SourcePath, Path: dir}, Name: dir, Default: true})
		}
	}
	return append(out, BackupDeviceSource{Source: BackupSource{Kind: SourcePanel}, Name: panelLabel, Default: true})
}

func registerDevices(r *api.Registry, svc *Service, tag string) {
	const path = "/backups/device"
	api.Register(r, api.Op{
		ID: "listBackupDeviceSources", Method: http.MethodGet, Path: path + "/sources", Tag: tag, Scope: auth.ScopeBackupsDevice, ReadOnly: true, NoMCP: true,
		Summary: "What a computer with Ingrest Desktop can keep copies of",
	}, func(ctx context.Context, _ *struct{}) (*deviceSourcesOut, error) {
		out := &deviceSourcesOut{}
		out.Body.Items = svc.DeviceSources(ctx)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createBackupDevice", Method: http.MethodPost, Path: path, Tag: tag, Scope: auth.ScopeBackupsDevice, NoMCP: true, Status: http.StatusCreated,
		Summary:     "Start keeping backups on a computer with Ingrest Desktop",
		Description: "Creates a storage of kind device and a backup set of its own. The server writes the copies through a channel the app opens; the app decides how long they are kept. Commands before and after a backup are not accepted here.",
	}, func(ctx context.Context, in *deviceCreateIn) (*deviceCreateOut, error) {
		out, name, err := svc.CreateDevice(ctx, in.Body)
		if err != nil {
			return nil, deviceErr(err)
		}
		audit.SetTarget(ctx, name)
		audit.Detail(ctx, "name", name)
		audit.Detail(ctx, "platform", in.Body.Platform)
		audit.Detail(ctx, "sources", len(in.Body.Sources))
		return &deviceCreateOut{Body: out}, nil
	})

	api.Register(r, api.Op{
		ID: "getBackupDevice", Method: http.MethodGet, Path: path + "/{id}", Tag: tag, Scope: auth.ScopeBackupsDevice, ReadOnly: true, NoMCP: true,
		Summary: "Backups on a computer: settings, the next and the last run",
	}, func(ctx context.Context, in *deviceIn) (*deviceOut, error) {
		d, err := svc.Device(ctx, in.ID, in.Key)
		if err != nil {
			return nil, deviceErr(err)
		}
		return &deviceOut{Body: d}, nil
	})

	api.Register(r, api.Op{
		ID: "updateBackupDevice", Method: http.MethodPut, Path: path + "/{id}", Tag: tag, Scope: auth.ScopeBackupsDevice, NoMCP: true, Idempotent: true,
		Summary: "Change what is backed up to a computer and when",
	}, func(ctx context.Context, in *deviceUpdateIn) (*deviceOut, error) {
		d, err := svc.UpdateDevice(ctx, in.ID, in.Key, in.Body)
		if err != nil {
			return nil, deviceErr(err)
		}
		audit.SetTarget(ctx, d.Name)
		audit.Detail(ctx, "enabled", d.Enabled)
		audit.Detail(ctx, "sources", len(d.Sources))
		return &deviceOut{Body: d}, nil
	})

	api.Register(r, api.Op{
		ID: "runBackupDevice", Method: http.MethodPost, Path: path + "/{id}/run", Tag: tag, Scope: auth.ScopeBackupsDevice, NoMCP: true, Status: http.StatusAccepted, External: true,
		Summary: "Back up to a computer now; its channel must be open",
	}, func(ctx context.Context, in *deviceIn) (*deviceOut, error) {
		_, name, err := svc.RunDevice(ctx, in.ID, in.Key, auth.ActorOf(ctx))
		if err != nil {
			return nil, deviceErr(err)
		}
		audit.SetTarget(ctx, name)
		d, err := svc.Device(ctx, in.ID, in.Key)
		if err != nil {
			return nil, deviceErr(err)
		}
		return &deviceOut{Body: d}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteBackupDevice", Method: http.MethodDelete, Path: path + "/{id}", Tag: tag, Scope: auth.ScopeBackupsDevice, NoMCP: true, Status: http.StatusNoContent,
		Summary: "Stop keeping backups on a computer; the copies on it stay",
	}, func(ctx context.Context, in *deviceIn) (*struct{}, error) {
		name, err := svc.DeleteDevice(ctx, in.ID, in.Key)
		if err != nil {
			return nil, deviceErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})
	registerOffers(r, svc, tag)
}

func refuseChannel(w http.ResponseWriter, err error) {
	var se *api.Error
	if !errors.As(err, &se) {
		slog.Error("backup device channel", "err", err)
	}
	api.WriteProblem(w, err)
}

func channelAllowed(ctx context.Context) error {
	p := auth.PrincipalFrom(ctx)
	switch {
	case p == nil:
		return api.Unauthorized()
	case !p.MayRun(auth.ScopeBackupsDevice):
		return api.Forbidden("scope", "the token has no scope "+auth.ScopeBackupsDevice)
	}
	return nil
}

func (s *Service) serveChannel(w http.ResponseWriter, r *http.Request, port *devlink.Port, name string, up func()) {
	sess, err := devlink.Accept(r.Context(), w, r)
	if err != nil {
		slog.Debug("backup device channel", "name", name, "err", err)
		return
	}
	_ = port.Attach(r.Context(), sess, func() {
		s.changed("backupDeviceConnected", name)
		up()
	})
	s.changed("backupDeviceDisconnected", name)
}

func (s *Service) DeviceChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := channelAllowed(ctx); err != nil {
		refuseChannel(w, err)
		return
	}
	st, set, err := s.deviceRow(ctx, r.PathValue("id"), r.Header.Get(StorageKeyHeader))
	if err != nil {
		refuseChannel(w, deviceErr(err))
		return
	}
	live, err := s.liveDevice(st.ID, set.ID)
	if err != nil {
		refuseChannel(w, err)
		return
	}
	if _, err := s.storageRow(ctx, st.ID); err != nil {
		if errors.Is(err, ErrNotFound) {
			s.dropDevice(st.ID)
		}
		refuseChannel(w, deviceErr(err))
		return
	}
	s.serveChannel(w, r, live.port, st.Name, s.poke)
}
