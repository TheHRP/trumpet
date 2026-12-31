---
title: "Go 1.26, pure Go, one static binary"
status: accepted
date: 2026-12-21
areas: ["language","framework","package manager","stack"]
---

# Go 1.26, pure Go, one static binary

## Context

Trumpet must be one file a volunteer downloads and runs, with no runtime, libc or helper process (ARCHITECTURE.md, "One static binary"). The BitTorrent and DHT libraries it plans to use are Go, and anacrolix/dht v2.25 already requires Go 1.26.

## Decision

Go, built with CGO_ENABLED=0. go.mod requires go 1.26; CI builds on the current stable release. Module path github.com/TheHRP/trumpet. Dependencies are Go modules, standard library first, pure Go only. No application framework. Subcommands are parsed with the standard library flag package.

## Alternatives considered

Go 1.27 as the floor: drops a release that is still supported for no gain today. cobra for the CLI: a dependency for what a switch over seven subcommands does.

## Consequences

A change that needs cgo is rejected. Raising the Go floor is a one-line change when a dependency demands it. If flag parsing grows painful, cobra can replace it without touching internal packages.

[Decision 0008](0008-brass-family-one-repository-several-static-binaries.md) lets this repository build more than one program. This note then applies to each of them: every program is one static binary. Its "no helper process" has one exception there, for the Trombone worker.

[Decision 0014](0014-go-1-27-for-crypto-mldsa.md) raises the floor to Go 1.27. TOOT-160 makes the change. Everything else in this note stays.
