package certs

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-acme/lego/v5/challenge"
	"github.com/go-acme/lego/v5/challenge/dns01"
	"github.com/go-acme/lego/v5/providers/dns/cloudflare"
	"github.com/go-acme/lego/v5/providers/dns/desec"
	"github.com/go-acme/lego/v5/providers/dns/digitalocean"
	"github.com/go-acme/lego/v5/providers/dns/dnsupdate"
	"github.com/go-acme/lego/v5/providers/dns/duckdns"
	"github.com/go-acme/lego/v5/providers/dns/gandiv5"
	"github.com/go-acme/lego/v5/providers/dns/godaddy"
	"github.com/go-acme/lego/v5/providers/dns/hetzner"
	"github.com/go-acme/lego/v5/providers/dns/httpreq"
	"github.com/go-acme/lego/v5/providers/dns/linode"
	"github.com/go-acme/lego/v5/providers/dns/namecheap"
	"github.com/go-acme/lego/v5/providers/dns/ovh"
	"github.com/go-acme/lego/v5/providers/dns/pdns"
	"github.com/go-acme/lego/v5/providers/dns/porkbun"
	"github.com/go-acme/lego/v5/providers/dns/regru"
	"github.com/go-acme/lego/v5/providers/dns/route53"
	"github.com/go-acme/lego/v5/providers/dns/selectelv2"
	"github.com/go-acme/lego/v5/providers/dns/timewebcloud"
	"github.com/go-acme/lego/v5/providers/dns/vultr"
	"github.com/go-acme/lego/v5/providers/dns/yandexcloud"

	"github.com/ingrest-dev/ingrest/internal/textx"
)

type DNSField struct {
	Key      string `json:"key" doc:"Credential key (the lego environment variable name)"`
	Secret   bool   `json:"secret"`
	Optional bool   `json:"optional"`
	Endpoint bool   `json:"endpoint,omitempty" doc:"Server address; changing it requires entering the secrets again"`
}

type DNSProvider struct {
	Code   string     `json:"code"`
	Name   string     `json:"name"`
	Docs   string     `json:"docs"`
	Fields []DNSField `json:"fields"`
	create func() (challenge.Provider, error)
}

func secret(key string) DNSField   { return DNSField{Key: key, Secret: true} }
func plain(key string) DNSField    { return DNSField{Key: key} }
func optional(key string) DNSField { return DNSField{Key: key, Optional: true} }
func endpoint(key string) DNSField { return DNSField{Key: key, Endpoint: true} }

func wrap[T challenge.Provider](f func() (T, error)) func() (challenge.Provider, error) {
	return func() (challenge.Provider, error) { return f() }
}

var DNSProviders = []DNSProvider{
	{Code: "cloudflare", Name: "Cloudflare", Fields: []DNSField{secret("CLOUDFLARE_DNS_API_TOKEN"), {Key: "CLOUDFLARE_ZONE_API_TOKEN", Secret: true, Optional: true}}, create: wrap(cloudflare.NewDNSProvider)},
	{Code: "hetzner", Name: "Hetzner", Fields: []DNSField{secret("HETZNER_API_TOKEN")}, create: wrap(hetzner.NewDNSProvider)},
	{Code: "digitalocean", Name: "DigitalOcean", Fields: []DNSField{secret("DO_AUTH_TOKEN")}, create: wrap(digitalocean.NewDNSProvider)},
	{Code: "ovh", Name: "OVH", Fields: []DNSField{endpoint("OVH_ENDPOINT"), plain("OVH_APPLICATION_KEY"), secret("OVH_APPLICATION_SECRET"), secret("OVH_CONSUMER_KEY")}, create: wrap(ovh.NewDNSProvider)},
	{Code: "gandiv5", Name: "Gandi", Fields: []DNSField{secret("GANDIV5_PERSONAL_ACCESS_TOKEN")}, create: wrap(gandiv5.NewDNSProvider)},
	{Code: "porkbun", Name: "Porkbun", Fields: []DNSField{plain("PORKBUN_API_KEY"), secret("PORKBUN_SECRET_API_KEY")}, create: wrap(porkbun.NewDNSProvider)},
	{Code: "namecheap", Name: "Namecheap", Fields: []DNSField{plain("NAMECHEAP_API_USER"), secret("NAMECHEAP_API_KEY")}, create: wrap(namecheap.NewDNSProvider)},
	{Code: "duckdns", Name: "Duck DNS", Fields: []DNSField{secret("DUCKDNS_TOKEN")}, create: wrap(duckdns.NewDNSProvider)},
	{Code: "desec", Name: "deSEC", Fields: []DNSField{secret("DESEC_TOKEN")}, create: wrap(desec.NewDNSProvider)},
	{Code: "selectelv2", Name: "Selectel", Fields: []DNSField{plain("SELECTELV2_USERNAME"), secret("SELECTELV2_PASSWORD"), plain("SELECTELV2_ACCOUNT_ID"), plain("SELECTELV2_PROJECT_ID")}, create: wrap(selectelv2.NewDNSProvider)},
	{Code: "yandexcloud", Name: "Yandex Cloud", Fields: []DNSField{secret("YANDEX_CLOUD_IAM_TOKEN"), plain("YANDEX_CLOUD_FOLDER_ID")}, create: wrap(yandexcloud.NewDNSProvider)},
	{Code: "regru", Name: "REG.RU", Fields: []DNSField{plain("REGRU_USERNAME"), secret("REGRU_PASSWORD")}, create: wrap(regru.NewDNSProvider)},
	{Code: "timewebcloud", Name: "Timeweb Cloud", Fields: []DNSField{secret("TIMEWEBCLOUD_AUTH_TOKEN")}, create: wrap(timewebcloud.NewDNSProvider)},
	{Code: "route53", Name: "Amazon Route 53", Fields: []DNSField{plain("AWS_ACCESS_KEY_ID"), secret("AWS_SECRET_ACCESS_KEY"), plain("AWS_REGION"), optional("AWS_HOSTED_ZONE_ID")}, create: wrap(route53.NewDNSProvider)},
	{Code: "pdns", Name: "PowerDNS", Fields: []DNSField{endpoint("PDNS_API_URL"), secret("PDNS_API_KEY"), optional("PDNS_SERVER_NAME")}, create: wrap(pdns.NewDNSProvider)},
	{Code: "linode", Name: "Linode (Akamai)", Fields: []DNSField{secret("LINODE_TOKEN")}, create: wrap(linode.NewDNSProvider)},
	{Code: "vultr", Name: "Vultr", Fields: []DNSField{secret("VULTR_API_KEY")}, create: wrap(vultr.NewDNSProvider)},
	{Code: "godaddy", Name: "GoDaddy", Fields: []DNSField{plain("GODADDY_API_KEY"), secret("GODADDY_API_SECRET")}, create: wrap(godaddy.NewDNSProvider)},
	{Code: "rfc2136", Name: "RFC 2136 (BIND, Knot, PowerDNS)", Fields: []DNSField{endpoint("RFC2136_NAMESERVER"), plain("RFC2136_TSIG_KEY"), secret("RFC2136_TSIG_SECRET"), optional("RFC2136_TSIG_ALGORITHM")}, create: wrap(dnsupdate.NewDNSProvider)},
	{Code: "httpreq", Name: "HTTP request (custom webhook)", Fields: []DNSField{endpoint("HTTPREQ_ENDPOINT"), optional("HTTPREQ_MODE"), optional("HTTPREQ_USERNAME"), {Key: "HTTPREQ_PASSWORD", Secret: true, Optional: true}}, create: wrap(httpreq.NewDNSProvider)},
}

