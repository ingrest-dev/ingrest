package alerts

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/ingrest-dev/ingrest/internal/httpx"
)

const sendTimeout = 20 * time.Second

type Message struct {
	Event    string    `json:"event" enum:"firing,repeat,resolved,digest,test,report"`
	Severity string    `json:"severity"`
	Title    string    `json:"title"`
	Text     string    `json:"text"`
	AIText   string    `json:"explanation,omitempty" doc:"AI explanation, also included in text"`
	Rule     string    `json:"rule,omitempty"`
	Incident string    `json:"incident,omitempty"`
	Link     string    `json:"link,omitempty"`
	Host     string    `json:"host"`
	At       time.Time `json:"at"`
}

type target struct {
	cfg    channelConfig
	secret channelSecret
}

type sender struct {
	hooks *http.Client
	dial  func(ctx context.Context, network, addr string) (net.Conn, error)
}

func newSender() *sender {
	base := httpx.DefaultTransport()
	return &sender{
		hooks: &http.Client{
			Timeout:       sendTimeout,
			Transport:     uaTransport{base: base},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
	}
}

func (s *sender) send(ctx context.Context, t target, m Message) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	return s.shoutrrr(ctx, t, m)
}

var severityMarks = map[string]string{SeverityCrit: "🔴", SeverityWarning: "🟠", SeverityInfo: "🔵"}

func (m Message) absLink() string {
	if strings.HasPrefix(m.Link, "https://") || strings.HasPrefix(m.Link, "http://") {
		return m.Link
	}
	return ""
}

func mark(m Message) string {
	if m.Event == "resolved" {
		return "✅"
	}
	if v, ok := severityMarks[m.Severity]; ok {
		return v
	}
	return "🔔"
}
