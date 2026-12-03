package logs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/fielderr"
	"github.com/ingrest-dev/ingrest/internal/store"
)

const (
	storageKey    = "logs.storage"
	storageSecret = "logs-storage"
	ModeOff       = "off"
	ModeLibrary   = "library"
	ModeExternal  = "external"
)

var ErrStorage = errors.New("log storage")

func invalid(field, format string, args ...any) error {
	return fielderr.New(ErrStorage, field, format, args...)
}

type storedStorage struct {
	Mode      string   `json:"mode"`
	InstallID string   `json:"install_id,omitempty"`
	URL       string   `json:"url,omitempty"`
	Auth      string   `json:"auth,omitempty"`
	Username  string   `json:"username,omitempty"`
	Sealed    []byte   `json:"sealed,omitempty"`
	Sources   []string `json:"sources,omitempty"`
	SkipUnits []string `json:"skip_units,omitempty"`
	damaged   bool
}

type LogStorageInput struct {
	Mode      string   `json:"mode" enum:"off,library,external"`
	InstallID string   `json:"install_id,omitempty" maxLength:"64" doc:"Library install of the victorialogs app (mode library)"`
	URL       string   `json:"url,omitempty" maxLength:"500" doc:"Base URL of an external VictoriaLogs (mode external), e.g. https://logs.example.com"`
	Auth      string   `json:"auth,omitempty" enum:"none,basic,bearer," doc:"Authentication for an external URL"`
	Username  string   `json:"username,omitempty" maxLength:"200"`
	Secret    *string  `json:"secret,omitempty" maxLength:"4000" doc:"Password or bearer token; omit to keep the stored one (only while the URL, auth type and username stay the same)"`
	Sources   []string `json:"sources,omitempty" enum:"web,web_err,container,system,panel,security" doc:"Sources to ship; all by default"`
	SkipUnits []string `json:"skip_units,omitempty" maxItems:"32" doc:"Systemd units whose journal lines are not shipped, such as tailscaled.service; a name without a suffix gets .service"`
}

type LogShipper struct {
	Source  string     `json:"source" enum:"web,web_err,container,system,panel,security"`
	Shipped int64      `json:"shipped" doc:"Lines shipped since the panel started"`
	Gaps    int64      `json:"gaps" doc:"Times since the panel started that lines were lost: shipping fell too far behind or the storage rejected a line"`
	Last    *time.Time `json:"last,omitempty" doc:"Time of the newest shipped line"`
	Error   string     `json:"error,omitempty"`
}

type LogStorage struct {
	Mode      string       `json:"mode" enum:"off,library,external"`
	InstallID string       `json:"install_id,omitempty"`
	URL       string       `json:"url,omitempty"`
	Endpoint  string       `json:"endpoint,omitempty" doc:"Resolved VictoriaLogs base URL"`
	Auth      string       `json:"auth,omitempty" enum:"none,basic,bearer,"`
	Username  string       `json:"username,omitempty"`
	HasSecret bool         `json:"has_secret"`
	Sources   []string     `json:"sources"`
	SkipUnits []string     `json:"skip_units" doc:"Systemd units whose journal lines are not shipped"`
	Healthy   bool         `json:"healthy"`
	Error     string       `json:"error,omitempty"`
	Since     *time.Time   `json:"since,omitempty" doc:"Shipping covers lines from this time on"`
	Shippers  []LogShipper `json:"shippers"`
}

func (s *Service) loadStorage(ctx context.Context) (storedStorage, error) {
	st := storedStorage{Mode: ModeOff}
	if s.d.Store == nil {
		return st, nil
	}
	_, err := store.LoadJSON(ctx, s.d.Store.Q, storageKey, &st)
	if errors.Is(err, store.ErrDamaged) {
		return storedStorage{Mode: ModeOff, damaged: true}, nil
	}
	return st, err
}

func (st storedStorage) sameAuth(next storedStorage) bool {
	return st.Mode == ModeExternal && next.Mode == ModeExternal && st.Auth == next.Auth && st.URL == next.URL && st.Username == next.Username
}

