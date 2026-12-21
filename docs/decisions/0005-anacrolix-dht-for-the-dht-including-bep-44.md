---
title: "anacrolix/dht for the DHT, including BEP 44"
status: accepted
date: 2026-12-21
areas: ["DHT","BEP 44","dependencies","networking"]
---

# anacrolix/dht for the DHT, including BEP 44

## Context

Build order step 1 in AGENTS.md asks one question: does
[anacrolix/dht/v2](https://pkg.go.dev/github.com/anacrolix/dht/v2) handle BEP 44
mutable items in a pure-Go build with `CGO_ENABLED=0`? The answer gates every
other ticket. The feed design needs a salted mutable item, sequence-number
updates, and keyless republishing by followers; an immutable item may hold the
root statement.

BEP 44 has two limits that matter. The bencoded value may be at most 1000 bytes,
and a stored item may expire after two hours unless it is re-announced.

## Decision

Use `github.com/anacrolix/dht/v2` v2.25.0, including its `bep44` and
`exts/getput` packages, for the DHT. The spike in
`internal/swarm/spike/spike_test.go` answers yes: every required behaviour works
on the public DHT, in a static build, with no cgo, helper process or non-Go
runtime. The test sits behind the `network` build tag; `make network-test` runs
it and `make check` does not touch the network.

## Evidence

Measured on the maintainer's network with Go 1.26.0 and `CGO_ENABLED=0`. The
DHT nodes were ordinary `dht.NewServer(nil)` servers bootstrapped from the
public routers. Two complete `make network-test` runs passed back to back on
2026-12-21. Times below are from those two runs and exclude bootstrap, which
took 15-33 seconds per node. Public-DHT timings vary; these are observations,
not a benchmark.

### Static build and size

`make check` is green: gofmt, `go vet`, unit tests, the linux/amd64 build and
all eight cross-builds. `cmd/trumpet` imports `internal/swarm/spike`, which
references the DHT packages, so the cross-compiles link the dependency rather
than merely compiling the test.

| linux/amd64 binary, `CGO_ENABLED=0` | Bytes |
| --- | ---: |
| Before the dependency is linked | 2,423,833 |
| After, with anacrolix/dht linked | 11,701,200 |
| Increase | 9,277,367 |

The result is an ELF executable marked statically linked.

### The five behaviours

| Behaviour | Result | Measured |
| --- | --- | --- |
| Put a salted mutable item at seq 1 with a fresh ed25519 key; read it from a second DHT node | Works | Put 7.59 s / 8.33 s; get 7.38 s / 6.44 s |
| Put seq 2 with a new value; put seq 1 again | Works | Seq 2 put 8.02 s / 8.20 s; get 6.53 s / 6.15 s and returns seq 2's value. Every storage node refused the lower seq with KRPC error 302, and the getter still saw seq 2 |
| Re-put using only public key, salt, seq, value and signature, with the private-key node closed | Works | 6.68 s / 4.89 s; a third node read the value back |
| Put and get an immutable item | Works | Put 8.19 s / 8.70 s; get 0.47 s / 0.37 s |
| Put a bencoded `v` of exactly 1000 bytes; try 1001 | Works at 1000; 1001 rejected | 1000-byte put 6.90 s / 6.97 s and read back. 1001 bytes fails `bep44.Check` and the network put with KRPC error 205, "message (v field) too big" |

Two caveats:

- The limit counts the bencoded form of `v`. A 1000-byte Go string bencodes to
  1005 bytes and is over the limit; a 996-byte byte string is exactly 1000
  bytes bencoded and fits. Formats built later must measure the encoded value.
- `getput.Get` returns the sequence, value and signature but not the public
  key. That is enough for republishing: the public key is already public and,
  with the salt, derives the target. The test passes only those five public
  values to the re-put.

### Retention without re-put

One item was put once, its node was closed, and fresh nodes looked it up
without ever re-putting it. The check itself ran just after the named
interval, once bootstrap completed. This was one observation, not a
guarantee: BEP 44 allows storage nodes to expire an item after two hours.

| Elapsed since the put | Actual check | Retrievable without re-put |
| --- | --- | --- |
| 30 minutes | 30m 27s | Yes; get took 6.39 s |
| 1 hour | 1h 0m 34s | Yes; get took 6.39 s |
| 2 hours | 2h 0m 32s | Yes; get took 8.76 s |

## Alternatives considered

Write Trumpet's own DHT client: only if the library failed, and it did not.
Use anacrolix/dht for the DHT but implement BEP 44 in Trumpet: rejected because
the library already signs, verifies, derives targets and enforces sequence
rules, and the spike exercised those paths successfully.

## Consequences

- The dependency fits decision 0001: it is pure Go, needs no cgo or helper
  process, and dht v2.25.0 already requires Go 1.26.
- `go.mod` now carries 28 modules: dht, anacrolix/torrent (used by dht for
  bencode and types) and 26 transitive modules. 27 are linked into the Go 1.26
  linux/amd64 binary; the remaining one is only for Go before 1.21. All 28
  license notices are kept in [docs/licenses/](../licenses/), and the pull
  request lists them. Licenses are MIT, MPL-2.0, Apache-2.0 and BSD-3-Clause.
- The binary grows by about 9.28 MB. The anchor in `cmd/trumpet` is deliberate
  and temporary: it keeps the dependency linked so `make cross` proves the
  static build. The ticket that gives `internal/swarm` its real interface
  removes the anchor and the spike.
- A follower must re-put the current record about once an hour, as BEP 44
  specifies; a single put is not permanent storage. Retrieval must tolerate
  the latency and failure rates seen above.
- Production code must keep the bencoded value below 1000 bytes and must treat
  a lower-sequence put as a no-op, not an error that stops a follower.