PUBLIC_IMAGE := "hoophq/hoop"
VERSION ?= $(or ${GIT_TAG},${GIT_TAG},v0)
GITCOMMIT ?= $(shell git rev-parse HEAD)
DIST_FOLDER ?= ./dist
MSSQL_JDBC_FIXTURE := agent/integration/testdata/mssql-jdbc
MSSQL_JDBC_CLASSPATH_FILE := $(CURDIR)/$(MSSQL_JDBC_FIXTURE)/target/classpath.txt

DATE ?= $(shell date -u "+%Y-%m-%dT%H:%M:%SZ")

GOOS ?= linux
GOARCH ?= amd64
# compatible with uname -s
OS := $(shell echo "$(GOOS)" | awk '{print toupper(substr($$0, 1, 1)) tolower(substr($$0, 2))}')
SYMLINK_ARCH := $(if $(filter $(GOARCH),amd64),x86_64,$(if $(filter $(GOARCH),arm64),aarch64,$(ARCH)))
POSTREST_ARCH_SUFFIX := $(if $(filter $(GOARCH),amd64),linux-static-x64.tar.xz,$(if $(filter $(GOARCH),arm64),ubuntu-aarch64.tar.xz,$(ARCH)))

UNAME_S := $(shell uname -s)
UNAME_M := $(shell uname -m)
ifeq ($(UNAME_S),Darwin)
  ifeq ($(UNAME_M),x86_64)
    RUST_TARGET := x86_64-apple-darwin
  else ifeq ($(UNAME_M),arm64)
    RUST_TARGET := aarch64-apple-darwin
  endif
else ifeq ($(UNAME_S),Linux)
  ifeq ($(UNAME_M),x86_64)
    RUST_TARGET := x86_64-unknown-linux-gnu
  else ifeq ($(UNAME_M),aarch64)
    RUST_TARGET := aarch64-unknown-linux-gnu
  endif
endif

LDFLAGS := "-s -w \
-X github.com/hoophq/hoop/common/version.version=${VERSION} \
-X github.com/hoophq/hoop/common/version.gitCommit=${GITCOMMIT} \
-X github.com/hoophq/hoop/common/version.buildDate=${DATE} \
-X github.com/hoophq/hoop/common/monitoring.sentryDSN=${SENTRY_DSN} \
-X github.com/hoophq/hoop/gateway/analytics.segmentApiKey=${SEGMENT_API_KEY} \
-X github.com/hoophq/hoop/sidecar/analytics.writeKey=${SEGMENT_API_KEY} \
-X github.com/hoophq/hoop/gateway/analytics.intercomHmacKey=${INTERCOM_HMAC_KEY}"

# scripts/dev/run.sh sets HOOP_RS_OUT for HOOPDEV_SLOT > 0, so that slots do not share one binary.
HOOP_RS_OUT ?= ${HOME}/.hoop/bin/hoop_rs

# libhoop-ensure, not libhoop-map: agentrs takes a Cargo path dependency on
# ../libhoop/rdp-guard (the swappable PII guard crate), and an unresolvable
# path dependency is a hard error rather than a warning, so ./libhoop must
# exist before any cargo invocation. It must NOT be reset to the stub though:
# scripts/dev/run.sh symlinks an enterprise libhoop and THEN calls
# build-dev-rust, and libhoop-map's `rm libhoop` succeeds against a symlink,
# so depending on it here would silently downgrade every enterprise dev build
# to the stub.
build-dev-rust: libhoop-ensure
	# since we are in osx machine cross needs to be used to build linux binary because some crypto libs does not have cross compilation
	echo "Building hoop_rs for dev"
	cd agentrs && cross build --release --target aarch64-unknown-linux-gnu
	mkdir -p $(patsubst %/,%,$(dir ${HOOP_RS_OUT}))
	cp agentrs/target/aarch64-unknown-linux-gnu/release/agentrs ${HOOP_RS_OUT}
	chmod +x ${HOOP_RS_OUT}

install-rust:
	./scripts/install-rust.sh

run-dev:
	./scripts/dev/run.sh

# Runs on the host, not in the run-dev container: that container starts an
# agent, and the control plane opens no gRPC transport for it to reach.
run-dev-control-plane:
	./scripts/dev/run-control-plane.sh

run-dev-postgres:
	./scripts/dev/run-postgres.sh

# Every session kind of the Sessions behavior matrix, on a running dev stack.
# See scripts/dev/seed-sessions/README.md.
seed-dev-sessions:
	node scripts/dev/seed-sessions/seed.mjs

# With SEED_DB_URI and API_URL set, it also seeds the stack twice and compares.
test-seed-sessions:
	node --test scripts/dev/seed-sessions/seed.test.mjs

# Every resource family of the Resources behavior matrix and the AWS Connect
# jobs, on a running dev stack. See scripts/dev/seed-resources/README.md.
seed-dev-resources:
	node scripts/dev/seed-resources/seed.mjs

# The org with no connection, no resource and no protection profile.
seed-dev-resources-empty:
	node scripts/dev/seed-resources/seed.mjs empty

test-seed-resources:
	node --test scripts/dev/seed-resources/seed.test.mjs

run-dev-presidio:
	./scripts/dev/run-presidio.sh

run-dev-spiffe-prep:
	./scripts/dev/spiffe-prep.sh

run-dev-spiffe-agent:
	./scripts/dev/run-spiffe-agent.sh

run-dev-spiffe: run-dev-spiffe-agent

