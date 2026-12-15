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
	Test    string   `json:"test"`
	Host    string   `json:"host"`
	RX      int64    `json:"rx"`
	TX      int64    `json:"tx"`
	Reboot  bool     `json:"reboot,omitempty"`
	Images  []string `json:"images,omitempty"`
	Read    int64    `json:"disk_read,omitempty"`
	Write   int64    `json:"disk_write,omitempty"`
	SwapIn  int64    `json:"swap_in,omitempty"`
	SwapOut int64    `json:"swap_out,omitempty"`
}

type trafficSample struct {
	boot            string
	rx, tx          int64
	read, write     int64
	swapIn, swapOut int64
	images          map[string]bool
	imagesOK        bool
}

const trafficProbe = `for d in /sys/class/net/*; do [ -e "$d/device" ] && echo net $(cat "$d/statistics/rx_bytes") $(cat "$d/statistics/tx_bytes"); done
for d in /sys/block/*; do [ -e "$d/device" ] && echo disk $(awk '{print $3, $7}' "$d/stat"); done
echo swap $(awk '$1=="pswpin"{i=$2} $1=="pswpout"{o=$2} END{print i+0, o+0}' /proc/vmstat)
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
		rec := TrafficRecord{Test: t.Name(), Host: h.Addr}
		rec.set(after, *before)
		if after.boot != before.boot || rec.RX < 0 || rec.TX < 0 || rec.Read < 0 || rec.Write < 0 || rec.SwapIn < 0 || rec.SwapOut < 0 {
			rec.set(after, trafficSample{})
			rec.Reboot = true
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

func (r *TrafficRecord) set(after, before trafficSample) {
	r.RX, r.TX = after.rx-before.rx, after.tx-before.tx
	r.Read, r.Write = after.read-before.read, after.write-before.write
	r.SwapIn, r.SwapOut = after.swapIn-before.swapIn, after.swapOut-before.swapOut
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
		case "net", "disk", "swap":
			a, b, ok := pair(rest)
			if !ok {
				return trafficSample{}, false
			}
			switch kind {
			case "net":
				s.rx += a
				s.tx += b
			case "disk":
				s.read += a * 512
				s.write += b * 512
			case "swap":
				s.swapIn += a * 4096
				s.swapOut += b * 4096
			}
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

func pair(s string) (int64, int64, bool) {
	x, y, _ := strings.Cut(s, " ")
	a, err1 := strconv.ParseInt(x, 10, 64)
	b, err2 := strconv.ParseInt(y, 10, 64)
	return a, b, err1 == nil && err2 == nil
}

func shortID(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	return id[:min(12, len(id))]
}
