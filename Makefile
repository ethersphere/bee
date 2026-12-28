GO ?= go
GOBIN ?= $$($(GO) env GOPATH)/bin
GOLANGCI_LINT ?= $(GOBIN)/golangci-lint
GOLANGCI_LINT_VERSION ?= v2.15.0
GOFUMPT_VERSION ?= v0.11.0
GCI_VERSION ?= v0.14.0
GOGOPROTOBUF ?= protoc-gen-gogofaster
GOGOPROTOBUF_VERSION ?= v1.3.1
BEEKEEPER_INSTALL_DIR ?= $(GOBIN)
BEEKEEPER_USE_SUDO ?= false
BEEKEEPER_CLUSTER ?= local
BEELOCAL_BRANCH ?= main
BEEKEEPER_BRANCH ?= master
REACHABILITY_OVERRIDE_PUBLIC ?= false
BATCHFACTOR_OVERRIDE_PUBLIC ?= 5
BEE_IMAGE ?= ethersphere/bee:latest
PLATFORM ?= linux/amd64
# go test defaults to 10m per package binary, which the pkg/api suite exceeds
# under the race detector on the slower CI runners.
TEST_TIMEOUT ?= 30m

# Fuzzing knobs.
# FUZZTIME is the time budget per fuzz target, FUZZMINIMIZETIME caps input
# minimization once a crasher is found. Override on the command line, e.g.
#   make fuzz FUZZTIME=1m FUZZPKG=./pkg/soc/...
FUZZTIME ?= 10s
FUZZMINIMIZETIME ?= 5s
FUZZPKG ?= ./...
FUZZFLAGS ?=

BEE_API_VERSION ?= "$(shell grep '^  version:' openapi/Swarm.yaml | awk '{print $$2}')"

VERSION ?= "$(shell git describe --tags --abbrev=0 | cut -c2-)"
COMMIT_HASH ?= "$(shell git describe --long --dirty --always --match "" || true)"
CLEAN_COMMIT ?= "$(shell git describe --long --always --match "" || true)"
LDFLAGS ?= -s -w \
-X github.com/ethersphere/bee/v2.version="$(VERSION)" \
-X github.com/ethersphere/bee/v2.commitHash="$(COMMIT_HASH)" \
-X github.com/ethersphere/bee/v2/pkg/api.Version="$(BEE_API_VERSION)" \
-X github.com/ethersphere/bee/v2/pkg/p2p/libp2p.reachabilityOverridePublic="$(REACHABILITY_OVERRIDE_PUBLIC)" \
-X github.com/ethersphere/bee/v2/pkg/postage/listener.batchFactorOverridePublic="$(BATCHFACTOR_OVERRIDE_PUBLIC)"

.PHONY: all
all: build lint test-race binary

.PHONY: binary
binary: export CGO_ENABLED=0
binary: dist FORCE
	$(GO) version
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/bee ./cmd/bee

dist:
	mkdir $@

.PHONY: beekeeper
beekeeper:
ifeq ($(BEEKEEPER_BRANCH), master)
	curl -sSfL https://raw.githubusercontent.com/ethersphere/beekeeper/master/scripts/install.sh | BEEKEEPER_INSTALL_DIR=$(BEEKEEPER_INSTALL_DIR) USE_SUDO=$(BEEKEEPER_USE_SUDO) bash
else
	git clone -b $(BEEKEEPER_BRANCH) https://github.com/ethersphere/beekeeper.git && mv beekeeper beekeeper_src && cd beekeeper_src && mkdir -p $(BEEKEEPER_INSTALL_DIR) && make binary
ifeq ($(BEEKEEPER_USE_SUDO), true)
	sudo mv beekeeper_src/dist/beekeeper $(BEEKEEPER_INSTALL_DIR)
else
	mv beekeeper_src/dist/beekeeper $(BEEKEEPER_INSTALL_DIR)
endif
	rm -rf beekeeper_src
endif
	test -f ~/.beekeeper.yaml || curl -sSfL https://raw.githubusercontent.com/ethersphere/beekeeper/$(BEEKEEPER_BRANCH)/config/beekeeper-local.yaml -o ~/.beekeeper.yaml
	mkdir -p ~/.beekeeper && curl -sSfL https://raw.githubusercontent.com/ethersphere/beekeeper/$(BEEKEEPER_BRANCH)/config/local.yaml -o ~/.beekeeper/local.yaml

.PHONY: beelocal
beelocal:
	curl -sSfL https://raw.githubusercontent.com/ethersphere/beelocal/$(BEELOCAL_BRANCH)/beelocal.sh | bash

.PHONY: deploylocal
deploylocal:
	beekeeper create bee-cluster --cluster-name $(BEEKEEPER_CLUSTER)

.PHONY: testlocal
testlocal:
	export PATH=${PATH}:$(GOBIN)
	beekeeper check --cluster-name local --checks=ci-full-connectivity,ci-manifest,ci-pingpong,ci-pss,ci-pushsync-chunks,ci-retrieval,ci-settlements,ci-soc

.PHONY: testlocal-all
testlocal-all: beekeeper beelocal deploylocal testlocal

.PHONY: install-formatters
install-formatters:
	$(GO) install github.com/daixiang0/gci@$(GCI_VERSION)
	$(GO) install mvdan.cc/gofumpt@$(GOFUMPT_VERSION)

FOLDER=$(shell pwd)

.PHONY: format
format:
	$(GOBIN)/gofumpt -l -w $(FOLDER)

