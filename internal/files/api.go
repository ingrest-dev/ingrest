package files

import (
	"bufio"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/jobs"
)

const (
	JobArchive = "files.archive"
	JobExtract = "files.extract"
	JobFetch   = "files.fetch"
	tag        = "Files"
)

type filePathIn struct {
	Path string `query:"path" required:"true" maxLength:"4096" doc:"Absolute path"`
}

type fileListIn struct {
	Path   string `query:"path" required:"true" maxLength:"4096" doc:"Absolute path"`
	Q      string `query:"q" maxLength:"200" doc:"Only names containing this text, case-insensitive"`
	Offset int    `query:"offset" minimum:"0" default:"0"`
	Limit  int    `query:"limit" enum:"100,200,500,1000" default:"100"`
}

type dirUsageIn struct {
	Body struct {
		Paths []string `json:"paths" minItems:"1" maxItems:"1000" doc:"Absolute directory paths"`
	}
}

type dirUsageOut struct {
	Body struct {
		Items []DirUsage `json:"items"`
	}
}

type filePlacesOut struct {
	Body struct {
		Items []FilePlace `json:"items"`
	}
}

type fileListOut struct{ Body *FileListing }

type fileStatOut struct{ Body *FileEntry }

type fileContentOut struct{ Body *FileContent }

type fileWriteIn struct {
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
	Body     struct {
		Path    string `json:"path" maxLength:"4096"`
		Content string `json:"content"`
		Base    string `json:"base,omitempty" maxLength:"64" doc:"Hash returned by readFile; the save fails with 409 when the file changed since"`
		Create  bool   `json:"create,omitempty" doc:"Create a new file; fails when it exists"`
	}
}

type fileFetchIn struct {
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
	Body     struct {
		URL       string `json:"url" minLength:"8" maxLength:"2048" doc:"http or https address on the public internet"`
		Path      string `json:"path" maxLength:"4096" doc:"Absolute path of the file to create"`
		Overwrite bool   `json:"overwrite,omitempty" doc:"Replace an existing file"`
	}
}

type fileMkdirIn struct {
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
	Body     struct {
		Path    string `json:"path" maxLength:"4096"`
		Parents bool   `json:"parents,omitempty" doc:"Also create missing parent directories, like mkdir -p; an existing directory is then no error"`
	}
}

type fileMoveIn struct {
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
	Body     struct {
		From      string `json:"from" maxLength:"4096"`
		To        string `json:"to" maxLength:"4096"`
		Overwrite bool   `json:"overwrite,omitempty"`
	}
}

type fileDeleteIn struct {
	Body struct {
		Paths     []string `json:"paths" minItems:"1" maxItems:"1000"`
		Permanent bool     `json:"permanent,omitempty" doc:"Delete without moving to the trash"`
	}
}

type fileDeleteOut struct {
	Body struct {
		Trash []string `json:"trash" doc:"Trash item ids"`
	}
}

type fileChmodIn struct {
	Body struct {
		Paths     []string `json:"paths" minItems:"1" maxItems:"1000"`
		Mode      string   `json:"mode" pattern:"^0?[0-7]{3,4}$" example:"0644"`
		DirMode   string   `json:"dir_mode,omitempty" pattern:"^0?[0-7]{3,4}$" doc:"Mode for directories when recursive; defaults to mode"`
		Recursive bool     `json:"recursive,omitempty"`
	}
}

type fileChownIn struct {
	Body struct {
		Paths     []string `json:"paths" minItems:"1" maxItems:"1000"`
		Owner     string   `json:"owner,omitempty" maxLength:"64"`
		Group     string   `json:"group,omitempty" maxLength:"64"`
		Recursive bool     `json:"recursive,omitempty"`
	}
}

type fileSearchIn struct {
	Path  string `query:"path" required:"true" maxLength:"4096"`
	Q     string `query:"q" required:"true" minLength:"1" maxLength:"255" doc:"Part of the file name, case-insensitive"`
	Limit int    `query:"limit" minimum:"1" maximum:"500" default:"200"`
}

type fileSearchOut struct {
	Body struct {
		Items     []FileEntry `json:"items"`
		Truncated bool        `json:"truncated"`
	}
}

