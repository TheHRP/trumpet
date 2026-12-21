# Third-party notices

These are the license texts of the 86 modules in `go.mod`, kept as AGENTS.md
requires. They were copied from the module cache on 2026-12-21, after
`go mod tidy`. The `go-llsqlite/adapter` module zip contains no license file,
so its upstream repository's MPL-2.0 `LICENSE` is kept here.

74 of the 86 modules are linked into the `CGO_ENABLED=0` linux/amd64 binary.
The rest are build or test dependencies for other configurations; their
notices are kept because `go.mod` carries them. The linked set is the output
of:

```
CGO_ENABLED=0 go list -deps -f '{{if .Module}}{{.Module.Path}}|{{.Module.Version}}{{end}}' ./cmd/trumpet
```

Each file is the upstream license, unchanged, under the module's path. The
versions are the ones in `go.mod`. The 74 modules linked by the
`CGO_ENABLED=0` binary are pure Go and need no cgo, helper process or non-Go
runtime. The cgo-only SQLite storage backend is in `go.mod` for other build
configurations but is not linked by this build, which uses the pure-Go bbolt
completion store instead.

| Module | Version | License | Notice |
| --- | --- | --- | --- |
| github.com/RoaringBitmap/roaring/v2 | v2.16.0 | BSD-3-Clause | [LICENSE](github.com/RoaringBitmap/roaring/v2/LICENSE) [LICENSE-2.0.txt](github.com/RoaringBitmap/roaring/v2/LICENSE-2.0.txt) |
| github.com/anacrolix/btree | v0.1.1 | Apache-2.0 | [LICENSE](github.com/anacrolix/btree/LICENSE) |
| github.com/anacrolix/chansync | v0.8.0 | MIT | [LICENSE](github.com/anacrolix/chansync/LICENSE) |
| github.com/anacrolix/dht/v2 | v2.25.0 | MPL-2.0 | [LICENSE](github.com/anacrolix/dht/v2/LICENSE) |
| github.com/anacrolix/envpprof | v1.6.0 | MIT | [LICENSE](github.com/anacrolix/envpprof/LICENSE) |
| github.com/anacrolix/generics | v0.2.0 | MPL-2.0 | [LICENSE](github.com/anacrolix/generics/LICENSE) |
| github.com/anacrolix/go-libutp | v1.5.2-0.20260908013213-836dd42cdde6 | MIT | [LICENSE](github.com/anacrolix/go-libutp/LICENSE) |
| github.com/anacrolix/go-utp | v0.0.0-20260908033909-9f1664acf866 | MIT | [LICENSE](github.com/anacrolix/go-utp/LICENSE) |
| github.com/anacrolix/log | v0.17.1-0.20251118025802-918f1157b7bb | MPL-2.0 | [LICENSE](github.com/anacrolix/log/LICENSE) |
| github.com/anacrolix/missinggo | v1.3.0 | MIT | [LICENSE](github.com/anacrolix/missinggo/LICENSE) |
| github.com/anacrolix/missinggo/perf | v1.0.0 | MIT | [LICENSE](github.com/anacrolix/missinggo/perf/LICENSE) |
| github.com/anacrolix/missinggo/v2 | v2.11.0 | MIT | [LICENSE](github.com/anacrolix/missinggo/v2/LICENSE) |
| github.com/anacrolix/mmsg | v1.0.1 | MPL-2.0 | [LICENSE](github.com/anacrolix/mmsg/LICENSE) |
| github.com/anacrolix/multiless | v0.4.0 | MPL-2.0 | [LICENCE](github.com/anacrolix/multiless/LICENCE) |
| github.com/anacrolix/sync | v0.6.0 | MPL-2.0 | [LICENCE](github.com/anacrolix/sync/LICENCE) |
| github.com/anacrolix/torrent | v1.62.0 | MPL-2.0 | [LICENSE](github.com/anacrolix/torrent/LICENSE) |
| github.com/anacrolix/upnp | v0.1.4 | MPL-2.0 | [LICENCE](github.com/anacrolix/upnp/LICENCE) |
| github.com/bahlo/generic-list-go | v0.2.0 | BSD-3-Clause | [LICENSE](github.com/bahlo/generic-list-go/LICENSE) |
| github.com/benbjohnson/immutable | v0.4.3 | MIT | [LICENSE](github.com/benbjohnson/immutable/LICENSE) |
| github.com/bits-and-blooms/bitset | v1.24.2 | BSD-3-Clause | [LICENSE](github.com/bits-and-blooms/bitset/LICENSE) |
| github.com/bradfitz/iter | v0.0.0-20191230175014-e8f45d346db8 | BSD-3-Clause | [LICENSE](github.com/bradfitz/iter/LICENSE) |
| github.com/cespare/xxhash | v1.1.0 | MIT | [LICENSE.txt](github.com/cespare/xxhash/LICENSE.txt) |
| github.com/cespare/xxhash/v2 | v2.3.0 | MIT | [LICENSE.txt](github.com/cespare/xxhash/v2/LICENSE.txt) |
| github.com/coder/websocket | v1.8.15 | ISC | [LICENSE.txt](github.com/coder/websocket/LICENSE.txt) |
| github.com/davecgh/go-spew | v1.1.1 | ISC | [LICENSE](github.com/davecgh/go-spew/LICENSE) |
| github.com/dustin/go-humanize | v1.0.0 | MIT | [LICENSE](github.com/dustin/go-humanize/LICENSE) |
| github.com/edsrzf/mmap-go | v1.1.0 | BSD-3-Clause | [LICENSE](github.com/edsrzf/mmap-go/LICENSE) |
| github.com/felixge/fgprof | v0.9.5 | MIT | [LICENSE.txt](github.com/felixge/fgprof/LICENSE.txt) |
| github.com/go-llsqlite/adapter | v0.0.0-20230927005056-7f5ce7f0c916 | MPL-2.0 | [LICENSE](github.com/go-llsqlite/adapter/LICENSE) |
| github.com/go-llsqlite/crawshaw | v0.5.6-0.20250312230104-194977a03421 | ISC | [LICENSE](github.com/go-llsqlite/crawshaw/LICENSE) |
| github.com/go-logr/logr | v1.4.4 | Apache-2.0 | [LICENSE](github.com/go-logr/logr/LICENSE) |
| github.com/go-logr/stdr | v1.2.2 | Apache-2.0 | [LICENSE](github.com/go-logr/stdr/LICENSE) |
| github.com/google/btree | v1.1.2 | Apache-2.0 | [LICENSE](github.com/google/btree/LICENSE) |
| github.com/google/go-cmp | v0.7.0 | BSD-3-Clause | [LICENSE](github.com/google/go-cmp/LICENSE) |
| github.com/google/pprof | v0.0.0-20240227163752-401108e1b7e7 | Apache-2.0 | [LICENSE](github.com/google/pprof/LICENSE) |
| github.com/google/uuid | v1.6.0 | BSD-3-Clause | [LICENSE](github.com/google/uuid/LICENSE) |
| github.com/huandu/xstrings | v1.3.2 | MIT | [LICENSE](github.com/huandu/xstrings/LICENSE) |
| github.com/klauspost/cpuid/v2 | v2.2.3 | MIT | [LICENSE](github.com/klauspost/cpuid/v2/LICENSE) |
| github.com/mattn/go-isatty | v0.0.16 | MIT | [LICENSE](github.com/mattn/go-isatty/LICENSE) |
| github.com/minio/sha256-simd | v1.0.0 | Apache-2.0 | [LICENSE](github.com/minio/sha256-simd/LICENSE) |
| github.com/mr-tron/base58 | v1.2.0 | MIT | [LICENSE](github.com/mr-tron/base58/LICENSE) |
| github.com/mschoch/smat | v0.2.0 | Apache-2.0 | [LICENSE](github.com/mschoch/smat/LICENSE) |
| github.com/multiformats/go-multihash | v0.2.3 | MIT | [LICENSE](github.com/multiformats/go-multihash/LICENSE) |
| github.com/multiformats/go-varint | v0.0.6 | MIT | [LICENSE](github.com/multiformats/go-varint/LICENSE) |
| github.com/pion/datachannel | v1.5.9 | MIT | [LICENSE](github.com/pion/datachannel/LICENSE) |
| github.com/pion/dtls/v3 | v3.0.11 | MIT | [LICENSE](github.com/pion/dtls/v3/LICENSE) |
| github.com/pion/ice/v4 | v4.0.2 | MIT | [LICENSE](github.com/pion/ice/v4/LICENSE) |
| github.com/pion/interceptor | v0.1.40 | MIT | [LICENSE](github.com/pion/interceptor/LICENSE) |
| github.com/pion/logging | v0.2.4 | MIT | [LICENSE](github.com/pion/logging/LICENSE) |
| github.com/pion/mdns/v2 | v2.0.7 | MIT | [LICENSE](github.com/pion/mdns/v2/LICENSE) |
| github.com/pion/randutil | v0.1.0 | MIT | [LICENSE](github.com/pion/randutil/LICENSE) |
| github.com/pion/rtcp | v1.2.15 | MIT | [LICENSE](github.com/pion/rtcp/LICENSE) |
| github.com/pion/rtp | v1.8.18 | MIT | [LICENSE](github.com/pion/rtp/LICENSE) |
| github.com/pion/sctp | v1.8.33 | MIT | [LICENSE](github.com/pion/sctp/LICENSE) |
| github.com/pion/sdp/v3 | v3.0.9 | MIT | [LICENSE](github.com/pion/sdp/v3/LICENSE) |
| github.com/pion/srtp/v3 | v3.0.4 | MIT | [LICENSE](github.com/pion/srtp/v3/LICENSE) |
| github.com/pion/stun/v3 | v3.0.0 | MIT | [LICENSE](github.com/pion/stun/v3/LICENSE) |
| github.com/pion/transport/v3 | v3.0.7 | MIT | [LICENSE](github.com/pion/transport/v3/LICENSE) |
| github.com/pion/transport/v4 | v4.0.1 | MIT | [LICENSE](github.com/pion/transport/v4/LICENSE) |
| github.com/pion/turn/v4 | v4.0.0 | MIT | [LICENSE](github.com/pion/turn/v4/LICENSE) |
| github.com/pion/webrtc/v4 | v4.0.0 | MIT | [LICENSE](github.com/pion/webrtc/v4/LICENSE) |
| github.com/pkg/errors | v0.9.1 | BSD-2-Clause | [LICENSE](github.com/pkg/errors/LICENSE) |
| github.com/protolambda/ctxlock | v0.1.0 | MIT | [LICENSE](github.com/protolambda/ctxlock/LICENSE) |
| github.com/remyoudompheng/bigfft | v0.0.0-20230129092748-24d4a6f8daec | BSD-3-Clause | [LICENSE](github.com/remyoudompheng/bigfft/LICENSE) |
| github.com/rs/dnscache | v0.0.0-20230804202142-fc85eb664529 | MIT | [LICENSE](github.com/rs/dnscache/LICENSE) |
| github.com/spaolacci/murmur3 | v1.1.0 | BSD-3-Clause | [LICENSE](github.com/spaolacci/murmur3/LICENSE) |
| github.com/tidwall/btree | v1.8.1 | MIT | [LICENSE](github.com/tidwall/btree/LICENSE) |
| github.com/wlynxg/anet | v0.0.5 | BSD-3-Clause | [LICENSE](github.com/wlynxg/anet/LICENSE) |
| go.etcd.io/bbolt | v1.3.6 | MIT | [LICENSE](go.etcd.io/bbolt/LICENSE) |
| go.opentelemetry.io/auto/sdk | v1.2.1 | Apache-2.0 | [LICENSE](go.opentelemetry.io/auto/sdk/LICENSE) |
| go.opentelemetry.io/otel | v1.45.0 | BSD-3-Clause | [LICENSE](go.opentelemetry.io/otel/LICENSE) |
| go.opentelemetry.io/otel/metric | v1.45.0 | BSD-3-Clause | [LICENSE](go.opentelemetry.io/otel/metric/LICENSE) |
| go.opentelemetry.io/otel/trace | v1.45.0 | BSD-3-Clause | [LICENSE](go.opentelemetry.io/otel/trace/LICENSE) |
| golang.org/x/crypto | v0.57.0 | BSD-3-Clause | [LICENSE](golang.org/x/crypto/LICENSE) |
| golang.org/x/exp | v0.0.0-20251113190631-e25ba8c21ef6 | BSD-3-Clause | [LICENSE](golang.org/x/exp/LICENSE) |
| golang.org/x/net | v0.60.0 | BSD-3-Clause | [LICENSE](golang.org/x/net/LICENSE) |
| golang.org/x/sync | v0.23.0 | BSD-3-Clause | [LICENSE](golang.org/x/sync/LICENSE) |
| golang.org/x/sys | v0.48.0 | BSD-3-Clause | [LICENSE](golang.org/x/sys/LICENSE) |
| golang.org/x/text | v0.42.0 | BSD-3-Clause | [LICENSE](golang.org/x/text/LICENSE) |
| golang.org/x/time | v0.16.0 | BSD-3-Clause | [LICENSE](golang.org/x/time/LICENSE) |
| lukechampine.com/blake3 | v1.1.6 | MIT | [LICENSE](lukechampine.com/blake3/LICENSE) |
| modernc.org/libc | v1.22.3 | BSD-3-Clause | [LICENSE](modernc.org/libc/LICENSE) [LICENSE-GO](modernc.org/libc/LICENSE-GO) |
| modernc.org/mathutil | v1.5.0 | BSD-3-Clause | [LICENSE](modernc.org/mathutil/LICENSE) |
| modernc.org/memory | v1.5.0 | BSD-3-Clause | [LICENSE](modernc.org/memory/LICENSE) [LICENSE-GO](modernc.org/memory/LICENSE-GO) [LICENSE-MMAP-GO](modernc.org/memory/LICENSE-MMAP-GO) |
| modernc.org/sqlite | v1.21.1 | BSD-3-Clause | [LICENSE](modernc.org/sqlite/LICENSE) |
| zombiezen.com/go/sqlite | v0.13.1 | ISC | [LICENSE](zombiezen.com/go/sqlite/LICENSE) |

The licenses are MIT, MPL-2.0, Apache-2.0, BSD-3-Clause, BSD-2-Clause and ISC.
The MPL-2.0 modules are file-level copyleft: their own source files stay under
the MPL, and the notices above name the exact upstream version. The rest are
permissive licenses that require the copyright and permission notice to travel
with binary copies; this directory is that notice.