package backups

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

type fakeVersion struct {
	id     string
	size   int
	marker bool
}

type fakeS3 struct {
	mu         sync.Mutex
	versioning string
	lifecycle  string
	policy     string
	allow      map[string]bool
	objects    map[string][]fakeVersion
	seq        int
	down       bool
}

func newFakeS3() *fakeS3 {
	return &fakeS3{allow: map[string]bool{}, objects: map[string][]fakeVersion{}}
}

func (f *fakeS3) fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>%s</Message></Error>", code, code)
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		f.fail(w, http.StatusServiceUnavailable, "ServiceUnavailable")
		return
	}
	q := r.URL.Query()
	_, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	op := func(name string) bool {
		if !f.allow[name] {
			f.fail(w, http.StatusForbidden, "AccessDenied")
			return false
		}
		return true
	}
	body, _ := io.ReadAll(r.Body)
	switch {
	case q.Has("versioning") && r.Method == http.MethodGet:
		if op("GetBucketVersioning") {
			fmt.Fprintf(w, "<VersioningConfiguration><Status>%s</Status></VersioningConfiguration>", f.versioning)
		}
	case q.Has("versioning") && r.Method == http.MethodPut:
		if op("PutBucketVersioning") {
			var v struct{ Status string }
			_ = xml.Unmarshal(body, &v)
			f.versioning = v.Status
		}
	case q.Has("lifecycle") && r.Method == http.MethodGet:
		switch {
		case !op("GetLifecycleConfiguration"):
		case f.lifecycle == "":
			f.fail(w, http.StatusNotFound, "NoSuchLifecycleConfiguration")
		default:
			fmt.Fprint(w, f.lifecycle)
		}
	case q.Has("lifecycle") && r.Method == http.MethodPut:
		if op("PutLifecycleConfiguration") {
			f.lifecycle = string(body)
		}
	case q.Has("lifecycle") && r.Method == http.MethodDelete:
		if op("DeleteLifecycle") {
			f.lifecycle = ""
			w.WriteHeader(http.StatusNoContent)
		}
	case q.Has("policy") && r.Method == http.MethodGet:
		switch {
		case !op("GetBucketPolicy"):
		case f.policy == "":
			f.fail(w, http.StatusNotFound, "NoSuchBucketPolicy")
		default:
			fmt.Fprint(w, f.policy)
		}
	case q.Has("policy") && r.Method == http.MethodPut:
		if op("PutBucketPolicy") {
			f.policy = string(body)
			w.WriteHeader(http.StatusNoContent)
		}
	case q.Has("policy") && r.Method == http.MethodDelete:
		if op("PutBucketPolicy") {
			f.policy = ""
			w.WriteHeader(http.StatusNoContent)
		}
	case q.Has("versions"):
		if op("ListBucketVersions") {
			f.listVersions(w, q.Get("prefix"))
		}
	case r.Method == http.MethodPut && key != "":
		f.seq++
		v := fakeVersion{size: len(body)}
		if f.versioning == "Enabled" {
			v.id = "v" + strconv.Itoa(f.seq)
			w.Header().Set("x-amz-version-id", v.id)
			f.objects[key] = append(f.objects[key], v)
		} else {
			f.objects[key] = []fakeVersion{v}
		}
	case r.Method == http.MethodDelete && q.Has("versionId"):
		if op("DeleteObjectVersion") {
			f.objects[key] = slices.DeleteFunc(f.objects[key], func(v fakeVersion) bool { return v.id == q.Get("versionId") })
			w.WriteHeader(http.StatusNoContent)
		}
	case r.Method == http.MethodDelete && key != "":
		f.seq++
		if f.versioning == "Enabled" {
			f.objects[key] = append(f.objects[key], fakeVersion{id: "v" + strconv.Itoa(f.seq), marker: true})
		} else {
			delete(f.objects, key)
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f.fail(w, http.StatusNotImplemented, "NotImplemented")
	}
}

func (f *fakeS3) listVersions(w http.ResponseWriter, prefix string) {
	var b strings.Builder
	b.WriteString("<ListVersionsResult><IsTruncated>false</IsTruncated>")
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range f.objects {
			if !yield(k) {
				return
			}
		}
	}) {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		vs := f.objects[k]
		for i, v := range vs {
			tag := "Version"
			if v.marker {
				tag = "DeleteMarker"
			}
			fmt.Fprintf(&b, "<%s><Key>%s</Key><VersionId>%s</VersionId><IsLatest>%t</IsLatest><Size>%d</Size></%s>", tag, k, v.id, i == len(vs)-1, v.size, tag)
		}
	}
	b.WriteString("</ListVersionsResult>")
	fmt.Fprint(w, b.String())
}