build-dev-client:
	go build -ldflags "-s -w -X github.com/hoophq/hoop/client/proxy.defaultListenAddrValue=0.0.0.0" -o ${HOME}/.hoop/bin/hoop github.com/hoophq/hoop/client

build-dev-webapp:
	./scripts/dev/build-webapp.sh

# Development against a local libhoop clone at ./libhoop. One module,
# github.com/hoophq/libhoop: the protocol proxies and redactors at its root,
# and the codecs the sidecar plugs in under ./v2/codec. That is a plain
# directory, not a second module — the `v2` in the import path names a folder,
# not a major version.
#
# A replace rather than `go work use`: the consumers pin a released version and
# Go resolves it first, so a checkout ahead of the last tag would be ignored
# and one before the first tag fails outright.
#
# Not needed to build or test (the module resolves from the proxy) and
# deliberately not a prerequisite of any target, so a dirty go.work is always
# something you opted into. Undo with:
#   go work edit -dropreplace github.com/hoophq/libhoop
libhoop-dev:
	go work edit -replace github.com/hoophq/libhoop=./libhoop

# Ensure ./libhoop merely EXISTS, defaulting to the stub. Unlike libhoop-map
# this never replaces an enterprise checkout or a dev symlink, which is what
# a Cargo path dependency needs: presence, not a particular flavor.
libhoop-ensure:
	@test -e libhoop || ln -s _libhoop libhoop

# Generate WASM module for RDP parser
generate-wasm:
	cd gateway/rdp/parser && go generate

test: test-oss

test-oss: generate-wasm test-sidecar test-sidecar-plugins test-unit

# The unit suite without the per-module sidecar loop; CI runs the two in
# parallel jobs. gateway/models starts an isolated PGlite instance per test.
# Its full suite can exceed Go's default 10-minute per-package timeout in CI.
#
# SHARD=i SHARDS=n runs shard i of n (scripts/ci/unit-shards.sh), as CI does
# on n runners. Without SHARD, the full suite.
test-unit: generate-wasm
	@set -e; pkgs=github.com/hoophq/hoop/...; \
	if [ -n "$(SHARD)" ]; then pkgs=$$(scripts/ci/unit-shards.sh list "$(SHARD)" "$(SHARDS)"); fi; \
	env CGO_ENABLED=0 go test -timeout 15m -json -v $$pkgs

# `github.com/hoophq/hoop/...` now matches the sidecar module too, since it
# was renamed to sit under the repository path. What it does NOT do is prove
# each nested module builds on its own: in workspace mode every module
# resolves against the union of the workspace, so a go.mod missing a require
# still passes. This target enters each module directory, which is the only
# way to catch that before the proxy does. One go.mod per optional dependency
# is what keeps the root's dependency set down to libhoop alone, and this is
# what defends it.
#
# The list is discovered rather than written down, so a nested module added
# later is covered on the day it is added. It is then filtered to the modules
# go.work actually lists: `go test` refuses to run in a directory the active
# workspace does not contain ("directory prefix . does not contain modules
# listed in go.work"), which under set -e aborts the loop and takes test-oss
# with it. sidecar/e2e is out of the workspace on purpose and is the module
# this skips today; see test-sidecar-e2e, which is how that one runs.
test-sidecar:
	@set -e; for m in $$(find sidecar -name go.mod -exec dirname {} \;); do \
		grep -q "^[[:space:]]*\./$$m$$" go.work || continue; \
		(cd $$m && env CGO_ENABLED=0 go test -json -v ./...); \
	done

# The codec plug-in SDKs and examples under sidecar/codec/wasm. The job that
# runs test-oss has Go and Rust and nothing else: no TinyGo, no lld. So this
# target runs what those two reach, the Rust crate and the Rust example on
# the host, the TinyGo SDK and the Go example with the standard toolchain,
# and then proves the CHECKED-IN .wasm artifacts against the ABI and their
# fixtures with hoop-inspect. Rebuilding the artifacts and comparing digests
# needs the guest toolchains and lives in the path-filtered plug-in workflow.
#
# sdk/tinygo and examples/memcache are not in go.work, so test-sidecar
# skips them on purpose (it filters its module walk against go.work) and
# the two go test lines here need GOWORK=off. cargo test in sdk/rust runs
# the root crate only; examples/acmewire is a cdylib without tests.
test-sidecar-plugins:
	sidecar/codec/wasm/sdk/c/test.sh
	cd sidecar/codec/wasm/sdk/rust && cargo test
	cd sidecar/codec/wasm/examples/resp && cargo test
	cd sidecar/codec/wasm/sdk/tinygo && env GOWORK=off CGO_ENABLED=0 go test ./...
	cd sidecar/codec/wasm/examples/memcache && env GOWORK=off CGO_ENABLED=0 go test ./...
	@set -e; w=$(CURDIR)/sidecar/codec/wasm; bin=$$w/.build/hoop-inspect; mkdir -p $$w/.build; \
	(cd sidecar/cmd && env CGO_ENABLED=0 go build -o $$bin .); \
	$$bin -codec-test $$w/testdata/acmewire.wasm $$w/testdata/acmewire.fixtures.json; \
	for e in resp memcache sqlframe; do \
		$$bin -codec-test $$w/examples/$$e/$$e.wasm $$w/examples/$$e/fixtures.json; \
	done

