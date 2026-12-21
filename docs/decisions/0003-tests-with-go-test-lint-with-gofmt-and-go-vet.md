---
title: "Tests with go test, lint with gofmt and go vet"
status: accepted
date: 2026-12-21
areas: ["tests","lint","formatter"]
---

# Tests with go test, lint with gofmt and go vet

## Context

Placement, scoring, eviction and timer logic are pure functions, and thirty-day timers must be testable in milliseconds. The project prefers the standard toolchain over extra tools.

## Decision

Tests use the standard testing package and run with go test ./... . The clock is injected. Unit tests touch no network; tests that use the public DHT or real swarms sit behind a build tag. Lint is gofmt (no unformatted files) plus go vet ./... . make check runs lint, test, build and the cross-compile.

## Alternatives considered

staticcheck or golangci-lint on top: more findings, one more tool to install and pin. Left out until go vet misses something that matters.

## Consequences

No test or lint dependency in go.mod. Adding staticcheck later is one line in the Makefile.