func (f *fakeS3) snapshot() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := []string{}
	for k, vs := range f.objects {
		if strings.Contains(k, protectDir) {
			continue
		}
		keys = append(keys, fmt.Sprintf("%s=%v", k, vs))
	}
	slices.Sort(keys)
	return strings.Join([]string{f.versioning, canonLifecycle(f.lifecycle), f.policy, strings.Join(keys, ";")}, "|")
}

func canonLifecycle(raw string) string {
	var c struct {
		Rules []struct {
			ID     string
			Status string
			Prefix string `xml:"Filter>Prefix"`
			Hidden int    `xml:"NoncurrentVersionExpiration>NoncurrentDays"`
			Abort  int    `xml:"AbortIncompleteMultipartUpload>DaysAfterInitiation"`
			Expire int    `xml:"Expiration>Days"`
		} `xml:"Rule"`
	}
	if raw == "" {
		return ""
	}
	if err := xml.Unmarshal([]byte(raw), &c); err != nil {
		return "bad xml: " + err.Error()
	}
	return fmt.Sprintf("%+v", c.Rules)
}

func (f *fakeS3) hidden(prefix string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for k, vs := range f.objects {
		if !strings.HasPrefix(k, prefix) || len(vs) == 0 {
			continue
		}
		for _, v := range vs[:len(vs)-1] {
			n += int64(v.size)
		}
	}
	return n
}

