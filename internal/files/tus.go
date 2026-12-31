package files

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/httpx"
)

const (
	UploadPath    = api.Prefix + "/files/uploads"
	tusVersion    = "1.0.0"
	MaxUpload     = 64 << 30
	uploadMaxAge  = 24 * time.Hour
	uploadScope   = "files:write"
	uploadContent = "application/offset+octet-stream"
)

type upload struct {
	ID        string    `json:"id"`
	Dir       string    `json:"dir"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	Rel       string    `json:"rel,omitempty"`
	Bundle    bool      `json:"bundle,omitempty"`
	Overwrite bool      `json:"overwrite"`
	Actor     string    `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
	skipped   int
}

type Uploads struct {
	s        *Service
	audit    *audit.Recorder
	onChange func(path string)
	mu       sync.Mutex
	busy     map[string]bool
}

func NewUploads(s *Service, rec *audit.Recorder, onChange func(path string)) *Uploads {
	return &Uploads{s: s, audit: rec, onChange: onChange, busy: map[string]bool{}}
}

func (u *Uploads) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Tus-Resumable", tusVersion)
	if r.Method == http.MethodOptions {
		w.Header().Set("Tus-Version", tusVersion)
		w.Header().Set("Tus-Extension", "creation,termination")
		w.Header().Set("Tus-Max-Size", strconv.FormatInt(MaxUpload, 10))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	p := auth.PrincipalFrom(r.Context())
	if err := authorizeUpload(r, p); err != nil {
		writeProblem(w, err)
		return
	}
	if r.Header.Get("Tus-Resumable") != tusVersion {
		w.Header().Set("Tus-Version", tusVersion)
		writeProblem(w, api.NewError(http.StatusPreconditionFailed, "tus_version", "Tus-Resumable 1.0.0 is required"))
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, UploadPath), "/")
	switch {
	case id == "" && r.Method == http.MethodPost:
		u.create(w, r, p)
	case id != "" && r.Method == http.MethodHead:
		u.head(w, id, p)
	case id != "" && r.Method == http.MethodPatch:
		u.patch(w, r, id, p)
	case id != "" && r.Method == http.MethodDelete:
		u.terminate(w, id, p)
	default:
		writeProblem(w, api.NewError(http.StatusMethodNotAllowed, "method", "method not allowed"))
	}
}

func authorizeUpload(r *http.Request, p *auth.Principal) error {
	if p == nil {
		return api.Unauthorized()
	}
	if p.IsSession() && p.Source == auth.SourceUI && r.Method != http.MethodHead && !api.CSRFValid(r.Header.Get(api.CSRFHeader), p.CSRFToken) {
		return api.Forbidden("csrf", "missing or invalid CSRF token")
	}
	if !p.Allows(uploadScope) {
		return api.Forbidden("scope", "token lacks scope "+uploadScope)
	}
	if p.Source == auth.SourceToken && !p.Allows(auth.ScopeSudo) {
		return api.Forbidden("scope", "uploads write files like writeFile, a destructive operation: tokens need scope "+auth.ScopeSudo)
	}
	return nil
}

func sudoOf(p *auth.Principal) bool { return p.Elevated(time.Now()) }

func parseMetadata(h string) map[string]string {
	out := map[string]string{}
	for _, pair := range strings.Split(h, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(pair), " ")
		if k == "" {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(v)
		if err == nil {
			out[k] = string(b)
		}
	}
	return out
}