# End-to-end sidecar suite (DEP-170): boots a real mysql:8 container through
# testcontainers-go and drives the shipped hoop-inspect binary (sidecar/cmd)
# as a subprocess in front of it, so masking and the auth handshake are proven
# over the wire instead of against a decoder in isolation. `sidecar/e2e` is a
# nested module, and `./sidecar/e2e/...` from here matches nothing for the
# reason above, so the target enters the directory. No -race: the work is in
# the container and the binary under test is a separate process anyway.
#
# GOWORK=off is required, not tidiness: this module is absent from go.work on
# purpose — a testcontainers/docker dependency tree has no business in the
# workspace every other module resolves against — and a workspace that does
# not list it refuses the build outright ("directory prefix . does not contain
# modules listed in go.work"). The harness re-derives the setting for the
# sidecar/cmd build it shells out to, which must keep the workspace.
#
# NOT a dependency of test-oss or test-sidecar, and must not become one. Those
# run in the unit-test job, which has no Docker guarantee and no budget for a
# container pull plus boot plus binary build on every unit run. This target has
# its own CI job (sidecar-e2e in .github/workflows/pullrequest.yml).
test-sidecar-e2e:
	cd sidecar/e2e && env GOWORK=off CGO_ENABLED=0 go test -tags integration -v -timeout 10m -count=1 ./...

# ADR-0032: the twins module sits outside go.work. test-twins runs the kit
# and twin tests and the contract suites; test-twins-scenario boots the real
# hoop binary against the twins (twins/README.md has the variables).
test-twins:
	cd twins && env GOWORK=off CGO_ENABLED=0 go test -count=1 -v ./...

test-twins-scenario:
	cd twins/scenario && env GOWORK=off CGO_ENABLED=0 go test -tags scenario -count=1 -v -timeout 10m ./...

# The same stack with the web UI of this branch. test-twins-browser drives
# it in a headless Chrome (nightly in CI); twins-up leaves it up for a
# browser on this host, and twins-down stops it.
test-twins-browser:
	cd twins/scenario && env GOWORK=off CGO_ENABLED=0 go test -tags scenario,browser -run '^TestBrowser' -count=1 -v -timeout 20m ./...

twins-up:
	cd twins/scenario && env GOWORK=off CGO_ENABLED=0 go test -tags scenario,twinsup -run '^TestUp$$' -count=1 -v -timeout 20m ./...

twins-down:
	cd twins/scenario && env GOWORK=off CGO_ENABLED=0 go test -tags scenario,twinsup -run '^TestDown$$' -count=1 -v -timeout 2m ./...

# EVL-338: the previous release must decode the document this plane serves.
# The test builds a decoder in a worktree of the newest release tag HEAD does
# not contain, so it needs the tags (fetch-depth: 0). The grep makes a renamed
# test fail here instead of matching nothing. Own CI job: sidecar-compat.
test-sidecar-compat:
	@set -e; \
	prev=$$(git tag -l --no-contains HEAD --sort=-v:refname | grep -E '^[0-9]+\.[0-9]+\.[0-9]+$$' | head -1); \
	test -n "$$prev" || { echo "no release tag found; fetch the tags first" >&2; exit 1; }; \
	tree=$$(cd "$$(mktemp -d)" && pwd -P); trap 'git worktree remove --force "$$tree"' EXIT; \
	git worktree add --quiet --detach "$$tree" "$$prev"; \
	echo "previous release: $$prev"; \
	out=$$(cd sidecar/daemon && env CGO_ENABLED=0 SIDECAR_PREVIOUS_RELEASE_TREE="$$tree" SIDECAR_PREVIOUS_RELEASE="$$prev" \
		go test -count=1 -v -run '^TestThePreviousReleaseDecodesTheServedDocument$$' . 2>&1) \
		|| { echo "$$out"; exit 1; }; \
	echo "$$out"; \
	echo "$$out" | grep -q -- '--- PASS: TestThePreviousReleaseDecodesTheServedDocument'

# The Oracle E2E tests against Oracle XE 21c (TTC field version 16), once with
# its own SQL*Plus 21 and once with SQL*Plus 23 from the Free image. The XE
# image is amd64 only; it runs under emulation on arm64 hosts.
test-sidecar-e2e-oracle21:
	cd sidecar/e2e && env GOWORK=off CGO_ENABLED=0 SIDECAR_E2E_ORACLE_IMAGE=gvenzl/oracle-xe:21-slim-faststart SIDECAR_E2E_ORACLE_SERVICE=XEPDB1 \
		go test -tags integration -v -timeout 20m -count=1 -run 'TestOracle' ./...
	cd sidecar/e2e && env GOWORK=off CGO_ENABLED=0 SIDECAR_E2E_ORACLE_IMAGE=gvenzl/oracle-xe:21-slim-faststart SIDECAR_E2E_ORACLE_SERVICE=XEPDB1 \
		SIDECAR_E2E_ORACLE_CLIENT_IMAGE=gvenzl/oracle-free:23-slim-faststart \
		go test -tags integration -v -timeout 20m -count=1 -run 'TestOracleThick' ./...

# Rust tests for the agent and the swappable PII guard crate.
#
# agentrs/tests/guard_surface.rs is the important one: it type-checks the
# in-tree guard seam (agentrs/src/guard.rs) against the hoop-rdp-guard crate
# resolved through the libhoop symlink. Nothing else compiles the two
# together, so without this a signature change on either side would only
# surface when the guard implementation is swapped — in whichever repository
# the drift was not introduced in.
#
# Run it under BOTH flavors. Against _libhoop it proves the OSS stub still
# satisfies every consumer; against a hoophq/libhoop checkout it proves the
# enterprise crate does.
test-rust: libhoop-ensure
	cd agentrs && cargo test --all-targets
	cd libhoop/rdp-guard && cargo test

