VERSION ?= $(shell scripts/version.sh 2>/dev/null || echo 0.0.0-dev)
RELEASE_PUB ?= packaging/ingrest.pub
UPDATE_KEY := $(shell tail -n 1 $(RELEASE_PUB) 2>/dev/null)
EDGE_KEY := $(shell tail -n 1 packaging/edge.pub)
BUILT ?= $(shell git log -1 --format=%ct 2>/dev/null)
LDFLAGS := -s -w -X github.com/ingrest-dev/ingrest/internal/version.Version=$(VERSION) -X github.com/ingrest-dev/ingrest/internal/version.UpdateKey=$(UPDATE_KEY) -X github.com/ingrest-dev/ingrest/internal/version.EdgeKey=$(EDGE_KEY) -X github.com/ingrest-dev/ingrest/internal/version.Built=$(BUILT)
CHANNEL ?= stable
WEBRUN := sh scripts/web.sh
-include Makefile.local
need = $(if $(strip $($(1))),,$(error set $(1): a command that rolls the VM back to a clean snapshot, for example in Makefile.local))
inroot = $(if $(strip $(1)),cd "$(CURDIR)" && $(1))
RUN ?= .
ARCHES := amd64 arm64
GOFLAGS := -trimpath
PKGS := ./cmd/... ./internal/... ./web
SEQCHAINS := ^(TestConfRandomEdits|TestShieldRandomEdits|TestMainConfRandomEdits|TestHiddenEncodedSameAsPlain)$$
MODULE := github.com/ingrest-dev/ingrest
export CGO_ENABLED := 0

.PHONY: agenteval dast all web build test test-go test-race test-seq fuzz race-soak cover cover-report vm-env vm-snapshot-env vmtest vmtest-par vmready apicheck readme-check lint quality check-gen generate release release-build release-bin edge-floor edge-floor-check rclone-catalog tool-sums notices

all: web build

web:
	$(WEBRUN) --net bun install --frozen-lockfile
	$(WEBRUN) bun run build
	go run ./cmd/notices web web/dist/.vite/licenses.json web/node_modules web/notices/web.json

DNSBIN := internal/egress/dnsbin/dist/ingrest-dns.gz

build:
	go build $(GOFLAGS) -ldflags '-s -w' -o bin/ingrest-dns ./cmd/ingrest-dns
	gzip -9 -n -c bin/ingrest-dns > $(DNSBIN)
	go build $(GOFLAGS) $(if $(COVER),-cover -coverpkg=$(MODULE)/...) -ldflags '$(LDFLAGS)' -o bin/ingrest ./cmd/ingrest

test: test-go
	$(WEBRUN) bun run test

test-go: test-race test-seq

test-race:
	CGO_ENABLED=1 go test -race -timeout 25m -skip '$(SEQCHAINS)' $(if $(SHARD),$$(sh scripts/test-shard.sh $(subst /, ,$(SHARD)) $(PKGS)),$(PKGS))

test-seq:
	go test -timeout 25m -run '$(SEQCHAINS)' ./internal/sites ./internal/shield ./internal/edge

fuzz:
	sh scripts/fuzz.sh $(or $(FUZZTIME),10m) '$(or $(FUZZ),.)'

race-soak:
	sh scripts/race-soak.sh $(or $(SCALE),1)

COVERDIR := $(CURDIR)/.dev/cover
STAMP := $(shell date +%Y%m%d-%H%M%S)

cover:
	mkdir -p $(COVERDIR)/unit-$(STAMP)
	git rev-parse --short HEAD > $(COVERDIR)/unit-$(STAMP)/COMMIT
	go test -count=1 -cover -coverpkg=$(MODULE)/... $(PKGS) -args -test.gocoverdir=$(COVERDIR)/unit-$(STAMP)

cover-report:
	sh scripts/cover-report.sh $(COVERDIR) docs.local/reports/coverage-$(STAMP).md

VMENV = VM_MIRROR=$(MIRROR) VM_APT_PROXY=$(APT_PROXY) $(if $(COVER),VM_COVERDIR=$(COVERDIR)/vm-$(STAMP)) $(if $(TRAFFIC),VM_TRAFFIC_LOG=$(abspath $(TRAFFIC))) VM_FRESH=$(FRESH) VM_SCHEMA=$(SCHEMA) VM_HOST=$(HOST) VM_RESET='$(call inroot,$(RESET))' VM_HOST2=$(HOST2) VM_RESET2='$(call inroot,$(RESET2))' VM_TINY=$(TINY) VM_RESET_TINY='$(call inroot,$(RESET3))' VM_CACHE=$(CURDIR)/.dev/cache VM_BINARY=$(CURDIR)/bin/ingrest VM_EDGE=$(if $(EDGE),$(abspath $(EDGE)))

vm-env:
	$(call need,RESET)$(if $(HOST2),$(call need,RESET2))$(if $(TINY),$(call need,RESET3))

vm-snapshot-env:
	$(call need,RESET)$(call need,SNAPSHOT)

vmtest: vm-env build
	$(if $(COVER),mkdir -p $(COVERDIR)/vm-$(STAMP) && git rev-parse --short HEAD > $(COVERDIR)/vm-$(STAMP)/COMMIT)
	$(VMENV) go test -tags vm -v -count=1 -timeout 120m -run '$(RUN)' ./test/vm

vmtest-par: vm-env build
	$(if $(COVER),mkdir -p $(COVERDIR)/vm-$(STAMP) && git rev-parse --short HEAD > $(COVERDIR)/vm-$(STAMP)/COMMIT)
	$(VMENV) go run ./cmd/vmpar -run '$(RUN)' -vms '$(VMS)' $(if $(PLAN),-plan)

