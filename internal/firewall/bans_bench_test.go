package firewall

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/store"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const benchList = "0190a0b0-0000-7000-8000-000000000001"

type quietNFT struct{}

func (quietNFT) Available() bool                                        { return true }
func (quietNFT) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }

func benchAddr(v6 bool, i int) string {
	if v6 {
		return fmt.Sprintf("2001:db8:%x:%x::/64", i>>16, i&0xffff)
	}
	return netip.AddrFrom4([4]byte{byte(11 + i>>24), byte(i >> 16), byte(i >> 8), byte(i)}).String()
}

func benchService(b *testing.B, v6 bool, bans, listed int) *Service {
	b.Helper()
	var nft NFT = quietNFT{}
	if os.Getenv("INGREST_NFT_NETNS") == "1" {
		nft = OSNFT{}
	}
	s := newService(b, nft)
	s.env.ListsDir = b.TempDir()
	s.env.BootDir = b.TempDir()
	s.env.Root = b.TempDir()
	s.bootDelay = time.Hour
	s.client = &http.Client{Transport: http.NewFileTransport(http.Dir(s.env.ListsDir))}
	cfg := DefaultConfig()
	cfg.Enabled = true
	if listed > 0 {
		s.trustedURL = "https://bots.invalid/trusted-bots.txt"
		cfg.Lists = []IPList{{ID: benchList, Name: "drops", URL: "https://lists.invalid/drops.txt"}}
		var drops, bots strings.Builder
		for i := range listed {
			fmt.Fprintf(&drops, "%d.%d.%d.0/24\n", 60+i>>16, i>>8&255, i&255)
		}
		for i := range 3000 {
			fmt.Fprintf(&bots, "198.%d.%d.0/28\n", 20+i>>8, i&255)
		}
		for name, data := range map[string]string{benchList: drops.String(), trustedID: bots.String()} {
			if err := os.WriteFile(filepath.Join(s.env.ListsDir, name+".txt"), []byte(data), 0o600); err != nil {
				b.Fatal(err)
			}
		}
	}
	expires := store.NullTime(time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second))
	err := s.st.Tx(b.Context(), func(q *db.Queries) error {
		for i := range bans {
			if err := q.InsertFirewallEntry(b.Context(), db.InsertFirewallEntryParams{
				ID: fmt.Sprintf("ban-%d", i), NodeID: store.LocalNode, SetName: SetBlock, Cidr: benchAddr(v6, i),
				Comment: "shield: blocked requests", Source: "shield", ExpiresAt: expires, CreatedAt: store.Now(),
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := s.Apply(b.Context(), cfg, false); err != nil {
		b.Fatal(err)
	}
	if err := s.Confirm(b.Context(), ""); err != nil {
		b.Fatal(err)
	}
	return s
}

func BenchmarkBan(b *testing.B) {
	for _, v6 := range []bool{false, true} {
		for _, listed := range []int{0, 20000, 200000} {
			for _, bans := range []int{100, 1000, 10000, 40000, maxAutoBans} {
				for _, batch := range []int{1, 1000} {
					b.Run(fmt.Sprintf("v6=%v/listed=%d/bans=%d/batch=%d", v6, listed, bans, batch), func(b *testing.B) {
						s := benchService(b, v6, bans, listed)
						next := bans
						b.ReportAllocs()
						for b.Loop() {
							list := make([]BanInput, batch)
							for i := range list {
								list[i] = BanInput{IP: benchAddr(v6, next), TTL: 24 * time.Hour, Reason: "shield: blocked requests", Source: "shield"}
								next++
							}
							res, err := s.BanAll(b.Context(), list)
							if err != nil || res[0].Repeat != 1 {
								b.Fatalf("%+v %v", res, err)
							}
						}
					})
				}
			}
		}
	}
}

func BenchmarkBootFile(b *testing.B) {
	for _, bans := range []int{1000, 10000, 50000} {
		b.Run(fmt.Sprintf("bans=%d", bans), func(b *testing.B) {
			s := benchService(b, true, bans, 0)
			b.ReportAllocs()
			for b.Loop() {
				s.bootSum = "changed"
				s.flushBoot(b.Context())
			}
		})
	}
}
