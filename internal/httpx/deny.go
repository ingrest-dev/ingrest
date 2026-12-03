package httpx

import (
	"context"
	"net/http"
	"time"
)

type softKey struct{}

func WithSoftDeny(ctx context.Context) context.Context {
	return context.WithValue(ctx, softKey{}, true)
}

func Deny(w http.ResponseWriter, r *http.Request) {
	if r != nil {
		if soft, _ := r.Context().Value(softKey{}).(bool); soft {
			clear(w.Header())
			w.Header().Set("Content-Length", "0")
			w.WriteHeader(http.StatusNotFound)
			return
		}
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now())
	panic(http.ErrAbortHandler)
}