# End-to-end check of the agent's RDP plumbing against a real RDP server.
#
# Boots scripts/dev/rdp-testserver (FreeRDP's shadow server with NLA, serving a
# headless X display of known PII) and drives it with the rdp_caps_probe
# example, which runs the same IronRDP connect path the agent uses: X.224
# negotiation -> TLS -> CredSSP -> capability exchange -> update stream.
#
# Two things are asserted, and they are the two the PII guard depends on:
#
#   1. CONNECTED — NLA works. The agent requests HYBRID|HYBRID_EX and refuses
#      to downgrade, so a server without NLA (xrdp, for one) cannot be proxied
#      at all.
#   2. BITMAP-ONLY — with no codecs advertised the server sends plain Fast-Path
#      Bitmap updates. That is the only update path the redaction rewriter
#      handles; SurfaceCommands/RemoteFX bypass it entirely.
#
# Needs Docker. Does NOT need the enterprise libhoop, a GPU, OCR or Presidio:
# this covers transport, not detection. And FreeRDP's NLA is not Microsoft's,
# so it validates the plumbing rather than Windows-specific CredSSP behavior.
RDP_TESTSERVER_PORT ?= 33389
test-rdp-plumbing: libhoop-ensure
	docker build -q -t hoop-rdp-testserver scripts/dev/rdp-testserver
	@# One shell for create + run + assert, with the cleanup trap installed BEFORE
	@# the container exists. Installing it after `docker run` leaks the container
	@# whenever run itself fails late (a port already bound, for instance): make
	@# aborts before the trap shell is ever entered.
	@trap 'docker rm -f hoop-rdp-testserver >/dev/null 2>&1 || true' EXIT INT TERM; \
	docker rm -f hoop-rdp-testserver >/dev/null 2>&1 || true; \
	docker run -d --name hoop-rdp-testserver -p $(RDP_TESTSERVER_PORT):3389 hoop-rdp-testserver >/dev/null; \
	echo "waiting for the RDP test server..."; \
	ready=0; \
	for i in $$(seq 1 60); do \
	  if docker logs hoop-rdp-testserver 2>&1 | grep -q '\[rdp-testserver\] serving'; then ready=1; break; fi; \
	  sleep 1; \
	done; \
	[ "$$ready" = "1" ] || { echo "FAIL: server never announced readiness"; docker logs hoop-rdp-testserver 2>&1 | tail -20; exit 1; }; \
	out=""; \
	for attempt in 1 2 3; do \
	  out=$$(cd agentrs && cargo run --quiet --example rdp_caps_probe -- \
	          127.0.0.1:$(RDP_TESTSERVER_PORT) hooptest hooptest 6 none 2>&1); \
	  echo "$$out" | grep -q 'CONNECTED' && break; \
	  echo "attempt $$attempt did not connect; retrying"; sleep 3; \
	done; \
	echo "$$out"; \
	echo "$$out" | grep -q 'CONNECTED' \
	  || { echo "FAIL: never completed the RDP connection (NLA/CredSSP path)"; exit 1; }; \
	echo "$$out" | grep -q 'BITMAP-ONLY OBSERVED' \
	  || { echo "FAIL: server did not deliver plain Fast-Path Bitmap updates"; exit 1; }; \
	echo "PASS: NLA connection established and update stream is bitmap-only"

prepare-mssql-jdbc:
	$(RM) $(MSSQL_JDBC_CLASSPATH_FILE)
	mvn -q -f $(MSSQL_JDBC_FIXTURE)/pom.xml dependency:build-classpath -DincludeScope=runtime -Dmdep.outputFile=$(MSSQL_JDBC_CLASSPATH_FILE)

# Integration tests drive the real controller.Agent against upstream
# containers via libhoop. Protocol proxying lives in the private
# github.com/hoophq/libhoop module, resolved from the module proxy; a build
# without credentials for it fails outright rather than degrading to no-op
# protocol handling.
#
# CI shards the suite by test name with INTEGRATION_RUN / INTEGRATION_SKIP
# (go test -run / -skip). Both empty runs every test.
INTEGRATION_RUN ?=
INTEGRATION_SKIP ?=
test-integration: generate-wasm prepare-mssql-jdbc
	env CGO_ENABLED=1 MSSQL_JDBC_CLASSPATH_FILE="$(MSSQL_JDBC_CLASSPATH_FILE)" go test -tags integration -race -v -timeout 10m -count=1 \
		$(if $(INTEGRATION_RUN),-run '$(INTEGRATION_RUN)') $(if $(INTEGRATION_SKIP),-skip '$(INTEGRATION_SKIP)') ./agent/integration/...

# Agent↔gateway transport harness. Runs against the real gateway gRPC
# transport; the PG round-trip goes through the proxy implementation in the
# private github.com/hoophq/libhoop module, so a build without credentials
# for it fails outright. Kept a separate target/CI job from test-integration
# so its Postgres containers don't contend with the heavy agent suite on a
# shared runner.
test-transport: generate-wasm
	env CGO_ENABLED=1 go test -tags integration -race -v -timeout 8m -count=1 ./gateway/integration/transport/...

