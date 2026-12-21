export CGO_ENABLED := 0

# Every target in ARCHITECTURE.md. linux/arm is built as ARMv7.
TARGETS := linux/amd64 linux/arm64 linux/arm darwin/amd64 darwin/arm64 \
	windows/amd64 windows/arm64 freebsd/amd64

.PHONY: check build lint test cross network-test network-retention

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
		GOOS=$${t%/*} GOARCH=$${t#*/} GOARM=7 go build -o /dev/null ./cmd/trumpet || exit 1; \
	done

# The network tests use the public DHT. They are not part of make check.
network-test:
	go test -tags network -count=1 -v -timeout 30m ./internal/swarm/spike/...

# Measure how long a stored item survives without being re-put (two hours).
network-retention:
	TRUMPET_SPIKE_RETENTION=1 go test -tags network -count=1 -v -timeout 3h \
		-run '^TestRetention$$' ./internal/swarm/spike/...
