//go:build vm

package vm

import (
	"os"
	"testing"
)

const (
	schemathesis = "4.32.7"
	schemaChecks = "[checks.not_a_server_error]\nexpected-statuses = [\"1XX\", \"2XX\", \"3XX\", \"4XX\", 502]\n"
	schemaSkip   = "^/(firewall|ssh|panel|system|terminal|processes|nodes|agent|mesh|events|auth|account|oauth|webserver/remove)"
)

func TestAPISchema(t *testing.T) {
	if os.Getenv("VM_SCHEMA") == "" {
		t.Skip("set VM_SCHEMA=1 to fuzz the API from docs/openapi.json")
	}
	h := Ready(t)
	h.Install(t)
	h.Job(t, "POST", "/webserver/deploy", nil)
	h.Put(t, "../../docs/openapi.json", "/root/openapi.json")
	h.Run(t, "printf '"+schemaChecks+"' > /root/schemathesis.toml")
	h.Run(t, "DEBIAN_FRONTEND=noninteractive apt-get install -y -q python3-venv socat >/dev/null && python3 -m venv /root/st && /root/st/bin/pip install -q schemathesis=="+schemathesis)
	h.Run(t, "systemd-run --unit st-api socat TCP-LISTEN:18999,bind=127.0.0.1,fork,reuseaddr UNIX-CONNECT:/run/ingrest/ingrest.sock")
	h.addSite(t, "schema", "schema.test.lan")
	failed := false
	for _, phase := range []string{"examples", "coverage", "fuzzing", "stateful"} {
		out, err := h.Try("cd /root && timeout 1200 /root/st/bin/st run openapi.json --url http://127.0.0.1:18999/api/v1 --checks not_a_server_error,response_schema_conformance --phases " + phase + " --max-examples 4 --workers 2 --request-timeout 90 --exclude-path-regex '" + schemaSkip + "' --no-color > " + phase + ".log 2>&1; code=$?; tail -500 " + phase + ".log; exit $code")
		t.Logf("%s\n%s", phase, out)
		failed = failed || err != nil
	}
	if failed {
		t.Fatal("schemathesis found problems")
	}
}