func (u *Uploads) create(w http.ResponseWriter, r *http.Request, p *auth.Principal) {
	size, err := strconv.ParseInt(r.Header.Get("Upload-Length"), 10, 64)
	if err != nil || size < 0 {
		writeProblem(w, api.BadRequest("invalid", "Upload-Length is required"))
		return
	}
	if size > MaxUpload {
		writeProblem(w, api.NewError(http.StatusRequestEntityTooLarge, "too_large", "upload exceeds the maximum size"))
		return
	}
	u.Prune()
	meta := parseMetadata(r.Header.Get("Upload-Metadata"))
	up := upload{ID: uuid.Must(uuid.NewV7()).String(), Name: meta["filename"], Size: size, Bundle: meta["bundle"] == "1", Overwrite: meta["overwrite"] == "1", Actor: p.Actor, CreatedAt: u.s.now().UTC()}
	dir, err := clean("dir", meta["dir"])
	if err == nil {
		up.Rel, err = cleanRel(meta["relative"])
	}
	if err == nil {
		err = validName("filename", up.Name)
	}
	if err == nil {
		up.Dir = resolved(dir)
		err = u.s.checkWrite(up.target(), sudoOf(p))
	}
	if err == nil {
		err = u.s.checkTarget(dir, up.Dir, sudoOf(p), meta["real_path"])
	}
	if err == nil {
		if st, serr := os.Stat(up.Dir); serr != nil || !st.IsDir() {
			err = ErrNotDir
		}
	}
	if err == nil && !up.Overwrite && !up.Bundle {
		if _, serr := os.Lstat(up.target()); serr == nil {
			err = ErrExists
		}
	}
	if err != nil {
		writeProblem(w, problem(err))
		return
	}
	ur, err := openDirs(u.s.upload, true, 0o700)
	if err != nil {
		writeProblem(w, err)
		return
	}
	free := freeSpace(ur)
	closeRoot(ur)
	if free >= 0 && size > free-diskReserve {
		writeProblem(w, api.NewError(http.StatusInsufficientStorage, "no_space", "not enough free disk space for this upload"))
		return
	}
	b, _ := json.Marshal(up)
	if err := os.WriteFile(u.metaPath(up.ID), b, 0o600); err != nil {
		writeProblem(w, err)
		return
	}
	if err := os.WriteFile(u.dataPath(up.ID), nil, 0o600); err != nil {
		writeProblem(w, err)
		return
	}
	w.Header().Set("Location", UploadPath+"/"+up.ID)
	w.Header().Set("Upload-Offset", "0")
	if size == 0 {
		if err := u.finish(r.Context(), &up, p); err != nil {
			writeProblem(w, problem(err))
			return
		}
	}
	w.WriteHeader(http.StatusCreated)
}

func cleanRel(rel string) (string, error) {
	rel = strings.Trim(rel, "/")
	if rel == "" {
		return "", nil
	}
	parts := strings.Split(rel, "/")
	if len(parts) > 64 {
		return "", invalid("relative", "too deep")
	}
	for _, part := range parts {
		if err := validName("relative", part); err != nil {
			return "", err
		}
	}
	return filepath.Join(parts...), nil
}

func (up *upload) dir() string { return filepath.Join(up.Dir, up.Rel) }

func (up *upload) target() string {
	if up.Bundle {
		return up.dir()
	}
	return filepath.Join(up.dir(), up.Name)
}

func (u *Uploads) metaPath(id string) string { return filepath.Join(u.s.upload, id+".json") }

func (u *Uploads) dataPath(id string) string { return filepath.Join(u.s.upload, id+".part") }

func (u *Uploads) load(id string, p *auth.Principal) (*upload, int64, error) {
	if !trashIDRe.MatchString(id) {
		return nil, 0, ErrNotFound
	}
	b, err := os.ReadFile(u.metaPath(id))
	if err != nil {
		return nil, 0, notExist(err)
	}
	var up upload
	if err := json.Unmarshal(b, &up); err != nil {
		return nil, 0, err
	}
	if up.Actor != p.Actor {
		return nil, 0, ErrNotFound
	}
	st, err := os.Stat(u.dataPath(id))
	if err != nil {
		return nil, 0, notExist(err)
	}
	return &up, st.Size(), nil
}

