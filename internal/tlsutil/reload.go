package tlsutil

import (
	"crypto/tls"
	"log/slog"
	"os"
	"sync"
	"time"
)

type Reloader struct {
	cert, key string
	mu        sync.Mutex
	cur       *tls.Certificate
	stamp     time.Time
	checked   time.Time
	failed    time.Time
}

func NewReloader(cert, key string) (*Reloader, error) {
	r := &Reloader{cert: cert, key: key}
	if _, err := r.load(time.Now()); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Reloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return r.load(time.Now())
}

func (r *Reloader) load(now time.Time) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cur != nil && now.Sub(r.checked) < time.Second {
		return r.cur, nil
	}
	r.checked = now
	st, err := os.Stat(r.cert)
	if err == nil && r.cur != nil && st.ModTime().Equal(r.stamp) {
		return r.cur, nil
	}
	pair, err := tls.LoadX509KeyPair(r.cert, r.key)
	if err != nil {
		if r.cur != nil {
			if st != nil && !st.ModTime().Equal(r.failed) {
				r.failed = st.ModTime()
				slog.Warn("certificate reload failed, keeping the loaded one", "cert", r.cert, "err", err)
			}
			return r.cur, nil
		}
		return nil, err
	}
	r.cur = &pair
	if st != nil {
		r.stamp = st.ModTime()
	}
	return r.cur, nil
}
