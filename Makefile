export CGO_ENABLED := 0

# Every target in ARCHITECTURE.md. linux/arm is built as ARMv7.
TARGETS := linux/amd64 linux/arm64 linux/arm darwin/amd64 darwin/arm64 \
	windows/amd64 windows/arm64 freebsd/amd64
REVIEW_DIR := .github/advisory-reviewer
BASE ?= main

.PHONY: check build lint test cross bench network-test e2e review

check: lint test build cross

build:
	go build -o trumpet ./cmd/trumpet

lint:
	@unformatted="$$(gofmt -l .)"; test -z "$$unformatted" || { echo "gofmt needed:"; echo "$$unformatted"; exit 1; }
	go vet ./...

test:
	go test ./...

cross:
	@for t in $(TARGETS); do \
		echo "build $$t"; \
		GOOS=$${t%/*} GOARCH=$${t#*/} GOARM=7 go build ./... || exit 1; \
	done

# The scale benchmarks are not part of check. They run one case per process
# so each case has its own OS peak-RSS high-water mark. The default sizes are
# the measured set; 10M is explicit because it needs much more memory.
BENCH_SIZES ?= 10000 100000 1000000
BENCH_OPS ?= verify fold fill incremental

bench:
	@set -eu; \
	root="$${TRUMPET_BENCH_ROOT:-}"; \
	if [ -z "$$root" ]; then \
		root="$$(mktemp -d "$${TMPDIR:-/tmp}/trumpet-bench.XXXXXX")"; \
		trap 'rm -rf "$$root"' EXIT HUP INT TERM; \
	else \
		mkdir -p "$$root"; \
	fi; \
	root="$$(cd "$$root" && pwd)"; \
	export TRUMPET_BENCH_ROOT="$$root"; \
	results="$${TRUMPET_BENCH_RESULTS:-$$root/results}"; \
	mkdir -p "$$root/fixtures" "$$results"; \
	results="$$(cd "$$results" && pwd)"; \
	export TRUMPET_BENCH_RESULTS="$$results"; \
	rm -f "$$results/"*.json; \
	echo "TOOT-78 benchmark fixtures: $$root/fixtures"; \
	echo "TOOT-78 benchmark results: $$results"; \
	for n in $(BENCH_SIZES); do \
		echo "=== fixture N=$$n ==="; \
		TRUMPET_BENCH_N=$$n go test -run '^TestScaleFixture$$' -count=1 -v -timeout 2h ./internal/index; \
		for op in $(BENCH_OPS); do \
			echo "=== $$op N=$$n ==="; \
			TRUMPET_BENCH_N=$$n TRUMPET_BENCH_OP=$$op go test -run '^$$' \
				-bench '^BenchmarkIndexScale$$' -benchtime=1x -benchmem -count=1 \
				-timeout 2h ./internal/index; \
		done; \
	done; \
	go test -run '^TestScaleReport$$' -count=1 -v ./internal/index

# The network tests use the public DHT or a loopback swarm and a stock
# BitTorrent client. They are not part of make check.
network-test:
	go test -tags network -count=1 -v -timeout 30m ./internal/swarm/... ./internal/feed/... ./internal/publish/...

# The end-to-end test runs a whole swarm of trumpet processes on this computer,
# in a build of its own, and reaches no other computer. It needs Linux or macOS.
# TRUMPET_E2E_LOGS=<folder> keeps every process's output.
e2e:
	go vet -tags e2e ./cmd/trumpet ./internal/swarm ./test/e2e
	go test -tags e2e -count=1 -v -timeout 15m ./test/e2e

# Local advisory review. This needs Node and the River Pilot app; it is
# deliberately not part of `check`, which stays offline and Go-only. The code
# goes to River and the reviewer's tools are not limited: read the risk in
# docs/ADVISORY_REVIEW.md first. REVIEW_BACKEND=pi uses Pi with Ergo, which is
# paid. Check every finding against the code before you act on it.
review:
	@command -v git >/dev/null 2>&1 || { echo "git is required for make review"; exit 1; }
	@command -v node >/dev/null 2>&1 || { echo "node >= 22.19.0 is required for make review"; exit 1; }
	@node $(REVIEW_DIR)/local-review.mjs --base "$(BASE)"
