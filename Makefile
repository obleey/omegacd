.PHONY: build web proto deb release-install test test-integration test-engines test-all test-linux cover cover-profiles gate e2e docker run stop up down clean

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/obleey/omegacd/internal/version.Version=$(VERSION)

build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/omegacd ./cmd/omegacd

web:
	cd web && pnpm install --frozen-lockfile && pnpm run build

# Generated code is committed; CI checks that this leaves it unchanged.
BUF := go run github.com/bufbuild/buf/cmd/buf@v1.75.0
proto:
	$(BUF) lint
	$(BUF) generate

# the .deb (M6-09, Q258): DEB_BIN (default: a Linux build of this checkout for DEB_ARCH) with packaging/'s units, into
# DEB_OUT (a folder ending in /, or a file name)
NFPM := go run github.com/goreleaser/nfpm/v2/cmd/nfpm@v2.48.0
DEB_ARCH ?= $(shell go env GOARCH)
DEB_OUT ?= bin/
deb:
	mkdir -p bin/deb
	$(if $(DEB_BIN),install -m 0755 $(DEB_BIN) bin/deb/omegacd,CGO_ENABLED=0 GOOS=linux GOARCH=$(DEB_ARCH) go build -trimpath -ldflags "$(LDFLAGS)" -o bin/deb/omegacd ./cmd/omegacd)
	VERSION=$(VERSION) ARCH=$(DEB_ARCH) $(NFPM) package -f packaging/nfpm.yaml -p deb -t $(DEB_OUT)

# install.sh as a release ships it, into OUT: this VERSION, the omegacd-caddy image's CADDY_DIGEST (Q266, Q406), the
# omegacd image's IMAGE_DIGEST, the sha256 of each file it fetches from deploy/ and packaging/ (E1) and of each .deb in
# DEBS (Q572); the release workflow and e2e https-modes both make it here (Q495)
release-install:
	sed -e "s/@VERSION@/$(VERSION)/" -e "s/@CADDY_DIGEST@/$(CADDY_DIGEST)/" -e "s/@IMAGE_DIGEST@/$(IMAGE_DIGEST)/" \
		-e "s/@DEB_SUMS@/$$([ -z "$(DEBS)" ] || sha256sum $(DEBS) | awk '{ n = $$2; sub(".*/", "", n); printf "%s%s:%s", (NR > 1 ? " " : ""), $$1, n }')/" \
		-e "s/@DEPLOY_SUMS@/$$(find deploy packaging/containers.conf.d -type f ! -path deploy/install.sh | LC_ALL=C sort | \
			xargs sha256sum | awk '{ printf "%s%s:%s", (NR > 1 ? " " : ""), $$1, $$2 }' | sed 's|/|\\/|g')/" \
		deploy/install.sh > $(OUT)

test:
	go test ./...

test-integration:
	go test -tags integration ./...

# the Agent's integration tests against each engine it supports (test/engines.sh starts the rootless ones)
ENGINES_ROOT ?= $(abspath $(or $(TMPDIR),/tmp))/omegacd-engines
# ENGINES picks some: test/linux.sh adds host-podman (the machine's own rootless Podman, run as the test's user:
# Q58's rootless case) on every machine
ENGINES ?= rootful rootless podman
# what runs on each engine (Q332): every integration test of the Agent, the importer and the engine package
ENGINE_PKGS := ./internal/agent ./internal/importer ./internal/engine

