package server

import (
	"errors"
	"net/http"
	"runtime/debug"

	"github.com/ingrest-dev/ingrest/internal/crash"
)

func recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if err, ok := p.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(p)
			}
			crash.Report("http "+r.Method, p, debug.Stack())
			if r.Header.Get("Upgrade") == "" {
				w.WriteHeader(http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}
