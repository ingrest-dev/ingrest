package main

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

type trafficRecord struct {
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

const trafficTop = 25

func trafficLog(logPath string) string {
	return strings.TrimSuffix(logPath, ".log") + ".traffic.jsonl"
}

func readTraffic(runs []laneRun) []trafficRecord {
	var out []trafficRecord
	for _, r := range runs {
		f, err := os.Open(trafficLog(r.Log))
		if err != nil {
			continue
		}
		recs, err := parseTraffic(f)
		f.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "vmpar: traffic of lane %s: %v\n", r.Name, err)
		}
		out = append(out, recs...)
	}
	return out
}

func parseTraffic(r io.Reader) ([]trafficRecord, error) {
	var out []trafficRecord
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var rec trafficRecord
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Test != "" {
			out = append(out, rec)
		}
	}
	return out, sc.Err()
}

func writeTraffic(b *strings.Builder, recs []trafficRecord) {
	if len(recs) == 0 {
		return
	}
	var rx, tx int64
	for _, r := range recs {
		rx += r.RX
		tx += r.TX
	}
	sorted := slices.Clone(recs)
	slices.SortStableFunc(sorted, func(a, b trafficRecord) int { return cmp.Compare(b.RX, a.RX) })
	fmt.Fprintf(b, "\n## Traffic\n\nReceived %s, sent %s on the test VMs (internet and LAN; a reboot counts since boot).\n\n", bytesText(rx), bytesText(tx))
	b.WriteString("| Test | Host | RX | TX | New images |\n| --- | --- | --- | --- | --- |\n")
	for _, r := range sorted[:min(trafficTop, len(sorted))] {
		note := ""
		if r.Reboot {
			note = " (reboot)"
		}
		fmt.Fprintf(b, "| %s | %s | %s%s | %s | %d |\n", r.Test, r.Host, bytesText(r.RX), note, bytesText(r.TX), len(r.Images))
	}
	type seen struct{ image, test, host string }
	var images []seen
	known := map[string]bool{}
	for _, r := range recs {
		for _, img := range r.Images {
			if key := r.Host + " " + img; !known[key] {
				known[key] = true
				images = append(images, seen{img, r.Test, r.Host})
			}
		}
	}
	if len(images) == 0 {
		return
	}
	slices.SortStableFunc(images, func(a, b seen) int { return cmp.Compare(a.image, b.image) })
	b.WriteString("\n## Images that appeared during the run\n\nPulled or built after the snapshot, so downloaded again on every run unless they are built locally.\n\n")
	b.WriteString("| Image (size, id) | First test | Host |\n| --- | --- | --- |\n")
	for _, s := range images {
		fmt.Fprintf(b, "| %s | %s | %s |\n", s.image, s.test, s.host)
	}
}

func writeDisk(b *strings.Builder, recs []trafficRecord) {
	var read, write, swapIn, swapOut int64
	for _, r := range recs {
		read += r.Read
		write += r.Write
		swapIn += r.SwapIn
		swapOut += r.SwapOut
	}
	if read+write == 0 {
		return
	}
	sorted := slices.Clone(recs)
	slices.SortStableFunc(sorted, func(a, b trafficRecord) int { return cmp.Compare(b.Read+b.Write, a.Read+a.Write) })
	fmt.Fprintf(b, "\n## Disk\n\nRead %s, written %s, swapped in %s, out %s inside the test VMs (guest block devices; a reboot counts since boot).\n\n",
		bytesText(read), bytesText(write), bytesText(swapIn), bytesText(swapOut))
	b.WriteString("| Test | Host | Read | Written | Swap in | Swap out |\n| --- | --- | --- | --- | --- | --- |\n")
	for _, r := range sorted[:min(trafficTop, len(sorted))] {
		note := ""
		if r.Reboot {
			note = " (reboot)"
		}
		fmt.Fprintf(b, "| %s | %s | %s%s | %s | %s | %s |\n", r.Test, r.Host, bytesText(r.Read), note, bytesText(r.Write), bytesText(r.SwapIn), bytesText(r.SwapOut))
	}
}

func bytesText(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit && exp < 4; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTP"[exp])
}
