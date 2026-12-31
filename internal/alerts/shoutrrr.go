package alerts

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/nicholas-fedor/shoutrrr/pkg/format"
	"github.com/nicholas-fedor/shoutrrr/pkg/router"
	"github.com/nicholas-fedor/shoutrrr/pkg/services/specialized/generic"
	"github.com/nicholas-fedor/shoutrrr/pkg/types"
)

type ChannelServiceField struct {
	Key         string   `json:"key"`
	Description string   `json:"description"`
	Required    bool     `json:"required"`
	Secret      bool     `json:"secret"`
	Default     string   `json:"default,omitempty"`
	Type        string   `json:"type" enum:"string,number,bool,list"`
	Options     []string `json:"options,omitempty"`
	Endpoint    bool     `json:"endpoint" doc:"Changing it asks for the secret fields again"`
}

type ChannelService struct {
	Scheme string                `json:"scheme"`
	Fields []ChannelServiceField `json:"fields"`
}

var (
	skippedServices = []string{"logger", "hangouts", "healthchecks", "watchgoose"}
	tcpPorts        = map[string]string{"mqtt": "1883", "mqtts": "8883"}
	managedFields   = map[string][]string{
		"":         {"title"},
		"generic":  {"template", "contenttype", "disabletls"},
		"telegram": {"parsemode", "preview"},
		"ntfy":     {"priority", "tags", "click"},
		"smtp":     {"subject"},
	}
	endpointKeys = []string{"apiurl", "scheme", "disabletls", "skiptlsverify", "host", "port", "websocketpath", "tokenurl", "encryption", "usestarttls", "requirestarttls"}
)

var genericFields = []ChannelServiceField{
	{Key: "url", Description: "The http or https address the JSON is sent to", Required: true, Secret: true, Type: "string", Endpoint: true},
	{Key: "token", Description: "Sent as Authorization: Bearer <token>", Secret: true, Type: "string"},
}

type serviceField struct {
	ChannelServiceField
	info *format.FieldInfo
}

type serviceSpec struct {
	ChannelService
	fields map[string]serviceField
}

var specs = sync.OnceValue(func() map[string]serviceSpec {
	out := map[string]serviceSpec{}
	r := &router.ServiceRouter{}
	for _, scheme := range router.SupportedSchemas() {
		if slices.Contains(skippedServices, scheme) {
			continue
		}
		svc, err := r.NewService(scheme)
		if err != nil {
			continue
		}
		sp := serviceSpec{ChannelService: ChannelService{Scheme: scheme, Fields: []ChannelServiceField{}}, fields: map[string]serviceField{}}
		if scheme == generic.Scheme {
			for _, f := range genericFields {
				sp.Fields = append(sp.Fields, f)
				sp.fields[f.Key] = serviceField{ChannelServiceField: f}
			}
		}
		for _, it := range format.GetConfigFormat(format.GetServiceConfig(svc)).Items {
			f := it.Field()
			key := strings.ToLower(f.Name)
			if len(f.Keys) > 0 {
				key = f.Keys[0]
			}
			kind := fieldType(f)
			if kind == "" || managed(scheme, key) {
				continue
			}
			field := ChannelServiceField{Key: key, Description: f.Description, Required: f.Required, Secret: f.Sensitive, Default: f.DefaultValue, Type: kind, Endpoint: endpoint(f, key)}
			if f.IsEnum() {
				field.Options = slices.DeleteFunc(slices.Clone(f.EnumFormatter.Names()), func(s string) bool { return s == "" })
			}
			sp.Fields = append(sp.Fields, field)
			sp.fields[key] = serviceField{ChannelServiceField: field, info: f}
		}
		out[scheme] = sp
	}
	return out
})

func fieldType(f *format.FieldInfo) string {
	if f.IsEnum() {
		return "string"
	}
	switch f.Type.Kind() {
	case reflect.Bool:
		return "bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "number"
	case reflect.Slice, reflect.Array:
		return "list"
	case reflect.String, reflect.Struct:
		return "string"
	}
	return ""
}

func managed(scheme, key string) bool {
	return slices.Contains(managedFields[""], key) || slices.Contains(managedFields[scheme], key)
}

func endpoint(f *format.FieldInfo, key string) bool {
	return slices.Contains(f.URLParts, format.URLHost) || slices.Contains(f.URLParts, format.URLPort) || slices.Contains(endpointKeys, key)
}

