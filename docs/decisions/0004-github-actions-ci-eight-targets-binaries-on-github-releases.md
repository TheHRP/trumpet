---
title: "GitHub Actions CI, eight targets, binaries on GitHub Releases"
status: accepted
date: 2026-12-21
areas: ["CI","deployment","targets"]
---

# GitHub Actions CI, eight targets, binaries on GitHub Releases

## Context

The repository is on GitHub. ARCHITECTURE.md named Linux amd64, arm64 and armv7 but gave no architecture for macOS, Windows and FreeBSD. Volunteers fetch a release from GitHub when they choose; the binary never updates itself.

## Decision

GitHub Actions runs make check on every pull request and on pushes to main: gofmt, go vet, go test, build, and a cross-compile of every target. Targets: linux/amd64, linux/arm64, linux/arm (GOARM=7), darwin/amd64, darwin/arm64, windows/amd64, windows/arm64, freebsd/amd64. Releases are binaries attached to GitHub Releases, built by hand for now.

## Alternatives considered

A tag-triggered release workflow now: wider than the bootstrap, and how a volunteer verifies a release is still an open question in ARCHITECTURE.md.

## Consequences

A change is not done until all eight targets compile. Release automation and release verification need their own ticket.