func init() {
	for i := range DNSProviders {
		p := &DNSProviders[i]
		p.Docs = "https://go-acme.github.io/lego/dns/" + p.Code + "/"
	}
}

func findProvider(code string) (*DNSProvider, bool) {
	i := slices.IndexFunc(DNSProviders, func(p DNSProvider) bool { return p.Code == code })
	if i < 0 {
		return nil, false
	}
	return &DNSProviders[i], true
}

func (p *DNSProvider) validate(values map[string]string) error {
	for k, v := range values {
		if !slices.ContainsFunc(p.Fields, func(f DNSField) bool { return f.Key == k }) {
			return invalid("secrets."+k, "unknown field for %s", p.Code)
		}
		if strings.ContainsAny(v, "\x00\r\n") || len(v) > 8192 {
			return invalid("secrets."+k, "invalid value")
		}
	}
	for _, f := range p.Fields {
		if !f.Optional && values[f.Key] == "" {
			return invalid("secrets."+f.Key, "required")
		}
	}
	return nil
}

var envMu sync.Mutex

func (p *DNSProvider) build(values map[string]string) (challenge.Provider, error) {
	envMu.Lock()
	defer envMu.Unlock()
	for _, f := range p.Fields {
		if err := os.Unsetenv(f.Key); err != nil {
			return nil, err
		}
		if v := values[f.Key]; v != "" {
			if err := os.Setenv(f.Key, v); err != nil {
				return nil, err
			}
		}
	}
	defer func() {
		for _, f := range p.Fields {
			_ = os.Unsetenv(f.Key)
		}
	}()
	var hide []string
	for _, f := range p.Fields {
		if f.Secret {
			hide = append(hide, values[f.Key])
		}
	}
	prov, err := p.create()
	if err != nil {
		return nil, hidden(fmt.Errorf("%s: %w", p.Code, err), hide)
	}
	m := maskedProvider{prov, hide}
	if order, ok := prov.(sequentialProvider); ok {
		return maskedSequential{m, order}, nil
	}
	return m, nil
}

type maskedError struct {
	msg string
	err error
}

func (e maskedError) Error() string { return e.msg }
func (e maskedError) Unwrap() error { return e.err }

func hidden(err error, secrets []string) error {
	if err == nil {
		return nil
	}
	return maskedError{textx.Hide(err.Error(), secrets...), err}
}

type maskedProvider struct {
	challenge.Provider
	hide []string
}

func (p maskedProvider) Present(ctx context.Context, domain, token, keyAuth string) error {
	return hidden(p.Provider.Present(ctx, domain, token, keyAuth), p.hide)
}

func (p maskedProvider) CleanUp(ctx context.Context, domain, token, keyAuth string) error {
	return hidden(p.Provider.CleanUp(ctx, domain, token, keyAuth), p.hide)
}

func (p maskedProvider) Timeout() (time.Duration, time.Duration) {
	if t, ok := p.Provider.(challenge.ProviderTimeout); ok {
		return t.Timeout()
	}
	return dns01.DefaultPropagationTimeout, dns01.DefaultPollingInterval
}

type maskedSequential struct {
	maskedProvider
	order sequentialProvider
}

func (p maskedSequential) Sequential() time.Duration {
	return p.order.Sequential()
}