func ChannelServices() []ChannelService {
	all := specs()
	out := make([]ChannelService, 0, len(all))
	for _, scheme := range router.SupportedSchemas() {
		if sp, ok := all[scheme]; ok {
			out = append(out, sp.ChannelService)
		}
	}
	return out
}

func fieldKey(key string) string { return "fields." + key }

func currentKey(scheme, key string) string {
	sp := specs()[scheme]
	if _, ok := sp.fields[key]; ok {
		return key
	}
	for k, f := range sp.fields {
		if f.info != nil && strings.ToLower(f.info.Name) == key {
			return k
		}
	}
	return key
}

func buildURL(scheme string, vals map[string]string) (string, error) {
	sp, ok := specs()[scheme]
	if !ok {
		return "", invalid("service", "unknown service")
	}
	for k := range vals {
		if _, ok := sp.fields[k]; !ok {
			return "", invalid(fieldKey(k), "unknown field")
		}
	}
	if scheme == generic.Scheme {
		return genericURL(sp, vals)
	}
	svc, err := (&router.ServiceRouter{}).NewService(scheme)
	if err != nil {
		return "", invalid("service", "unknown service")
	}
	cfg := format.GetServiceConfig(svc)
	rv := reflect.Indirect(reflect.ValueOf(cfg))
	for _, f := range sp.Fields {
		v := strings.TrimSpace(vals[f.Key])
		if v == "" {
			v = f.Default
		}
		if v == "" {
			if f.Required {
				return "", invalid(fieldKey(f.Key), "required")
			}
			continue
		}
		if ok, err := format.SetConfigField(rv, sp.fields[f.Key].info, v); !ok || err != nil {
			return "", invalid(fieldKey(f.Key), "not a valid value")
		}
	}
	raw := cfg.GetURL().String()
	if _, err := (&router.ServiceRouter{}).Locate(raw); err != nil {
		return "", invalid("fields", "%s", strings.TrimPrefix(err.Error(), scheme+": "))
	}
	return raw, nil
}

func genericURL(sp serviceSpec, vals map[string]string) (string, error) {
	target, err := url.Parse(strings.TrimSpace(vals["url"]))
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		return "", invalid(fieldKey("url"), "an http or https URL")
	}
	q := target.Query()
	_, pkr := generic.DefaultConfig()
	reserved := pkr.QueryFields()
	for k := range q {
		if strings.HasPrefix(k, "@") || strings.HasPrefix(k, "$") || slices.Contains(reserved, strings.ToLower(k)) {
			return "", invalid(fieldKey("url"), "the query key %s is taken by the webhook settings; paste a generic:// service URL instead", k)
		}
	}
	for _, f := range sp.Fields {
		v := strings.TrimSpace(vals[f.Key])
		if sp.fields[f.Key].info == nil || v == "" || sameValue(f, v, f.Default) {
			continue
		}
		q.Set(f.Key, v)
	}
	q.Set("template", "json")
	if token := strings.TrimSpace(bearerToken(vals["token"])); token != "" {
		q.Set("@Authorization", "Bearer "+token)
	}
	target.RawQuery = q.Encode()
	u, err := (&generic.Service{}).GetServiceURLFromCustom(target)
	if err != nil {
		return "", invalid(fieldKey("url"), "%s", err)
	}
	raw := u.String()
	if _, err := (&router.ServiceRouter{}).Locate(raw); err != nil {
		return "", invalid("fields", "%s", strings.TrimPrefix(err.Error(), generic.Scheme+": "))
	}
	return raw, nil
}

func bearerToken(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 6 && strings.EqualFold(v[:6], "bearer") && (len(v) == 6 || unicode.IsSpace(rune(v[6]))) {
		return strings.TrimSpace(v[6:])
	}
	return v
}

func escapeWebhookQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	_, pkr := generic.DefaultConfig()
	reserved := pkr.QueryFields()
	q := u.Query()
	for k, v := range q {
		if slices.Contains(reserved, strings.ToLower(k)) {
			delete(q, k)
			q[format.EscapeKey(k)] = v
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func keepGenericExtras(old, raw string, given map[string]string) (string, error) {
	ou, err := url.Parse(old)
	if err != nil {
		return "", err
	}
	nu, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	q := nu.Query()
	has := func(key string) bool {
		for k := range q {
			if strings.EqualFold(k, key) {
				return true
			}
		}
		return false
	}
	for k, v := range ou.Query() {
		if strings.EqualFold(k, "@authorization") {
			if _, ok := given["token"]; ok {
				continue
			}
		} else if !strings.HasPrefix(k, "@") && !strings.HasPrefix(k, "$") && !strings.EqualFold(k, "contenttype") {
			continue
		}
		if !has(k) {
			q[k] = v
		}
	}
	nu.RawQuery = q.Encode()
	return nu.String(), nil
}

func genericValues(raw string, cfg *generic.Config, vals map[string]string) {
	vals["url"] = cfg.WebhookURL().String()
	u, err := url.Parse(raw)
	if err != nil {
		return
	}
	for k, v := range u.Query() {
		if strings.EqualFold(k, "@authorization") && len(v) > 0 {
			if len(v[0]) > 7 && strings.EqualFold(v[0][:7], "bearer ") {
				vals["token"] = bearerToken(v[0])
			}
		}
	}
}

func readURL(raw string) (string, map[string]string, error) {
	r := &router.ServiceRouter{}
	scheme, _, err := r.ExtractServiceName(raw)
	if err != nil {
		return "", nil, invalid("url", "not a service URL")
	}
	sp, ok := specs()[scheme]
	if !ok {
		return "", nil, invalid("url", "unknown service %s", scheme)
	}
	svc, err := r.Locate(raw)
	if err != nil {
		return "", nil, invalid("url", "%s", strings.TrimPrefix(err.Error(), scheme+": "))
	}
	cfg := format.GetServiceConfig(svc)
	res := format.NewPropKeyResolver(cfg)
	rv := reflect.Indirect(reflect.ValueOf(cfg))
	nodes := map[string]format.Node{}
	for _, it := range format.GetConfigFormat(cfg).Items {
		nodes[it.Field().Name] = it
	}
	vals := map[string]string{}
	if gc, ok := cfg.(*generic.Config); ok {
		genericValues(raw, gc, vals)
	}
	for _, f := range sp.Fields {
		info := sp.fields[f.Key].info
		if info == nil {
			continue
		}
		v, err := fieldValue(res, rv, info, nodes[info.Name])
		if err != nil || v == "" || f.Key == "port" && v == "0" || sameValue(f, v, f.Default) {
			continue
		}
		vals[f.Key] = v
	}
	return scheme, vals, nil
}

func fieldValue(res format.PropKeyResolver, rv reflect.Value, info *format.FieldInfo, node format.Node) (string, error) {
	if len(info.Keys) > 0 {
		return res.Get(info.Keys[0])
	}
	if p, ok := rv.FieldByName(info.Name).Addr().Interface().(types.ConfigProp); ok {
		return p.GetPropValue()
	}
	switch n := node.(type) {
	case *format.ValueNode:
		return n.Value, nil
	case *format.ContainerNode:
		parts := []string{}
		for _, it := range n.Items {
			if vn, ok := it.(*format.ValueNode); ok {
				parts = append(parts, vn.Value)
			}
		}
		sep := info.ItemSeparator
		if sep == 0 {
			sep = ','
		}
		return strings.Join(parts, string(sep)), nil
	}
	return "", fmt.Errorf("field %s has no value", info.Name)
}

func splitFields(scheme string, vals map[string]string) (map[string]string, []string) {
	sp := specs()[scheme]
	shown, secret := map[string]string{}, []string{}
	for k, v := range vals {
		if sp.fields[k].Secret {
			secret = append(secret, k)
		} else {
			shown[k] = v
		}
	}
	slices.Sort(secret)
	return shown, secret
}

func secretValues(raw string) []string {
	scheme, vals, err := readURL(raw)
	if err != nil {
		return nil
	}
	_, keys := splitFields(scheme, vals)
	out := []string{}
	add := func(v string) {
		if len(v) < 4 {
			return
		}
		for _, x := range []string{v, url.QueryEscape(v), url.PathEscape(v)} {
			if !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
	}
	for _, k := range keys {
		add(vals[k])
	}
	if u, err := url.Parse(raw); err == nil {
		add(strings.Trim(u.Path, "/"))
		add(strings.Trim(u.EscapedPath(), "/"))
		if scheme == generic.Scheme {
			for k, vs := range u.Query() {
				if strings.HasPrefix(k, "@") || strings.HasPrefix(k, "$") {
					for _, v := range vs {
						add(v)
					}
				}
			}
		}
	}
	slices.SortFunc(out, func(a, b string) int { return len(b) - len(a) })
	return out
}

func messageFor(scheme string, m Message) (string, types.Params) {
	lines := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), "\n")
	}
	head := mark(m) + " " + m.Title
	link := m.absLink()
	switch scheme {
	case "telegram":
		text := fmt.Sprintf("%s <b>%s</b>", mark(m), html.EscapeString(m.Title))
		if m.Text != "" {
			text += "\n" + html.EscapeString(m.Text)
		}
		text += "\n<i>" + html.EscapeString(m.Host) + "</i>"
		if link != "" {
			text += "\n<a href=\"" + html.EscapeString(link) + "\">" + html.EscapeString(link) + "</a>"
		}
		return text, types.Params{"parsemode": "HTML", "preview": "No"}
	case "ntfy":
		p := types.Params{"title": m.Title, "priority": "3"}
		if m.Event != "resolved" {
			if v, ok := map[string]string{SeverityCrit: "5", SeverityWarning: "4"}[m.Severity]; ok {
				p["priority"] = v
			}
		}
		tags := map[string]string{SeverityCrit: "rotating_light", SeverityWarning: "warning", SeverityInfo: "information_source"}[m.Severity]
		if m.Event == "resolved" {
			tags = "white_check_mark"
		}
		if tags != "" {
			p["tags"] = tags
		}
		if link != "" {
			p["click"] = link
		}
		text := m.Text
		if text == "" {
			text = m.Title
		}
		return lines(text, m.Host), p
	case generic.Scheme:
		p := types.Params{"title": m.Title, "event": m.Event, "severity": m.Severity, "host": m.Host, "at": m.At.UTC().Format(time.RFC3339)}
		for k, v := range map[string]string{"rule": m.Rule, "incident": m.Incident, "link": m.Link, "explanation": m.AIText} {
			if v != "" {
				p[k] = v
			}
		}
		return m.Text, p
	case "smtp":
		subject := fmt.Sprintf("[%s] %s", strings.ToUpper(m.Severity), m.Title)
		if m.Event == "resolved" {
			subject = "[RESOLVED] " + m.Title
		}
		return m.Title + "\n\n" + lines(m.Text, "", m.Host, link), types.Params{"subject": subject}
	}
	return lines(m.Text, m.Host, link), types.Params{"title": head}
}