type fileArchiveIn struct {
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
	Body     struct {
		Paths  []string `json:"paths" minItems:"1" maxItems:"1000"`
		Dest   string   `json:"dest" maxLength:"4096" doc:"Archive path; the extension must match the format"`
		Format string   `json:"format" enum:"zip,tar.gz,tar.zst"`
	}
}

type fileExtractIn struct {
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
	Body     struct {
		Path      string `json:"path" maxLength:"4096"`
		Dest      string `json:"dest" maxLength:"4096" doc:"Target directory; created when missing"`
		Overwrite bool   `json:"overwrite,omitempty"`
	}
}

type fileTrashOut struct {
	Body struct {
		Items         []TrashItem `json:"items"`
		RetentionDays int         `json:"retention_days"`
	}
}

type fileTrashIn struct {
	ID string `path:"id" minLength:"36" maxLength:"36"`
}

type fileRestoreIn struct {
	ID       string `path:"id" minLength:"36" maxLength:"36"`
	RealPath string `query:"real_path" maxLength:"4096" doc:"Real target path, as named in the linked_path error: confirms a write that leaves the sites directory through a link"`
}

type fileRestoreOut struct{ Body *TrashItem }

type fileEmptyOut struct {
	Body struct {
		Removed int `json:"removed"`
	}
}

type FileAccount struct {
	Name   string `json:"name"`
	ID     int    `json:"id"`
	System bool   `json:"system" doc:"Service account: hidden from owner pickers by default"`
}

type fileOwnersOut struct {
	Body struct {
		Users  []FileAccount `json:"users"`
		Groups []FileAccount `json:"groups"`
	}
}

type fileEmpty struct{}

func sudoFrom(ctx context.Context) bool {
	p := auth.PrincipalFrom(ctx)
	return p != nil && sudoOf(p)
}

func panelFrom(ctx context.Context) bool {
	p := auth.PrincipalFrom(ctx)
	return p != nil && (p.Source == auth.SourceUI && p.IsSession() || p.Source == auth.SourceCLI && !p.Remote)
}

func sudoRead(ctx context.Context, svc *Service, path string) {
	if svc.NeedsSudo(path) {
		audit.Force(ctx)
		audit.SetTarget(ctx, path)
		audit.Detail(ctx, "sudo_read", true)
	}
}

func problem(err error) *api.Error {
	var fe *fielderr.Error
	var ae *api.Error
	var le *LinkedError
	switch {
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &fe):
		return api.Invalid("invalid", "body."+fe.Field, fe.Msg, fe.Error())
	case errors.As(err, &le):
		e := api.NewError(http.StatusConflict, "linked_path", le.Error())
		e.Errors = []*huma.ErrorDetail{{Location: "query.real_path", Message: "confirm the real path", Value: le.Real}}
		return e
	case errors.Is(err, ErrNotFound):
		return api.NewError(http.StatusNotFound, "not_found", "not found")
	case errors.Is(err, ErrProtected):
		return api.NewError(http.StatusForbidden, "protected", "panel data is protected: change it through the settings or the ingrest CLI")
	case errors.Is(err, ErrReadOnly):
		return api.NewError(http.StatusForbidden, "read_only", "this location is read-only")
	case errors.Is(err, ErrSudo):
		return api.NewError(http.StatusForbidden, "sudo_required", "confirm with a second factor to continue")
	case errors.Is(err, ErrExists):
		return api.NewError(http.StatusConflict, "exists", "a file with this name already exists")
	case errors.Is(err, ErrConflict):
		return api.NewError(http.StatusConflict, "changed", "the file changed since it was opened")
	case errors.Is(err, ErrNotDir):
		return api.NewError(http.StatusBadRequest, "not_dir", "not a directory")
	case errors.Is(err, ErrIsDir):
		return api.NewError(http.StatusBadRequest, "is_dir", "is a directory")
	case errors.Is(err, ErrBinary):
		return api.NewError(http.StatusBadRequest, "binary", "not a regular text file")
	case errors.Is(err, ErrTooLarge):
		return api.NewError(http.StatusRequestEntityTooLarge, "too_large", "the file is too large")
	case errors.Is(err, os.ErrPermission):
		return api.NewError(http.StatusForbidden, "permission", err.Error())
	}
	return api.NewError(http.StatusInternalServerError, "internal", "internal error")
}

func apiErr(err error) error {
	if err == nil {
		return nil
	}
	if p := problem(err); p.GetStatus() != http.StatusInternalServerError {
		return p
	}
	return err
}

