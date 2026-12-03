package idempotency

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/secrets"
	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	Header         = "Idempotency-Key"
	ReplayedHeader = "Idempotent-Replayed"
	TTL            = 24 * time.Hour
	staleAfter     = time.Hour
	maxKey         = 255
	maxBody        = 1 << 20
	sealContext    = "idempotency.body"
)

type Store struct {
	st  *store.Store
	box *secrets.Box
	now func() time.Time
}

func New(st *store.Store, box *secrets.Box) *Store {
	return &Store{st: st, box: box, now: store.Now}
}

func retryable(status int) bool {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout, http.StatusConflict,
		http.StatusLocked, http.StatusTooEarly, http.StatusTooManyRequests:
		return true
	}
	return status >= http.StatusInternalServerError
}

func owner(p *auth.Principal) string {
	switch {
	case p.TokenID != "":
		return "token:" + p.TokenID
	case p.SessionID != "":
		return "user:" + p.Actor
	}
	return string(p.Source) + ":" + p.Actor
}

func validKey(k string) bool {
	if k == "" || len(k) > maxKey {
		return false
	}
	for i := range len(k) {
		if k[i] < 0x21 || k[i] > 0x7e {
			return false
		}
	}
	return true
}

func problem(w http.ResponseWriter, err *api.Error) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(err.GetStatus())
	_ = json.NewEncoder(w).Encode(err)
}

func (s *Store) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get(Header)
		p := auth.PrincipalFrom(r.Context())
		if key == "" || p == nil || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if !validKey(key) {
			problem(w, api.NewError(http.StatusBadRequest, "idempotency_key_invalid", "Idempotency-Key must be 1-255 printable ASCII characters"))
			return
		}
		if r.ContentLength > maxBody {
			problem(w, api.NewError(http.StatusRequestEntityTooLarge, "idempotency_body_too_large", "requests with Idempotency-Key are limited to 1 MiB"))
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil {
			problem(w, api.NewError(http.StatusBadRequest, "body_read", "cannot read the request body"))
			return
		}
		if len(body) > maxBody {
			problem(w, api.NewError(http.StatusRequestEntityTooLarge, "idempotency_body_too_large", "requests with Idempotency-Key are limited to 1 MiB"))
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		h := sha256.New()
		h.Write([]byte(r.Method + " " + r.URL.RequestURI() + "\n"))
		h.Write(body)
		hash := hex.EncodeToString(h.Sum(nil))
		own := owner(p)
		ctx := context.WithoutCancel(r.Context())
		claimed, row, err := s.claim(ctx, own, key, hash)
		if err != nil {
			slog.Error("idempotency claim", "err", err)
			problem(w, api.NewError(http.StatusInternalServerError, "internal", "internal error"))
			return
		}
		if !claimed {
			switch {
			case row.RequestHash != hash:
				problem(w, api.NewError(http.StatusUnprocessableEntity, "idempotency_key_reused", "this Idempotency-Key was used for a different request"))
			case row.Status == 0:
				problem(w, api.NewError(http.StatusConflict, "idempotency_in_flight", "a request with this Idempotency-Key is still running"))
			default:
				body, err := s.box.Open(row.Body, sealContext)
				if err != nil {
					slog.Error("idempotency open", "err", err)
					problem(w, api.NewError(http.StatusInternalServerError, "internal", "internal error"))
					return
				}
				if row.ContentType != "" {
					w.Header().Set("Content-Type", row.ContentType)
				}
				if row.Location != "" {
					w.Header().Set("Location", row.Location)
				}
				w.Header().Set(ReplayedHeader, "true")
				w.WriteHeader(int(row.Status))
				_, _ = w.Write(body)
			}
			return
		}
		rec := &recorder{ResponseWriter: w, status: http.StatusOK}
		finished := false
		defer func() {
			var sealed []byte
			if finished && !retryable(rec.status) && !rec.overflow {
				sealed, err = s.box.Seal(rec.body.Bytes(), sealContext)
				if err != nil {
					slog.Warn("idempotency seal", "err", err)
				}
			}
			if sealed == nil {
				if err := s.st.Q.DeleteIdempotencyKey(ctx, db.DeleteIdempotencyKeyParams{Owner: own, Key: key}); err != nil {
					slog.Warn("idempotency release", "err", err)
				}
				return
			}
			err := s.st.Q.FinishIdempotencyKey(ctx, db.FinishIdempotencyKeyParams{
				Status: int64(rec.status), ContentType: w.Header().Get("Content-Type"), Location: w.Header().Get("Location"), Body: sealed, Owner: own, Key: key,
			})
			if err != nil {
				slog.Warn("idempotency store", "err", err)
			}
		}()
		next.ServeHTTP(rec, r)
		finished = true
	})
}

func (s *Store) claim(ctx context.Context, own, key, hash string) (bool, db.IdempotencyKey, error) {
	for range 2 {
		n, err := s.st.Q.ClaimIdempotencyKey(ctx, db.ClaimIdempotencyKeyParams{Owner: own, Key: key, RequestHash: hash, CreatedAt: s.now()})
		if err != nil {
			return false, db.IdempotencyKey{}, err
		}
		if n == 1 {
			return true, db.IdempotencyKey{}, nil
		}
		row, err := s.st.Q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{Owner: own, Key: key})
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, row, err
		}
		if s.now().Sub(row.CreatedAt) < TTL {
			return false, row, nil
		}
		if err := s.st.Q.DeleteIdempotencyKey(ctx, db.DeleteIdempotencyKeyParams{Owner: own, Key: key}); err != nil {
			return false, row, err
		}
	}
	return false, db.IdempotencyKey{}, errors.New("idempotency key changed concurrently")
}

func (s *Store) Run(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		now := s.now()
		if err := s.st.Q.PruneIdempotencyKeys(ctx, db.PruneIdempotencyKeysParams{CreatedAt: now.Add(-TTL), Stale: now.Add(-staleAfter)}); err != nil && ctx.Err() == nil {
			slog.Warn("prune idempotency keys", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

type recorder struct {
	http.ResponseWriter
	status   int
	wrote    bool
	body     bytes.Buffer
	overflow bool
}

func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wrote = true
	if !r.overflow {
		if r.body.Len()+len(b) > maxBody {
			r.overflow = true
			r.body.Reset()
		} else {
			r.body.Write(b)
		}
	}
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