type uaTransport struct{ base http.RoundTripper }

func (t uaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", "Ingrest")
	return t.base.RoundTrip(req)
}

type sendError struct {
	msg string
	err error
}

func (e *sendError) Error() string { return e.msg }
func (e *sendError) Unwrap() error { return e.err }

func (s *sender) shoutrrr(ctx context.Context, t target, m Message) error {
	raw := t.secret.URL
	scheme, _, err := (&router.ServiceRouter{}).ExtractServiceName(raw)
	if raw == "" || err != nil {
		return errors.New("the channel has no service URL")
	}
	svc, err := (&router.ServiceRouter{}).Locate(raw)
	if err != nil {
		return errors.New("the stored service URL is not valid")
	}
	text, params := messageFor(scheme, m)
	res := format.NewPropKeyResolver(format.GetServiceConfig(svc))
	known := res.QueryFields()
	for k := range params {
		if scheme != generic.Scheme && !slices.Contains(known, k) {
			if k == "title" {
				text = params[k] + "\n" + text
			}
			delete(params, k)
		}
	}
	rt, err := router.NewWithOptions(nil, types.SenderOptions{HTTPClient: s.hooks, DialContext: s.dial, Timeout: sendTimeout}, raw)
	if err != nil {
		return errors.New("the stored service URL is not valid")
	}
	defer func() { _ = rt.Close() }()
	for _, e := range rt.SendContext(ctx, text, &params) {
		if e == nil {
			continue
		}
		var te *types.TargetError
		if errors.As(e, &te) {
			e = te.Err
		}
		msg := e.Error()
		for _, v := range secretValues(raw) {
			msg = strings.ReplaceAll(msg, v, "***")
		}
		return &sendError{msg: msg, err: e}
	}
	return nil
}
