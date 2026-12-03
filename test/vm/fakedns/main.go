package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
)

type zone struct {
	name   string
	ns     string
	mu     sync.Mutex
	txt    map[string][]string
	hidden bool
}

func (z *zone) soa() dns.RR {
	return &dns.SOA{
		Hdr:    dns.RR_Header{Name: z.name, Rrtype: dns.TypeSOA, Class: dns.ClassINET, Ttl: 60},
		Ns:     z.ns,
		Mbox:   "hostmaster." + z.name,
		Serial: 1, Refresh: 60, Retry: 60, Expire: 60, Minttl: 60,
	}
}

func (z *zone) records(name string) []string {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.hidden {
		return nil
	}
	return z.txt[name]
}

func (z *zone) answer(w dns.ResponseWriter, r *dns.Msg, stale bool) {
	m := new(dns.Msg)
	m.SetReply(r)
	m.Authoritative = !stale
	m.RecursionAvailable = stale
	q := r.Question[0]
	name := strings.ToLower(q.Name)
	switch {
	case q.Qtype == dns.TypeSOA && name == z.name:
		m.Answer = []dns.RR{z.soa()}
	case q.Qtype == dns.TypeNS && name == z.name:
		m.Answer = []dns.RR{&dns.NS{Hdr: dns.RR_Header{Name: z.name, Rrtype: dns.TypeNS, Class: dns.ClassINET, Ttl: 60}, Ns: z.ns}}
	case q.Qtype == dns.TypeTXT && !stale:
		for _, v := range z.records(name) {
			m.Answer = append(m.Answer, &dns.TXT{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 60}, Txt: []string{v}})
		}
	}
	if len(m.Answer) == 0 {
		m.Ns = []dns.RR{z.soa()}
		if name != z.name {
			m.Rcode = dns.RcodeNameError
		}
	}
	if err := w.WriteMsg(m); err != nil {
		log.Print(err)
	}
}

func (z *zone) change(w http.ResponseWriter, r *http.Request, apply func(string, string)) {
	var in struct {
		FQDN  string `json:"fqdn"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	apply(strings.ToLower(in.FQDN), in.Value)
}

func (z *zone) routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /present", func(w http.ResponseWriter, r *http.Request) {
		z.change(w, r, func(fqdn, value string) { z.txt[fqdn] = append(z.txt[fqdn], value) })
	})
	mux.HandleFunc("POST /cleanup", func(w http.ResponseWriter, r *http.Request) {
		z.change(w, r, func(fqdn, _ string) { delete(z.txt, fqdn) })
	})
	mux.HandleFunc("POST /hide", func(w http.ResponseWriter, r *http.Request) {
		z.mu.Lock()
		defer z.mu.Unlock()
		z.hidden = r.URL.Query().Get("on") == "1"
	})
	mux.HandleFunc("GET /records", func(w http.ResponseWriter, _ *http.Request) {
		z.mu.Lock()
		defer z.mu.Unlock()
		if err := json.NewEncoder(w).Encode(z.txt); err != nil {
			log.Print(err)
		}
	})
	return mux
}

func serve(addr string, stale bool, z *zone) {
	handler := dns.HandlerFunc(func(w dns.ResponseWriter, r *dns.Msg) { z.answer(w, r, stale) })
	for _, network := range []string{"udp", "tcp"} {
		go func() {
			log.Fatal((&dns.Server{Addr: addr, Net: network, Handler: handler}).ListenAndServe())
		}()
	}
}

func main() {
	auth := flag.String("auth", "127.0.0.2:53", "authoritative server")
	stale := flag.String("stale", "127.0.0.3:53", "resolver that never sees TXT records")
	api := flag.String("http", "127.0.0.1:8056", "records API, shaped for the lego httpreq provider")
	name := flag.String("zone", "dns01.test.", "zone")
	flag.Parse()
	z := &zone{name: *name, ns: "ns1." + *name, txt: map[string][]string{}}
	serve(*auth, false, z)
	serve(*stale, true, z)
	log.Fatal((&http.Server{Addr: *api, Handler: z.routes(), ReadHeaderTimeout: 10 * time.Second}).ListenAndServe())
}