func (st storedStorage) target() string {
	if st.Mode == ModeLibrary {
		return "library:" + st.InstallID
	}
	return st.Mode + ":" + st.URL
}

func (st storedStorage) sources() []string {
	if len(st.Sources) == 0 {
		return Sources
	}
	return st.Sources
}

var unitRe = regexp.MustCompile(`^[A-Za-z0-9:_.@\\-]{1,256}$`)

const maxSkipUnits = 32

func skipUnits(in []string, panel string) ([]string, error) {
	if len(in) > maxSkipUnits {
		return nil, invalid("skip_units", "at most %d units", maxSkipUnits)
	}
	out := []string{}
	for _, u := range in {
		u = strings.TrimSpace(u)
		if !unitRe.MatchString(u) {
			return nil, invalid("skip_units", "%q is not a systemd unit name", u)
		}
		if !strings.Contains(u, ".") {
			u += ".service"
		}
		if u == panel {
			return nil, invalid("skip_units", "the panel unit ships as the panel source; turn that source off instead")
		}
		if !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func (s *Service) newClient(ctx context.Context, st storedStorage) (*vlClient, error) {
	c := &vlClient{http: &http.Client{Timeout: 2 * vlTimeout, Transport: vlTransport, CheckRedirect: noRedirect}}
	switch st.Mode {
	case ModeLibrary:
		if s.d.LibraryURL == nil {
			return nil, fmt.Errorf("%w: the app library is not available", ErrStorage)
		}
		u, err := s.d.LibraryURL(ctx, st.InstallID)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStorage, err)
		}
		c.base = u
	case ModeExternal:
		c.base = st.URL
		if len(st.Sealed) > 0 && s.d.Box != nil {
			secret, err := s.d.Box.Open(st.Sealed, storageSecret)
			if err != nil {
				return nil, err
			}
			switch st.Auth {
			case "basic":
				c.user, c.pass = st.Username, string(secret)
			case "bearer":
				c.token = string(secret)
			}
		} else if st.Auth == "basic" {
			c.user = st.Username
		}
	default:
		return nil, nil
	}
	return c, nil
}

func validURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return invalid("url", "url must be http(s)://host[:port][/path] without credentials or query")
	}
	return nil
}

func (s *Service) SetStorage(ctx context.Context, in LogStorageInput) (*LogStorage, error) {
	cur, err := s.loadStorage(ctx)
	if err != nil {
		return nil, err
	}
	next := storedStorage{Mode: in.Mode, Sources: in.Sources}
	for _, src := range in.Sources {
		if !slices.Contains(Sources, src) {
			return nil, invalid("sources", "unknown source %q", src)
		}
	}
	if next.SkipUnits, err = skipUnits(in.SkipUnits, s.d.PanelUnit); err != nil {
		return nil, err
	}
	kept := false
	switch in.Mode {
	case ModeLibrary:
		if in.InstallID == "" {
			return nil, invalid("install_id", "choose a VictoriaLogs app")
		}
		next.InstallID = in.InstallID
	case ModeExternal:
		if kept, err = s.externalStorage(in, cur, &next); err != nil {
			return nil, err
		}
	case ModeOff:
	default:
		return nil, fmt.Errorf("%w: unknown mode %q", ErrStorage, in.Mode)
	}
	if next.Mode != ModeOff {
		c, err := s.newClient(ctx, next)
		if err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		err = c.health(cctx)
		cancel()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrStorage, err)
		}
	}
	if err := s.saveStorage(ctx, next, kept); err != nil {
		return nil, err
	}
	return s.Storage(ctx)
}

func (s *Service) externalStorage(in LogStorageInput, cur storedStorage, next *storedStorage) (bool, error) {
	next.URL = strings.TrimRight(strings.TrimSpace(in.URL), "/")
	if err := validURL(next.URL); err != nil {
		return false, err
	}
	next.Auth = in.Auth
	if next.Auth == "none" {
		next.Auth = ""
	}
	if next.Auth == "basic" {
		next.Username = in.Username
		if next.Username == "" {
			return false, invalid("username", "username is required for basic auth")
		}
	}
	if next.Auth != "" {
		switch {
		case in.Secret != nil && *in.Secret != "":
			if s.d.Box == nil {
				return false, fmt.Errorf("%w: secrets are not available", ErrStorage)
			}
			sealed, err := s.d.Box.Seal([]byte(*in.Secret), storageSecret)
			if err != nil {
				return false, err
			}
			next.Sealed = sealed
		case cur.sameAuth(*next):
			next.Sealed = cur.Sealed
			return true, nil
		default:
			return false, invalid("secret", "a password or token is required")
		}
	}
	return false, nil
}