test-engines:
	test/engines.sh up $(ENGINES_ROOT)
	$(if $(filter rootful,$(ENGINES)),go test -tags integration -count=1 -timeout 30m $(call cov,engines-rootful,./internal/...) $(ENGINE_PKGS))
	$(if $(filter rootless,$(ENGINES)),DOCKER_HOST=tcp://127.0.0.1:23750 OMEGACD_IT_ROOT=$(ENGINES_ROOT) go test -tags integration -count=1 -timeout 30m $(call cov,engines-rootless,./internal/...) $(ENGINE_PKGS))
	$(if $(filter podman,$(ENGINES)),DOCKER_HOST=tcp://127.0.0.1:23751 OMEGACD_IT_ROOT=$(ENGINES_ROOT) go test -tags integration -count=1 -timeout 30m $(call cov,engines-podman,./internal/...) $(ENGINE_PKGS))
	$(if $(filter host-podman,$(ENGINES)),DOCKER_HOST=unix://$$XDG_RUNTIME_DIR/podman/podman.sock go test -tags integration -count=1 -timeout 30m $(call cov,engines-host-podman,./internal/...) $(ENGINE_PKGS))
	@echo "engines tested: $(ENGINES)"

# the whole suite, as before every PR (web/build must exist: make web): vet, unit with -race, integration, the Agent on
# every engine, end-to-end with Forgejo
test-all: export OMEGACD_TEST_ALL = 1 # a test whose environment is missing fails here instead of skipping
test-all:
	go vet ./... && go vet -tags integration ./...
	go test -race -count=1 $(call cov,unit) ./...
	go test -count=1 -tags integration -timeout 30m $(call cov,integration) ./...
	$(MAKE) test-engines
	docker compose -f test/e2e/forgejo.yaml up -d --wait --force-recreate
	CGO_ENABLED=0 go build $(if $(COVER_DIR),-cover -coverpkg=$(COVERPKG)) -o bin/omegacd-$$(go env GOARCH) ./cmd/omegacd
	$(if $(COVER_DIR),mkdir -p $(COVER_DIR)/e2e && GOCOVERDIR=$(COVER_DIR)/e2e) OMEGACD_BIN=$(CURDIR)/bin/omegacd-$$(go env GOARCH) test/e2e/run.sh
	$(if $(COVER_DIR),go tool covdata textfmt -i=$(COVER_DIR)/e2e -o $(COVER_DIR)/e2e.out)

# Coverage (Q96): COVER_DIR=dir makes test-all write a profile per kind of test there (unit, integration, each engine,
# and the e2e scripts' binary built with -cover); generated protobuf code is left out. make cover runs it and checks
# (Q150): every reachable block covered, a block no test reaches failing unless marked "coverage: unreachable, <reason>"
# in the code.
COVERPKG = ./cmd/...,./internal/... # patterns, so the commands stay short; test/coverage leaves the generated code out
# cov NAME[,PATTERNS]: the Agent alone depends on nothing in cmd/ (Go warns about a pattern matching nothing)
cov = $(if $(COVER_DIR),-coverpkg=$(or $(2),$(COVERPKG)) -coverprofile=$(COVER_DIR)/$(1).out)
cover: cover-profiles
	go run ./test/coverage -all cover/*.out
cover-profiles:
	rm -rf cover && mkdir -p cover
	$(MAKE) test-all COVER_DIR=$(CURDIR)/cover

# the gate before a push: cover-profiles on every supported Linux Host at once, their coverage merged and checked, one
# short summary (cover/gate-summary.txt); see test/gate.sh
gate: web
	test/gate.sh

# test-all on the supported Linux Hosts: Ubuntu 24.04 and Debian 13, amd64 and arm64, the same tests on each
# (test/linux.sh: Hetzner servers from ../omegacd-testinfra)
test-linux: web
	test/linux.sh

# end-to-end: throwaway OmegaCDs driven through the CLI against the local Docker engine (see test/e2e/run.sh)
e2e: build
	test/e2e/run.sh

docker:
	docker build --build-arg VERSION=$(VERSION) -t omegacd:$(VERSION) .

run: build
	OMEGACD_DATA=./data OMEGACD_AGE_KEY_FILE=./data/age.key ./bin/omegacd

# Stops only the process LISTENING on the port. Never `kill $$(lsof -ti tcp:8080)`: that also hits
# everything merely connected to it, e.g. OrbStack/Docker Desktop relaying a scrape, or your browser.
stop:
	@pid=$$(lsof -nP -t -iTCP:$${OMEGACD_PORT:-8080} -sTCP:LISTEN); \
	if [ -z "$$pid" ]; then echo "nothing listening on $${OMEGACD_PORT:-8080}"; exit 0; fi; \
	echo "stopping $$(ps -o comm= -p $$pid) (pid $$pid)"; kill $$pid

# Runs OmegaCD as a container (deploy/compose.yaml) from this checkout, with the same data as `make run`; stop
# `make run` first, both use port 8080.
up: docker
	OMEGACD_IMAGE=omegacd:$(VERSION) docker compose -f deploy/compose.yaml up -d

down:
	docker compose -f deploy/compose.yaml down

clean:
	rm -rf bin web/build
