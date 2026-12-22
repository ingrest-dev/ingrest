//go:build vm

package vm

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	postgresImage = "postgres:18.6-alpine3.24"
	testImage     = "busybox:1.37.0"
)

func TestIntegration(t *testing.T) {
	h := Shared(t)
	t.Cleanup(func() {
		_, _ = h.Try("docker rm -f it-pg; rm -rf /root/it")
	})
	h.Run(t, "docker run -d --name it-pg -e POSTGRES_PASSWORD=postgres -p 127.0.0.1:55432:5432 "+postgresImage)
	end := time.Now().Add(2 * time.Minute)
	for {
		if _, err := h.Try("docker exec it-pg pg_isready -U postgres -h 127.0.0.1"); err == nil {
			break
		}
		if time.Now().After(end) {
			t.Fatal("postgres did not start")
		}
		time.Sleep(time.Second)
	}

	vars := strings.Join([]string{
		"INGREST_TEST_PG=127.0.0.1:55432",
		"INGREST_TEST_RESTIC=/usr/local/bin/restic",
		"INGREST_TEST_RUNTIME_SOCKET=/run/docker.sock",
		"INGREST_TEST_IMAGE=" + testImage,
		"INGREST_TEST_PULL_IMAGE=" + testImage,
	}, " ")
	for pkg, required := range map[string][]string{
		"postgres":   {"TestReaderSequence", "TestExecuteFailureReports", "TestResponseIsBounded"},
		"backups":    {"TestSafetyFlow", "TestResticFlow"},
		"containers": {"TestDocker", "TestRuntimeObjects", "TestRuntimeCreate"},
	} {
		t.Run(pkg, func(t *testing.T) {
			local := filepath.Join(t.TempDir(), pkg+".test")
			build := exec.CommandContext(context.Background(), "go", "test", "-c", "-o", local, "../../internal/"+pkg)
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			dir := "/root/it/" + pkg
			h.Run(t, "mkdir -p "+dir)
			h.Put(t, local, dir+"/test")
			data := exec.CommandContext(context.Background(), "sh", "-c", "find . -type f ! -name '*.go' | tar -cf - -T -")
			data.Dir = "../../internal/" + pkg
			files, err := data.Output()
			if err != nil {
				t.Fatalf("package files: %v", err)
			}
			if len(files) > 0 {
				cmd := exec.CommandContext(context.Background(), "ssh", append(h.sshArgs(), h.Addr, "tar -C "+dir+" -xf -")...)
				cmd.Stdin = bytes.NewReader(files)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("copy package files: %v\n%s", err, out)
				}
			}
			mig := exec.CommandContext(context.Background(), "tar", "-cf", "-", "migrations")
			mig.Dir = "../../internal/store"
			tree, err := mig.Output()
			if err != nil {
				t.Fatalf("store migrations: %v", err)
			}
			h.Run(t, "mkdir -p /root/it/store")
			cmd := exec.CommandContext(context.Background(), "ssh", append(h.sshArgs(), h.Addr, "tar -C /root/it/store -xf -")...)
			cmd.Stdin = bytes.NewReader(tree)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("copy store migrations: %v\n%s", err, out)
			}
			out, err := h.Try(fmt.Sprintf("cd %s && %s ./test -test.v -test.count=1 -test.timeout=20m 2>&1", dir, vars))
			if err != nil {
				t.Fatalf("%v\n%s", err, failedTests(out))
			}
			for _, name := range required {
				if !strings.Contains(out, "--- PASS: "+name+" ") {
					t.Fatalf("%s did not pass\n%s", name, tail(out, 40))
				}
			}
		})
	}
}

func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func failedTests(out string) string {
	lines := strings.Split(out, "\n")
	start := map[string]int{}
	var b strings.Builder
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if name, ok := strings.CutPrefix(trimmed, "=== RUN   "); ok {
			start[name] = i
			continue
		}
		rest, ok := strings.CutPrefix(trimmed, "--- FAIL: ")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(rest, " ")
		from := max(start[name], i-40)
		b.WriteString(strings.Join(lines[from:i+1], "\n") + "\n")
	}
	if b.Len() == 0 {
		return tail(out, 60)
	}
	return b.String()
}