DAST ?= TestLeakProbe TestNucleiScan TestWordPressScan TestZAPMCP TestZAPPanel
DAST_OUT ?= dast.local

dast: vm-env build
	$(if $(HOST2),,$(error set HOST2: the scanner VM))mkdir -p $(DAST_OUT)
	fail=0; for t in $(DAST); do $(VMENV) LEAK_REPORT=$(abspath $(DAST_OUT))/leaks.md NUCLEI_REPORT=$(abspath $(DAST_OUT))/nuclei.md \
		WP_REPORT=$(abspath $(DAST_OUT))/wordpress.md ZAP_REPORT=$(abspath $(DAST_OUT))/zap.md \
		go test -tags 'vm dast' -v -count=1 -timeout 300m -run "^$$t\$$" ./test/vm > $(DAST_OUT)/$$t.log 2>&1 || { echo "$$t failed: $(DAST_OUT)/$$t.log"; fail=1; }; done; exit $$fail

AGENT_OUT ?= docs.local/reports/agent-$(STAMP)

agenteval: vm-env build
	mkdir -p $(AGENT_OUT)
	$(VMENV) AGENT_OUT=$(abspath $(AGENT_OUT)) AGENT_MODELS=$(MODELS) AGENT_PROFILE=$(PROFILE) AGENT_REPEAT=$(REPEAT) \
		go test -tags 'vm agent' -v -count=1 -timeout 300m -run '^TestAgentEval$$/$(RUN)' ./test/vm

vmready: vm-snapshot-env build
	VM_PREPARE=1 VM_CACHE=$(CURDIR)/.dev/cache VM_MIRROR=$(MIRROR) VM_APT_PROXY=$(APT_PROXY) VM_HOST=$(HOST) VM_RESET='$(call inroot,$(RESET))' VM_SNAPSHOT_CMD='$(call inroot,$(SNAPSHOT))' VM_BINARY=$(CURDIR)/bin/ingrest go test -tags vm -v -count=1 -timeout 60m -run '^TestPrepareSnapshot$$' ./test/vm

check-gen:
	@sum() { find docs/openapi.json web/src/api/gen internal/store/db internal/notices/go.json -type f | sort | xargs sha256sum | sha256sum; }; \
	before=$$(sum); $(MAKE) --no-print-directory generate; \
	test "$$before" = "$$(sum)" || { echo "generated files were stale, review and commit them"; exit 1; }

APICHECK_BASE := v0.2.0

apicheck:
	sh scripts/apicheck.sh $(APICHECK_BASE)

readme-check:
	sh scripts/readme-check.sh

lint: check-gen apicheck readme-check
	golangci-lint run $(PKGS)
	golangci-lint run --build-tags vm,dast,agent ./test/...
	$(WEBRUN) bun run lint

quality:
	scripts/quality.sh

generate: notices
	go run ./cmd/ingrest openapi > docs/openapi.json
	sqlc generate
	$(WEBRUN) --net sh scripts/gen-api.sh install
	$(WEBRUN) sh scripts/gen-api.sh

rclone-catalog:
	sh scripts/backups/rclone-catalog.sh

tool-sums:
	go run ./cmd/toolsums

notices:
	go run ./cmd/notices

edge-floor:
	sh scripts/edge/floor.sh $(IMAGE)

edge-floor-check:
	sh scripts/edge/floor.sh --check

release: release-build
	@test -n "$(RELEASE_KEY)" || (echo "set RELEASE_KEY to the minisign secret key" && exit 1)
	go run ./cmd/release manifest -version $(VERSION) -channel $(CHANNEL) -dist dist $(if $(NOTES),-notes $(NOTES)) $(if $(SECURITY),-security) $(if $(PREVIOUS),-previous $(PREVIOUS))
	$(if $(filter stable,$(CHANNEL)),go run ./cmd/release manifest -version $(VERSION) -channel beta -dist dist $(if $(NOTES),-notes $(NOTES)) $(if $(SECURITY),-security))
	RELEASE_KEY=$(RELEASE_KEY) RELEASE_PUB=$(RELEASE_PUB) VERSION=$(VERSION) sh scripts/release.sh sign $(CHANNEL)

release-build: web release-bin

release-bin: edge-floor-check
	@test -n "$(UPDATE_KEY)" || (echo "missing $(RELEASE_PUB): create it with go run ./cmd/release keygen" && exit 1)
	@echo "$(VERSION)" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z]+(\.[0-9A-Za-z]+)*)?$$' && ! echo "$(VERSION)" | grep -Eq '(^|[-.])(dev|dirty)([.]|$$)' || (echo "$(VERSION) is not a release: tag the commit (git tag vX.Y.Z) on a clean tree" && exit 1)
	go test -count=1 ./cmd/notices
	rm -rf dist
	mkdir -p dist
	cp scripts/install.sh dist/install.sh
	go run $(GOFLAGS) -ldflags '$(LDFLAGS)' ./cmd/ingrest notices > dist/THIRD_PARTY_NOTICES.txt
	for arch in $(ARCHES); do \
		GOARCH=$$arch go build $(GOFLAGS) -ldflags '-s -w' -o dist/ingrest-dns_linux_$$arch ./cmd/ingrest-dns || exit 1; \
		gzip -9 -n -c dist/ingrest-dns_linux_$$arch > $(DNSBIN) || exit 1; \
		GOARCH=$$arch go build $(GOFLAGS) -ldflags '$(LDFLAGS)' -o dist/ingrest_linux_$$arch ./cmd/ingrest || exit 1; \
		rm -f dist/ingrest-dns_linux_$$arch $(DNSBIN); \
	done