# Gateway smoke tests only exercise the HTTP API / model / auth layers. They
# still link the private github.com/hoophq/libhoop module — resolved from
# the module proxy, so the build fails outright without credentials for it —
# but not a fresh WASM build: gateway/rdp/parser embeds the committed
# rdp_parser.wasm via go:embed, so the artifact already exists at build time.
# Skipping generate-wasm keeps this target independent of the Rust toolchain.
# The path is non-recursive on purpose: the transport suite (a subdir) drives
# protocol proxying and runs under test-transport instead.
test-gateway:
	env CGO_ENABLED=0 go test -tags integration -v -timeout 8m -count=1 ./gateway/integration/

# Same smoke suite, but the gateway state store is the embedded PGlite (wasm)
# database instead of a PostgreSQL container — the standalone-mode regression
# net. It fails on SQL the embedded backend cannot run and on code that
# deadlocks the pool capped at one connection, both invisible on regular
# PostgreSQL. No Docker required.
test-gateway-pglite:
	env CGO_ENABLED=0 GATEWAY_TEST_DB=pglite go test -tags integration -v -timeout 8m -count=1 ./gateway/integration/

# Standalone-mode lifecycle suite (DEP-38): boots the gateway on the embedded
# PGlite database with the full transport stack, provisions the dedicated
# `standalone` agent through the same services code path `hoop start
# standalone` runs, and asserts a real agent controller connects with the
# provisioned DSN. Nothing here proxies a protocol and the committed
# rdp_parser.wasm is embedded, so neither a WASM rebuild nor the Rust
# toolchain is required. No Docker either. The build still links the private
# github.com/hoophq/libhoop module and fails outright without credentials
# for the proxy fetch.
test-standalone:
	env CGO_ENABLED=0 go test -tags integration -v -timeout 8m -count=1 ./gateway/integration/standalone/

# True single-binary end-to-end (DEP-38): builds the hoop CLI and runs
# `hoop start standalone` as a subprocess twice against the same throwaway
# $HOME — first boot (initdb + migrations + agent provisioning) and resume
# boot (cluster resume + persisted credentials). The only test layer that
# exercises the shipped artifact itself: go:embed assets, CLI wiring, and
# the gateway+agent single-process composition.
test-standalone-e2e:
	./scripts/standalone-e2e.sh

# Daily parity acceptance (ENG-529): builds the hoop CLI, boots it with
# `start gateway` (plus an agent) and with `start control-plane`, then checks
# MUST_NOT_BREAK.md over HTTP. Needs
# Docker (Postgres) and a free port 8010. Narrow a local run with
# PARITY_RUNS=control-plane-alias and PARITY_CHECKS=SC-,RV-01; PARITY_LOG_DIR keeps
# the process logs and report.md. Own CI workflow: parity-daily.yml.
test-parity:
	cd gateway && env CGO_ENABLED=0 go test -tags integration,parity -v -timeout 30m -count=1 ./integration/parity/

# Boots both flavours of the control plane image with a read-only root
# filesystem (ENG-602). Fails when the boot needs a writable path that the
# image does not provide. Needs Docker.
test-controlplane-readonly:
	./scripts/controlplane-readonly-e2e.sh

generate-openapi-docs:
	cd ./gateway/ && go run github.com/swaggo/swag/cmd/swag@v1.16.3 init -g api/server.go -o api/openapi/autogen --outputTypes go --markdownFiles api/openapi/docs/ --parseDependency
	go run gateway/cmd/openapi-gen/main.go

swag-fmt:
	swag fmt

publish:
	./scripts/publish-release.sh

merge-artifacts:
	./scripts/merge-artifacts.sh

# Build all Darwin Rust binaries (for CI) - uses GOOS/GOARCH
build-rust-darwin-all: libhoop-ensure
	GOOS=darwin GOARCH=amd64 $(MAKE) build-rust-single
	GOOS=darwin GOARCH=arm64 $(MAKE) build-rust-single
# Build all Linux Rust binaries (for CI) - uses GOOS/GOARCH
build-rust-linux-all: libhoop-ensure
	GOOS=linux GOARCH=amd64 $(MAKE) build-rust-single
	GOOS=linux GOARCH=arm64 $(MAKE) build-rust-single

# Build single Rust binary using GOOS/GOARCH variables.
#
# RUST_FEATURES defaults to require-enforcement so a release cannot be built
# against the OSS guard stub: without a hoophq/libhoop checkout at ./libhoop,
# libhoop-ensure resolves the guard to the passthrough stub and this build
# would otherwise succeed and ship an agent that silently never enforces.
# The failure is a compile error (see agentrs/src/guard.rs).
#
# OSS builds that intentionally have no enforcement engine override it:
#   RUST_FEATURES= make build-rust-single
RUST_FEATURES ?= require-enforcement
build-rust-single: build-empty-folder libhoop-ensure
	cd agentrs && cargo build --release --target ${RUST_TARGET} \
	  $(if $(RUST_FEATURES),--features $(RUST_FEATURES),) && \
	cp target/${RUST_TARGET}/release/agentrs ../dist/binaries/${GOOS}_${GOARCH}/hoop_rs

build-empty-folder:
	mkdir -p ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH}

