---
title: "anacrolix/torrent v1.62.0 for the BitTorrent protocol"
status: accepted
date: 2026-12-21
areas: ["BitTorrent","swarm","dependencies","networking"]
---

# anacrolix/torrent v1.62.0 for the BitTorrent protocol

## Context

The design leaves the BitTorrent library unnamed. It needs more than an
ordinary download: metadata from a peer, file- and piece-selective download,
a one-block audit, a custom peer message, peer inspection, on-demand
re-verification, reuse of bytes already on disk, one listen port with the DHT,
and control over seeding and removal (TOOT-16).

The candidate is [anacrolix/torrent](https://pkg.go.dev/github.com/anacrolix/torrent).
It must work as pure Go with `CGO_ENABLED=0` on the eight targets in
ARCHITECTURE.md. TOOT-15 had already put `anacrolix/dht` v2.25.0 and
`anacrolix/torrent` v1.61.0 in `go.mod`; both spikes therefore share the
resulting dependency set.

## Decision

Use `github.com/anacrolix/torrent` v1.62.0 for BitTorrent. The loopback tests
in `internal/swarm/spike` run two or three clients in one process and answer
all eleven questions in TOOT-16. `make check` runs them without the public
network or DHT.

v1.61.0 does not compile in this module's dependency set. `anacrolix/dht`
v2.25.0 requires `anacrolix/missinggo/v2` v2.11.0, which uses
`github.com/RoaringBitmap/roaring/v2`; torrent v1.61.0 still passes v1
bitmaps into it. v1.62.0 is the first torrent release that uses the v2
bitmap API and keeps the Go 1.26 floor. Newer releases raise that floor:
v1.64.0 through v1.66.0 require Go 1.27, and v1.66.1 and v1.66.2 require Go
1.26.12. v1.63.0 also keeps Go 1.26 but was not needed.

## Evidence

Run on 2026-12-21 with Go 1.26.0 and `CGO_ENABLED=0`. `make check` is green:
gofmt, `go vet`, all unit tests (including the eleven below), the linux/amd64
build and all eight cross-builds. The network-tagged TOOT-15 tests also compile
with `-tags network`.

The linux/amd64 binary is an ELF executable marked statically linked. It is
30,227,502 bytes. TOOT-15 measured 11,701,200 bytes with the DHT stack; the
BitTorrent stack adds 18,526,302 bytes. `go version -m` on the binary lists
`github.com/anacrolix/torrent` v1.62.0.

The eleven results are:

| # | Result | Evidence and caveat |
| --- | --- | --- |
| 1 | Works | `metainfo.Info{PieceLength: 4 << 20}` and `BuildFromFilePath` create a v1 torrent from a directory. The test records the info hash, seeds it, and checks every piece complete. |
| 2 | Works | A second client with only the info hash obtains metadata from the one peer, then downloads and verifies every file. DHT, trackers and PEX are off. |
| 3 | Works | Three aligned 4 MiB files give one piece per file. `File.Download()` on the middle file downloads only piece 1: `BytesCompleted` is 4 MiB and pieces 0 and 2 stay incomplete. |
| 4 | Works with caveat | **The high-level `PeerConn` has no exported way to request a block.** The public lower-level `peer_protocol` package does it without a patch: a test opens a dedicated connection, performs `Handshake`, sends one `Request{Index: 1, Begin: 16 KiB, Length: 16 KiB}`, and reads the reply with `Decoder`. The returned bytes match the source, the seed's `BytesWrittenData` grows by exactly 16,384, and no other block arrives. An audit therefore needs a dedicated peer-protocol connection (or a future local wrapper); it cannot drive an existing high-level `PeerConn`. |
| 5 | Works | `PeerConnAdded` + `LocalLtepProtocolMap.AddUserProtocol` registers a custom BEP 10 extension; `PeerConnReadExtensionMessage` receives it and `WriteExtendedMessage` sends it. A 1,200-byte arbitrary payload round-trips exactly. |
| 6 | Works | `Torrent.PeerConns()` lists peers. `PeerConn.RemoteAddr` gives the IP, and `PeerConn.PeerPieces()` gives the claimed pieces: a full peer has cardinality equal to `NumPieces`, a peer with one piece does not. |
| 7 | Works with caveat | `Torrent.VerifyDataContext` rehashes all pieces. The test corrupts one byte, observes piece 0 become incomplete, and watches the client fetch exactly that piece again and repair the file. The method returns no failure list and can return just before piece state is updated, so callers inspect `PieceState` and wait; pausing downloads makes the check deterministic. |
| 8 | Works with caveat | A second index torrent reuses two same-named, same-sized segments already on disk. The old files keep their inode and mtime, and only the new 4 MiB segment is downloaded. **Reuse is inferred from path and length, not content hash**: a different file with the same path and length would be accepted until a re-verification. The index must keep one storage layout/name across versions or provide a custom path maker. |
| 9 | Works with caveat | With DHT and uTP enabled, `Client.LocalPort()` and the DHT server's UDP port are the same port. Router mapping is automatic when `NoDefaultPortForwarding` is false. The library's `portfwd.go` supports **UPnP only**, for TCP and UDP; there is no NAT-PMP or PCP code. On the maintainer's network UPnP discovered an IGD, but both `AddPortMapping` calls failed with the router's HTTP 500. A test starts the mapping path but cannot assert a mapping; external reachability was not verified. |
| 10 | Works with caveat | `DisallowDataUpload` stops seeding without touching files; `AllowDataUpload` resumes it. `Torrent.Drop` removes the torrent and keeps its files. **There is no library API that deletes a torrent's files**: the caller removes the paths it owns. |
| 11 | Works with caveat | Under `CGO_ENABLED=0`, default file storage creates `.torrent.bolt.db` in `DataDir`. It is embedded bbolt: pure Go, no server, confined to that directory. A cgo build may use the cgo-only SQLite backend and `.torrent.db` instead. `storage.NewFileOpts` with default part-files uses an in-memory completion map and `.part` names; the test sees `a.bin.part` while a piece is missing, `a.bin` after the last piece completes, and no database under the configured directory. That is the no-database route that fits decision 0002, but completion is inferred from file names and sizes. |

The tests are in `internal/swarm/spike/helpers_test.go`,
`internal/swarm/spike/bittorrent_test.go` and
`internal/swarm/spike/block_request_test.go`. Item 4 uses the public
`peer_protocol` package rather than a patch or a test-only hook.

## Alternatives considered

- **torrent v1.61.0**: rejected because it does not compile with the
  `missinggo/v2` version that `anacrolix/dht` v2.25.0 requires.
- **A patched torrent library for block requests**: not needed. The public
  `peer_protocol` package performs the exact one-block request. A patch is
  only necessary if an audit must reuse an existing high-level `PeerConn`.
- **Write Trumpet's own BitTorrent implementation**: rejected. The library
  covers the ordinary protocol and leaves only the audit connection as a
  small, well-defined use of its lower-level public API.

## Consequences

- `go.mod` now carries 86 modules, all with license notices in
  [docs/licenses/](../licenses/). 74 are linked into the CGO_ENABLED=0
  linux/amd64 binary. The licenses are MIT, MPL-2.0, Apache-2.0, BSD-3-Clause,
  BSD-2-Clause and ISC. The MPL modules are file-level copyleft.
- `cmd/trumpet` references both the DHT and torrent packages, so `make cross`
  links the libraries for every target instead of merely compiling tests.
  The anchor is temporary and goes when `internal/swarm` gets its real
  interface.
- The future audit code must own a raw peer-protocol connection for a block
  request; it must not assume that the high-level peer connection exposes one.
- Re-verification must compare `PieceState` after `VerifyDataContext`, and
  must not treat the method's nil return as proof that every piece passed.
- Index storage must preserve paths between versions, and the 30-day
  self-check must remain the content authority because the library's reuse
  check is by path and size.
- The no-embedded-database requirement from decision 0002 rules out the
  library's default bbolt completion file for Trumpet's own state unless a
  later decision allows it. The spike shows that part-file completion avoids
  it. The exact choice belongs to the `internal/store` work.
- The peer-message format used for the DHT record is still not specified.
  Item 5 proves only that an arbitrary BEP 10 payload can be carried.