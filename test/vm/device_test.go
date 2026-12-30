//go:build vm

package vm

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups"
	"github.com/ingrest-dev/ingrest/internal/backups/devlink/devlinktest"
)

type pcApp struct {
	base  string
	token string
	node  string
	key   string
	http  *http.Client
}

func (p *pcApp) header() http.Header {
	h := http.Header{"Authorization": {"Bearer " + p.token}, "Content-Type": {"application/json"}}
	if p.node != "" {
		h.Set("X-Ingrest-Node", p.node)
	}
	if p.key != "" {
		h.Set(backups.StorageKeyHeader, p.key)
	}
	return h
}

func (p *pcApp) want(t *testing.T, status int, method, path string, body, out any) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, p.base+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = p.header()
	res, err := p.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != status {
		t.Fatalf("%s %s: %d, want %d\n%s", method, path, res.StatusCode, status, got)
	}
	if out != nil {
		if err := json.Unmarshal(got, out); err != nil {
			t.Fatalf("%s %s: %v\n%s", method, path, err, got)
		}
	}
}

func (h *Host) number(t *testing.T, command string) int64 {
	t.Helper()
	n, err := strconv.ParseInt(strings.TrimSpace(h.Run(t, command)), 10, 64)
	if err != nil {
		t.Fatalf("%s: %v", command, err)
	}
	return n
}

func TestBackupToHomeComputer(t *testing.T) {
	far := secondHost(t)
	near := Shared(t)
	nodeID := joinNode(t, near, far, "second", false)
	session := near.adminSession(t)
	var code struct {
		Link string `json:"link"`
	}
	session.want(t, http.StatusCreated, "POST", "/api/v1/pair/codes", map[string]any{"backups": true}, &code)
	link, err := url.Parse(code.Link)
	if err != nil || link.Scheme != "ingrest" {
		t.Fatalf("link %q: %v", code.Link, err)
	}
	app := &pcApp{base: near.publicBase(t) + "/api/v1", token: link.Query().Get("code"), http: &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}},
	}}
	if !strings.HasPrefix(near.publicBase(t), "https://"+link.Host) {
		t.Fatalf("link %q does not lead to %s", code.Link, near.publicBase(t))
	}
	var paired struct {
		Key string `json:"key"`
	}
	app.want(t, http.StatusCreated, "POST", "/pair", map[string]any{"name": "vmtest", "platform": "linux"}, &paired)
	app.token = paired.Key
	copies := t.TempDir()
	for _, c := range []struct {
		name string
		h    *Host
		node string
	}{{"controller", near, ""}, {"node", far, nodeID}} {
		t.Run(c.name, func(t *testing.T) {
			one := *app
			one.node = c.node
			homeComputer(t, c.h, &one, near, copies)
		})
	}
	t.Run("another server", func(t *testing.T) { offeredCopy(t, near, app) })
}

