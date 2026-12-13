//go:build vm

package vm

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type TrafficRecord struct {
	Test   string   `json:"test"`
	Host   string   `json:"host"`
	RX     int64    `json:"rx"`
	TX     int64    `json:"tx"`
	Reboot bool     `json:"reboot,omitempty"`
	Images []string `json:"images,omitempty"`
}

type trafficSample struct {
	boot     string
	rx, tx   int64
	images   map[string]bool
	imagesOK bool
}

const trafficProbe = `for d in /sys/class/net/*; do [ -e "$d/device" ] && echo net $(cat "$d/statistics/rx_bytes") $(cat "$d/statistics/tx_bytes"); done
echo boot $(cat /proc/sys/kernel/random/boot_id)
if out=$(timeout 20 docker image ls --no-trunc --format '{{.ID}} {{.Repository}}:{{.Tag}} {{.Size}}' 2>/dev/null); then echo images; printf '%s\n' "$out" | sed 's/^/img /'; fi
true`

var trafficMu sync.Mutex

func (h *Host) meter(t *testing.T) {
	t.Helper()
	h.meterFrom(t, h.trafficStart())
}

func (h *Host) trafficStart() *trafficSample {
	if os.Getenv("VM_TRAFFIC_LOG") == "" {
		return nil
	}
	s, ok := h.sampleTraffic()
	if !ok {
		return nil
	}
	return &s
}

func (h *Host) meterFrom(t *testing.T, before *trafficSample) {
	t.Helper()
	path := os.Getenv("VM_TRAFFIC_LOG")
	if path == "" || before == nil {
		return
	}
	t.Cleanup(func() {
		after, ok := h.sampleTraffic()
		if !ok {
			return
		}
		rec := TrafficRecord{Test: t.Name(), Host: h.Addr, RX: after.rx - before.rx, TX: after.tx - before.tx}
		if after.boot != before.boot || rec.RX < 0 || rec.TX < 0 {
			rec.RX, rec.TX, rec.Reboot = after.rx, after.tx, true
		}
		if before.imagesOK && after.imagesOK {
			for img := range after.images {
				if !before.images[img] {
					rec.Images = append(rec.Images, img)
				}
			}
		}
		line, err := json.Marshal(rec)
		if err != nil {
			return
		}
		trafficMu.Lock()
		defer trafficMu.Unlock()
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Logf("traffic log: %v", err)
			return
		}
		defer f.Close()
		_, _ = f.Write(append(line, '\n'))
	})
}

func (h *Host) sampleTraffic() (trafficSample, bool) {
	out, err := h.Try(trafficProbe)
	if err != nil {
		return trafficSample{}, false
	}
	s := trafficSample{images: map[string]bool{}}
	for line := range strings.Lines(out) {
		kind, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch kind {
		case "net":
			rx, tx, _ := strings.Cut(rest, " ")
			r, err1 := strconv.ParseInt(rx, 10, 64)
			w, err2 := strconv.ParseInt(tx, 10, 64)
			if err1 != nil || err2 != nil {
				return trafficSample{}, false
			}
			s.rx += r
			s.tx += w
		case "boot":
			s.boot = rest
		case "images":
			s.imagesOK = true
		case "img":
			id, ref, _ := strings.Cut(rest, " ")
			s.images[ref+" "+shortID(id)] = true
		}
	}
	return s, s.boot != ""
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}
