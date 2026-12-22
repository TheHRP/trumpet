---
title: "BEP 44 root item for bootstrap from a feed address"
status: accepted
date: 2026-12-22
areas: ["bootstrap", "DHT", "BEP 44", "root statement", "feed address"]
---

# BEP 44 root item for bootstrap from a feed address

## Context

The feed address carries the root statement's SHA-256 Statement ID and a feed
key hint. The approved TOOT-19/TOOT-35 construction used the hint to fetch the
DHT record, then fetched the index torrent and read `root.txt` from it. That
works, but it leaves bootstrap unable to name the current feed key until a
BitTorrent index download has completed.

TOOT-46 needs the first network step to return the verified root statement,
the key statements that can be found, and the resolved key set. The approved
construction has no root object that a client holding only address text can
fetch. The root statement is unsigned, so any DHT transport key is only a
locator: the address hash is the proof.

An immutable BEP 44 item cannot be looked up from the address as it stands.
Its target is SHA-1 of the bencoded value, and the address carries SHA-256 of
the root file, not a value from which that target can be derived.

## Decision

Publish the root statement as a BEP 44 mutable **root item**:

- key: the feed key hint from the address;
- salt: `"trumpet-root-v1\x00" || root`, 48 bytes, where `root` is the raw
  32-byte root Statement ID;
- transport sequence: 1, because a feed has exactly one root;
- value: one bencoded byte string holding the exact root statement file, at
  most 996 bytes so the bencoded value stays within BEP 44's 1000 bytes.

The client fetches that item, checks the hint key, salt and BEP 44 signature,
and accepts the root only when SHA-256 of the exact file equals the address's
root hash. A different valid root at the same target is a possible attack, not
a miss: it is reported and is never retried with relaxed checks. A missing
root item after three lookups is "feed not found in the DHT yet".

The client then looks up key-statement items under the root's operator key
(`new-feed-key`) and each trustee key (`new-trustee` and
`new-operator-key`), merges statements held from an earlier run or an index,
and resolves the current key set. Only then does it fetch the DHT record
under the current feed key and the index. The index still carries
`root.txt`, and its root and policy checks remain mandatory; the root item
only makes the first step possible.

## Alternatives considered

- **Keep record then index bootstrap.** It works, but cannot deliver the
  root and key set without downloading an index first, and it leaves the
  ticket's first network step without a root source.
- **Immutable root item with a target in the address.** This was TOOT-19's
  option (a). It needs a different address payload and a second lookup; the
  current address format does not carry that target.
- **Embed the root statement in the address.** Much longer text and still no
  current feed key.
- **Derive an immutable target from the root hash.** Not possible: a SHA-256
  root hash does not determine SHA-1 of the bencoded value.

## Consequences

A feed now has one small root item in addition to its record and
key-statement items. The archive and followers re-put it about hourly while
they hold it, exactly as they re-put a record, using only the complete signed
item. It expires if nobody re-puts it, so a client with no cached root waits
and retries, or imports an out-of-band index.

The feed key hint is now a root-item locator. It need not be the current feed
key: the resolved key history decides which feed key signs the record and
index. A stale hint therefore works only while its root item is still
available, and reissuing the address with the current hint remains the
recovery path. A wrong or malicious hint can deny service or serve another
root, but it cannot make the client accept a root that does not hash to the
address.

ARCHITECTURE.md's bootstrap, lookup, republishing and starting-value sections
carry the exact format. TOOT-19's bootstrap question and TOOT-35's root-item
answer are superseded by this note.