package main

import (
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

type decoder func(string) (string, bool)

func once(p string) (string, bool) {
	out, err := url.PathUnescape(p)
	return out, err == nil
}

func twice(p string) (string, bool) {
	out, ok := once(p)
	if !ok {
		return "", false
	}
	return once(out)
}

func lookup(root, rel string) (string, bool) {
	cur := filepath.Join(root, rel)
	st, err := os.Stat(cur)
	if err != nil {
		return "", false
	}
	if st.IsDir() {
		cur = filepath.Join(cur, "index.html")
	}
	return cur, true
}

func handler(root string, decode decoder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _, _ := strings.Cut(r.RequestURI, "?")
		p, ok := decode(raw)
		if !ok {
			http.Error(w, "bad path", http.StatusBadRequest)
			return
		}
		file, ok := lookup(root, path.Clean("/"+p))
		if !ok {
			http.NotFound(w, r)
			return
		}
		data, err := os.ReadFile(file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	})
}

func main() {
	root := flag.String("root", "", "directory to serve")
	flag.Parse()
	for addr, h := range map[string]http.Handler{
		"127.0.0.1:19091": handler(*root, once),
		"127.0.0.1:19092": handler(*root, twice),
	} {
		srv := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
		go func() { log.Fatal(srv.ListenAndServe()) }()
	}
	select {}
}