build-tar-files:
	mkdir -p ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH}
	tar -czvf ${DIST_FOLDER}/binaries/hoop_${VERSION}_${OS}_${GOARCH}.tar.gz -C ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH} .
	tar -czvf ${DIST_FOLDER}/binaries/hoop_${VERSION}_${OS}_${SYMLINK_ARCH}.tar.gz -C ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH} .
	sha256sum ${DIST_FOLDER}/binaries/hoop_${VERSION}_${OS}_${GOARCH}.tar.gz > ${DIST_FOLDER}/binaries/hoop_${VERSION}_${OS}_${GOARCH}_checksum.txt
	sha256sum ${DIST_FOLDER}/binaries/hoop_${VERSION}_${OS}_${SYMLINK_ARCH}.tar.gz > ${DIST_FOLDER}/binaries/hoop_${VERSION}_${OS}_${SYMLINK_ARCH}_checksum.txt
	rm -rf ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH}

# The Linux hoop links the Citrix ICA engine (client/cmd/startsidecar_ica_linux.go),
# whose NER runs on ONNX Runtime through cgo, so it is a native CGO_ENABLED=1
# -tags ORT build: a linux runner per architecture, gcc, and hugot's static
# Rust tokenizer library at the version sidecar/ica pins. It cannot be
# cross-compiled from another OS. darwin and windows keep the static build,
# which refuses an ica lane. The release jobs run this inside a
# debian:bullseye container, which sets the glibc floor (2.31) the Linux CLI
# and the distroless images need.
TOKENIZERS_VERSION = $(shell cd sidecar/ica && go list -m -f '{{.Version}}' github.com/daulet/tokenizers)
LIBTOKENIZERS_DIR = $(DIST_FOLDER)/libtokenizers/$(TOKENIZERS_VERSION)/$(GOOS)-$(GOARCH)

$(LIBTOKENIZERS_DIR)/libtokenizers.a:
	mkdir -p $(LIBTOKENIZERS_DIR)
	curl -sSfL https://github.com/daulet/tokenizers/releases/download/$(TOKENIZERS_VERSION)/libtokenizers.$(GOOS)-$(GOARCH).tar.gz | tar -xz -C $(LIBTOKENIZERS_DIR)

ifeq ($(GOOS),linux)
build-go: build-empty-folder $(LIBTOKENIZERS_DIR)/libtokenizers.a
	@test "$(UNAME_S)" = Linux || { echo "build-go: the Linux hoop is a cgo build and needs a Linux host (or a container); GOOS=darwin builds the static CLI here" >&2; exit 1; }
	env CGO_ENABLED=1 GOOS=${GOOS} GOARCH=${GOARCH} CGO_LDFLAGS="-L$(abspath $(LIBTOKENIZERS_DIR))" go build -tags ORT -ldflags ${LDFLAGS} -o ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH}/ client/hoop.go
else
build-go: build-empty-folder
	env CGO_ENABLED=0 GOOS=${GOOS} GOARCH=${GOARCH} go build -ldflags ${LDFLAGS} -o ${DIST_FOLDER}/binaries/${GOOS}_${GOARCH}/ client/hoop.go
endif

# Hoop Tunnel daemon (hsh-tunneld).
#
# hsh-tunneld is the privileged tunnel daemon shipped with the `hsh` CLI
# (which lives in the separate hoophq/hsh repo). The `hsh` build downloads
# hsh-tunneld from the hoop GitHub Release and bundles it with the bun-built
# `hsh` binary into a per-platform archive.
#
# Output layout (intentionally distinct from build-go's ${GOOS}_${GOARCH}/
# folder): each invocation writes one flat per-target file under
# ${DIST_FOLDER}/release-binaries/ so the release workflow can collect them
# verbatim and attach them to a GitHub Release without unpacking. Windows
# binaries are suffixed `.exe`.
HSH_TUNNELD_EXE := $(if $(filter $(GOOS),windows),hsh-tunneld-${GOOS}-${GOARCH}.exe,hsh-tunneld-${GOOS}-${GOARCH})

build-hsh-tunneld:
	mkdir -p ${DIST_FOLDER}/release-binaries
	cd tunnel && env CGO_ENABLED=0 GOOS=${GOOS} GOARCH=${GOARCH} \
		go build -ldflags ${LDFLAGS} \
		-o ../${DIST_FOLDER}/release-binaries/${HSH_TUNNELD_EXE} \
		./cmd/hsh-tunneld

# Build hsh-tunneld for every supported target. Used by the release
# workflow and convenient for local cross-build verification.
build-hsh-tunneld-all:
	GOOS=linux   GOARCH=amd64 $(MAKE) build-hsh-tunneld
	GOOS=linux   GOARCH=arm64 $(MAKE) build-hsh-tunneld
	GOOS=darwin  GOARCH=amd64 $(MAKE) build-hsh-tunneld
	GOOS=darwin  GOARCH=arm64 $(MAKE) build-hsh-tunneld
	GOOS=windows GOARCH=amd64 $(MAKE) build-hsh-tunneld
	GOOS=windows GOARCH=arm64 $(MAKE) build-hsh-tunneld

# Stage the user-facing install/uninstall scripts (RD-226) into the
# release-binaries directory so they get uploaded as Release assets
# alongside the daemon binaries. Each per-platform archive consumer
# (RD-227's hsh bundle, the brew formula, the linux tarball builder)
# pulls them from there.
#
# Lives in this Makefile target (rather than the workflow file
# itself) so a local `make build-release-checksums` produces the same
# `dist/release-binaries/` tree that the workflow uploads.
stage-release-scripts:
	mkdir -p ${DIST_FOLDER}/release-binaries
	cp tunnel/dist/scripts/install.sh   ${DIST_FOLDER}/release-binaries/install.sh
	cp tunnel/dist/scripts/uninstall.sh ${DIST_FOLDER}/release-binaries/uninstall.sh
	chmod 0755 ${DIST_FOLDER}/release-binaries/install.sh
	chmod 0755 ${DIST_FOLDER}/release-binaries/uninstall.sh