.PHONY: format-imports
format-imports:
	$(GOBIN)/gci write -s standard -s default -s "prefix($$($(GO) list -m))" `find $(FOLDER) -type f \! -name "*.pb.go" -name "*.go" \! -path \*/\.git/\* -exec echo {} \;`

.PHONY: lint
lint: linter
	$(GOLANGCI_LINT) run ./...

.PHONY: nilaway
nilaway: nilaway-bin
	$(GOBIN)/nilaway ./...

.PHONY: nilaway-bin
nilaway-bin:
	test -f $(GOBIN)/nilaway || $(GO) install go.uber.org/nilaway/cmd/nilaway@latest

.PHONY: linter
linter:
	$(GOLANGCI_LINT) version --short 2>/dev/null | grep -qx '$(GOLANGCI_LINT_VERSION:v%=%)' || GOBIN=$(GOBIN) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

.PHONY: check-whitespace
check-whitespace:
	TREE=$$(git hash-object -t tree /dev/null); \
	TW=$$(git diff-index --cached --check --diff-filter=d "$${TREE}"); \
	[ "$${TW}" != "" ] && echo "Trailing whitespaces found:\n $${TW}" && exit 1; exit 0

.PHONY: test-race
test-race:
ifdef cover
	$(GO) test -race -failfast -timeout $(TEST_TIMEOUT) -coverprofile=cover.out -v ./...
else
	$(GO) test -race -failfast -timeout $(TEST_TIMEOUT) -v ./...
endif

.PHONY: test-integration
test-integration:
	$(GO) test -tags=integration -v ./...

.PHONY: test
test:
ifdef cover
	$(GO) test -failfast -coverprofile=cover.out -v ./...
else
	$(GO) test -failfast -v ./...
endif

.PHONY: test-ci
test-ci:
ifdef cover
	$(GO) test -timeout $(TEST_TIMEOUT) -coverprofile=cover.out ./...
else
	$(GO) test -timeout $(TEST_TIMEOUT) ./...
endif

.PHONY: test-ci-race
test-ci-race:
ifdef cover
	$(GO) test -race -timeout $(TEST_TIMEOUT) -coverprofile=cover.out ./...
else
	$(GO) test -race -timeout $(TEST_TIMEOUT) ./...
endif

# Run every fuzz target for FUZZTIME each. Go only fuzzes one target per
# invocation, so enumerate the targets and run them sequentially. Failures are
# collected and reported at the end instead of stopping the whole run.
.PHONY: fuzz
fuzz:
	@set -u; \
	failed=""; \
	for pkg in $$($(GO) list $(FUZZPKG)); do \
		targets=$$($(GO) test -list '^Fuzz' $$pkg 2>/dev/null | grep '^Fuzz' || true); \
		for t in $$targets; do \
			echo "==> fuzzing $$t ($$pkg) for $(FUZZTIME)"; \
			$(GO) test $$pkg -run '^$$' -fuzz "^$$t$$" \
				-fuzztime=$(FUZZTIME) -fuzzminimizetime=$(FUZZMINIMIZETIME) $(FUZZFLAGS) \
				|| failed="$$failed $$pkg:$$t"; \
		done; \
	done; \
	if [ -n "$$failed" ]; then \
		echo "fuzz failures:$$failed"; \
		exit 1; \
	fi

# Replay the seed corpus and the regression fixtures committed under
# testdata/fuzz/ without generating new inputs.
.PHONY: fuzz-regression
fuzz-regression:
	$(GO) test -run '^Fuzz' $(FUZZFLAGS) $(FUZZPKG)

.PHONY: build
build: export CGO_ENABLED=0
build:
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" ./...

# example: make docker-build PLATFORM=linux/amd64 BEE_IMAGE=ethersphere/bee:latest REACHABILITY_OVERRIDE_PUBLIC=false BATCHFACTOR_OVERRIDE_PUBLIC=5
.PHONY: docker-build
docker-build:
	docker build -f Dockerfile.dev \
		--platform $(PLATFORM) \
		-t $(BEE_IMAGE) . \
		--build-arg REACHABILITY_OVERRIDE_PUBLIC=$(REACHABILITY_OVERRIDE_PUBLIC) \
		--build-arg BATCHFACTOR_OVERRIDE_PUBLIC=$(BATCHFACTOR_OVERRIDE_PUBLIC)
	@echo "Docker image: $(BEE_IMAGE)"

.PHONY: githooks
githooks:
	ln -f -s ../../.githooks/pre-push .git/hooks/pre-push

.PHONY: protobuftools
protobuftools:
	which protoc || ( echo "install protoc for your system from https://github.com/protocolbuffers/protobuf/releases" && exit 1)
	which $(GOGOPROTOBUF) || ( cd /tmp && GO111MODULE=on $(GO) install github.com/gogo/protobuf/$(GOGOPROTOBUF)@$(GOGOPROTOBUF_VERSION) )

.PHONY: protobuf
protobuf: GOFLAGS=-mod=mod # use modules for protobuf file include option
protobuf: protobuftools
	$(GO) generate -run protoc ./...

# chunkrpc-proto regenerates the Go code of the SWIP-89 chunk RPC. The
# generated files are committed, so builds do not need protoc.
.PHONY: chunkrpc-proto
chunkrpc-proto:
	protoc --go_out=. --go_opt=module=github.com/ethersphere/bee/v2 \
	  --go-grpc_out=. --go-grpc_opt=module=github.com/ethersphere/bee/v2 \
	  pkg/chunkrpc/chunkv1/chunk.proto

.PHONY: clean
clean:
	$(GO) clean
	rm -rf dist/

FORCE:
