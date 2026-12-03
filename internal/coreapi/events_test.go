package coreapi

import (
	"testing"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/auth"
	"github.com/ingrest-dev/ingrest/internal/events"
	"github.com/ingrest-dev/ingrest/internal/realtime"
)

func TestEventAllowed(t *testing.T) {
	p := &auth.Principal{Scopes: []string{"events:read", "metrics:read"}}
	for _, c := range []struct {
		e  events.Event
		ok bool
	}{
		{events.Event{Topic: "metrics"}, true},
		{events.Event{Topic: "job:0190"}, false},
		{events.Event{Topic: "jobs"}, false},
		{events.Event{Topic: "shield"}, false},
		{events.Event{Topic: "unknown"}, false},
		{events.Event{Topic: realtime.TopicChanges, Data: api.Change{Scope: "metrics:write"}}, true},
		{events.Event{Topic: realtime.TopicChanges, Data: api.Change{Scope: "sites:write"}}, false},
		{events.Event{Topic: realtime.TopicChanges, Data: api.Change{Op: "createToken"}}, false},
	} {
		if eventAllowed(p, c.e) != c.ok {
			t.Errorf("%+v: want %v", c.e, c.ok)
		}
	}
	sess := &auth.Principal{SessionID: "s", Scopes: []string{"*"}}
	if !eventAllowed(sess, events.Event{Topic: realtime.TopicChanges, Data: api.Change{Op: "createToken"}}) {
		t.Fatal("the panel UI must see session-only changes")
	}
	if eventAllowed(nil, events.Event{Topic: "metrics"}) {
		t.Fatal("no principal")
	}
}