# SHA256SUMS over the release binaries + install scripts, ready to
# attach to a GitHub Release. Generated in
# `dist/release-binaries/SHA256SUMS` so consumers can verify with
# `sha256sum -c SHA256SUMS` after downloading.
#
# We include the scripts in the checksum file because RD-227's
# build-time download pipeline verifies *every* file it pulls from
# the hoop release against this SHA256SUMS — leaving scripts out
# would create a hole in the trust chain.
build-release-checksums: stage-release-scripts
	cd ${DIST_FOLDER}/release-binaries && sha256sum hsh-tunneld-* install.sh uninstall.sh > SHA256SUMS

build-webapp:
	mkdir -p ${DIST_FOLDER}
	# Build CLJS bundle
	cd ./webapp && npm install && npm run release:hoop-ui && cd ../
	cat ./webapp/src/webapp/version.js | awk -F"'" '{printf "%s", $$2}' > ./webapp/resources/version.txt
	# Build React shell (webapp_v2)
	cd ./webapp_v2 && npm ci && npm run build && cd ../
	# Merge: CLJS resources first, React shell on top (React's index.html wins)
	mkdir -p ${DIST_FOLDER}/_ui_merge
	cp -a ./webapp/resources/. ${DIST_FOLDER}/_ui_merge/
	cp -a ./webapp_v2/dist/. ${DIST_FOLDER}/_ui_merge/public/
	tar -czf ${DIST_FOLDER}/webapp.tar.gz -C ${DIST_FOLDER}/_ui_merge .
	rm -rf ${DIST_FOLDER}/_ui_merge

extract-webapp:
	mkdir -p ./rootfs/app/ui && tar -xf ${DIST_FOLDER}/webapp.tar.gz -C rootfs/app/ui/

# Stage the built webapp (dist/webapp.tar.gz) into the gateway embed
# directory so `make build-go` produces a binary carrying the web UI.
embed-webapp:
	rm -rf gateway/webappui/staticui
	mkdir -p gateway/webappui/staticui
	tar -xf ${DIST_FOLDER}/webapp.tar.gz -C gateway/webappui/staticui --strip-components=2 ./public
	touch gateway/webappui/staticui/.gitkeep

# Helm >= 3.19 tags a pushed chart by reading its manifest back, and GHCR can
# answer that read with 404 (helm/helm#31348). A retry finds it and tags it.
# No trailing slash: Helm 4.3.3 refuses "oci://.../helm-charts/".
helm_push = for i in 1 2 3; do helm push $(1) oci://ghcr.io/hoophq/helm-charts && exit 0; sleep 10; done; exit 1

build-helm-chart:
	mkdir -p ${DIST_FOLDER}
	helm package ./deploy/helm-chart/chart/agent/ --app-version ${VERSION} --destination ${DIST_FOLDER}/ --version ${VERSION}
	helm package ./deploy/helm-chart/chart/gateway/ --app-version ${VERSION} --destination ${DIST_FOLDER}/ --version ${VERSION}
	# The inspection sidecar. Standalone, not a wrapper: it depends on no other
	# chart and ships its own image, hoophq/hoopsidecar.
	helm package ./deploy/helm-chart/chart/sidecar/ --app-version ${VERSION} --destination ${DIST_FOLDER}/ --version ${VERSION}
	# The control plane. Standalone like the sidecar: it ships its own image,
	# hoophq/hoopcontrolplane, whose entrypoint runs `hoop start control-plane`.
	helm package ./deploy/helm-chart/chart/controlplane/ --app-version ${VERSION} --destination ${DIST_FOLDER}/ --version ${VERSION}
	# Clean image line (DEP-66): wrapper charts that bundle the base chart via a
	# file:// dependency (-u) and default images to the clean-only hoophq/*-ng repos.
	helm package -u ./deploy/helm-chart/chart/hoop-ng/ --app-version ${VERSION} --destination ${DIST_FOLDER}/ --version ${VERSION}
	helm package -u ./deploy/helm-chart/chart/hoopagent-ng/ --app-version ${VERSION} --destination ${DIST_FOLDER}/ --version ${VERSION}
	helm registry login ghcr.io --username ${GITHUB_USERNAME} --password ${GITHUB_CONTAINER_REGISTRY_TOKEN}
	$(call helm_push,${DIST_FOLDER}/hoop-chart-${VERSION}.tgz)
	$(call helm_push,${DIST_FOLDER}/hoopagent-chart-${VERSION}.tgz)
	$(call helm_push,${DIST_FOLDER}/hoopsidecar-chart-${VERSION}.tgz)
	$(call helm_push,${DIST_FOLDER}/hoopcontrolplane-chart-${VERSION}.tgz)
	$(call helm_push,${DIST_FOLDER}/hoop-ng-chart-${VERSION}.tgz)
	$(call helm_push,${DIST_FOLDER}/hoopagent-ng-chart-${VERSION}.tgz)