func Register(r *api.Registry, svc *Service, runner *jobs.Runner) {
	runner.Register(jobs.Kind{Name: JobArchive, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p ArchiveParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return map[string]string{"path": p.Dest}, svc.Archive(ctx, run, p)
	}})
	runner.Register(jobs.Kind{Name: JobExtract, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p ExtractParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		return map[string]string{"path": p.Dest}, svc.Extract(ctx, run, p)
	}})

	runner.Register(jobs.Kind{Name: JobFetch, Handler: func(ctx context.Context, run *jobs.Run) (any, error) {
		var p FetchParams
		if err := run.Params(&p); err != nil {
			return nil, err
		}
		n, err := svc.Fetch(ctx, run, p)
		if err != nil {
			return nil, err
		}
		return map[string]any{"path": p.Path, "size": n}, nil
	}})

	api.Register(r, api.Op{
		ID: "getFilePlaces", Method: http.MethodGet, Path: "/files/places", Tag: tag, Scope: "files:read", ReadOnly: true, NoMCP: true,
		Summary: "Quick-access directories: sites, stacks, web server configs, logs, container volumes, panel data and the root",
	}, func(ctx context.Context, _ *fileEmpty) (*filePlacesOut, error) {
		out := &filePlacesOut{}
		out.Body.Items = svc.Places(ctx)
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "listFiles", Method: http.MethodGet, Path: "/files", Tag: tag, Scope: "files:read", ReadOnly: true,
		Summary:     "List a directory",
		Description: "Directories first, then files, by name, one page at a time; total counts every entry matching q. zone tells what the location allows: free (sites), sudo (writes and reads elsewhere, stacks included, need sudo), readonly (logs, generated web server configs, /proc, /sys, /dev; reading /proc, /sys and /dev needs sudo) or protected (panel data: tokens and MCP see names only; a browser session in sudo or the local socket reads and downloads single files; nothing changes it). Secret files (.env, .env.*) need sudo everywhere.",
	}, func(_ context.Context, in *fileListIn) (*fileListOut, error) {
		l, err := svc.List(in.Path, ListOptions{Query: in.Q, Offset: in.Offset, Limit: in.Limit})
		if err != nil {
			return nil, apiErr(err)
		}
		return &fileListOut{Body: l}, nil
	})

	api.Register(r, api.Op{
		ID: "computeDirUsage", Method: http.MethodPost, Path: "/files/usage", Tag: tag, Scope: "files:read", ReadOnly: true, NoAudit: true,
		Summary:     "Compute directory sizes",
		Description: "Walks each directory for up to 30 seconds in total, staying on its filesystem and skipping panel data, /proc, /sys and /dev, which return no item. Results are kept in memory and shown as usage in listFiles until the panel restarts.",
	}, func(ctx context.Context, in *dirUsageIn) (*dirUsageOut, error) {
		items, err := svc.Usage(ctx, in.Body.Paths)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &dirUsageOut{}
		out.Body.Items = items
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "statFile", Method: http.MethodGet, Path: "/files/stat", Tag: tag, Scope: "files:read", ReadOnly: true,
		Summary: "File or directory metadata",
	}, func(_ context.Context, in *filePathIn) (*fileStatOut, error) {
		e, err := svc.Stat(in.Path)
		if err != nil {
			return nil, apiErr(err)
		}
		return &fileStatOut{Body: e}, nil
	})

	api.Register(r, api.Op{
		ID: "readFile", Method: http.MethodGet, Path: "/files/content", Tag: tag, Scope: "files:read", ReadOnly: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary:     "Read a text file",
		Description: "Files up to 2 MiB are returned whole with a hash for optimistic saving; larger files return their last 256 KiB. Binary files return metadata only. Outside sites, logs and web server configs, and for .env files and /proc, /sys, /dev, the caller needs sudo; such reads are audited. Panel data is readable only by a browser session in sudo or the local socket.",
	}, func(ctx context.Context, in *filePathIn) (*fileContentOut, error) {
		c, err := svc.Read(in.Path, sudoFrom(ctx), panelFrom(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		sudoRead(ctx, svc, in.Path)
		return &fileContentOut{Body: c}, nil
	})

	api.Register(r, api.Op{
		ID: "writeFile", Method: http.MethodPut, Path: "/files/content", Tag: tag, Scope: "files:write", MaxBody: MaxWrite + 64<<10, Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary:     "Save a text file",
		Description: "Atomic write that keeps the mode and owner. New files inherit the owner of the directory. Outside sites, and for .env files, the caller needs sudo.",
	}, func(ctx context.Context, in *fileWriteIn) (*fileContentOut, error) {
		c, err := svc.Write(in.Body.Path, in.Body.Content, in.Body.Base, in.Body.Create, sudoFrom(ctx), in.RealPath)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, c.Path)
		audit.Detail(ctx, "size", c.Size)
		return &fileContentOut{Body: c}, nil
	})

	api.Register(r, api.Op{
		ID: "createDirectory", Method: http.MethodPost, Path: "/files/mkdir", Tag: tag, Scope: "files:write", Status: http.StatusNoContent, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Create a directory",
	}, func(ctx context.Context, in *fileMkdirIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.Body.Path)
		if in.Body.Parents {
			return nil, apiErr(svc.MkdirParents(in.Body.Path, sudoFrom(ctx), in.RealPath))
		}
		return nil, apiErr(svc.Mkdir(in.Body.Path, sudoFrom(ctx), in.RealPath))
	})

	api.Register(r, api.Op{
		ID: "moveFile", Method: http.MethodPost, Path: "/files/move", Tag: tag, Scope: "files:write", Status: http.StatusNoContent, Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Move or rename a file or directory",
	}, func(ctx context.Context, in *fileMoveIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.Body.From)
		audit.Detail(ctx, "to", in.Body.To)
		return nil, apiErr(svc.Move(in.Body.From, in.Body.To, in.Body.Overwrite, sudoFrom(ctx), in.RealPath))
	})

	api.Register(r, api.Op{
		ID: "copyFile", Method: http.MethodPost, Path: "/files/copy", Tag: tag, Scope: "files:write", Status: http.StatusNoContent, Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Copy a file or directory",
	}, func(ctx context.Context, in *fileMoveIn) (*struct{}, error) {
		audit.SetTarget(ctx, in.Body.From)
		audit.Detail(ctx, "to", in.Body.To)
		return nil, apiErr(svc.Copy(in.Body.From, in.Body.To, in.Body.Overwrite, sudoFrom(ctx), in.RealPath))
	})

	api.Register(r, api.Op{
		ID: "deleteFiles", Method: http.MethodPost, Path: "/files/delete", Tag: tag, Scope: "files:write", Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary:     "Delete files and directories",
		Description: "Moves them to the trash, where they are kept for 7 days, unless permanent is set.",
	}, func(ctx context.Context, in *fileDeleteIn) (*fileDeleteOut, error) {
		audit.SetTarget(ctx, strings.Join(in.Body.Paths, ", "))
		audit.Detail(ctx, "permanent", in.Body.Permanent)
		ids, err := svc.Delete(in.Body.Paths, in.Body.Permanent, sudoFrom(ctx), auth.ActorOf(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		out := &fileDeleteOut{}
		out.Body.Trash = ids
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "chmodFiles", Method: http.MethodPost, Path: "/files/chmod", Tag: tag, Scope: "files:write", Status: http.StatusNoContent, Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Change permissions", Description: "Setuid, setgid and sticky bits need sudo. Recursive changes skip panel data and .env files below the given folder: change a .env file on its own, with sudo. Keep site code read-only for the app (folders 755, files 644), give write access only to data folders such as uploads or cache, keep secrets such as .env at 640 with the app's group or 600 owned by the app's user, never use 777.",
	}, func(ctx context.Context, in *fileChmodIn) (*struct{}, error) {
		audit.SetTarget(ctx, strings.Join(in.Body.Paths, ", "))
		audit.Detail(ctx, "mode", in.Body.Mode)
		return nil, apiErr(svc.Chmod(in.Body.Paths, in.Body.Mode, in.Body.DirMode, in.Body.Recursive, sudoFrom(ctx)))
	})

	api.Register(r, api.Op{
		ID: "chownFiles", Method: http.MethodPost, Path: "/files/chown", Tag: tag, Scope: "files:write", Status: http.StatusNoContent, Destructive: true, Sudo: true,
		Summary: "Change owner and group", Description: "Keep site code owned by root; give the app's user only its data folders (uploads, cache, storage), never the whole site.",
	}, func(ctx context.Context, in *fileChownIn) (*struct{}, error) {
		audit.SetTarget(ctx, strings.Join(in.Body.Paths, ", "))
		audit.Detail(ctx, "owner", in.Body.Owner+":"+in.Body.Group)
		return nil, apiErr(svc.Chown(in.Body.Paths, in.Body.Owner, in.Body.Group, in.Body.Recursive, sudoFrom(ctx)))
	})

	api.Register(r, api.Op{
		ID: "getFileOwners", Method: http.MethodGet, Path: "/files/owners", Tag: tag, Scope: "files:read", ReadOnly: true, NoMCP: true,
		Summary: "Local users and groups for chown",
	}, func(context.Context, *fileEmpty) (*fileOwnersOut, error) {
		out := &fileOwnersOut{}
		out.Body.Users = accounts("/etc/passwd")
		out.Body.Groups = accounts("/etc/group")
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "searchFiles", Method: http.MethodGet, Path: "/files/search", Tag: tag, Scope: "files:read", ReadOnly: true,
		Summary:     "Find files by name",
		Description: "Walks the tree below path for up to 10 seconds, skipping panel data, /proc, /sys and /dev.",
	}, func(ctx context.Context, in *fileSearchIn) (*fileSearchOut, error) {
		items, truncated, err := svc.Search(ctx, in.Path, in.Q, in.Limit)
		if err != nil {
			return nil, apiErr(err)
		}
		out := &fileSearchOut{}
		out.Body.Items, out.Body.Truncated = items, truncated
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "downloadFile", Produces: []string{"application/octet-stream"}, Method: http.MethodGet, Path: "/files/download", Tag: tag, Scope: "files:read", ReadOnly: true, NoMCP: true,
		Summary:     "Download a file, or a directory as tar.gz",
		Description: "Outside sites, logs and web server configs, and for .env files and /proc, /sys, /dev, the caller needs sudo; such downloads are audited. Directory archives skip .env files without sudo and panel data always. Single panel data files: a browser session in sudo or the local socket only.",
	}, func(ctx context.Context, in *filePathIn) (*huma.StreamResponse, error) {
		real, st, f, err := svc.PrepareDownload(in.Path, sudoFrom(ctx), panelFrom(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		sudoRead(ctx, svc, in.Path)
		sudo := sudoFrom(ctx)
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			name := filepath.Base(real)
			if st.IsDir() {
				name += ".tar.gz"
			}
			hc.SetHeader("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
			if f == nil {
				hc.SetHeader("Content-Type", "application/octet-stream")
				bw := bufio.NewWriterSize(hc.BodyWriter(), 64<<10)
				_ = svc.WriteTarGz(ctx, bw, real, sudo)
				_ = bw.Flush()
				return
			}
			defer f.Close()
			hc.SetHeader("Content-Type", "application/octet-stream")
			hc.SetHeader("Content-Length", strconv.FormatInt(st.Size(), 10))
			hc.SetHeader("Last-Modified", st.ModTime().UTC().Format(http.TimeFormat))
			_, _ = io.Copy(hc.BodyWriter(), io.LimitReader(f, st.Size()))
		}}, nil
	})

	api.Register(r, api.Op{
		ID: "fetchFileURL", Method: http.MethodPost, Path: "/files/fetch", Tag: tag, Scope: "files:write", Status: http.StatusAccepted, Sudo: true, Destructive: true, External: true,
		Summary:     "Download a URL to a file on the server (job)",
		Description: "http and https only. Private, loopback and link-local addresses are refused, also after a redirect or a DNS change, and so are files over 512 MiB. The target must not exist unless overwrite is set.",
	}, func(ctx context.Context, in *fileFetchIn) (*api.Accepted, error) {
		p := FetchParams{URL: in.Body.URL, Path: in.Body.Path, Overwrite: in.Body.Overwrite, Confirmed: in.RealPath}
		if err := svc.PrepareFetch(&p, sudoFrom(ctx)); err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobFetch, Target: p.Path, LockKey: "files:" + p.Path, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, p.Path)
		audit.Detail(ctx, "host", fetchHost(p.URL))
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "archiveFiles", Method: http.MethodPost, Path: "/files/archive", Tag: tag, Scope: "files:write", Status: http.StatusAccepted, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Pack files into a zip, tar.gz or tar.zst archive (job)",
	}, func(ctx context.Context, in *fileArchiveIn) (*api.Accepted, error) {
		p := ArchiveParams{Paths: append([]string(nil), in.Body.Paths...), Dest: in.Body.Dest, Format: in.Body.Format, Confirmed: in.RealPath}
		if err := svc.PrepareArchive(&p, sudoFrom(ctx)); err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobArchive, Target: p.Dest, LockKey: "files:" + p.Dest, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, p.Dest)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "extractArchive", Method: http.MethodPost, Path: "/files/extract", Tag: tag, Scope: "files:write", Status: http.StatusAccepted, Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary:     "Extract a zip, tar, tar.gz or tar.zst archive (job)",
		Description: "Entries with absolute paths, .. or links leaving the target are skipped; existing files are kept unless overwrite is set.",
	}, func(ctx context.Context, in *fileExtractIn) (*api.Accepted, error) {
		p := ExtractParams{Path: in.Body.Path, Dest: in.Body.Dest, Overwrite: in.Body.Overwrite, Confirmed: in.RealPath}
		if err := svc.PrepareExtract(&p, sudoFrom(ctx)); err != nil {
			return nil, apiErr(err)
		}
		j, err := runner.Submit(ctx, jobs.Spec{Kind: JobExtract, Target: p.Dest, LockKey: "files:" + p.Dest, Params: p, Actor: auth.ActorOf(ctx)})
		if err != nil {
			return nil, err
		}
		audit.SetTarget(ctx, p.Path)
		audit.Detail(ctx, "dest", p.Dest)
		audit.Detail(ctx, "job", j.ID)
		return api.NewAccepted(j.ID, string(j.Status)), nil
	})

	api.Register(r, api.Op{
		ID: "listTrash", Method: http.MethodGet, Path: "/files/trash", Tag: tag, Scope: "files:read", ReadOnly: true,
		Summary: "Deleted files kept for 7 days",
	}, func(context.Context, *fileEmpty) (*fileTrashOut, error) {
		items, err := svc.Trash()
		if err != nil {
			return nil, err
		}
		out := &fileTrashOut{}
		out.Body.Items, out.Body.RetentionDays = items, int(TrashRetention/(24*time.Hour))
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "restoreTrashItem", Method: http.MethodPost, Path: "/files/trash/{id}/restore", Tag: tag, Scope: "files:write", SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Restore a deleted item to its original location",
	}, func(ctx context.Context, in *fileRestoreIn) (*fileRestoreOut, error) {
		item, err := svc.Restore(in.ID, sudoFrom(ctx), in.RealPath)
		if err != nil {
			return nil, apiErr(err)
		}
		audit.SetTarget(ctx, item.Path)
		return &fileRestoreOut{Body: item}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteTrashItem", Method: http.MethodDelete, Path: "/files/trash/{id}", Tag: tag, Scope: "files:write", Destructive: true, Status: http.StatusNoContent, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Delete a trash item permanently",
	}, func(ctx context.Context, in *fileTrashIn) (*struct{}, error) {
		return nil, apiErr(svc.Purge(in.ID, sudoFrom(ctx)))
	})

	api.Register(r, api.Op{
		ID: "emptyTrash", Method: http.MethodDelete, Path: "/files/trash", Tag: tag, Scope: "files:write", Destructive: true, SudoIf: "the path is outside the sites directory or is a .env file",
		Summary: "Delete everything in the trash permanently",
	}, func(ctx context.Context, _ *fileEmpty) (*fileEmptyOut, error) {
		n, err := svc.EmptyTrashFor(sudoFrom(ctx))
		if err != nil {
			return nil, apiErr(err)
		}
		audit.Detail(ctx, "removed", n)
		out := &fileEmptyOut{}
		out.Body.Removed = n
		return out, nil
	})
}

var userAccounts = map[string]bool{"root": true, "www-data": true, "ingrest-edge": true}

func accounts(path string) []FileAccount {
	f, err := os.Open(path)
	if err != nil {
		return []FileAccount{}
	}
	defer f.Close()
	out := []FileAccount{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Split(sc.Text(), ":")
		if len(fields) < 3 || fields[0] == "" || strings.HasPrefix(fields[0], "#") {
			continue
		}
		id, err := strconv.Atoi(fields[2])
		if err != nil {
			continue
		}
		system := !userAccounts[fields[0]] && (id < 1000 || id > 65533)
		out = append(out, FileAccount{Name: fields[0], ID: id, System: system})
	}
	return out
}
