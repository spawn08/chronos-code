MODULE   := github.com/spawn08/chronos-code
BINARY   := chronos-code
BIN_DIR  := bin

VERSION  := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
COMMIT   := $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
BUILD_DATE := $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')

# Keep inlining on the interactive, orchestration and parser hot paths. Bound
# code growth in command setup and the optional provider/storage SDKs instead.
CLI_FLAGS := $(foreach pkg,cli eval,-gcflags=$(MODULE)/internal/$(pkg)=-l) \
	-gcflags=github.com/aws/...=-l -gcflags=github.com/jackc/...=-l \
	-gcflags=github.com/spawn08/chronos/sdk/...=-l
LDFLAGS  := -s -w \
	-X '$(MODULE)/internal/cli.Version=$(VERSION)' \
	-X '$(MODULE)/internal/cli.Commit=$(COMMIT)' \
	-X '$(MODULE)/internal/cli.BuildDate=$(BUILD_DATE)'

# No package uses cgo; builds are pure Go on every platform.
CGO_ENABLED ?= 0

# Tree-sitter grammars embedded in the binary: one per language pack under
# indexer/extract/packs. Without these tags gotreesitter embeds all
# of its ~200 grammars (about 18 MiB instead of 5 MiB); the build still works.
GRAMMARS := bash c cpp c_sharp dart java javascript kotlin objc php python ruby rust scala swift tsx typescript
PARSER_TAGS := grammar_subset $(addprefix grammar_subset_,$(GRAMMARS))
# Match the SDK driver to the orchestrator's existing opt-in Postgres backend.
STORAGE_TAG := $(if $(filter 1,$(POSTGRES)),postgres,chronos_no_postgres)
GRAMMAR_TAGS := lsp $(PARSER_TAGS) $(STORAGE_TAG)
CORE_TAGS := core $(PARSER_TAGS) $(STORAGE_TAG)

SIZE_LIMIT  := 49283072

.PHONY: build build-core build-slim build-full build-release grammar-tags release-compiler-flags test lint size-check size-check-core fmt vet tidy clean install install-core eval eval-edges eval-tasks-validate eval-fixture eval-live eval-runtime-test bench-index

build: build-full

# Run the generator on the host even for cross-builds. The overlay and all
# generated files are private to this invocation; plain go builds still work.
define packed-go
	@set -eu; tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	GOOS= GOARCH= go run ./scripts/packvocab "$$tmp"; \
	$(1) -overlay="$$tmp/overlay.json" $(2)
endef

TAGS := $(GRAMMAR_TAGS)
SUFFIX :=
TARGET :=
BUILD_FLAGS = $(CLI_FLAGS) -tags "$(TAGS)" -ldflags "$(LDFLAGS)" -trimpath $(VCS_FLAGS)

build-core: TAGS := $(CORE_TAGS)
build-core: SUFFIX := -core
# Opt-in Go-focused build: keep the native Go indexer, skip packaged parsers.
build-slim: TAGS := core slim $(STORAGE_TAG)
build-slim: SUFFIX := -slim
build-release: TARGET := GOOS=linux GOARCH=amd64
build-core build-slim build-release: CGO_ENABLED := 0
build-full build-core build-slim build-release:
	@mkdir -p $(BIN_DIR)
	$(call packed-go,CGO_ENABLED=$(CGO_ENABLED) $(TARGET) go build,$(BUILD_FLAGS) -o $(BIN_DIR)/$(BINARY)$(SUFFIX) ./cmd/chronos-code)

grammar-tags:
	@echo $(GRAMMAR_TAGS)

release-compiler-flags:
	@echo $(CLI_FLAGS)

lint:
	golangci-lint run ./...

size-check: build-release
	@SIZE=$$(stat -f%z $(BIN_DIR)/$(BINARY) 2>/dev/null || stat -c%s $(BIN_DIR)/$(BINARY)); \
	echo "Binary size: $$SIZE bytes ($$(( SIZE / 1048576 )) MiB)"; \
	if [ "$$SIZE" -gt "$(SIZE_LIMIT)" ]; then \
		echo "FAIL: binary exceeds $(SIZE_LIMIT) bytes"; exit 1; \
	fi; \
	if [ "$$SIZE" -gt 31457280 ]; then \
		echo "WARN: binary exceeds 30 MiB target ($(SIZE_LIMIT) byte gate active)"; \
	fi

