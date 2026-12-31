---
title: "Go 1.27 for crypto/mldsa"
status: accepted
date: 2026-12-31
areas: ["language","framework","stack"]
---

# Go 1.27 for crypto/mldsa

This note is part of TOOT-159 and was accepted on 2026-12-31 with [decision 0013](0013-composite-ml-dsa-65-and-ed25519-signatures.md). It replaces the version in [decision 0001](0001-go-1-26-pure-go-one-static-binary.md) and nothing else there.

## Context

Decision 0013 needs ML-DSA-65. Go 1.27 has it in the standard library as `crypto/mldsa`; Go 1.26 does not. Decision 0001 kept 1.26 as the floor because 1.27 brought nothing the project needed then.

## Decision

go.mod requires Go 1.27.0. TOOT-160 makes the change. Nothing else in decision 0001 changes: pure Go, `CGO_ENABLED=0`, standard library first.

## Alternatives

- **Stay on 1.26 with a third-party ML-DSA package.** A new dependency for the most sensitive code in the program, to be removed later.
- **Copy the package into the repository.** The project would have to follow its security fixes by hand.

## Consequences

- CI already builds with the current stable release, 1.27.5 on 2026-12-31, and `main` passes there.
- A program that uses `crypto/mldsa` was built with Go 1.27.0 and cgo off for all eight targets. It was run on darwin/arm64 only.
- Go 1.27 needs macOS 13 or later.
- Someone with Go 1.26 installed gets the newer toolchain downloaded by the `go` command, unless they turned that off.
