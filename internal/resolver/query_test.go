package resolver

import (
	"context"
	"testing"

	"github.com/miekg/dns"
)

type captureUp struct {
	fakeUp
	got []*dns.Msg
}

func (u *captureUp) Exchange(ctx context.Context, m *dns.Msg) (*dns.Msg, error) {
	u.got = append(u.got, m.Copy())
	return u.fakeUp.Exchange(ctx, m)
}

func TestUpstreamQueryHasItsOwnID(t *testing.T) {
	for _, pass := range []bool{false, true} {
		s, st := testState()
		u := &captureUp{fakeUp: fakeUp{ttl: 60}}
		st.fwd.links = []*link{{u: u, st: UpstreamStatus{Healthy: true}}}
		st.cache, st.cfg.Passthrough = nil, pass
		ids := map[uint16]bool{}
		for range 8 {
			m := q("a.test")
			m.Id = 4242
			m.SetEdns0(4096, true)
			if r, _ := s.resolve(m, st, dstShared, srcWeb); r == nil || m.Id != 4242 {
				t.Fatal("the client message must be answered and stay as it is")
			}
		}
		for _, m := range u.got {
			ids[m.Id] = true
			if o := m.IsEdns0(); o == nil || !o.Do() || m.Question[0].Name != "a.test." {
				t.Fatalf("the rest of the query must go through: %v", m)
			}
		}
		if len(ids) < 7 {
			t.Fatalf("passthrough %v: every exchange needs its own id: %v", pass, ids)
		}
	}
}
