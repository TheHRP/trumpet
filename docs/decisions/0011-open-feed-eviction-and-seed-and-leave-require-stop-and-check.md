---
title: "Open-feed eviction and seed-and-leave require stop-and-check"
status: accepted
date: 2026-12-23
areas: ["open feeds", "eviction", "audits", "seed and leave", "holder counts"]
---

# Open-feed eviction and seed-and-leave require stop-and-check

## Context

An open-feed client could evict a dataset when five other holders passed its audits in the last seven days. A pass remained fresh even after the audited holder stopped serving or erased its copy. Several holders of one dataset could therefore all pass each other's eviction checks and then evict it, each still counting the others.

TOOT-114 added a repeatable model in `internal/audit/open_feed_model_test.go`. It uses the real `MayEvict` gate for each client and tracks audits, serving, the seven-day window, per-client eviction credit and allowance, replacement verification, and seed-and-leave.

With 6, 7, 12 and 30 holders, both the ordinary-allowance and large-batch cases reached **zero copies**. The evictions could be simultaneous or sequential within the audit window. The model also showed that seed-and-leave could report five verified holders after those volunteers had evicted, or let the archive leave before the five volunteers evicted using their still-fresh audits of the archive.

## Decision

Open-feed eviction and seed-and-leave both use **stop-and-check**:

1. Stop serving the dataset, including all audit answers, but keep its bytes.
2. Audit the others again. Only audits started after the stop count for this check, and the seven-day freshness limit still applies. The priority target is six groups; five post-stop passes are required.
3. If at least five distinct public network groups pass, the client may erase the victim, or the archive may report that dataset safe to leave. A client must not resume serving between a passing check and the erasure.
4. If fewer pass, resume serving at once. Wait a random 1 to 7 days before another stop-and-check for that dataset.

For eviction, the replacement is already downloaded and verified first, and the allowance and victim order are rechecked after the post-stop audits. A multi-victim batch checks each victim immediately before its removal; the first failed check stops the batch, and earlier evictions are not undone.

For seed-and-leave, the archive performs this check for every dataset in one leaving attempt. It keeps passed datasets stopped during that attempt. Only post-stop passes count, and each must still be younger than seven days when the archive leaves. If an attempt runs long enough that a pass would reach seven days, the archive re-audits that dataset while it is still stopped; a failed refresh fails the attempt. If any dataset has fewer than five post-stop verified holders, the archive resumes every dataset and retries the whole attempt after the random wait; a resumed dataset needs a new check. Only when every dataset passes in the same attempt with fresh post-stop audits may it leave them stopped and report that it is safe to go.

The two changes are inseparable. The model leaves zero serving copies when only the report changes, and four when only eviction changes. With both, the eviction model leaves at least five copies for every tested population, and seed-and-leave leaves five when the archive starts with five volunteers.

## Cost

Each eviction attempt adds one post-stop audit round. Five passes are required; with a sixth group available, up to six may answer so one can fail. That is normally **5-6 block audits, 80-96 KiB of block payload**, plus handshake, bitfield, request and connection overhead. An answered audit has up to 60 seconds of existing timeout budget. A no-answer peer has one retry after 60 seconds, so a fully serial 12-peer round is bounded at about 36 minutes by the existing timeouts. A failed check resumes service and delays that eviction by 1-7 days.

Seed-and-leave pays the same per dataset before the archive can leave: normally 80-96 KiB of block payload per dataset, plus overhead, with the same retry wait when a dataset has fewer than five serving holders. Attempts that last longer than seven days also refresh each dataset's passes before they expire.

## Alternatives

- **Keep seven-day audits without a post-stop check.** Rejected: the model reaches zero copies.
- **Change only eviction or only seed-and-leave.** Rejected: the mixed models leave zero or four serving copies.
- **Use a central coordinator or a cross-client eviction lock.** Rejected: the design has no server or coordinator. Stop-and-check uses only the client's own audits, as AGENTS.md rule 6 requires.

## Consequences

- Eviction and seed-and-leave gain a final check that old ledger entries cannot satisfy. The pure `MayEvict` gate is unchanged; its caller must supply the count from the current post-stop audit round.
- A failed check can delay eviction by up to seven days. The replacement remains staged, so it also blocks a further eviction replacement, as the existing refused-pair rule says, until it is given up.
- A staged replacement that is given up is erased without a stop-and-check, also when it is complete. The maintainer decided this in TOOT-149; ARCHITECTURE.md question 10 gives the rule and its cost.
- The archive may take longer to leave, especially with many datasets. It stays online until every dataset passes; it must not go offline on stale ledger entries.
- TOOT-60 implements the eviction order and TOOT-61 implements the seed-and-leave report.