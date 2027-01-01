package backups

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/audit"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink"
	"github.com/ingrest-dev/ingrest/internal/randutil"
	"github.com/ingrest-dev/ingrest/internal/textx"
)

const (
	OfferChannelPath = api.Prefix + "/backups/device-offers/{id}/channel"

	offerPrefix = "computer:"
	offerLinger = 10 * time.Minute
	maxOffers   = 10
)

var ErrOfferLimit = fmt.Errorf("at most %d copies can be offered at a time", maxOffers)

type BackupOfferInput struct {
	Name       string `json:"name" minLength:"1" maxLength:"64" doc:"Name of the computer"`
	Server     string `json:"server" minLength:"1" maxLength:"64" doc:"Name of the server the copies were made on"`
	Repository string `json:"repository" format:"uuid" doc:"repository from createBackupDevice of that server"`
	Password   string `json:"password" minLength:"1" maxLength:"256" doc:"Password of the restic repository; kept in memory only"`
}

type BackupOfferCreated struct {
	ID         string `json:"id"`
	StorageKey string `json:"storage_key" doc:"Goes into X-Ingrest-Storage-Key; shown only once"`
}

type BackupOffer struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Server    string    `json:"server"`
	Connected bool      `json:"connected"`
	CreatedAt time.Time `json:"created_at"`
	Keys      string    `json:"keys" doc:"Send it as keys to inspectPanelRestore and the calls after it"`
}

type deviceOffer struct {
	view     BackupOffer
	repo     string
	password string
	keyHash  string
	seen     time.Time
	port     *devlink.Port
}

func (s *Service) sweepOffers() {
	now := s.now()
	var gone []*deviceOffer
	s.devices.mu.Lock()
	for id, o := range s.devices.offers {
		if o.port.Online() {
			o.seen = now
		} else if now.Sub(o.seen) > offerLinger {
			gone = append(gone, o)
			delete(s.devices.offers, id)
		}
	}
	s.devices.mu.Unlock()
	closeOffers(gone)
}

func closeOffers(list []*deviceOffer) {
	for _, o := range list {
		if err := o.port.Close(); err != nil {
			slog.Warn("close the socket of an offered copy", "offer", o.view.ID, "err", err)
		}
	}
}

func (s *Service) renewOffer(repo string, in BackupOfferInput, key string) *BackupOfferCreated {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	for id, o := range s.devices.offers {
		if o.repo == repo && subtle.ConstantTimeCompare([]byte(o.password), []byte(in.Password)) == 1 {
			o.view.Name, o.view.Server = offerNames(in)
			o.keyHash, o.seen = textx.SHA256Hex([]byte(key)), s.now()
			return &BackupOfferCreated{ID: id, StorageKey: key}
		}
	}
	return nil
}

func offerNames(in BackupOfferInput) (name, server string) {
	return cleanDeviceName(in.Name), textx.Clip(textx.Printable(in.Server), 64)
}

func (s *Service) OfferDevice(ctx context.Context, in BackupOfferInput) (*BackupOfferCreated, error) {
	s.sweepOffers()
	repo, err := uuid.Parse(in.Repository)
	if err != nil {
		return nil, invalid("repository", "not a repository id")
	}
	key := DeviceKeyPrefix + randutil.Token(32)
	if again := s.renewOffer(repo.String(), in, key); again != nil {
		return again, nil
	}
	id := uuid.Must(uuid.NewV7()).String()
	port, err := devlink.OpenReadOnly(context.WithoutCancel(ctx), filepath.Join(s.deps.Sockets, id+".sock"), repo.String())
	if err != nil {
		return nil, err
	}
	now := s.now()
	name, server := offerNames(in)
	o := &deviceOffer{
		view: BackupOffer{ID: id, Name: name, Server: server, CreatedAt: now.UTC(), Keys: offerPrefix + id},
		repo: repo.String(), password: in.Password, keyHash: textx.SHA256Hex([]byte(key)), seen: now, port: port,
	}
	var old []*deviceOffer
	s.devices.mu.Lock()
	for k, x := range s.devices.offers {
		if x.repo == o.repo {
			old = append(old, x)
			delete(s.devices.offers, k)
		}
	}
	full := len(s.devices.offers) >= maxOffers
	if !full {
		s.devices.offers[id] = o
	}
	s.devices.mu.Unlock()
	closeOffers(old)
	if full {
		closeOffers([]*deviceOffer{o})
		return nil, ErrOfferLimit
	}
	return &BackupOfferCreated{ID: id, StorageKey: key}, nil
}

func (s *Service) offer(id, key string) (*deviceOffer, error) {
	s.devices.mu.Lock()
	defer s.devices.mu.Unlock()
	o := s.devices.offers[id]
	if o == nil {
		return nil, ErrNotFound
	}
	if subtle.ConstantTimeCompare([]byte(textx.SHA256Hex([]byte(key))), []byte(o.keyHash)) != 1 {
		return nil, ErrDeviceKey
	}
	return o, nil
}

