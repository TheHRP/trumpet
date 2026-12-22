export CGO_ENABLED := 0

# Every target in ARCHITECTURE.md. linux/arm is built as ARMv7.
TARGETS := linux/amd64 linux/arm64 linux/arm darwin/amd64 darwin/arm64 \
	windows/amd64 windows/arm64 freebsd/amd64
REVIEW_DIR := .github/advisory-reviewer
BASE ?= main

.PHONY: check build lint test cross network-test review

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

# The network tests use the public DHT. They are not part of make check.
network-test:
	go test -tags network -count=1 -v -timeout 30m ./internal/swarm/... ./internal/feed/...

# Local advisory review. This needs Node and a Pi/Bedrock authentication; it is
# deliberately not part of `check`, which stays offline and Go-only.
review:
	@command -v git >/dev/null 2>&1 || { echo "git is required for make review"; exit 1; }
	@command -v node >/dev/null 2>&1 || { echo "node >= 22.19.0 is required for make review"; exit 1; }
	@node $(REVIEW_DIR)/local-review.mjs --base "$(BASE)"
