---
title: "Composite ML-DSA-65 and Ed25519 signatures"
status: accepted
date: 2026-12-31
areas: ["signatures","keys","statements","index","DHT","BEP 44","feed address"]
---

# Composite ML-DSA-65 and Ed25519 signatures

This is the TOOT-159 decision. The maintainer accepted it on 2026-12-31. [ARCHITECTURE.md](../../ARCHITECTURE.md#post-quantum-signatures-not-built) has the exact formats. This note records the choice.

## Context

On 2026-12-30 NIST deprecated Ed25519. Signing with it is disallowed after 2027-12-31, except as one component of a dual signature with another component that is approved. Every authority in Trumpet rests on Ed25519 today, and nothing has been released, so the formats can still change without stranding a feed.

BEP 44 allows only Ed25519, and at most 1,000 bytes in a value. An ML-DSA signature is larger than that.

## Decision

1. Every feed, operator and trustee key is a composite key: ML-DSA-65 and Ed25519, joined as RFC 10073 defines `id-MLDSA65-Ed25519-SHA512`. Both halves must verify.
2. Formats name a key by a SHA-256 hash. The public keys travel in the index.
3. Index entries are signed in runs: one signature for a row of entries by the same signers. Each operator entry is a run of its own.
4. BEP 44 items are signed by a separate Ed25519 locator key, which authorizes nothing. Signatures that do not fit an item travel in immutable items.
5. The feed key signs an index-version statement, so a follower downloads nothing on the word of an Ed25519 signature.
6. The algorithm belongs to the version of a key's public key file. A feed can later replace the keys it uses one by one, without a fork. The keys in the root statement stay what they are: a new client trusts them for the start of the history, so if their algorithm is broken, only a fork helps new clients.
7. Version 1 of the formats changes in place, for the last time.
8. A wait does not end while enough DHT slots are unusable to hide a veto or a freeze (option B). Until now such slots counted as empty.

## Alternatives

- **ML-DSA-44 or ML-DSA-87.** 44 saves four of 17 DHT carriers for a freeze by three trustees and has less margin. 87 has no standard combination with Ed25519.
- **SLH-DSA for the offline keys.** The most cautious algorithm. It is not in Go's standard library, and a freeze by three trustees would need 39 or more DHT carriers instead of 17. It can be added later, one key at a time.
- **ML-DSA alone.** Saves 2% of each signature and leaves everything on one young algorithm.
- **A signature on every entry.** 566 MB for 100,000 entries, above the 512 MiB limit.
- **A signature on the head only.** An online key would then vouch for operator deletes, and freezes and co-signed deletes would lose their footing.
- **The Ed25519 half as the locator.** RFC 10073 forbids using a component key alone as well.
- **Keep Ed25519 and change after the release.** Every feed would then need a fork and a new address.

## Consequences

- The first release waits for TOOT-160 to TOOT-167.
- Go 1.27 becomes the floor ([decision 0014](0014-go-1-27-for-crypto-mldsa.md)). No dependency is added.
- An index with large publishes gets smaller and faster to check. One with many small publishes grows, and reaches the 512 MiB limit at about 720,000 entries in runs of 10.
- The BEP 44 envelope stays signed by Ed25519 alone. NIST's rule disallows that after 2027 and BEP 44 allows nothing else. Nothing that carries authority depends on it.
- A feed without a freeze makes about 41 DHT puts an hour instead of 3. 22 of them give a new client the root's public keys, so it can check every signature from the start.
- People exchange public key files of 3,341 bytes and compare names of 52 characters.
- If Ed25519 falls, nothing can be forged, but the DHT can be blocked, and a new client can be shown an old real state of the feed. If ML-DSA-65 falls, nothing changes until Ed25519 falls too.
- Checking a signature by hand needs OpenSSL 3.5 or later. Restoring the data still needs no signature check.