size-check-core: build-core
	@SIZE=$$(stat -f%z $(BIN_DIR)/$(BINARY)-core 2>/dev/null || stat -c%s $(BIN_DIR)/$(BINARY)-core); \
	echo "Core binary: $$SIZE bytes (limit $(SIZE_LIMIT))"; \
	test "$$SIZE" -le "$(SIZE_LIMIT)"

test:
	$(call packed-go,go test,-tags "$(GRAMMAR_TAGS)" -race -count=1 ./...)

# eval runs the token-efficiency eval suite (PRD P3-006) against the
# checked-in baseline (benchmark/eval/baseline.json) and fails if any task's
# efficiency contract broke or optimized tokens regressed >10%. It is fully
# offline/deterministic — no API key or network access required.
eval: build
	$(BIN_DIR)/$(BINARY) eval run --md benchmark/eval/report.md

EVAL_MANIFEST ?= benchmark/runtime/manifest.yaml
EVAL_REPETITIONS ?= 2
EVAL_OUTPUT ?= bin/eval/runtime.jsonl
EVAL_CONFIG ?= benchmark/runtime/config.yaml
EVAL_LIVE_CONFIG ?=

# Runtime fixtures use the actual orchestrator with a scripted loopback provider.
eval-tasks-validate: build
	$(BIN_DIR)/$(BINARY) eval tasks --validate-only --manifest "$(EVAL_MANIFEST)"

eval-fixture: build
	@DATA_HOME=$$(mktemp -d); trap 'rm -rf "$$DATA_HOME"' EXIT; \
	CHRONOS_CODE_DATA_HOME="$$DATA_HOME" $(BIN_DIR)/$(BINARY) --config "$(EVAL_CONFIG)" eval tasks --run --manifest "$(EVAL_MANIFEST)" --fixture-provider benchmark/runtime/provider.yaml --repetitions $(EVAL_REPETITIONS) --output "$(EVAL_OUTPUT)"

# Live runs require explicit model configuration and real provider credentials.
eval-live: build
	@test -n "$(EVAL_LIVE_CONFIG)" || (echo 'Set EVAL_LIVE_CONFIG to a real provider configuration'; exit 1)
	$(BIN_DIR)/$(BINARY) --config "$(EVAL_LIVE_CONFIG)" eval tasks --run --manifest "$(EVAL_MANIFEST)" --repetitions $(EVAL_REPETITIONS) --output "$(EVAL_OUTPUT)"

eval-runtime-test:
	go test -tags "$(GRAMMAR_TAGS)" -race ./internal/eval ./internal/cli -run 'Test(ConfiguredFixture|RunMetadata|SourceSnapshot|FixtureHash|RunRecord|EvalTasks)' -count=1

# eval-edges measures reference resolution against SCIP indexes of pinned
# repositories (benchmark/edges/repos.tsv) and updates
# benchmark/edges/baseline.json. It needs network access and the SCIP
# indexers (see benchmark/edges/run.sh); it is not part of CI.
eval-edges:
	benchmark/edges/run.sh

# bench-index measures indexing latency of the chronos indexer on a private
# copy of this repo, and the graph tools' query latency over its index
# (docs/chronos-indexer.md, "Measurement"). Indexing iterations are
# expensive, so they run a fixed count; queries use -benchtime.
BENCH_COUNT ?= 5
bench-index:
	go test ./indexer -tags "$(GRAMMAR_TAGS)" -run '^$$' -bench '^BenchmarkIndex' -benchtime=20x -count=$(BENCH_COUNT) -timeout 30m
	go test ./internal/graph -tags "$(GRAMMAR_TAGS)" -run '^$$' -bench '^BenchmarkScope' -benchtime=1s -count=$(BENCH_COUNT) -benchmem -timeout 30m

fmt:
	gofmt -s -w .

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf $(BIN_DIR)

install:
	$(call packed-go,CGO_ENABLED=$(CGO_ENABLED) go install,$(BUILD_FLAGS) ./cmd/chronos-code)

install-core: build-core
	@dest="$$(go env GOBIN)"; \
	if [ -z "$$dest" ]; then dest="$$(go env GOPATH | cut -d: -f1)/bin"; fi; \
	mkdir -p "$$dest" && install $(BIN_DIR)/$(BINARY)-core "$$dest/$(BINARY)-core"