func offeredCopy(t *testing.T, h *Host, app *pcApp) {
	if lastCopy.made.Repository == "" {
		t.Skip("no copy was made")
	}
	var offer struct {
		ID  string `json:"id"`
		Key string `json:"storage_key"`
	}
	one := *app
	one.want(t, http.StatusCreated, "POST", "/backups/device-offers", map[string]any{
		"name": "vmtest", "server": "second", "repository": lastCopy.made.Repository, "password": lastCopy.made.Password,
	}, &offer)
	one.key = offer.Key
	pc := &devlinktest.Device{Dir: lastCopy.dir, ReadOnly: true}
	t.Cleanup(pc.Disconnect)
	go func() {
		_ = pc.Connect(context.WithoutCancel(t.Context()), strings.Replace(one.base, "https://", "wss://", 1)+"/backups/device-offers/"+offer.ID+"/channel", one.http, one.header())
	}()
	session := h.adminSession(t)
	var offers struct {
		Items []backups.BackupOffer `json:"items"`
	}
	for end := time.Now().Add(20 * time.Second); len(offers.Items) != 1 || !offers.Items[0].Connected; time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatalf("offers %+v", offers.Items)
		}
		session.want(t, http.StatusOK, "GET", "/api/v1/backups/device-offers", nil, &offers)
	}
	keys := offers.Items[0].Keys
	var found struct {
		Sources []backups.PanelRestoreSource `json:"sources"`
	}
	session.want(t, http.StatusOK, "POST", "/api/v1/backups/panel-restore/inspect", map[string]any{"keys": keys}, &found)
	if len(found.Sources) != 1 || found.Sources[0].Problem != "" || len(found.Sources[0].Snapshots) != 2 || !found.Sources[0].Snapshots[0].Panel {
		t.Fatalf("sources %+v", found.Sources)
	}
	src := map[string]any{"keys": keys, "source": found.Sources[0].ID, "snapshot": found.Sources[0].Snapshots[0].ID}
	var job struct {
		ID string `json:"job_id"`
	}
	session.want(t, http.StatusAccepted, "POST", "/api/v1/backups/panel-restore/stage", src, &job)
	h.WaitJob(t, job.ID)
	session.want(t, http.StatusNoContent, "DELETE", "/api/v1/backups/panel-restore", nil, nil)

	h.Run(t, "rm -rf /srv/restored; docker volume rm -f pcvol")
	t.Cleanup(func() { h.Run(t, "rm -rf /srv/restored; docker volume rm -f pcvol") })
	files := maps.Clone(src)
	files["items"], files["mode"], files["target"] = []string{"path:/srv/sites"}, "directory", "/srv/restored"
	session.want(t, http.StatusAccepted, "POST", "/api/v1/backups/foreign/restore", files, &job)
	h.WaitJob(t, job.ID)
	volume := maps.Clone(src)
	volume["items"], volume["mode"] = []string{"volume:docker/pcvol"}, "original"
	session.want(t, http.StatusAccepted, "POST", "/api/v1/backups/foreign/restore", volume, &job)
	h.WaitJob(t, job.ID)
	if got := h.Run(t, "find /srv/restored -path '*pc/note' -exec cat {} +; docker run --rm -v pcvol:/v busybox cat /v/file"); got != "second\nkept\n" {
		t.Fatalf("restored %q", got)
	}
	if n := pc.Refused.Load(); n != 0 {
		t.Fatalf("%d writes reached the computer", n)
	}
	one.want(t, http.StatusNoContent, "DELETE", "/backups/device-offers/"+offer.ID, nil, nil)
}

var lastCopy struct {
	made backups.BackupDeviceCreated
	dir  string
}

func homeComputer(t *testing.T, h *Host, app *pcApp, controller *Host, copies string) {
	h.Run(t, "mkdir -p /srv/sites/pc && head -c 300000000 /dev/urandom > /srv/sites/pc/big && echo first > /srv/sites/pc/note && docker volume create pcvol && docker run --rm -v pcvol:/v busybox sh -c 'echo kept > /v/file' 2>/dev/null")
	t.Cleanup(func() { h.Run(t, "rm -rf /srv/sites/pc; docker volume rm -f pcvol") })
	var src struct {
		Items []backups.BackupDeviceSource `json:"items"`
	}
	app.want(t, http.StatusOK, "GET", "/backups/device/sources", nil, &src)
	sources, kinds := []backups.BackupSource{}, map[string]int{}
	for _, it := range src.Items {
		kinds[it.Source.Kind]++
		if it.Source.Kind != backups.SourceVolume || it.Source.Volume == "pcvol" {
			sources = append(sources, it.Source)
		}
	}
	if kinds[backups.SourcePath] == 0 || kinds[backups.SourcePanel] != 1 || kinds[backups.SourceVolume] == 0 {
		t.Fatalf("sources %+v", src.Items)
	}
	var made backups.BackupDeviceCreated
	app.want(t, http.StatusCreated, "POST", "/backups/device", backups.BackupDeviceInput{Name: "vmtest", Platform: "linux", Sources: sources, Schedule: "@daily"}, &made)
	app.key = made.StorageKey
	path := "/backups/device/" + made.ID
	view := func() backups.BackupDevice {
		t.Helper()
		var d backups.BackupDevice
		app.want(t, http.StatusOK, "GET", path, nil, &d)
		return d
	}
	until := func(what string, limit time.Duration, ok func(backups.BackupDevice) bool) backups.BackupDevice {
		t.Helper()
		for end := time.Now().Add(limit); ; time.Sleep(500 * time.Millisecond) {
			d := view()
			if ok(d) {
				return d
			}
			if time.Now().After(end) {
				t.Fatalf("%s: %+v %+v", what, d, d.LastRun)
			}
		}
	}
	if d := view(); !d.Due || d.Connected {
		t.Fatalf("new computer %+v", d)
	}
	id := app.node
	if id == "" {
		id = "local"
	}
	signaled := false
	for end := time.Now().Add(100 * time.Second); !signaled && time.Now().Before(end); time.Sleep(2 * time.Second) {
		var sum struct {
			Servers []struct {
				ID      string `json:"id"`
				Devices []struct {
					ID  string `json:"id"`
					Due bool   `json:"due"`
				} `json:"devices"`
			} `json:"servers"`
		}
		app.want(t, http.StatusOK, "GET", "/summary", nil, &sum)
		for _, s := range sum.Servers {
			for _, d := range s.Devices {
				signaled = signaled || s.ID == id && d.ID == made.ID && d.Due
			}
		}
	}
	if !signaled {
		t.Fatal("the summary does not call for the computer")
	}

	const used = "du -sb /opt/ingrest/data | cut -f1"
	const parts = "cd /opt/ingrest/data && du -sm * | sort -rn | head -8 | tr '\\n' ' '"
	t.Logf("before: %s", h.Run(t, parts))
	before := h.number(t, used)
	pc := &devlinktest.Device{Dir: copies}
	t.Cleanup(pc.Disconnect)
	lost := make(chan string, 8)
	connect := func() {
		go func() {
			lost <- fmt.Sprint(pc.Connect(context.WithoutCancel(t.Context()), strings.Replace(app.base, "https://", "wss://", 1)+path+"/channel", app.http, app.header()))
		}()
		until("the channel", 20*time.Second, func(d backups.BackupDevice) bool {
			select {
			case why := <-lost:
				t.Fatalf("the channel closed: %s", why)
			default:
			}
			return d.Connected
		})
	}
	start := time.Now()
	connect()
	var peak int64
	d := until("the first backup", 3*time.Minute, func(d backups.BackupDevice) bool {
		peak = max(peak, h.number(t, used))
		return d.Running == nil && d.LastRun != nil
	})
	if d.LastRun.Status != "succeeded" || pc.Refused.Load() != 0 {
		t.Fatalf("first backup %+v, %d refused", d.LastRun, pc.Refused.Load())
	}
	t.Logf("first backup: %s, %d MB sent, data dir before %d, peak %d, after %d MB, restic cache %s, panel memory peak %s", time.Since(start).Round(time.Second), pc.Bytes.Load()>>20,
		before>>20, peak>>20, h.number(t, used)>>20, strings.TrimSpace(h.Run(t, "du -sh /opt/ingrest/data/backups/*cache* 2>/dev/null | tr '\\n' ' '")), strings.TrimSpace(h.Run(t, "systemctl show -P MemoryPeak ingrest")))
	t.Logf("after: %s", h.Run(t, parts))
	if grown := h.number(t, used) - before; grown > 60<<20 {
		t.Errorf("the backup left %d MB on the server", grown>>20)
	}

	h.Run(t, "echo second > /srv/sites/pc/note; head -c 200000000 /dev/urandom > /srv/sites/pc/more")
	sent := pc.Bytes.Load()
	pc.CutAfter(40 << 20)
	app.want(t, http.StatusAccepted, "POST", path+"/run", nil, nil)
	until("the cut", time.Minute, func(d backups.BackupDevice) bool { return !d.Connected })
	<-lost
	time.Sleep(5 * time.Second)
	connect()
	d = until("the continued backup", 3*time.Minute, func(d backups.BackupDevice) bool { return d.Running == nil && d.LastRun != nil && d.LastRun.ID != "" })
	if d.LastRun.Status != "succeeded" {
		t.Fatalf("continued backup %+v", d.LastRun)
	}
	t.Logf("after the cut: %d MB sent for 200 MB of new data", (pc.Bytes.Load()-sent)>>20)

	var snaps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	h.API(t, "GET", "/backups/sets/"+made.Repository+"/snapshots?storage="+made.ID, nil, &snaps)
	if len(snaps.Items) != 2 {
		t.Fatalf("snapshots %+v", snaps)
	}
	h.Run(t, "echo broken > /srv/sites/pc/note; rm /srv/sites/pc/more; docker run --rm -v pcvol:/v busybox sh -c 'echo broken > /v/file'")
	var contents struct {
		Items []struct {
			Key  string `json:"key"`
			Kind string `json:"kind"`
		} `json:"items"`
	}
	h.API(t, "GET", "/backups/sets/"+made.Repository+"/snapshots/"+snaps.Items[0].ID+"?storage="+made.ID, nil, &contents)
	items := []string{}
	for _, it := range contents.Items {
		if it.Kind == backups.SourceVolume || it.Key == "path:/srv/sites" {
			items = append(items, it.Key)
		}
	}
	h.Job(t, "POST", "/backups/sets/"+made.Repository+"/restore", map[string]any{"storage": made.ID, "snapshot": snaps.Items[0].ID, "items": items, "mode": "original"})
	if got := h.Run(t, "cat /srv/sites/pc/note; stat -c %s /srv/sites/pc/more; docker run --rm -v pcvol:/v busybox cat /v/file"); got != "second\n200000000\nkept\n" {
		t.Fatalf("restored %q", got)
	}

	pc.Disconnect()
	<-lost
	until("the channel is closed", 30*time.Second, func(d backups.BackupDevice) bool { return !d.Connected })
	if status, data, err := h.Request("GET", "/backups/sets/"+made.Repository+"/snapshots?storage="+made.ID, nil); err != nil || status != http.StatusConflict || !strings.Contains(string(data), "device_offline") {
		t.Fatalf("copies of a closed computer: %d %v %s", status, err, data)
	}
	if !view().Wanted {
		t.Fatal("the computer is not called for")
	}
	h.Run(t, "systemctl restart ingrest")
	h.waitAPI(t, time.Minute)
	for end := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		status, _, err := controller.Request("GET", "/nodes", nil)
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, app.base+path, nil)
		req.Header = app.header()
		if res, rerr := app.http.Do(req); err == nil && status == http.StatusOK && rerr == nil {
			_ = res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(end) {
			t.Fatal("the panel did not come back")
		}
	}
	connect()
	app.want(t, http.StatusNoContent, "DELETE", path, nil, nil)
	select {
	case <-lost:
	case <-time.After(20 * time.Second):
		t.Fatal("the channel of a removed computer stays open")
	}
	if left := strings.TrimSpace(h.Run(t, "ls /run/ingrest/devices 2>/dev/null | wc -l")); left != "0" {
		t.Fatalf("%s sockets left", left)
	}
	lastCopy.made, lastCopy.dir = made, copies
	if left := fmt.Sprint(h.Run(t, "ls /opt/ingrest/data/backups")); strings.Contains(left, made.ID) {
		t.Fatalf("left on the server: %s", left)
	}
}
