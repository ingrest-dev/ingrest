package updates

import (
	"github.com/ingrest-dev/ingrest/internal/panel"
	"github.com/ingrest-dev/ingrest/internal/relchan"
	"github.com/ingrest-dev/ingrest/internal/updpolicy"
)

type NodePanel struct {
	When    string
	Pending string
}

func (n NodePanel) auto() bool { return n.When != updpolicy.WhenNotify }

func (n NodePanel) waits(st *panel.PanelUpdate) bool {
	return n.auto() && relchan.Newer(n.Pending, st.Current) && !relchan.Newer(n.Pending, st.Latest.Version)
}

func (s *Service) countNodes(match func(NodePanel) bool) int {
	if s.d.Nodes == nil {
		return 0
	}
	count := 0
	for _, n := range s.d.Nodes() {
		if match(n) {
			count++
		}
	}
	return count
}

func (s *Service) waitingNodes(st *panel.PanelUpdate) int {
	return s.countNodes(func(n NodePanel) bool { return n.waits(st) })
}

func (s *Service) autoNodes() int { return s.countNodes(NodePanel.auto) }