func (f *fakeS3) set(change func(*fakeS3)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func lifecycleXML(rules ...string) string {
	return "<LifecycleConfiguration>" + strings.Join(rules, "") + "</LifecycleConfiguration>"
}

func ruleXML(id, prefix, body string) string {
	return fmt.Sprintf("<Rule><ID>%s</ID><Filter><Prefix>%s</Prefix></Filter><Status>Enabled</Status>%s</Rule>", id, prefix, body)
}

const (
	keepHidden30 = "<NoncurrentVersionExpiration><NoncurrentDays>30</NoncurrentDays></NoncurrentVersionExpiration>"
	abortUploads = "<AbortIncompleteMultipartUpload><DaysAfterInitiation>7</DaysAfterInitiation></AbortIncompleteMultipartUpload>"
)

func codes(p BackupStorageProtection) []string {
	out := []string{}
	for _, x := range p.Problems {
		c := x.Code
		if x.Blocker {
			c += "!"
		}
		if x.Detail != "" {
			c += " " + x.Detail
		}
		out = append(out, c)
	}
	return out
}

func TestS3ProtectionCheck(t *testing.T) {
	f := newFakeS3()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	st, err := newS3Store(storageConfig{Endpoint: srv.URL, Bucket: "bk/backups", Region: "us-east-1"}, storageSecret{AccessKey: "a", SecretKey: "b"})
	if err != nil {
		t.Fatal(err)
	}
	reads := []string{"GetBucketVersioning", "GetLifecycleConfiguration", "GetBucketPolicy", "ListBucketVersions"}
	full := append(slices.Clone(reads), "DeleteObjectVersion", "PutBucketVersioning", "PutLifecycleConfiguration", "DeleteLifecycle", "PutBucketPolicy")
	allow := func(names ...string) func(*fakeS3) {
		return func(f *fakeS3) {
			f.allow = map[string]bool{}
			for _, n := range names {
				f.allow[n] = true
			}
		}
	}
	f.set(func(f *fakeS3) {
		allow(full...)(f)
		f.objects["backups/set1/config"] = []fakeVersion{{size: 155}}
		f.objects["other/file"] = []fakeVersion{{size: 9}}
	})
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	step := func(name, state string, want ...string) BackupStorageProtection {
		t.Helper()
		before := f.snapshot()
		p := checkS3Protection(t.Context(), st, now)
		if p.State != state || !slices.Equal(codes(p), append([]string{}, want...)) {
			t.Fatalf("%s: state %s, problems %q, error %q", name, p.State, codes(p), p.Error)
		}
		if after := f.snapshot(); after != before {
			t.Fatalf("%s: the check changed the bucket\nbefore %s\nafter  %s", name, before, after)
		}
		return p
	}

	step("no versioning", ProtectionFailed, "versioning_off!")
	f.set(func(f *fakeS3) {
		f.versioning = "Enabled"
		f.objects["backups/set1/config"] = []fakeVersion{{id: "v0", size: 155}}
	})
	step("full key", ProtectionFailed, "no_history_limit", "no_multipart_abort", "version_delete_allowed! s3:DeleteObjectVersion",
		"settings_writable! s3:PutBucketVersioning, s3:PutLifecycleConfiguration, s3:PutBucketPolicy")
	f.set(allow(append(slices.Clone(reads), "PutBucketPolicy")...))
	step("key may change the policy", ProtectionFailed, "no_history_limit", "no_multipart_abort", "settings_writable! s3:PutBucketPolicy")
	f.set(allow(append(slices.Clone(reads), "DeleteLifecycle")...))
	step("restricted key that may only drop the lifecycle, no lifecycle", ProtectionOK, "no_history_limit", "no_multipart_abort")
	f.set(allow(append(slices.Clone(reads), "PutLifecycleConfiguration")...))
	p := checkS3Protection(t.Context(), st, now)
	if p.State != ProtectionFailed || !slices.Equal(codes(p), []string{"no_history_limit", "no_multipart_abort", "settings_writable! s3:PutLifecycleConfiguration"}) {
		t.Fatalf("key may add but not drop a lifecycle: state %s, problems %q, error %q", p.State, codes(p), p.Error)
	}
	f.set(func(f *fakeS3) { f.lifecycle = "" })
	f.set(allow(append(slices.Clone(reads), "DeleteLifecycle")...))
	f.set(func(f *fakeS3) { f.lifecycle = lifecycleXML(ruleXML("hist", "", keepHidden30+abortUploads)) })
	p = step("lifecycle 30 days", ProtectionOK)
	if p.HistoryDays != 30 {
		t.Fatalf("history days %d", p.HistoryDays)
	}
	f.set(func(f *fakeS3) {
		f.lifecycle = lifecycleXML(ruleXML("hist", "", keepHidden30+abortUploads), ruleXML("short", "backups/data/", "<NoncurrentVersionExpiration><NoncurrentDays>2</NoncurrentDays></NoncurrentVersionExpiration>"))
	})
	if p := step("shorter history under the prefix", ProtectionOK); p.HistoryDays != 2 {
		t.Fatalf("history days %d, want the shorter rule", p.HistoryDays)
	}
	f.set(func(f *fakeS3) {
		f.lifecycle = lifecycleXML(ruleXML("short", "backups/data/", "<NoncurrentVersionExpiration><NoncurrentDays>2</NoncurrentDays></NoncurrentVersionExpiration>"+abortUploads))
	})
	if p := step("history limit for a part only", ProtectionOK, "no_history_limit", "no_multipart_abort"); p.HistoryDays != 0 {
		t.Fatalf("history days %d, want none while a part keeps history forever", p.HistoryDays)
	}
	f.set(func(f *fakeS3) { f.lifecycle = lifecycleXML(ruleXML("hist", "elsewhere/", keepHidden30+abortUploads)) })
	step("rule for another prefix", ProtectionOK, "no_history_limit", "no_multipart_abort")
	f.set(func(f *fakeS3) {
		f.lifecycle = lifecycleXML(ruleXML("hist", "", keepHidden30+abortUploads), ruleXML("purge", "backups/set1/", "<Expiration><Days>7</Days></Expiration>"))
	})
	step("rule expires live backups", ProtectionFailed, "expires_current! purge")
	f.set(func(f *fakeS3) {
		f.lifecycle = lifecycleXML(ruleXML("hist", "", keepHidden30+abortUploads), ruleXML("tmp", "tmp/", "<Expiration><Days>1</Days></Expiration>"))
	})
	f.set(allow(append(slices.Clone(reads), "PutLifecycleConfiguration")...))
	step("key may change the lifecycle", ProtectionFailed, "settings_writable! s3:PutLifecycleConfiguration")
	f.set(allow(reads...))
	f.set(func(f *fakeS3) {
		f.objects["backups/set1/old"] = []fakeVersion{{id: "v1", size: 4000}, {id: "v2", marker: true}}
		f.objects["backups/set1/config"] = []fakeVersion{{id: "v0", size: 155}, {id: "v3", size: 160}}
	})
	p = step("hidden versions counted", ProtectionOK)
	if want := f.hidden("backups/"); p.HiddenBytes != want || want < 4155 {
		t.Fatalf("hidden bytes %d, want %d", p.HiddenBytes, want)
	}
	f.set(allow("GetLifecycleConfiguration", "GetBucketPolicy", "ListBucketVersions"))
	step("versioning unreadable", ProtectionFailed, "no_permission! s3:GetBucketVersioning")
	f.set(allow("GetBucketVersioning", "GetLifecycleConfiguration", "GetBucketPolicy"))
	step("versions unlistable", ProtectionOK, "no_permission s3:ListBucketVersions")
	f.set(func(f *fakeS3) { f.down = true })
	if p := checkS3Protection(t.Context(), st, now); p.State != ProtectionError || p.Error == "" {
		t.Fatalf("storage down: %+v", p)
	}
}

func TestProtectedStorageLifecycle(t *testing.T) {
	f := newFakeS3()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	f.set(func(f *fakeS3) {
		f.versioning = "Enabled"
		f.lifecycle = lifecycleXML(ruleXML("hist", "", keepHidden30+abortUploads))
		f.allow = map[string]bool{"GetBucketVersioning": true, "GetLifecycleConfiguration": true, "GetBucketPolicy": true, "ListBucketVersions": true}
	})
	s := newTestService(t)
	ctx := t.Context()
	on, off := true, false
	in := BackupStorageInput{Name: "safe", Kind: KindS3, Provider: "s3-minio", Endpoint: srv.URL, Bucket: "bkt/backups", Region: "us-east-1", AccessKey: new("a"), SecretKey: new("b"), Protected: &on}
	for _, bad := range []BackupStorageInput{
		{Name: "r2", Kind: KindS3, Provider: "s3-r2", Endpoint: srv.URL, Bucket: "bkt", AccessKey: new("a"), SecretKey: new("b"), Protected: &on},
		{Name: "loc", Kind: KindLocal, Path: t.TempDir(), Protected: &on},
	} {
		if _, err := s.CreateStorage(ctx, bad); fieldOf(err) != "protected" {
			t.Fatalf("%s: %v", bad.Name, err)
		}
	}
	st, err := s.CreateStorage(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	expect := func(name string, protected bool, state string) {
		t.Helper()
		got, err := s.Storage(ctx, st.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case got.Protected != protected:
			t.Fatalf("%s: protected %v", name, got.Protected)
		case state == "" && got.Protection != nil:
			t.Fatalf("%s: protection %+v", name, got.Protection)
		case state != "" && (got.Protection == nil || got.Protection.State != state):
			t.Fatalf("%s: protection %+v", name, got.Protection)
		}
	}
	expect("created", true, ProtectionOK)
	set, err := s.CreateSet(ctx, BackupSetInput{Name: "files", Spec: BackupSetSpec{Sources: []BackupSource{{Kind: SourcePanel}}, Storages: []string{st.ID}, Keep: BackupKeep{Daily: 7}}})
	if err != nil {
		t.Fatal(err)
	}
	failure := func() string {
		t.Helper()
		list, err := s.Health(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range list {
			for _, x := range h.Failures {
				if h.ID == set.ID && x.Kind == "storage_protection" {
					return x.Error
				}
			}
		}
		return ""
	}
	if msg := failure(); msg != "" {
		t.Fatalf("healthy storage reported: %s", msg)
	}
	f.set(func(f *fakeS3) { f.allow["DeleteObjectVersion"] = true })
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "safe", Kind: KindS3, Endpoint: srv.URL, Bucket: "bkt/backups", Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	expect("update keeps the mode and checks again", true, ProtectionFailed)
	if msg := failure(); msg != "safe: not protected (version delete allowed)" {
		t.Fatalf("health: %q", msg)
	}
	v, err := s.storageRow(ctx, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	view, err := s.open(v)
	if err != nil {
		t.Fatal(err)
	}
	f.set(func(f *fakeS3) { delete(f.allow, "DeleteObjectVersion") })
	s.refreshProtection(ctx, view, false)
	expect("a fresh result is not checked again", true, ProtectionFailed)
	s.now = func() time.Time { return time.Now().Add(protectEvery + time.Minute) }
	s.refreshProtection(ctx, view, false)
	expect("a day later the check runs again", true, ProtectionOK)
	f.set(func(f *fakeS3) { f.allow["DeleteObjectVersion"] = true })
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "safe", Kind: KindS3, Endpoint: srv.URL, Bucket: "bkt/backups", Region: "us-east-1", Protected: &off}); err != nil {
		t.Fatal(err)
	}
	expect("turned off", false, "")
	if msg := failure(); msg != "" {
		t.Fatalf("unprotected storage still reported: %s", msg)
	}
	f.set(func(f *fakeS3) { delete(f.allow, "DeleteObjectVersion") })
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "safe", Kind: KindS3, Endpoint: srv.URL, Bucket: "bkt/backups", Region: "us-east-1", Protected: &on}); err != nil {
		t.Fatal(err)
	}
	expect("turned on again", true, ProtectionOK)
	v, err = s.storageRow(ctx, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	stale, err := s.open(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "safe", Kind: KindS3, Endpoint: srv.URL, Bucket: "bkt/moved", Region: "us-east-1"}); err != nil {
		t.Fatal(err)
	}
	f.set(func(f *fakeS3) { f.allow["DeleteObjectVersion"] = true })
	s.refreshProtection(ctx, stale, true)
	expect("a check of the old settings does not overwrite the new result", true, ProtectionOK)
	v, err = s.storageRow(ctx, st.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stale, err = s.open(v); err != nil {
		t.Fatal(err)
	}
	f.set(func(f *fakeS3) { delete(f.allow, "DeleteObjectVersion") })
	if _, err := s.UpdateStorage(ctx, st.ID, BackupStorageInput{Name: "safe", Kind: KindS3, Endpoint: srv.URL, Bucket: "bkt/moved", Region: "us-east-1", AccessKey: new("restricted"), SecretKey: new("c")}); err != nil {
		t.Fatal(err)
	}
	expect("a new key is checked", true, ProtectionOK)
	f.set(func(f *fakeS3) { f.allow["DeleteObjectVersion"] = true })
	s.refreshProtection(ctx, stale, true)
	expect("a check with the old key does not overwrite the new result", true, ProtectionOK)
}

func TestS3RepliesAreCapped(t *testing.T) {
	big := strings.Repeat("x", maxS3Reply+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case q.Has("policy") && r.Header.Get("X-Test") == "claim":
			conn, buf, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			fmt.Fprintf(buf, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n{}", 64<<20)
			_ = buf.Flush()
		case q.Has("policy") && r.Header.Get("X-Test") == "":
			w.Header().Set("Content-Length", strconv.Itoa(len(big)))
			fmt.Fprint(w, big)
		case q.Has("policy"):
			w.(http.Flusher).Flush()
			fmt.Fprint(w, big)
		case q.Has("versioning"):
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, "<Error><Code>AccessDenied</Code><Message>"+big+"</Message></Error>")
		case q.Has("lifecycle"):
			fmt.Fprint(w, `{"Version":"2012-10-17"}`)
		case r.Method == http.MethodHead:
			w.Header().Set("Content-Length", strconv.Itoa(64<<20))
		default:
			fmt.Fprint(w, big)
		}
	}))
	t.Cleanup(srv.Close)
	st, err := newS3Store(storageConfig{Endpoint: srv.URL, Bucket: "bk/backups", Region: "us-east-1"}, storageSecret{AccessKey: "a", SecretKey: "b"})
	if err != nil {
		t.Fatal(err)
	}
	bucket := &st.bucket
	if _, err := st.client.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: bucket}); !errors.Is(err, errS3ReplyTooLarge) {
		t.Fatalf("policy with a large Content-Length: %v", err)
	}
	if _, err := st.client.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: bucket}, func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, smithyhttp.AddHeaderValue("X-Test", "chunked"))
	}); !errors.Is(err, errS3ReplyTooLarge) {
		t.Fatalf("policy streamed without a length: %v", err)
	}
	if _, err := st.client.GetBucketPolicy(t.Context(), &s3.GetBucketPolicyInput{Bucket: bucket}, func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, smithyhttp.AddHeaderValue("X-Test", "claim"))
		o.RetryMaxAttempts = 1
	}); !errors.Is(err, errS3ReplyTooLarge) {
		t.Fatalf("policy that claims a large Content-Length: %v", err)
	}
	if _, err := st.client.GetBucketVersioning(t.Context(), &s3.GetBucketVersioningInput{Bucket: bucket}); err == nil || len(err.Error()) > maxS3Reply {
		t.Fatalf("large error reply: %d bytes", len(fmt.Sprint(err)))
	}
	if _, err := st.client.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: bucket, Key: aws.String("backups/set1/archive")}); err != nil {
		t.Fatalf("head of a large object: %v", err)
	}
	rc, err := st.Open(t.Context(), "set1/archive")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	if n, err := io.Copy(io.Discard, rc); err != nil || n != int64(len(big)) {
		t.Fatalf("object read: %d bytes, %v", n, err)
	}
}