func (u *Uploads) head(w http.ResponseWriter, id string, p *auth.Principal) {
	up, off, err := u.load(id, p)
	if err != nil {
		w.WriteHeader(problem(err).GetStatus())
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Upload-Offset", strconv.FormatInt(off, 10))
	w.Header().Set("Upload-Length", strconv.FormatInt(up.Size, 10))
	w.WriteHeader(http.StatusOK)
}

func (u *Uploads) lock(id string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.busy[id] {
		return false
	}
	u.busy[id] = true
	return true
}

func (u *Uploads) unlock(id string) {
	u.mu.Lock()
	delete(u.busy, id)
	u.mu.Unlock()
}

func (u *Uploads) patch(w http.ResponseWriter, r *http.Request, id string, p *auth.Principal) {
	if r.Header.Get("Content-Type") != uploadContent {
		writeProblem(w, api.NewError(http.StatusUnsupportedMediaType, "content_type", "Content-Type must be "+uploadContent))
		return
	}
	if !u.lock(id) {
		writeProblem(w, api.Conflict("busy", "the upload is being written by another request"))
		return
	}
	defer u.unlock(id)
	up, off, err := u.load(id, p)
	if err != nil {
		writeProblem(w, problem(err))
		return
	}
	want, err := strconv.ParseInt(r.Header.Get("Upload-Offset"), 10, 64)
	if err != nil || want != off {
		writeProblem(w, api.Conflict("offset", "Upload-Offset does not match the stored offset"))
		return
	}
	f, err := os.OpenFile(u.dataPath(id), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		writeProblem(w, err)
		return
	}
	n, cerr := io.Copy(f, io.LimitReader(r.Body, up.Size-off))
	if err := f.Close(); err != nil && cerr == nil {
		cerr = err
	}
	off += n
	w.Header().Set("Upload-Offset", strconv.FormatInt(off, 10))
	if cerr != nil && off < up.Size {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if off == up.Size {
		if r.Context().Err() != nil {
			writeProblem(w, api.Unauthorized())
			return
		}
		if err := u.finish(r.Context(), up, p); err != nil {
			writeProblem(w, problem(err))
			return
		}
		if up.Bundle {
			w.Header().Set("Upload-Skipped", strconv.Itoa(up.skipped))
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

func (u *Uploads) finish(ctx context.Context, up *upload, p *auth.Principal) error {
	dst := up.target()
	if err := u.s.checkWrite(dst, sudoOf(p)); err != nil {
		return err
	}
	dr, err := openDirs(up.dir(), true, 0o755)
	if err != nil {
		return err
	}
	defer closeRoot(dr)
	if up.Bundle {
		return u.finishBundle(ctx, up, p, dr)
	}
	name := up.Name
	if st, err := dr.Lstat(name); err == nil {
		if !up.Overwrite {
			name = freeName(dr, name)
		} else if st.IsDir() {
			return ErrIsDir
		}
	}
	ur, err := openDir(u.s.upload)
	if err != nil {
		return err
	}
	defer closeRoot(ur)
	part := up.ID + ".part"
	if err := ur.Chmod(part, 0o644); err != nil {
		return err
	}
	if err := moveAt(ur, part, dr, name); err != nil {
		return err
	}
	inheritOwnerAt(dr, name)
	dst = filepath.Join(up.dir(), name)
	_ = os.Remove(u.metaPath(up.ID))
	if u.audit != nil {
		u.audit.Record(ctx, audit.Entry{
			Source: string(p.Source), Actor: p.Actor, IP: httpx.ClientIP(ctx).String(), Operation: "uploadFile", Target: dst, Status: http.StatusCreated,
			Details: map[string]any{"size": up.Size},
		})
	}
	if u.onChange != nil {
		u.onChange(dst)
	}
	return nil
}

func (u *Uploads) finishBundle(ctx context.Context, up *upload, p *auth.Principal, root *os.Root) error {
	src := u.dataPath(up.ID)
	dir := up.dir()
	n, skipped, err := u.s.extractBundle(ctx, src, root, dir, up.Overwrite, sudoOf(p))
	_ = os.Remove(src)
	_ = os.Remove(u.metaPath(up.ID))
	if err != nil {
		return err
	}
	up.skipped = skipped
	if u.audit != nil {
		u.audit.Record(ctx, audit.Entry{
			Source: string(p.Source), Actor: p.Actor, IP: httpx.ClientIP(ctx).String(), Operation: "uploadFile", Target: dir, Status: http.StatusCreated,
			Details: map[string]any{"size": up.Size, "files": n, "skipped": skipped},
		})
	}
	if u.onChange != nil {
		u.onChange(dir)
	}
	return nil
}

func freeName(r *os.Root, base string) string {
	ext := filepath.Ext(base)
	if strings.HasSuffix(strings.ToLower(base), ".tar"+strings.ToLower(ext)) {
		ext = base[len(base)-len(ext)-4:]
	}
	stem := strings.TrimSuffix(base, ext)
	for i := 1; ; i++ {
		c := fmt.Sprintf("%s (%d)%s", stem, i, ext)
		if _, err := r.Lstat(c); errors.Is(err, os.ErrNotExist) {
			return c
		}
	}
}

func (u *Uploads) terminate(w http.ResponseWriter, id string, p *auth.Principal) {
	if _, _, err := u.load(id, p); err != nil {
		writeProblem(w, problem(err))
		return
	}
	_ = os.Remove(u.dataPath(id))
	_ = os.Remove(u.metaPath(id))
	w.WriteHeader(http.StatusNoContent)
}

func (u *Uploads) Prune() {
	des, err := os.ReadDir(u.s.upload)
	if err != nil {
		return
	}
	cut := u.s.now().Add(-uploadMaxAge)
	for _, d := range des {
		if info, err := d.Info(); err == nil && info.ModTime().Before(cut) {
			_ = os.Remove(filepath.Join(u.s.upload, d.Name()))
		}
	}
}

func writeProblem(w http.ResponseWriter, err error) {
	var e *api.Error
	if !errors.As(err, &e) {
		e = api.NewError(http.StatusInternalServerError, "internal", "internal error")
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(e.GetStatus())
	_ = json.NewEncoder(w).Encode(e)
}
