# Third-party notices

These are the license texts of every Go module that `cmd/trumpet` links, kept as
AGENTS.md requires. They were copied from the module cache on 2026-12-21, after
`go mod tidy`, with:

```
go list -deps -f '{{if .Module}}{{.Module.Path}}|{{.Module.Dir}}{{end}}' ./cmd/trumpet
```

Each file is the upstream license, unchanged, under the module's path. The
versions are the ones in `go.mod`. All 28 modules are Go source; none of them
is a cgo wrapper, a helper process or a non-Go runtime. 27 are linked into the
Go 1.26 linux/amd64 binary. `github.com/minio/sha256-simd` is only used by
`go-multihash` on Go versions before 1.21, so the Go 1.26 build does not link
it; its notice is kept because `go.mod` still carries it.

| Module | Version | License | Notice |
| --- | --- | --- | --- |
| github.com/anacrolix/chansync | v0.8.0 | MIT | [LICENSE](github.com/anacrolix/chansync/LICENSE) |
| github.com/anacrolix/dht/v2 | v2.25.0 | MPL-2.0 | [LICENSE](github.com/anacrolix/dht/v2/LICENSE) |
| github.com/anacrolix/envpprof | v1.6.0 | MIT | [LICENSE](github.com/anacrolix/envpprof/LICENSE) |
| github.com/anacrolix/generics | v0.2.0 | MPL-2.0 | [LICENSE](github.com/anacrolix/generics/LICENSE) |
| github.com/anacrolix/log | v0.17.1-0.20251118025802-918f1157b7bb | MPL-2.0 | [LICENSE](github.com/anacrolix/log/LICENSE) |
| github.com/anacrolix/missinggo | v1.3.0 | MIT | [LICENSE](github.com/anacrolix/missinggo/LICENSE) |
| github.com/anacrolix/missinggo/perf | v1.0.0 | MIT | [LICENSE](github.com/anacrolix/missinggo/perf/LICENSE) |
| github.com/anacrolix/missinggo/v2 | v2.11.0 | MIT | [LICENSE](github.com/anacrolix/missinggo/v2/LICENSE) |
| github.com/anacrolix/sync | v0.6.0 | MPL-2.0 | [LICENCE](github.com/anacrolix/sync/LICENCE) |
| github.com/anacrolix/torrent | v1.61.0 | MPL-2.0 | [LICENSE](github.com/anacrolix/torrent/LICENSE) |
| github.com/benbjohnson/immutable | v0.4.3 | MIT | [LICENSE](github.com/benbjohnson/immutable/LICENSE) |
| github.com/edsrzf/mmap-go | v1.1.0 | BSD-3-Clause | [LICENSE](github.com/edsrzf/mmap-go/LICENSE) |
| github.com/felixge/fgprof | v0.9.5 | MIT | [LICENSE.txt](github.com/felixge/fgprof/LICENSE.txt) |
| github.com/google/pprof | v0.0.0-20240227163752-401108e1b7e7 | Apache-2.0 | [LICENSE](github.com/google/pprof/LICENSE) |
| github.com/huandu/xstrings | v1.3.2 | MIT | [LICENSE](github.com/huandu/xstrings/LICENSE) |
| github.com/klauspost/cpuid/v2 | v2.2.3 | MIT | [LICENSE](github.com/klauspost/cpuid/v2/LICENSE) |
| github.com/minio/sha256-simd | v1.0.0 | Apache-2.0 | [LICENSE](github.com/minio/sha256-simd/LICENSE) |
| github.com/mr-tron/base58 | v1.2.0 | MIT | [LICENSE](github.com/mr-tron/base58/LICENSE) |
| github.com/multiformats/go-multihash | v0.2.3 | MIT | [LICENSE](github.com/multiformats/go-multihash/LICENSE) |
| github.com/multiformats/go-varint | v0.0.6 | MIT | [LICENSE](github.com/multiformats/go-varint/LICENSE) |
| github.com/rs/dnscache | v0.0.0-20230804202142-fc85eb664529 | MIT | [LICENSE](github.com/rs/dnscache/LICENSE) |
| github.com/spaolacci/murmur3 | v1.1.0 | BSD-3-Clause | [LICENSE](github.com/spaolacci/murmur3/LICENSE) |
| golang.org/x/crypto | v0.44.0 | BSD-3-Clause | [LICENSE](golang.org/x/crypto/LICENSE) |
| golang.org/x/exp | v0.0.0-20251113190631-e25ba8c21ef6 | BSD-3-Clause | [LICENSE](golang.org/x/exp/LICENSE) |
| golang.org/x/sync | v0.18.0 | BSD-3-Clause | [LICENSE](golang.org/x/sync/LICENSE) |
| golang.org/x/sys | v0.48.0 | BSD-3-Clause | [LICENSE](golang.org/x/sys/LICENSE) |
| golang.org/x/time | v0.16.0 | BSD-3-Clause | [LICENSE](golang.org/x/time/LICENSE) |
| lukechampine.com/blake3 | v1.1.6 | MIT | [LICENSE](lukechampine.com/blake3/LICENSE) |

The MPL-2.0 modules are file-level copyleft: their own source files stay under
the MPL, and the notices above name the exact upstream version. The rest are
permissive licenses that require the copyright and permission notice to travel
with binary copies; this directory is that notice.