build-gateway-bundle:
	rm -rf ${DIST_FOLDER}/hoopgateway
	mkdir -p ${DIST_FOLDER}/hoopgateway/opt/hoop/bin
	mkdir -p ${DIST_FOLDER}/hoopgateway/opt/hoop/migrations
	mkdir -p ${DIST_FOLDER}/hoopgateway/opt/hoop/webapp
	tar -xf ${DIST_FOLDER}/binaries/hoop_${VERSION}_Linux_${GOARCH}.tar.gz -C ${DIST_FOLDER}/hoopgateway/opt/hoop/bin/ && \
	cp gateway/migrations/*.up.sql ${DIST_FOLDER}/hoopgateway/opt/hoop/migrations/ && \
	tar -xf ${DIST_FOLDER}/webapp.tar.gz -C ${DIST_FOLDER}/hoopgateway/opt/hoop/webapp --strip 1 && \
	tar -czf ${DIST_FOLDER}/hoopgateway_${VERSION}-Linux_${GOARCH}.tar.gz -C ${DIST_FOLDER}/ hoopgateway

release-s3: release-s3-cf-templates
	./scripts/generate-changelog.sh ${VERSION} > ${DIST_FOLDER}/CHANGELOG.txt
	find ${DIST_FOLDER}/binaries/ -name *_checksum.txt -exec cat '{}' \; > ${DIST_FOLDER}/checksums.txt
	mv ${DIST_FOLDER}/binaries/*.tar.gz ${DIST_FOLDER}/
	aws s3 cp ${DIST_FOLDER}/ s3://hoopartifacts/release/${VERSION}/ --exclude "*" --exclude webapp.tar.gz --include checksums.txt --include "*.tgz" --include "*.tar.gz" --recursive
	aws s3 cp ${DIST_FOLDER}/CHANGELOG.txt s3://hoopartifacts/release/${VERSION}/CHANGELOG.txt

release-s3-latest:
	echo -n "${VERSION}" > ${DIST_FOLDER}/latest.txt
	aws s3 cp ${DIST_FOLDER}/latest.txt s3://hoopartifacts/release/latest.txt
	aws s3 cp ./scripts/install-cli.sh s3://hoopartifacts/release/install-cli.sh

# CloudFormation templates for Launch Stack links: one bucket per Region.
CF_TEMPLATE_REGIONS := us-east-1 us-east-2 us-west-1 us-west-2 eu-west-1 eu-west-2 eu-central-1 ap-southeast-2
CF_TEMPLATES := hoopdev-platform.template.yaml agentcore-http.template.yaml

release-s3-cf-templates-latest:
	@set -e; for r in ${CF_TEMPLATE_REGIONS}; do for t in ${CF_TEMPLATES}; do \
		aws s3 cp --region $$r ${DIST_FOLDER}/$$t s3://hoopdev-platform-cf-$$r/latest/$$t; \
	done; done

release-s3-cf-templates:
	sed "s|LATEST_HOOP_VERSION|${VERSION}|g" deploy/aws/hoopdev-platform.template.yaml > ${DIST_FOLDER}/hoopdev-platform.template.yaml
	cp deploy/agentcore/http/template.yaml ${DIST_FOLDER}/agentcore-http.template.yaml
	@set -e; for r in ${CF_TEMPLATE_REGIONS}; do for t in ${CF_TEMPLATES}; do \
		aws s3 cp --region $$r ${DIST_FOLDER}/$$t s3://hoopdev-platform-cf-$$r/${VERSION}/$$t; \
	done; done

publish-sentry-sourcemaps:
	tar -xvf ${DIST_FOLDER}/webapp.tar.gz
	sentry-cli sourcemaps upload --release=$$(cat ./version.txt) ./public/js/app.js.map --org hoopdev --project webapp

# GCP Marketplace listing of the sidecar (RD-413). On demand, never part of a
# release, and nothing here makes anything public. The skill at
# .claude/skills/gcp-marketplace-publish/ walks the whole flow.
.PHONY: gcp-marketplace-sidecar-setup gcp-marketplace-sidecar-bundle gcp-marketplace-sidecar-publish gcp-marketplace-sidecar-test
gcp-marketplace-sidecar-setup:
	./scripts/gcp-marketplace/sidecar.sh setup
gcp-marketplace-sidecar-bundle:
	VERSION=$(VERSION) DIST_FOLDER=$(abspath $(DIST_FOLDER)) ./scripts/gcp-marketplace/sidecar.sh bundle
gcp-marketplace-sidecar-publish:
	VERSION=$(VERSION) DIST_FOLDER=$(abspath $(DIST_FOLDER)) ./scripts/gcp-marketplace/sidecar.sh publish
gcp-marketplace-sidecar-test:
	VERSION=$(VERSION) DIST_FOLDER=$(abspath $(DIST_FOLDER)) ./scripts/gcp-marketplace/sidecar.sh test

.PHONY: libhoop-ensure test-rdp-plumbing test-rust test-parity test-twins test-twins-scenario test-twins-browser twins-up twins-down run-dev run-dev-control-plane run-dev-postgres seed-dev-sessions test-seed-sessions seed-dev-resources seed-dev-resources-empty test-seed-resources build-dev-webapp test-oss test-unit test test-sidecar-plugins prepare-mssql-jdbc test-integration test-transport test-gateway test-gateway-pglite test-standalone test-standalone-e2e test-controlplane-readonly test-sidecar-compat test-gateway-pglite generate-openapi-docs build-go build-dev-client build-webapp build-helm-chart build-gateway-bundle extract-webapp publish release-s3 release-s3-latest release-s3-cf-templates-latest release-s3-cf-templates-latest swag-fmt build-rust-darwin-all build-rust-linux-all build-rust-single build-empty-folder build-dev-rust install-rust merge-artifacts generate-wasm build-hsh-tunneld build-hsh-tunneld-all build-release-checksums stage-release-scripts