func (s *Service) Offers() []BackupOffer {
	s.sweepOffers()
	out := []BackupOffer{}
	s.devices.mu.Lock()
	for _, o := range s.devices.offers {
		v := o.view
		v.Connected = o.port.Online()
		out = append(out, v)
	}
	s.devices.mu.Unlock()
	slices.SortFunc(out, func(a, b BackupOffer) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (s *Service) DropOffer(id, key string) (string, error) {
	o, err := s.offer(id, key)
	if err != nil {
		return "", err
	}
	s.devices.mu.Lock()
	delete(s.devices.offers, id)
	s.devices.mu.Unlock()
	closeOffers([]*deviceOffer{o})
	return o.view.Name, nil
}

func (s *Service) offerInputs(id string) (*restoreInputs, error) {
	s.devices.mu.Lock()
	o := s.devices.offers[id]
	s.devices.mu.Unlock()
	if o == nil {
		return nil, invalid("keys", "the computer no longer offers this copy: offer it again in Ingrest Desktop")
	}
	if err := os.MkdirAll(s.backupsDir("tmp"), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(s.backupsDir("tmp"), "panel-restore-")
	if err != nil {
		return nil, err
	}
	src := &restoreSource{view: PanelRestoreSource{ID: sourceID(offerPrefix + o.repo), Set: o.view.Server, SetID: o.repo, Storage: o.view.Name, Kind: KindDevice, Snapshots: []PanelRestoreSnapshot{}}}
	if o.port.Online() {
		src.repo = &repo{readOnly: true, url: o.port.URL(), device: &liveDevice{port: o.port}, env: sourceEnv(tmp, o.password)}
	} else {
		src.view.Problem = ErrDeviceOffline.Error()
	}
	return &restoreInputs{tmp: tmp, sources: []*restoreSource{src}}, nil
}

func (s *Service) OfferChannel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if err := errors.Join(channelAllowed(ctx), LocalOnly(ctx)); err != nil {
		refuseChannel(w, err)
		return
	}
	o, err := s.offer(r.PathValue("id"), r.Header.Get(StorageKeyHeader))
	if err != nil {
		refuseChannel(w, deviceErr(err))
		return
	}
	s.serveChannel(w, r, o.port, o.view.Name, func() {})
	s.sweepOffers()
}

type offerCreateIn struct {
	Body BackupOfferInput
}

type offerCreateOut struct {
	Body *BackupOfferCreated
}

type offersOut struct {
	Body struct {
		Items []BackupOffer `json:"items"`
	}
}

func registerOffers(r *api.Registry, svc *Service, tag string) {
	const path = "/backups/device-offers"
	api.Register(r, api.Op{
		ID: "listBackupOffers", Method: http.MethodGet, Path: path, Tag: tag, Scope: "backups:write", SessionOnly: true, ReadOnly: true, NoMCP: true,
		Summary: "Copies of other servers that connected computers offer to restore from",
	}, func(ctx context.Context, _ *struct{}) (*offersOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		out := &offersOut{}
		out.Body.Items = svc.Offers()
		return out, nil
	})

	api.Register(r, api.Op{
		ID: "createBackupOffer", Method: http.MethodPost, Path: path, Tag: tag, Scope: auth.ScopeBackupsDevice, NoMCP: true, Status: http.StatusCreated,
		Summary:     "Offer the copies of another server, kept on this computer",
		Description: "The offer and its password live in memory until the channel has been closed for ten minutes. The server only reads the copies; what to restore is chosen in the panel. Offering the same copies with the same password again keeps the id and gives a new key.",
	}, func(ctx context.Context, in *offerCreateIn) (*offerCreateOut, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		out, err := svc.OfferDevice(ctx, in.Body)
		if err != nil {
			return nil, deviceErr(err)
		}
		audit.SetTarget(ctx, cleanDeviceName(in.Body.Name))
		audit.Detail(ctx, "server", in.Body.Server)
		audit.Detail(ctx, "repository", in.Body.Repository)
		return &offerCreateOut{Body: out}, nil
	})

	api.Register(r, api.Op{
		ID: "deleteBackupOffer", Method: http.MethodDelete, Path: path + "/{id}", Tag: tag, Scope: auth.ScopeBackupsDevice, NoMCP: true, Status: http.StatusNoContent,
		Summary: "Stop offering copies",
	}, func(ctx context.Context, in *deviceIn) (*struct{}, error) {
		if err := LocalOnly(ctx); err != nil {
			return nil, err
		}
		name, err := svc.DropOffer(in.ID, in.Key)
		if err != nil {
			return nil, deviceErr(err)
		}
		audit.SetTarget(ctx, name)
		return nil, nil
	})
}