func (s *Service) saveStorage(ctx context.Context, next storedStorage, kept bool) error {
	s.storageMu.Lock()
	defer s.storageMu.Unlock()
	if kept {
		now, err := s.loadStorage(ctx)
		if err != nil {
			return err
		}
		if !now.sameAuth(next) {
			return invalid("secret", "the saved settings changed meanwhile: enter the password or token again")
		}
		next.Sealed = now.Sealed
	}
	if err := store.SaveJSON(ctx, s.d.Store.Q, storageKey, next); err != nil {
		return err
	}
	s.setShipErr(s.restartShipper(ctx, next))
	s.vlRecover()
	return nil
}

func (s *Service) Storage(ctx context.Context) (*LogStorage, error) {
	st, err := s.loadStorage(ctx)
	if err != nil {
		return nil, err
	}
	out := &LogStorage{Mode: st.Mode, InstallID: st.InstallID, URL: st.URL, Auth: st.Auth, Username: st.Username, HasSecret: len(st.Sealed) > 0, Sources: st.sources(), SkipUnits: append([]string{}, st.SkipUnits...), Shippers: []LogShipper{}}
	if st.damaged {
		out.Error = "the saved log storage settings are damaged: save them again"
	}
	if st.Mode == ModeOff {
		return out, nil
	}
	c, err := s.newClient(ctx, st)
	if err != nil {
		out.Error = err.Error()
		return out, nil
	}
	out.Endpoint = c.base
	hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.health(hctx); err != nil {
		out.Error = err.Error()
	} else {
		out.Healthy = true
	}
	if sh := s.currentShipper(); sh != nil {
		since, list := sh.snapshot()
		out.Since, out.Shippers = &since, list
	}
	if err := s.shipFailure(); err != nil {
		out.Healthy, out.Error = false, "log shipping is not running: "+err.Error()
	}
	return out, nil
}

func (s *Service) victoria(ctx context.Context) (*vlClient, error) {
	st, err := s.loadStorage(ctx)
	if err != nil || st.Mode == ModeOff {
		return nil, err
	}
	return s.newClient(ctx, st)
}

func (s *Service) vlDown() (string, bool) {
	s.vlMu.Lock()
	defer s.vlMu.Unlock()
	return s.vlErr, s.d.Now().Before(s.vlUntil)
}

func (s *Service) vlTrip(err error) {
	s.vlMu.Lock()
	defer s.vlMu.Unlock()
	s.vlErr, s.vlUntil = err.Error(), s.d.Now().Add(vlPause)
}

func (s *Service) vlRecover() {
	s.vlMu.Lock()
	defer s.vlMu.Unlock()
	s.vlErr, s.vlUntil = "", time.Time{}
}

func (s *Service) Query(ctx context.Context, p Params, live bool) (Result, string, string) {
	if live {
		return s.Search(ctx, p), "local", ""
	}
	c, err := s.victoria(ctx)
	if err != nil {
		return s.Search(ctx, p), "local", err.Error()
	}
	if c == nil {
		return s.Search(ctx, p), "local", ""
	}
	if msg, down := s.vlDown(); down {
		return s.Search(ctx, p), "local", msg
	}
	if !s.acquire(ctx) {
		return Result{Busy: true}, "victorialogs", ""
	}
	res, err := func() (Result, error) {
		defer func() { <-s.searches }()
		return s.searchVictoria(ctx, c, p)
	}()
	if err == nil {
		s.vlRecover()
		return res, "victorialogs", ""
	}
	var rejected *vlRejected
	if ctx.Err() == nil && !errors.As(err, &rejected) {
		s.vlTrip(err)
	}
	return s.Search(ctx, p), "local", err.Error()
}
