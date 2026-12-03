package ai

import (
	"strings"
	"testing"
)

func TestConnectionNameCountsLetters(t *testing.T) {
	s := newTestService(t)
	ctx := t.Context()
	name := strings.Repeat("ш", 60)
	c, err := s.SaveConnection(ctx, "", AIConnectionInput{Name: name, Protocol: ProtocolOpenAI, Model: "m", APIKey: "sk-1"})
	if err != nil || c.Name != name {
		t.Fatalf("60 letters: %+v %v", c, err)
	}
	if c, err = s.SaveConnection(ctx, c.ID, AIConnectionInput{Name: " " + name + " ", Protocol: ProtocolOpenAI, Model: "m"}); err != nil || c.Name != name {
		t.Fatalf("saved again: %+v %v", c, err)
	}
	if _, err := s.SaveConnection(ctx, c.ID, AIConnectionInput{Name: name + "ш", Protocol: ProtocolOpenAI, Model: "m"}); err == nil {
		t.Fatal("61 letters accepted")
	}
	set, err := s.Settings(ctx)
	if err != nil || len(set.Connections) != 1 || set.Connections[0].Name != name {
		t.Fatalf("after a refused rename: %+v %v", set.Connections, err)
	}
}
