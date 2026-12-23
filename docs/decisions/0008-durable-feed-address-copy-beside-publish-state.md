---
title: "Durable feed address copy beside publish state"
status: accepted
date: 2026-12-23
areas: ["state management","persistence","publish","feed address","bootstrap"]
---

# Durable feed address copy beside publish state

## Context

A feed address carries a root Statement ID and a feed key hint. The verified
index can supply the root and the current key history, but it cannot supply the
hint that an earlier address handed out. After a key rotation, rebuilding the
address from the current feed key can therefore change the address and strand
the old root-item location.

`publish-state` was the only durable copy of that hint. Losing or damaging it
made publish rebuild the address from `--feed-key`, and TOOT-95 requires a
malformed state to behave like a lost cache. A fail-before-write rule for every
lost state would remove that required recovery behaviour.

## Decision

The archive work directory keeps a second durable, versioned text file named
`feed-address` beside `publish-state`. It contains the canonical feed address.
The exact format is in ARCHITECTURE.md under the work-directory layout and
`publish-state` format.

On a later run, publish compares the addresses in both files with the index
root. A usable `publish-state` remains the everyday source; a missing or
unparseable one falls back to `feed-address`, and a successful no-op repair
restores both. A file for another root is ignored when the other file matches.
Two files that both match the root but carry different hints are a fatal
conflict, not a choice publish makes silently.

If neither file yields an address for the existing index, a normal publish or
`publish --append` fails before writing a new index, torrent or state. The
operator restores one of the files. `publish --export-head` is read-only and
can still export the verified head without a hint. A first publish writes both.
An existing work directory without `feed-address` gains it on the next
successful publish while `publish-state` is usable.

The first publish stages its address copy in the managed temporary directory
before the index swap. Interrupted-commit recovery installs it only when a real
index with `root.txt` is present or restored, and discards it when no index
survived. This keeps a crash from leaving a new index whose hint cannot be
recovered.

## Alternatives considered

- **Fail whenever `publish-state` is missing or unreadable.** Smaller and safe,
  but it removes TOOT-95's automatic malformed-cache recovery even when the
  address could be preserved.
- **Rebuild the hint from the current feed key.** Rejected: the current feed
  key need not be the hint in an address that was already distributed, and the
  resulting new address may have no root item.
- **Put the address in the index torrent.** Rejected: the hint is not part of
  the feed's verified content, and changing index metadata for it would change
  index identity.

## Consequences

- `publish-state` remains the online-half handoff and a cache of facts that the
  verified index and signed record can rebuild. The address hint is no longer
  dependent on that one file.
- The work directory still follows decision 0002: everything durable is a file
  in the archive's own folder, with no database or config file.
- Losing both address copies blocks normal publish and append until one is
  restored. That is a deliberate fail-before-write boundary, not a reason to
  guess a hint. Read-only head export does not need the hint.
- The work-directory first-run guard treats `feed-address` as evidence of an
  existing feed, so an address file cannot be mistaken for an empty directory
  and replaced with a new feed.
