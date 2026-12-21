# Architecture

This is the design of record for Trumpet. Nothing is built yet. Words in **bold** on first use are defined in [TERMINOLOGY.md](TERMINOLOGY.md).

Trumpet is a redesign of [Elephant](https://github.com/skorokithakis/elephant/blob/main/DESIGN.md), which solves the same problem with a central coordinator.

## Summary

An archive publishes a signed feed of datasets into the BitTorrent DHT. A volunteer runs one command naming that feed and a disk budget. Each client then decides for itself what to hold, checks other holders itself, and keeps seeding whether or not the archive still exists.

| | Elephant | Trumpet |
| --- | --- | --- |
| Who decides what a volunteer stores | The operator's server | Each client, from a hash and what it observes |
| What a client trusts | An HTTPS hostname | The keys authorized by a root statement fixed by the feed address hash |
| If the operator vanishes | Data is recoverable, but nothing is placed or repaired | Clients keep placing, repairing and seeding |
| If the server or domain is hijacked | The attacker assigns anything | No server exists to hijack |
| Operator's view of copies | Exact, from client polls | Estimated, from a crawl anyone can run |

Kept from Elephant unchanged:

- Datasets are fixed chunks of up to 10 GB, each an ordinary public torrent.
- Files are stored under their SHA-256 hash, with a manifest of original names.
- Nothing but a signed order removes data a client would otherwise keep.
- Each client re-checks its stored data about once a month.
- A stock BitTorrent client is enough to get the data back.

## Goals and non-goals

The single binary is the first goal, and every other choice gives way to it.

1. **One static binary.** Download one file and run one command. No runtime, no database, no config file, no account, no root.
2. **No operator after the first upload.** Publishing needs a key and a seed for a while. Nothing afterwards depends on a machine or domain the archive runs.
3. **Nothing to hijack.** Every instruction a client acts on is signed by a key authorized by the root statement and key history that verify back to the hash in the feed address.
4. **Rare data first, with no coordinator.** Copies spread evenly by default, and datasets with too few holders pull in more.
5. **A volunteer's disk is safe.** A signed delete waits 30 days before erasing, and eviction is slow and checked.
6. **Recovery without Trumpet.** From the index onward, a stock BitTorrent client is enough.

Non-goals:

- A web front end for end users. `retrieve` fetches files as an ordinary BitTorrent peer.
- Anonymity for volunteers.
- Erasure coding.
- Proof that a volunteer really stores the data.
- Access control or encryption. Every dataset is public.
- An exact, authoritative count of copies.

## One binary

A volunteer's whole setup is two lines, on any box with nothing installed:

```
wget <release URL>/trumpet && chmod +x trumpet
./trumpet follow <feed address> --space 200G
```

- **Static build.** Pure Go with cgo off, so the binary needs no libc and no shared libraries. Targets are Linux (amd64, arm64, armv7), macOS (amd64, arm64), Windows (amd64, arm64) and FreeBSD (amd64).
- **Everything compiled in.** BitTorrent, the DHT, signature checks and the placement logic are in the one file. There is no tracker, web server or database to install.
- **No config file.** The feed address and a disk budget are the only inputs. Defaults cover the rest, and flags override them.
- **State is a directory.** Datasets live in one folder beside a small state file and a few small durable files. The state file is a cache: delete it and the client rebuilds it by rescanning the folder. The durable files hold what no rescan can recover — the client ID, first-seen times, the local drop list and the eviction ledger — and losing one always takes the slow, safe direction. See [Data directory](#data-directory).
- **Unprivileged.** It runs as a normal user, opens one port, asks the router for a port mapping, and writes only inside its own folder. It refuses a non-empty folder it did not create.
- **No self-update.** The binary never replaces itself, so no update channel can wipe disks. Formats are versioned, clients ignore fields they don't know, and the protocol is kept small enough to freeze. Volunteers fetch a new release from GitHub when they choose.

| Command | Who runs it | What it does |
| --- | --- | --- |
| `trumpet follow <address> --space 200G` | Volunteer | Stores and seeds a share of the feed |
| `trumpet drop <dataset>` | Volunteer | Erases one dataset at once and never fetches it again |
| `trumpet publish <dir>` | Archive | Cuts a directory into datasets, appends them to the index, signs, seeds |
| `trumpet publish --append <entry file>…` | Archive | Appends offline-signed retire, delete and void entries after checking the head |
| `trumpet publish --export-head <file>` | Archive | Exports the head and targets for offline signing |
| `trumpet retrieve <feed or dataset> <path regex> <dest>` | Anyone | Fetches matching files under their original names, joining split parts |
| `trumpet survey <address>` | Anyone | Crawls the swarms and reports copies per dataset |
| `trumpet rebuild <address> <dir>` | Anyone | Restores every file to its original name |
| `trumpet keys` | Archive, trustees | Creates keys and signs statements and operator entries offline (`keys entry`) |

`follow` takes `--only` and `--skip` with collection names. A volunteer can decline a collection but cannot pick datasets by popularity, which would leave obscure data with no copies. Each followed feed has its own disk budget, so one feed cannot crowd out another.

## Data directory

Everything a volunteer's client keeps is in one data directory. This section specifies that directory, the state file, and the durable files that hold what a rescan cannot recover. The byte formats of statements, segments, DHT records and index-swarm messages belong to their own tickets.

The maintainer accepted the recommended defaults for the three cross-cutting choices: the split between the state file and durable files ("The state file is a cache"), one data directory for several feeds (question 6), and what a budget counts (question 7). The alternatives remain recorded below.

### Location and marker (questions 1 and 2)

The default data directory is `trumpet-data` in the volunteer's home directory (`$HOME`, or the platform equivalent), so it is `~/trumpet-data` on Unix. `--data-dir <path>` overrides it for every command that opens the data directory. There is no environment variable, working-directory fallback, search path or second location. A data directory in the current working directory is the alternative; it is rejected because running the same command from another folder would create a different client. A per-user OS data directory such as `~/.local/share/trumpet` or `~/Library/Application Support/Trumpet` is rejected too: it hides the folder and differs between systems. The client prints the resolved path at startup. If the home directory cannot be determined, the client asks for `--data-dir` rather than guessing.

One folder is the whole footprint. The client writes nowhere else: nothing in the home directory outside it, no OS cache or temporary directory, no config file and no helper state. To stop donating space, the volunteer stops `follow` and deletes the data directory. That removes every dataset, index, key, timer, log and preference, and there is no second copy to clean up. If the folder disappears while `follow` is running, the client stops rather than recreating it or writing a replacement.

The client creates the directory when the path does not exist or is an empty directory. It then writes the marker file, `trumpet-data-dir`, before any other file. The marker is a regular file, not a symbolic link, containing exactly these two lines and a final newline:

```
trumpet data directory
format 1
```

The exact opening rule is:

- A missing path: create the directory and the marker.
- An existing directory with no entries: create the marker.
- An existing directory with a valid marker: open it. Unknown files are left alone and are never deleted by a rescan.
- An existing directory with any entry but no valid marker: refuse, and change nothing in it, not even a temporary file. This includes a directory that holds only `lost+found`.
- A marker with a newer format, bad contents or an unreadable file: treat it as foreign and refuse. Never rewrite or delete it. A newer Trumpet may use a different layout.
- A path that is not a directory: refuse.
- A path that resolves to the filesystem root, the volunteer's home directory or the current working directory: refuse, even if it has a valid marker. A child of any of them is allowed.

The marker is deliberately trivial to restore. Its loss is still fail-closed: a non-empty data directory without it looks foreign, so the client writes nothing until the volunteer restores the two lines or moves the data aside.

### Layout (question 3)

Datasets sit directly under the data directory as `<data directory>/<dataset ID>/`, as in Elephant. A dataset ID is the 40-character lowercase hex BitTorrent v1 info hash. `<feed address>` is one path-safe component; its exact text form belongs to TOOT-19, and the store rejects an address that is not a single confined component. `<hash[0:2]>` is the first two hex characters of a file's SHA-256, and `<file hash>` is the whole hash.

**D** means durable: a rescan reuses it and cannot recreate it, and losing it changes behaviour as the table below says. **R** means rebuilt by rescan: startup rediscovers or recreates it. Public data marked R is refetched if it is missing, so losing it costs time and bandwidth, not a volunteer's instruction. The quarantine payload is D because its location is the record that it must not be seeded and is waiting for erasure.

```
<data directory>/
├── trumpet-data-dir                     D  marker
├── lock                                 R  empty file; the lock itself is kernel state
├── client-id                            D  random client ID and its creation time
├── first-seen                           D  append-only entry and key-statement times
├── drops                                D  append-only local drop list
├── drops.blocked                        D  fail-closed latch; exists only after drop-list loss
├── evictions                            D  append-only eviction ledger
├── state                                R  global state cache
├── state.tmp                            R  exists only during an atomic state write
├── control/                             R  short-lived command handoff
│   ├── <token>.request                  R  a follow or drop request
│   └── <token>.ack                      R  the running client's answer
├── torrents/                            R  shared public dataset metadata
│   └── <dataset ID>.torrent             R
├── partial/                             R  shared in-progress downloads
│   └── <dataset ID>/                    R
├── quarantine/                          R  the container; the payloads below are durable
│   └── <dataset ID>/                    D  deleted data awaiting its 30-day erasure
│       ├── manifest                     D
│       └── <hash[0:2]>/<file hash>      D
├── <dataset ID>/                        R  one complete, active dataset
│   ├── manifest                         R
│   └── <hash[0:2]>/<file hash>          R
└── feeds/                               R
    └── <feed address>/                  D  the feed has been followed; losing it forgets the feed only
        ├── state                        R  per-feed state cache
        ├── state.tmp                    R  exists only during an atomic state write
        ├── index.torrent                R  cached index metadata
        ├── index/                       R  index torrent payload
        ├── dht-record                   R  last verified DHT record
        └── key-statements/              R
            └── <statement hash>         R  verified key statements
```

The inside of `index/` is the index torrent's payload, including its root statement, segments and key statements. Its internal names are specified with those formats in TOOT-19 and TOOT-25. A dataset folder holds every file its torrent lists and no private staging files. Partial downloads never sit inside a complete dataset folder.

Deleting the state files loses nothing in the D rows. A D row is either a volunteer's instruction, a timer, or data that is deliberately not being seeded.

### The state file is a cache, beside durable facts (the contradiction)

**Decided: a cache plus durable files.** The old sentence said that the state file is only a cache, while the design also needs facts that no rescan can recover. The accepted answer is: keep the state file a cache and put those facts in small durable files beside it. This is the only option that keeps "delete the state file and rescan" true without making a restart destructive.

Alternatives considered:

- **A cache plus durable files.** The layout below. A rescan rebuilds the cache and leaves every durable fact alone.
- **One file with durable and cached sections.** Deleting it loses the client ID, timers, drop list and eviction allowance. That contradicts the recovery promise and needs a new warning not to delete it. It also makes a torn write more dangerous.
- **Everything in the cache.** Rejected. A restart could move every placement, forget a local drop, restart every quarantine from zero, and reset the 5% eviction limit.

The durable facts are:

| Fact | Where it lives | What breaks if it is lost | What the client does then |
| --- | --- | --- | --- |
| That this folder is Trumpet's | `trumpet-data-dir` | A non-empty folder looks foreign and the client refuses to write | Refuse and change nothing. The volunteer restores the two marker lines or chooses another folder; the client never re-adopts a non-empty folder by itself |
| Random client ID, and when it was created | `client-id` | Every score changes, so placement moves | Generate a new 32-byte ID from the system secure random source and warn loudly on every start for 30 days. Keep every held dataset. Until 30 days after the new ID's recorded creation, automatic eviction is disabled, so the new identity cannot cause an early erase. Signed deletes, emergency erase and local drop keep their own rules |
| First-seen time of each entry and key statement | `first-seen` | Quarantine, succession and fork-age checks lose their start times | Record a missing time as "now" when the item is next processed; for an item with a pending timer already known, record "now" when the loss is detected. Every 30-day wait restarts in full. Never use an earlier deadline from the state cache. A fork cannot prove that old history is older than the rebuild |
| Datasets the volunteer locally dropped | `drops` | A dropped dataset could be fetched again | Fail closed: create `drops.blocked`, keep seeding what is held, and download no dataset not already held. Warn on every start. No timer clears the latch |
| Whether the drop list is trustworthy | `drops.blocked` | If `drops` is still missing, the next start recreates the latch. If `drops` was restored, there is no need for it | The latch is removed only by the volunteer, after restoring `drops` or deliberately creating a valid empty list and accepting that old drops may be fetched again |
| Bytes evicted per feed in the last 7 days | `evictions` | The 5% weekly eviction limit could reset | Disable automatic eviction for 7 days and write a `blocked-until` record. Other erase paths are unaffected |
| Which datasets are in quarantine, and their bytes | `quarantine/<dataset ID>/` | If the folder is gone, the data is gone. If the reason is unavailable, the client cannot safely time the erase | Never move a quarantined dataset back to active just because state is missing. Re-read the feed indexes and the first-seen log; a lost first-seen time restarts 30 days. If no delete entry can be verified, leave it in quarantine, unseeded, with no erase timer. A later entry that lists it again restores it from disk while it is still there; after erasure it is fetched normally |
| Which feeds have history on disk | `feeds/<feed address>/` | That feed's index, key statements and quarantine reasons disappear; the client cannot rebuild them locally | Leave every shared `<dataset ID>/` folder untouched. Re-run `follow` to follow the feed again. A feed is never followed just because its folder exists, and budgets are command-line inputs that are never guessed after a restart |

Two details keep the loss rules safe:

- A first-seen time in the future relative to the client's clock counts as "now" for elapsed-time calculations. Setting the clock back cannot shorten a wait.
- The state cache may hold a deadline for display, but it never overrides a durable first-seen record. Losing a record can delay an erase, never bring one forward.

Audit evidence, verified-holder counts, holder samples, rescue epochs, DHT sequence numbers, last feed-check times and self-check progress are also unrecoverable by a rescan, but they are not durable. They live in the state cache. Losing them means re-auditing, re-fetching or re-checking, which can delay a rescue or eviction but cannot trigger an erase. Rescue epochs end when their samples are lost. An eviction-credit epoch also lives in the state cache; losing it starts the 7-day eviction block described under Placement rather than guessing an older epoch.

### State file layout (question 4)

The root `state` and each `feeds/<feed address>/state` use the same versioned text format. The first line is exactly:

```
trumpet-state 1
```

Each following line is one record: a record type, an optional key, then tab-separated `name=value` fields. IDs are lowercase hex, integers are decimal, and values contain no whitespace. `<entry hash>` and `<statement hash>` are the hashes defined by the entry and statement formats, written as lowercase hex; those byte layouts belong to TOOT-25 and TOOT-19. Blank lines are ignored. A later duplicate of a record replaces the earlier one. Writers sort records by type and key. These are the records defined now:

| File | Record | Fields | Meaning, all rebuildable |
| --- | --- | --- | --- |
| root `state` | `dataset <dataset ID>` | `bytes=<n>`, `complete=yes` or `no`, `last-check=<unix seconds>` | Presence and size of an active dataset, and when its pieces last passed a full check. `bytes` is logical file size, which is physical size while hard links are out of scope |
| per-feed `state` | `index <index info hash>` | `sequence=<n>`, `checked=<unix seconds>` | Last verified index and when it was checked |
| per-feed `state` | `record` | `sequence=<n>`, `fetched=<unix seconds>` | Last verified DHT record |
| per-feed `state` | `quarantine <dataset ID>` | `entry=<entry hash>` | Which delete entry explains a quarantined dataset for this feed; rebuilt from the index where possible |

Unknown record types and unknown fields are ignored on read and preserved verbatim when the file is rewritten. This is how audit records and later additions can arrive without a format break. A record needed for safety belongs in a durable file, not here.

A state file with an unsupported version, bad syntax or an unreadable body is treated as missing, reported, and rebuilt by rescan. It is never trusted in part. Replacing it is safe because it is only a cache.

Every write is replace-and-rename in the same directory: write `state.tmp` (or the per-feed `state.tmp`), flush it, rename it over `state`, then flush the directory. A crash leaves either the old complete file or the new complete file. Temporary files are never read as state.

The durable files also have versioned headers: `trumpet-client-id 1`, `trumpet-first-seen 1`, `trumpet-drops 1`, `trumpet-drops-blocked 1` and `trumpet-evictions 1`. A durable file with an unknown header is treated as lost under its loss rule, never as empty. `client-id` holds its header, 32 random bytes as 64 hex characters, and `created=<unix seconds>`. `first-seen` and `evictions` are append-only lines with the same tab-separated `name=value` style: `seen=<unix seconds>` with `entry=<entry hash>` or `statement=<statement hash>`, and `time=<unix seconds>` with `feed=<feed address>`, `dataset=<dataset ID>` and `bytes=<n>`. An eviction-loss record is `blocked-until=<unix seconds>`. `drops` has its header and one `dataset=<dataset ID>` line per drop. `drops.blocked` holds `created=<unix seconds>` and `reason=drops-missing`. Each append is one flushed write. A torn final line in `first-seen` is ignored; any other invalid line means that durable file is lost and its loss rule applies. A torn line in `drops` or `evictions` is treated as loss, because ignoring it could fetch a dropped dataset or permit too much eviction.

### Rescan (question 9)

A rescan never reads every piece by default. A full check of 200 GB can take hours, so it happens only when the state cache cannot vouch for a dataset or when the normal 30-day self-check is due.

On startup the client:

1. Opens and locks the data directory, then reads the durable files and applies their loss rules before any network or destructive action.
2. Reads both state files. For each root `<dataset ID>/`, it checks the expected file names and sizes from the cached torrent, without reading the file contents. If state says the dataset was complete, the files and sizes match, and the torrent metadata matches the ID, the dataset is present and may seed at once. A due 30-day piece check is scheduled in the background, as it is during normal running.
3. If the state file is missing, or its record is absent or says `complete=no`, the client marks the dataset unverified. It checks every piece in the background and does not seed that dataset or count it as a holder until the check passes. This is the slow path after state loss. It is deliberate: presence-only seeding could serve corrupt bytes, while a full check on every start would make every restart slow.
4. Refetches missing torrent metadata by dataset ID before it can check or seed that dataset. A torrent that does not match the ID is discarded. Unknown files and malformed folder names are ignored for placement but still count as disk use; they are never deleted by rescan. No dataset path may be a symbolic link or resolve outside the data directory: such a dataset is not seeded, and the client leaves it for the volunteer rather than reading, repairing or deleting through the link.
5. For `partial/<dataset ID>/`, verifies only the pieces recorded as complete before resuming. A partial dataset is never held, seeded or counted as a copy. Discarding a partial download loses bandwidth, not a dataset copy.
6. Rebuilds each per-feed state from `feeds/<feed address>/`, validating the index torrent against its info hash and refetching what is missing. For each `quarantine/<dataset ID>/`, it looks for the delete entry in the feed indexes. It never seeds a quarantined dataset and never moves one back to active unless a later entry lists it again. If the delete entry cannot be verified, the dataset stays quarantined with no erase timer.
7. Applies the normal timers only after the durable first-seen records and the quarantine reasons agree. Rescan itself erases nothing.

A dataset that fails its piece check is incomplete, not held. The client downloads the bad pieces again and seeds it only after it verifies. This is also how silent disk damage is repaired during the ordinary 30-day cycle.

### One process, the lock, and `drop` (question 5)

There is one `follow` process per data directory. It takes an exclusive operating-system lock on `lock` for its lifetime. The lock is released by the kernel when the process exits or dies; the file remaining on disk does not mean the directory is in use. The lock holder is the only process that writes dataset state or deletes files. Short-lived commands have two narrow exceptions while it runs: they may append to `drops`, and they may write transient files in `control/`.

`trumpet drop <dataset>` works in both cases:

- **No running client.** It acquires the lock, appends the dataset ID to `drops`, flushes it, then erases the active dataset, any quarantine copy and any partial download through the store's single delete function, and releases the lock. If the dataset is not held, the ID is still recorded.
- **A running `follow`.** The short-lived `drop` does not delete anything. It appends and flushes the drop list first, then writes `control/<token>.request` naming the appended offset and waits for `control/<token>.ack`. The running client notices the request (and, independently, new drop-list lines), stops seeding the dataset, erases it at once, and acknowledges the offset. Local drop is immediate by design. If the wait times out, the drop is still durable: the running client or the next startup applies it, and `drop` says so rather than reporting a false success.

The append happens before the erase in both cases. A crash can therefore leave a dropped dataset on disk, but it can never make the client fetch it again. Two concurrent drops append whole lines with one flushed append each. The dataset ID is validated as one dataset ID before any path is built; a path-like ID is refused before anything is written.

A second `follow <address> --space <budget>` while one is running uses the same handoff: it writes a request, the running client adds or updates that feed and acknowledges, and the short-lived process exits. This is how one process follows several feeds without a config file. After a restart the volunteer repeats the `follow` commands; the data directory supplies the history, not the budgets.

### More than one feed (question 6)

**Decided: one data directory for all of a volunteer's feeds**, one process, datasets shared by ID, and per-feed subfolders for index and state. The alternatives were:

- **One directory per feed.** Simple isolation, but a fork no longer finds the old feed's datasets, and two feeds holding the same dataset store it twice. That contradicts "a fork costs volunteers nothing" unless the directories share hard links, which question 8 defers.
- **One shared directory, one process per feed.** Rejected. Concurrent writers would race on placement, eviction and the shared dataset folders; the single lock exists to prevent it.
- **One shared directory, per-feed dataset copies or hard links.** Rejected for the first version for the same reasons as question 8.

Under this layout:

- The client ID, first-seen log, drop list and eviction ledger are client-wide. A local drop applies to every feed, and a fork can read the old first-seen history even if the old feed's folder is gone.
- Each feed has its own `feeds/<feed address>/` for its index, DHT record, key statements and state cache. The index is always held and seeded by every follower, outside scoring.
- A dataset listed by two feeds is stored once at `<data directory>/<dataset ID>/` and seeded in both swarms. It counts once against each feed's budget. Neither feed subsidises the other, and the sum of budgets is a conservative bound on disk use.
- A signed delete from one feed marks the dataset deleted for that feed at once. The swarm is per dataset ID, so a copy held for another feed is still seeded and counts for both. The dataset stays active while any other followed feed still lists it. It moves to `quarantine/` only when no followed feed lists it, and then seeding stops. A later entry in any of those feeds, including a fork, moves it back and verifies it before seeding. If several feeds have deletes pending, the physical erase waits for the latest applicable 30-day timer. This can only delay an erase. Emergency erase and local drop still act at once. If another feed's index cannot be read, the client waits rather than guessing that the dataset is unreferenced.
- A dataset no longer listed by a feed stays on disk until the ordinary eviction rules allow its removal; it is not free space just because an index dropped it.

### What the budget counts, and the smallest budget (question 7)

**Decided: a budget is a cap on everything the client writes for that feed**, as Elephant's allocated space is, with the reserve inside the budget.

Counted against a feed's budget:

- Its held dataset folders, whether currently listed or not, at logical file size, including catalog datasets. A shared dataset counts in full against each feed that lists it. A held dataset that no feed lists stays charged to the feed that last listed it; if that feed is no longer followed, it becomes unattributed and counts against every remaining feed until it leaves the disk.
- Its quarantined datasets, in full against every feed whose delete is pending, and its partial downloads, in full against every feed that uses them.
- Its index, torrent metadata, DHT record, key statements and per-feed state.
- A conservative full share of the client-level marker, client ID, logs, ledger and control files. They are tiny, but nothing is silently outside the volunteer's disk allowance.
- The reserve as unwritten headroom: fill may use at most `budget - reserve`. It is not an extra charge on top of the budget. TOOT-43 fixes the reserve's size.

Unattributed files found in a marked data directory count as disk use too, because the volunteer's disk is what matters. They are charged in full to every feed and are never deleted just because they are unknown.

Alternatives considered:

- **Datasets only, with metadata, index, partials and quarantine on top.** Rejected: actual disk use could exceed `--space`, which is the one number the volunteer was promised.
- **Everything above, but with the reserve on top of `--space`.** Stronger disk safety, but the client can write more than the volunteer allowed. Rejected for the same reason.
- **The accepted rule, but shared datasets split between feeds.** Rejected: one feed could make another exceed its budget by listing the same data, and a fork would change both feeds' accounting.

The smallest budget `follow` accepts is 10,000,000,000 bytes. The reserve is 10% of the budget, rounded up to a whole byte, so it is 1,000,000,000 bytes at the minimum. A smaller budget is refused. This minimum does not promise room for a largest-size dataset or for staging its replacement: fill stops at the first candidate that does not fit, and TOOT-43 owns the exact reserve and fill arithmetic. Eviction still downloads the replacement first and never erases first to make room.

Sizes are decimal: `10 GB` is 10,000,000,000 bytes, and `--space 200G` is 200,000,000,000 bytes. The 4 MiB piece size stays binary. Binary units for budgets and the size cap (`1 GiB = 2^30` bytes) were the alternative. The accepted choice is decimal, and every comparison is made in bytes.

### Hard links (question 8)

Cross-dataset hard links are out of scope for the first version. Each dataset folder is complete and independent, exactly as it is in its torrent. The client does not deduplicate files between datasets, and a rescan may assume one logical size per file.

Elephant's "Hard links" rules show why this is not free: BitTorrent pieces can span file boundaries, a piece write can touch more than one file, and writing through a shared link would corrupt another dataset. Supporting links safely needs private staging for every download, link breaking before every repair, and relinking only after verification. That is a later optimisation with its own ticket, after the independent-dataset path is proven. It must never make one dataset depend on another to be complete.

## Trust

A client trusts keys, never a hostname. The feed address is text carrying the hash of a root statement and a feed key hint. The root statement lists five trustee keys, the operator key, the feed's class and the hash of its written content policy. Only the hash is trusted; everything else is verified back to it. [Keys, statements and feed addresses](#keys-statements-and-feed-addresses) fixes the exact bytes and the bootstrap checks.

```mermaid
flowchart LR
    T["Trustee keys<br/>five parties, offline"] -- "freeze at once,<br/>replace after 30 days" --> O["Operator key<br/>the archive, offline"]
    O -- "can replace" --> F["Feed key<br/>ingest machine, online"]
    F -- "signs" --> R["DHT record<br/>sequence number and<br/>index info hash"]
    O -- "signs retire,<br/>delete, void" --> I["Index torrent<br/>append-only log"]
    R -- "points to" --> I
    I -- "lists" --> D["Datasets<br/>public torrents,<br/>up to 10 GB"]
```

| Key | Held by | Kept | Can do |
| --- | --- | --- | --- |
| Feed key | The archive's ingest machine | Online | Append datasets to the index |
| Operator key | The archive | Offline | Retire or delete datasets, void entries, replace the feed key, veto a succession |
| Trustee keys (5) | Five independent parties | Offline | Any 3 can freeze a key at once or replace the operator key after a delay. Any 4 can replace it at once |

Each trustee holds an ordinary key of their own. Nothing is split or reassembled, and replacing a trustee is one more statement signed by three.

**The feed.** The feed key publishes one small signed record in the DHT, a mutable item as defined in [BEP 44](https://www.bittorrent.org/beps/bep_0044.html). It holds a sequence number and the info hash of the current index torrent, the pattern of [BEP 46](https://bittorrent.org/beps/bep_0046.html). Clients fetch it on a timer and republish it, which needs no private key. Peers in the index swarm also pass the record to each other, so a client cut off from the DHT still hears of updates.

**Key statements.** Statements that name a new feed key, operator key or trustee are published in the DHT under each signer's key and carried inside the index torrent. They form a gapless, hash-linked key history, so a client can order replacements without trusting a host.

**Getting the address.** The hash in the feed address is the root of all trust, so it should arrive through an offline channel: a user group, a conference, someone met in person. Key statements are small files, so trustees can sign on offline machines and exchange keys on physical media alone.

**Class.** Each feed declares a class in its root statement, such as `open`. The hash in the address commits to that statement, so the class and the policy cannot be changed or hidden later. `follow` shows both, and refuses any class other than `open` unless the volunteer passes `--accept-class`. Feeds of different classes use fully separate roots: their own address, operator key and trustees.

**Succession.** If the operator is gone, three trustees sign a statement naming a new operator key. Each client starts a 30-day timer when it first sees the statement, measured on its own clock. A veto signed by the old operator key cancels it. A living operator vetoes; a dead one cannot, and the new key takes over. A client that joins mid-succession runs its own full 30 days as well. Slow is the accepted price of caution.

**A stolen feed key** can append junk datasets, which the operator key then voids. It cannot retire, delete or rewrite earlier entries.

## Keys, statements and feed addresses

This section is the TOOT-19 design proposal. The bootstrap construction below was decided by the maintainer on 2026-12-21. The other choices become settled when this proposal is approved and merged; they are written as exact rules so that the review judges the same bytes that the code tickets will implement. TOOT-25 keeps the entry and segment formats, and TOOT-72 keeps the freeze, veto, fork and compromise state tables.

The ten questions in TOOT-19 have these answers.

| Question | Answer |
| --- | --- |
| 1. Signature algorithm | Ed25519 from Go's standard library, using the 32-byte public key and 64-byte signature form that BEP 44 requires. |
| 2. Hash | SHA-256 over the exact statement body bytes. The root statement's Statement ID is the hash in the feed address. |
| 3. Encoding | Versioned text. Keys and hashes are lower-case, unpadded RFC 4648 base32; signatures use the same encoding. Statements have one signed body line and separate signature lines, so the field and signature parser can also serve TOOT-25's entries. |
| 4. Bootstrap | Decided: the address carries the root-statement hash and a feed key hint. The client finds the feed key's DHT record, fetches the index, and checks the root and key history in that index. There is no introducer server. |
| 5. First and later feed keys | Sequence 1 is a `new-feed-key` statement signed by the root operator key. A gapless, hash-linked key history orders later statements; the current feed key is the last valid one authorized by the operator key in force. |
| 6. Address text | `trumpet1-` plus 103 lower-case Crockford base32 symbols and a seven-symbol checksum: 120 characters in all. A dataset ID remains a 40-character hexadecimal info hash, so the two argument forms cannot be confused. |
| 7. Class | One to 32 ASCII characters matching `[a-z][a-z0-9-]{0,31}`. Only `open` has a defined meaning. |
| 8. Content policy | The file `policy.txt` at the root of the index torrent. Its SHA-256 is over the exact UTF-8 file bytes, with no normalization. |
| 9. Private key files | One unencrypted Ed25519 seed per file, mode 0600. There is no passphrase in the first version; this is a known limit. |
| 10. Kinds defined now | `new-feed-key` (one operator signature), `new-trustee` (exactly three current trustee signatures), and `new-operator-key` (exactly three current trustee signatures for the delayed form, or exactly four for the immediate form). |

### Common statement encoding

All statements are UTF-8 text restricted to printable ASCII and LF (`0x0a`). There is no CR, tab, trailing space or blank line, and the last line ends with LF. A file has two lines before its signatures:

```text
trumpet-root 1
trustee=... trustee=... trustee=... trustee=... trustee=... operator=... class=open policy=...
```

or:

```text
trumpet-statement 1
feed=... sequence=... previous=... kind=... ...
signature ... ...
signature ... ...
```

The first line is the magic and format version. Version 1 fixes SHA-256, Ed25519 and the encodings here; it is not a negotiation field. A reader that does not support a version rejects it rather than guessing.

The second line is the body line. Fields are `name=value`, separated by one space. A name matches `[a-z][a-z0-9-]*`. A value is one or more printable ASCII characters other than space and `=`. Known fields appear in the order given below; unknown fields may only be appended after them. Apart from the five `trustee` fields in a root statement, a name occurs at most once. Unknown fields are still part of the signed and hashed bytes, but version-1 readers give them no meaning. A new meaning that changes authorization requires a new format version.

The **Statement body** is the exact bytes from the start of the file through the LF ending the body line. A signature covers those bytes directly, with no JSON, bencode or other re-encoding and no Ed25519 pre-hash. Appending a signature therefore does not change the bytes already signed. The **Statement ID** is SHA-256 over the Statement body, written as 52 base32 characters. It is not a hash of the signature lines, so adding a signature does not change a statement's ID or the file name derived from it.

A root statement has no signatures and its body is its whole file. A key statement has one or more signature lines after its body:

```text
signature <52-character signer public key> <103-character signature>
```

Each signature is over the same Statement body. Signature lines may arrive in any order and must name distinct signer keys. A client may union valid signature lines from copies with the same Statement ID, which lets signers pass one file around offline and also lets each publish the body under its own DHT key. A file with a malformed line, a duplicate signer, or an invalid signature is malformed and is not used.

TOOT-25 must reuse this field and signature grammar for index entries: an entry has one `name=value` body line, followed by signature lines when co-signatures are needed. Its “one signed line” is therefore still one line even for an emergency erase. TOOT-25 chooses the entry fields, kinds and chain hash, not a second encoding.

Keys, Statement IDs and signatures use lower-case RFC 4648 base32 with `=` padding removed. A 32-byte key or hash is 52 characters and a 64-byte signature is 103 characters. Decoders require the exact length and zero padding bits, then re-encode and compare so there is only one text form.

### Root statement

The root statement is the file `root.txt` at the root of the index torrent. It has exactly the fields shown in this order:

```text
trumpet-root 1
trustee=<key> trustee=<key> trustee=<key> trustee=<key> trustee=<key> operator=<key> class=<class> policy=<policy hash>
```

The five trustee keys must be distinct. Their order is fixed by the bytes but has no priority. Thresholds count trustee keys, never signatures by one key repeated. The operator key is separate from the five. There is no feed key, sequence number, timestamp, signature or policy text in this file. Unknown fields follow the common rule: they have no version-1 meaning and cannot alter the key set. Adding a field with authorization meaning needs a new root format and therefore a new feed identity.

The class matches `[a-z][a-z0-9-]{0,31}` and is case-sensitive. Only `open` has meaning today. `follow` shows it and refuses any other class unless `--accept-class` is given, as described under Trust.

The root Statement ID is SHA-256 over the complete root file. It is the feed's identity and the hash part of its feed address. The root needs no signature: possessing a root file whose ID equals that hash is the proof. A different line ending, field order or spelling is a different feed.

### Key statement kinds

Every key statement starts with these fields in this order:

```text
feed=<root Statement ID> sequence=<number> previous=<Statement ID> kind=<kind>
```

`feed` prevents a trustee who serves two feeds from replaying a signature on the other feed. `sequence` is a decimal integer from 1 through 18446744073709551615, with no leading zero. `previous` is the preceding Statement ID, or the root Statement ID at sequence 1. There is no signer-supplied time: compromise timers use each client's own first-seen clock.

Inside the index, a key statement lives at `key-statements/<sequence>-<Statement ID>.txt`, with the sequence in decimal and no leading zero. The name is only a locator; the signed bytes and the chain are what count.

The version-1 kinds are:

| Kind | Kind-specific fields | Required signatures | Effect |
| --- | --- | --- | --- |
| `new-feed-key` | `feed-key=<public key> after=<entry hash>` | Exactly one, by the operator key in force before this statement | Names the feed key from this point in key history and the entry after which it signs index entries. The new key must differ from the old one. Sequence 1 uses the root Statement ID as the genesis anchor; a later anchor must be an entry in the log. |
| `new-trustee` | `trustee=<new key> replaces=<old key>` | Exactly three distinct current trustee keys | Replaces one current trustee key. `replaces` must be current; `trustee` must not equal any other remaining trustee key. The set still has five keys. |
| `new-operator-key` | `operator=<new key> activation=delayed` or `activation=immediate` | Exactly three distinct current trustee keys for `delayed`, or exactly four for `immediate` | Starts a 30-day succession with the old operator's veto in the three-signature form, or replaces the operator key at once in the four-signature form. The new key must differ from the old operator key. |

The signers are checked against the keys in force immediately before the statement, not against the keys it introduces. `activation` is in the body, so the delayed and immediate forms have different Statement IDs even when they name the same operator key and carry the same signers. TOOT-72 specifies the full timer, veto and pending-replacement state tables without changing this envelope. The example uses the immediate four-signature form so that the next statement can be signed by the new operator key.

`after` is the entry-hash anchor defined in [Index entries, the hash chain, segments and the index torrent](#index-entries-the-hash-chain-segments-and-the-index-torrent). It does not change key-history ordering: the statement is still authorized by the operator key in force immediately before it. It decides which index entries the new feed key may sign, so old-key entries at or before the anchor stay valid. The anchor was added to this version-1 kind by TOOT-25 before any implementation.

The common body and signature lines also carry later kinds. Freeze, veto and fork add their own kind-specific fields and signer rules; an emergency erase can put its operator and trustee co-signatures on the delete entry body using the same signature-line encoding. Carrying an unknown kind is not permission to guess its meaning: an unknown kind that could change key state makes the later key history unverifiable and bootstrap fails closed.

### Key history and the current feed key

The root is sequence 0 of the feed's **Key history**. Sequence 1 must be `new-feed-key`, must name the root Statement ID as `previous`, and must be signed by the operator key in the root. This is how the first feed key is named; the root itself deliberately does not name it.

Every later statement must have the next sequence number and the preceding valid statement's ID. A client verifies the complete gapless chain before it uses a current key. A statement that skips a sequence, points at another parent, names another feed, has an unauthorized signer, or has the wrong signature count is not part of the valid history.

For each valid statement, the client applies the statement to the key state produced by the statements before it. The current feed key is the key named by the last valid `new-feed-key` statement whose signer was the operator in force at that point, subject to the compromise rules defined by TOOT-72. Replaying an old feed-key statement therefore has no effect: its sequence is already occupied and it cannot extend the head of the history.

The `after` anchor is checked against the index log when key history is used to authorize entries. A statement whose anchor is missing or is before the previous statement's anchor makes the candidate's key history invalid for that index. The client rejects the candidate and keeps the held log; it does not fall back to the old key. The signature and sequence chain can be valid on its own while the index is still unusable for entry authorization.

Two different valid statements with the same sequence and parent are a fork in key history. A client must not pick one by arrival order, hash order or the greater number of signatures. Bootstrap stops because it cannot establish a unique current feed key; TOOT-72 defines how a live follower handles such a conflict. A partially signed statement is not a fork: signatures for one Statement ID may be unioned until the required count is reached.

### Publishing statements in BEP 44

A key statement is published under each signer's DHT key as a BEP 44 mutable item. The item's bencoded `v` is one byte string containing the complete statement file, including the signature lines available to that publisher. The BEP 44 signature is a transport check made by that signer's key. The signatures inside the file are the lasting, offline authorization checked again when the statement travels in the index. Neither replaces the other.

The BEP 44 sequence number is independent of the key statement's `sequence`; TOOT-35 specifies the DHT keys and salts. A statement's file bytes, not a re-encoding, are what goes into `v`.

BEP 44 allows at most 1000 bytes in bencoded `v`, not in the raw file. A statement of 100 to 996 bytes therefore has a four-byte bencode prefix (`NNN:`). Every statement intended for the DHT is limited to 996 raw bytes. The largest version-1 kind, with a 20-digit sequence, is:

| Kind and signature count | Raw statement file | Bencoded `v` |
| --- | ---: | ---: |
| `new-feed-key`, one operator signature | 476 bytes | 480 bytes |
| `new-trustee`, three trustee signatures | 811 bytes | 815 bytes |
| `new-operator-key`, four trustee signatures | 943 bytes | 947 bytes |

The 943-byte case leaves 49 raw bytes below the 996-byte transport limit. The size includes the version line, all common fields, the kind-specific fields, four signer keys and four 103-character signatures. Unknown fields count against the same limit. A file over 996 bytes can still travel in the index, but it cannot be put in BEP 44 and is not a valid version-1 DHT statement.

### Feed address text

A feed address carries two things: the 32-byte root Statement ID and a 32-byte **Feed key hint**. The hash is the feed's identity and the only trust root. The hint says where to look first; it is not trusted as a key until the checks below succeed.

The canonical form is:

```text
trumpet1-<103 payload symbols>-<7 checksum symbols>
```

`trumpet1` is the literal prefix and address version 1. The payload is the root hash followed immediately by the feed key hint, encoded together with lower-case Crockford base32 using `0123456789abcdefghjkmnpqrstvwxyz`. Sixty-four bytes become 103 symbols; decoding must yield exactly 64 bytes with zero padding bits and one canonical encoding. The checksum is:

```text
SHA-256("trumpet feed address\x00" || 0x01 || root hash || feed key hint)[0:4]
```

Those four bytes are encoded as seven Crockford base32 symbols. The checksum catches typing errors; it adds no authority and does not make a wrong hint safe. A decoder rejects a bad version, length, alphabet, padding or checksum. It may accept upper-case input by lower-casing it first, but canonical output is lower-case.

The complete address is 120 characters and matches:

```text
^trumpet1-[0-9a-hjkmnp-tv-z]{103}-[0-9a-hjkmnp-tv-z]{7}$
```

A dataset ID is the 40 lower-case hexadecimal characters of its BitTorrent v1 info hash. The prefix, length, hyphens and alphabet make the forms disjoint. `retrieve` first tries the complete feed-address grammar, then the 40-character dataset-ID grammar, and rejects anything else; it never guesses from a substring.

Two address strings with the same root hash but different hints name the same feed. A client stores and keys the followed feed by the hash, not by the whole string. The hint can be replaced without changing the feed's identity.

### Bootstrap from a feed address

The chosen construction avoids the bootstrap gap without another trusted service:

1. Parse the address and checksum. Keep the root hash as the identity and the feed key hint as an untrusted lookup hint.
2. Derive the hint key's BEP 44 target and fetch its mutable record. Verify the record's BEP 44 signature against the hint key. Read the index torrent info hash from the record.
3. Fetch that index torrent from BitTorrent peers. Read `root.txt` and require SHA-256 of its exact bytes to equal the root hash in the address. If it is missing or different, stop. Nothing from this index is trusted before this check.
4. Read the key statements in `key-statements/` and rebuild the key history from the root. Require sequence 1 and every later step to verify. Apply any due succession and compromise rules, then require the resulting current feed key to equal the hint. If it does not, reject the record even though its BEP 44 signature is valid.
5. Read `policy.txt` from the same index and check its exact bytes against the root's policy hash. Show the class and policy to the volunteer. Only then use the index entries.

A wrong or forged hint can make steps 2 to 4 fail. It cannot make a client accept a root statement that does not hash to the address. A malicious index can repeat the real root while lying about key history, but it cannot produce operator or trustee signatures it does not have.

This check establishes that the hint is current **in the key history carried by the fetched index**. It cannot compare that history with one the client was never given. A stale old key can serve an old, internally consistent history; this is one reason the address's offline channel still matters and why a current address is reissued after a key replacement.

The record can lapse if nobody re-puts it; BEP 44 permits storage nodes to expire it after two hours. Existing followers re-put the current record about once an hour, but a new client has no such history. If the lookup finds nothing, it waits and retries, asks the archive or a follower to republish the record, or obtains the index and key statements out of band and performs the same checks. There is no fallback to an unsigned host, an introducer server or a different root. An ordinary DHT bootstrap node at a memorable address may be added beside the public bootstrap nodes, but it carries no trust and is not part of this format.

The three alternatives considered for question 4 were:

| Option | Cost and reason not chosen |
| --- | --- |
| (a) Hash plus the target of the root as a BEP 44 immutable item | Needs a second DHT object and a second lookup, a longer address, and continual re-putting of both objects. If the immutable item lapses, a new client is stuck in the same way. |
| (b) Embed the whole root statement in the address | Makes a several-hundred-character address much harder to read and type. It still does not name a current feed key, so the key-history problem remains. |
| (c) Hash plus the operator public key | Uses an offline key as an online lookup service or needs delegation, and operator replacement makes the hint stale. The current feed key would still have to be found afterwards. |

The chosen hint is the feed key because that key already publishes the DHT record that points to the index. This adds one lookup and no new object.

**Known limit: a stale hint.** If the feed key is frozen and replaced, address strings already handed out still contain the old hint. Existing followers are not affected: they hold the root, follow key statements and learn the new feed key. A new volunteer using an old string may fail to find a record; in the stale-history case above it may see only the old history. New volunteers need the reissued string, which has the same hash and a new hint. This limit cannot be repaired by trusting the hint more.

### Content policy

The content policy is `policy.txt` at the root of the index torrent. TOOT-25 must preserve that path and the paths `root.txt` and `key-statements/` when it specifies the rest of the index layout. The policy file is UTF-8 without a byte-order mark. Its bytes are hashed exactly as stored: no newline conversion, Unicode normalization or trimming. The root's `policy` field is SHA-256 of those bytes.

`follow` verifies the policy before displaying it. A missing file, invalid UTF-8 or hash mismatch means the index does not satisfy its root and is rejected. The terminal display may escape control characters for safety; that is a display concern and does not alter the bytes.

### Private key files

`trumpet keys` writes one private key per file and never overwrites an existing file:

```text
trumpet-private-key 1
seed=<52 base32 characters>
public=<52 base32 characters>
```

`seed` is the 32-byte Ed25519 seed and `public` is its derived 32-byte public key, both in the common base32 encoding. The reader rejects a mismatch. On Unix-like systems the file is created with mode 0600 and the command refuses a file that is already accessible by group or others. On systems without Unix permission bits, the command says that the operating system cannot enforce that mode.

There is no passphrase, encryption, key-stretching or agent support in the first version. Anyone who reads the file can use the key. This is a known limit: protect offline keys with the machine's own encrypted storage and backups, and do not mistake mode 0600 for protection from the same user or an administrator.

### Worked test vector

This vector uses real Ed25519 keys and signatures generated with Go's standard library. **Every seed below is public test material. Never use these keys for a feed.** The seeds are `SHA-256("trumpet TOOT-19 test vector: " + role)`, so a test can regenerate them without storing private-key files.

The policy file is one 52-byte line, including its final LF:

```text
Carry public-domain and openly licensed works only.
```

Each code block below is a complete file and ends with LF. The long body and signature lines are one physical line each; do not wrap them when turning the vector into test data.

| Role | Seed (hex, test only) | Ed25519 public key (base32) |
|---|---|---|
| trustee 1 | `1317b193d1915e5a9a77c4c9b572c8cd621c56f5834d2c4a9a7eff5a4937e60e` | `fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka` |
| trustee 2 | `9f1c9adc580a096c21b5bc3f3e3f10a5d1365816d59d98a74c007e0676abece5` | `n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a` |
| trustee 3 | `13abaf718893359f3c949168ee43ddc14e78700c2833853cc0b4bbf51eef7389` | `6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa` |
| trustee 4 | `e00d9d33459b1729b18bb36a5ea65770813b0be7af5141d3b5dc17a989f9ea09` | `qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta` |
| trustee 5 | `780f30a9741af316742f9c534908bb5285b3a7a167a2a209bf71dcbeef8dce4e` | `btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq` |
| trustee 6 | `b7d7c040a390171080a77335df8dfa179f18ce08612dba9301d602742f7f9b56` | `3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq` |
| operator 1 | `a9e8dfd6b3bd3baa6e3e1aa46df0d9aae1c64e65748da57be3644985d7cb198f` | `3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q` |
| operator 2 | `9255107ce257da1d5bca1e3fd986693794ed405f8229e344e6d02544c5757f67` | `vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla` |
| feed key 1 | `de47f5ca547b7aeb646812a368e5182681673e45d19d2f5a1cea1aae9bb7879f` | `ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq` |
| feed key 2 | `c45e76f0e606a8f205e7dc471b16770a3e41db6f000bd4c80821b194b11de034` | `klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq` |

Policy bytes (52): `"Carry public-domain and openly licensed works only.\n"`
Policy SHA-256 (base32): `5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga`

Root statement ID / address hash (base32): `l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq`
Root file bytes: 453

Current-key address (feed key 2): `trumpet1-bxrk64jbz77hs0jvw7m61v2z442adrc503k8xd6rnbz7kbpqf5qn5p9gav0spj50x854smkfkvqzx3bva7jzmp0gxjz7cvrx53xcswr-tb5fxx8`

Stale-key address (same feed, feed key 1): `trumpet1-bxrk64jbz77hs0jvw7m61v2z442adrc503k8xd6rnbz7kbpqf5qqav2ayhpnvx6qk8frf6hpbyf6e81cdgc06rwbrhhc3fy4dp2k968-zzek7mr`

Address length check: current=120 stale=120

#### Root statement

```text
trumpet-root 1
trustee=fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka trustee=n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a trustee=6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa trustee=qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta trustee=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga
```

#### Sequence 1: new feed key 1

Statement ID: `lnj3lkifows6fqksoom5p5aaeh5pwb6odzdu6o5zm4nbgcyyefjq`

File bytes: 457

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq after=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q kgrxsypbkkdjh3ri54tngsbx3ysgwfzb6ngq4ymgk5tvplpsmu5gbp6yq2zgimdnv4b5pluofxk24lvkke2dmvhjerooq5abcivwyca
```

#### Sequence 2: replace trustee 5 with trustee 6

Statement ID: `ey3qlqdtenlpxqkegfrzingxhmwtikhyrjku3fovqh4faq2s7biq`

File bytes: 792

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=2 previous=lnj3lkifows6fqksoom5p5aaeh5pwb6odzdu6o5zm4nbgcyyefjq kind=new-trustee trustee=3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq replaces=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka wb7moqmu6cbvwv3iat77iwhhumauh5txglqbjivsavooe6j6zb7rp6g3ts3b4coloan2mayo7zgzgiqt4bzq3dox2ufsjtvskcfcydq
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a lhfquwgv5fzhmv7fifkn3f54ixrbgs7hvaonzwwwmbmul65arpuuyn3oapoivprd6qanu7lnbsfz67je7twadwmoynh7r4kjwjczcaq
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa wrblpzjqana7egmfoeoxwlb5o26lb6fjkxrxet3bsu2s57pjgt6mornyqpk3jsznmypcg5omb5id7fvuvsvxextubjlkp4pao5hwybi
```

#### Sequence 3: replace operator 1 with operator 2

Statement ID: `67clrqj6s7hztksj7uxpzzlj3jvntms6t2ovqzpjpat3o5eowsfa`

File bytes: 924

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=ey3qlqdtenlpxqkegfrzingxhmwtikhyrjku3fovqh4faq2s7biq kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=immediate
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka gjdgylfsnhug5fl3uetkeewkggeerdjpbdsgksge63ztrs4ybyohuq3ceduyars46vdhlfmfozaslg5jiidm6lf76wvpwf2qhxkbkay
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a ss74xgaixps7yajjty6m7kfves4zz2affnljxskuskupiesvmoayzypsrj42t7yz7bioolaqfonhbr2ydzozmgnrceejkoqd72o56da
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa exsth4fpp5ozsw4m7ayimjmwmrnkfzhuvsin3p5wfvdhf6wnfnehgac3per7fl2xh4nncm5xanim3keinabouyyoboeagigsyud7kbq
signature qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta pa3oobyxhfipzlwlklvw3uvcmiy5g4psvaggesl2vnbx33jfimloiivjm37angrxf57owukxehfgqvapaipbjym2uspamnsqcwhzcda
```

#### Sequence 4: replace feed key 1 with feed key 2

Statement ID: `e377o6bzdqgncdidyezwotuk6bdhzrtgcrictil6ykd5zgqmctyq`

File bytes: 457

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=67clrqj6s7hztksj7uxpzzlj3jvntms6t2ovqzpjpat3o5eowsfa kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
signature vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla 3c5ijp6ghnawyujvsljt5l5hwqfgydwyt55byqvsh4p7uwmibqyrrffcjfnqhgdqaiagifeute3jgibsa4quz3yenbql7ezxiwlnkcq
```

The sequence-4 anchor is entry 6 of the index vector below. This statement-only vector does not carry an index, so the anchor is an opaque hash here; the index vector gives its meaning.

## Index and datasets

The index is an append-only log, published as a torrent that every follower seeds.

- **Segments.** The log is cut into segments. A new version appends a segment and never changes old ones, so an update is one small download. [Index entries, the hash chain, segments and the index torrent](#index-entries-the-hash-chain-segments-and-the-index-torrent) fixes the segment and index-torrent bytes.
- **Signed entries.** Each entry is signed by the key allowed to make it: add (feed key), or retire, delete and void (operator key). Each entry also carries the hash of the one before it, so one hash pins the whole history up to that point. [What the entry kinds do](#what-the-entry-kinds-do-questions-3-and-4) fixes their effect.
- **Weights.** An add entry carries the dataset's ID, name, size, collection and weight. The weight is an integer from 1 through 1,000,000. It is the archive's only steering control: a collection at weight 2 gets about twice the copies. Nothing is ever dropped automatically; when capacity is short, copies thin out by weight.
- **Self-proving.** The index torrent carries the root statement and every key statement since, so any copy of it proves its own authenticity.

### Index entries, the hash chain, segments and the index torrent

This is the TOOT-25 design proposal. It becomes settled when this pull request is approved and merged. Questions 3, 4, 9 and 10 change behaviour and need the maintainer's explicit answer on the pull request; the recommendations are written below as exact rules. Questions 1, 2, 5, 6, 7, 8 and 11 are proposals in the same review.

The eleven questions have these answers. The later subsections give the byte rules and the reasons.

| Question | Answer |
| --- | --- |
| 1. Entry bytes | An entry has one `trumpet-entry 1` magic line, one `name=value` body line and signature lines, reusing TOOT-19's grammar. The signature covers the magic line and body line, including both LFs. The entry hash is SHA-256 over those same body bytes, without signature lines. The entry number is implied by position. The first entry's `previous` is the root Statement ID: the feed identity carried by the address, not the address text with its replaceable hint. |
| 2. Time | None. Every timer uses the client's first-seen clock. |
| 3. Retire | **Recommended, needs the maintainer's answer:** a retired dataset leaves every wanted set. A held copy keeps seeding and stays charged to the budget. It can leave only by the ordinary eviction rules, with a verified replacement, 5 other verified holders and the 5% weekly allowance; by delete; or by local drop. Retire is not a fast removal path. |
| 4. Void | **Recommended, needs the maintainer's answer:** a void names its target by entry hash and may target an add, retire or delete, not another void. A voided operative add makes the dataset **voided**, which is treated as an ordinary delete with quarantine, never as an emergency erase. Voiding a retire or delete cancels it and restores the state that entry replaced; if that state was listed, seeding resumes from disk when the data is still there. |
| 5. Weight and collection | Weight is a decimal integer from 1 through 1,000,000 on each add entry. "A collection at weight 2" means the adds made for that collection carry 2; there is no separate collection-wide weight. A collection is a safe path segment of 1 to 248 printable ASCII bytes other than space, `=`, `/` and `\`, not `.` or `..`; ordinary data may not use the reserved `catalog`, which is exactly the collection of a catalog dataset. |
| 6. Segments | A segment is one publish or append batch, split at 10,000 entries. Files are `segments/000001` through `segments/999999`. The chain crosses a segment boundary exactly as it crosses an entry boundary: the first entry of the next segment names the last entry hash of the previous one. Empty segments are not written. |
| 7. Index torrent | Version 1, 16 KiB pieces, torrent name `trumpet-index-<root Statement ID>`. Files are appended in per-version blocks at the end of the file list, with a zero-filled padding file at the end of each block. The block starts and ends on a piece boundary, so adding a segment or key statement changes no earlier piece. `root.txt`, `policy.txt` and `key-statements/<sequence>-<Statement ID>.txt` keep the paths fixed by TOOT-19. |
| 8. Key positions | `new-feed-key` gains `after=<entry hash>`. The new feed key signs entries strictly after that anchor; the old key remains valid for entries up to and including it. Sequence 1 uses the root Statement ID as the genesis anchor. The anchor must be the head when the statement is first published, before any further add. |
| 9. Offline operator entries | **Recommended, needs the maintainer's answer:** `trumpet publish --export-head <file>` writes the head and targets; `trumpet keys entry retire|delete|void` signs offline; `trumpet publish --append <entry file>…` appends. If the head moved, the append is refused and nothing is written. |
| 10. A new index version | **Recommended, needs the maintainer's answer:** accept only a candidate whose entry bytes and key history extend the held ones. On a valid but divergent or truncated candidate, keep the held log, warn, and keep seeding the held index and datasets. |
| 11. Limits | A body line is at most 4096 bytes including LF; an entry has at most four signature lines; a segment has 1 to 10,000 entries. A dataset ID may be added again after it is no longer listed, but not while it is already listed. |

#### Choices that need the maintainer's answer

The four behaviour-changing choices are listed here with their options. The recommendation is the exact rule used in the rest of this section; the alternative is not the rule unless the maintainer selects it.

- **Question 3, retired data.** Option A (recommended): keep seeding, keep charging the budget, and allow removal only through the ordinary eviction gates. Option B: let retired data leave without the 5-holder and 5% checks, either at once or when space is needed. Option B is rejected because it would be a new one-signature erase path, contrary to rule 5, and because a retired dataset may still have no other holders.
- **Question 4, voided adds.** Option A (recommended): treat the operative voided add as an ordinary delete with a 30-day quarantine. Option B: treat it as retired. Option B is rejected because junk from a stolen feed key would keep seeding and could never meet the 5-holder eviction gate. Voiding a delete restores the prior state in either option.
- **Question 9, operator commands and head race.** Option A (recommended): `publish --export-head`, `keys entry`, and `publish --append`, with append refusing a moved head and writing nothing. Option B: use a separate top-level `trumpet index` command family for the same three operations; the head rule and offline keys stay the same. TOOT-39 uses the names chosen here.
- **Question 10, a valid candidate that does not extend the held log.** Option A (recommended): keep the held log, warn, and keep seeding the held index and datasets. Option B: adopt the candidate because it is internally valid. Option B is rejected because it lets a thief rewrite the history this client already verified.

#### Entry encoding: one signed line (questions 1, 2 and 11)

An entry reuses the common statement grammar from [Keys, statements and feed addresses](#keys-statements-and-feed-addresses). The file is printable ASCII with LF endings. There is no CR, tab, trailing space, blank line or final line without LF. Fields are `name=value`, separated by one space; a value has no space or `=`. Known fields appear in the order below. Unknown fields may only be appended after them, are signed and hashed like every other byte, and have no version-1 meaning. A repeated field name makes the entry invalid.

An entry has one magic line and one body line, then one or more signature lines:

```text
trumpet-entry 1
previous=<entry hash> kind=add dataset=<dataset ID> name=<torrent name> size=<bytes> collection=<collection> weight=<weight>
signature <signer public key> <signature>
```

The **entry body** is the exact bytes from the start of `trumpet-entry 1` through the LF ending the body line. It is what each signature covers and what SHA-256 hashes. The **entry hash** is that SHA-256, written as 52 lower-case, unpadded base32 characters. Signature lines are not in the entry hash, so a co-signature does not change an entry's identity. They are nevertheless part of the entry's bytes for the append-only check: once an entry is in the log, a co-signature cannot be added later. Co-signatures are therefore gathered before the entry is appended.

A signature line is exactly TOOT-19's:

```text
signature <52-character signer public key> <103-character signature>
```

An entry has at most four signature lines. Only distinct, valid signatures count as signers. A line with malformed key or signature encoding, a repeated signer key, or a bad signature is preserved in the entry bytes but does not count; it does not make the entry or the log malformed. This keeps junk from stopping the chain. Add, retire and void need exactly one valid signer. Delete needs exactly one valid operator signature, or exactly four valid signers for an emergency erase: the operator and three distinct trustees. A signer set that does not match its kind is well-formed but unauthorized and is ignored, not treated as a broken chain. An add signed by the operator, or a delete signed by the feed key, is unauthorized and has no effect.

Syntax and validity are separate. An entry with a parseable magic line and `name=value` field syntax is signature-checked even when a known field is missing, repeated, out of order, or outside its range. Such an entry is invalid, is carried and is ignored, and later entries still verify through it. An unknown kind is treated the same way. A line with bad field syntax or an unsupported magic/version is unparseable and stops verification from that point, as TOOT-27 specifies. Every entry, valid or invalid, must carry a `previous` that matches the preceding entry hash; a missing or different `previous` is a broken chain and also stops verification.

The common body fields are `previous` then `kind`. The kind-specific fields are:

| Kind | Body fields after `kind=` | Signer |
| --- | --- | --- |
| `add` | `dataset=<dataset ID> name=<torrent name> size=<bytes> collection=<collection> weight=<weight>` | The feed key in force at that position |
| `retire` | `dataset=<dataset ID>` | The operator key in force at that position |
| `delete` | `dataset=<dataset ID>` | The operator key in force; emergency erase also needs any three trustee keys in force |
| `void` | `entry=<entry hash>` | The operator key in force |

Field values have these exact forms:

- `previous` and `entry` are 52-character entry hashes. `previous` is the immediately preceding entry's hash. For the first entry of the log it is the root Statement ID, which is the hash half of the feed address. Using the root Statement ID rather than the 120-character address keeps the same log valid when only the feed key hint is reissued.
- `dataset` is the 40-character lower-case hexadecimal dataset ID.
- `name` is the dataset's torrent name: the collection, one hyphen and a six-digit sequence from `000001` through `999999`. It must equal `collection` plus that final `-NNNNNN`.
- `size` is the dataset's stored-torrent size in bytes, the sum of every file length in the torrent, including `manifest` and `wholes`. It is a decimal integer from 1 through 10,000,000,000 with no leading zero. This is the size used by the size cap, budget accounting and the `ceil(size / 4 MiB)` piece count.
- `collection` is the collection name, under the rule below. Ordinary data may not use the reserved `catalog`; only a catalog dataset may.
- `weight` is a decimal integer from 1 through 1,000,000 with no leading zero.
- `kind` is `add`, `retire`, `delete` or `void`. An unknown kind parses as "unknown kind" and is carried and ignored; it never changes state.

There is no sequence number and no signer time. The entry number is implied: entry 1 is the first entry of segment 1, and every later number is the count of entry bodies before it. A written number would be a second ordering field that could disagree with the chain and would not add a check. References use the entry hash, which already pins the entry and all history before it.

A body line is at most 4096 bytes including its LF. This leaves room for every version-1 field and for future appended fields while bounding parsers. A segment has at most 10,000 entries. A dataset ID may be added again only after its status has stopped being listed, as [What the entry kinds do](#what-the-entry-kinds-do-questions-3-and-4) defines.

#### Collection names and weight (question 5)

TOOT-30's collection name must also fit one entry field. The exact rule is:

- 1 to 248 bytes, so the torrent name is at most 255 bytes;
- every byte is printable ASCII from `!` (0x21) through `~` (0x7e), except `=` (0x3d), `/` (0x2f) and `\` (0x5c);
- not `.`, not `..`, and, for ordinary data, not the reserved name `catalog`;
- a safe path segment on the publishing system, and checked again before a reader writes it, under TOOT-30's path rules.

A catalog dataset is the one exception to the reserved-name exclusion: its collection is exactly `catalog` and its torrent name is `catalog-NNNNNN`, as TOOT-30 defines.

Space is excluded because one field cannot contain it. Non-ASCII names are excluded because version-1 statement values are printable ASCII. Publish refuses a name it cannot use in an entry; rebuild refuses one it cannot safely write. The final `-NNNNNN` of the torrent name is always the dataset sequence, so a collection may itself end in digits or hyphens.

Weight is per add entry. `publish --weight <n>` gives the same weight to every add in that run, which is what "a collection at weight 2" means in practice. It is not a separate setting that reaches backwards: existing datasets keep the weight on their add entries. A later add after a retire, delete or void may carry a different weight. A catalog's weight remains the largest weight among the datasets it covers, as TOOT-30 says. Integer weights are exact in binary64 and avoid NaN, infinity and decimal-rounding disagreements; 1,000,000 is far beyond any useful steering range. An archive that wants a collection to have relatively less weight raises the others instead of using a fraction.

#### Segments (question 6)

A segment file starts with this line and then contains one or more complete entry blocks:

```text
trumpet-segment 1
```

There is no blank line between blocks, and no empty segment. An empty log is zero segment files, not an empty file. The segment header is a format marker; the entry bodies carry the signatures and chain. The segment number is the file name's decimal number, counting from 1. Entry numbers are not written in the header.

Segment file names are `segments/000001` through `segments/999999`, six digits, so lexical order and numeric order agree. Catalog paths use the number in decimal without leading zeros, as TOOT-30 requires: segment file `segments/000001` is catalog path `1`.

A segment is cut at a publish or append batch:

- `publish <dir>` writes the run's add entries into data segments, at most 10,000 entries each, in packing order. If a run needs several, they are consecutive. It then writes the run's catalog add entries into one or more following segments, under the same limit. Every catalog segment follows every data segment of that run, so a catalog never names itself.
- `publish --append <entry file>…` writes the supplied operator entries into one segment, or several consecutive segments if there are more than 10,000, in the order given.
- A run with no entries writes no segment. A key-statement-only publish changes the index torrent but adds no segment.

The chain crosses segments without a second mechanism. The first entry of segment `n + 1` has the last entry hash of segment `n` as its `previous`. A missing, reordered or altered segment therefore breaks the same check as a missing, reordered or altered entry. Segment boundaries themselves are not entry bytes: the append-only comparison is entry for entry, so a candidate with the same entries may choose different segment boundaries. The accepted index torrent's info hash and file layout fix the boundaries used by catalog paths.

TOOT-30's catalog section is read with this cutting rule: a run can have several data segments and several following catalog segments, rather than the earlier "at most one of each". The logical paths `<segment number>/<torrent name>/manifest` and `wholes` are unchanged, and a catalog still covers exactly the ordinary add entries of the named segment.

#### The index torrent layout (question 7)

The index torrent is BitTorrent v1 only, with a piece length of 16,384 bytes (16 KiB). Dataset pieces stay 4 MiB. The smaller index piece keeps a publish update small: a version block is padded to a whole number of 16 KiB pieces, so the padding costs at most 16 KiB per version and an update needs no old piece. The piece-hash overhead is 20 bytes per 16 KiB, about 0.13% of the index.

The torrent name is:

```text
trumpet-index-<root Statement ID>
```

The root Statement ID is the 52-character base32 hash in the feed address. The name is the same for every version of one feed; the info hash, not the name, distinguishes versions. The metainfo has no tracker, creation date, comment, `created by` or other host-dependent field. Its file order is the historical append order below, not a global lexical sort.

The payload paths are:

```text
root.txt
policy.txt
segments/000001
segments/000002
...
key-statements/<sequence>-<Statement ID>.txt
...
padding/<S>-<K>
...
```

`root.txt` and `policy.txt` are the exact files TOOT-19 defines. `key-statements/` contains every key statement since the root, with the exact names TOOT-19 defines. `<sequence>` in a key statement name and `<S>` and `<K>` in a padding name are decimal without leading zeros. `S` is the number of segment files and `K` the number of key statement files after that version.

Files are appended in **version blocks**. A version is one new index torrent: one `publish`, one `publish --append`, or one publish carrying new key statements. A version block contains, in this order:

1. On the first version only, `root.txt` and `policy.txt`.
2. Every segment and key statement file new in this version, sorted by path bytes.
3. One padding file, `padding/<S>-<K>`, where `<S>` and `<K>` are the totals after this version.

The padding file is zero-filled and has length:

```text
P = 16,384
pad = P - (L mod P)                 1 <= pad <= P
L = total bytes of the other files in this version block
```

Thus `pad` is `P` when the other files already fill whole pieces; the file always exists and always has at least one byte. The block is a whole number of pieces. The torrent's file list is the concatenation of the version blocks, oldest first. A publisher must preserve every earlier block byte for byte and append the new block. It must not sort the whole list, rename an old file, or rebuild an old segment.

This is BEP 49's append-at-the-end and pad-to-a-piece-boundary construction, adapted to Trumpet's files. It gives the property the update needs:

- A version block starts at a piece boundary, because the previous block ended at one, and ends at one because of its padding file.
- Adding a segment or key statement appends a complete new block. Every earlier byte, piece hash and piece index stays unchanged. A follower downloads only the new block, including its padding. In the worked example below, each new version is exactly one 16 KiB piece.
- Adding a key statement does not touch a segment, and adding a segment does not touch a key statement, because both are new files at the end. There is no insertion before an old file.
- If a client already has the old files at their old paths, the library's path-and-length reuse from result 8 of [decision 0006](docs/decisions/0006-anacrolix-torrent-for-the-bittorrent-protocol.md) keeps them. The 16 KiB piece choice does not alter that evidence; it makes the unchanged-piece guarantee stronger because old piece indices also stay fixed.

The padding files are ordinary files, not BEP 47 pad-attribute files. Every stock client therefore downloads and verifies the same bytes without special support. They are part of the index, seeded and counted like the rest of it, and ignored by recovery. They are the price of never re-downloading an old piece: on average half a piece, 8 KiB, per version.

Readers locate files by their paths, not by position in the file list. A candidate with a different historical file order is still readable, but a publisher must use this order so followers get the reuse guarantee. The entry and key-history checks below decide whether the candidate is accepted.

#### Key statements and positions in the log (question 8)

`new-feed-key` gains one required field, after `feed-key`:

```text
feed=<root Statement ID> sequence=<n> previous=<Statement ID> kind=new-feed-key feed-key=<public key> after=<entry hash>
```

This is a coordinated amendment to TOOT-19's version-1 statement, made before any implementation. TOOT-19's table and worked vector carry it. `after` is the entry after which the new feed key signs. It is an entry hash, with the root Statement ID standing for the position before entry 1. Sequence 1 must use the root Statement ID. A later statement must name an entry that exists in the log.

For new-feed-key statements `S1` through `Sn` in key-history order, let `A1` through `An` be their anchors. `A1` is the root and the anchors must be non-decreasing in log order. The feed key named by `Si` signs entries at positions strictly after `Ai` and up to and including `A(i+1)`; the last key signs every entry after `An`. Therefore:

- Entries by the old key at or before the anchor stay valid. An add by the old key after the anchor is unauthorized and ignored.
- A statement whose anchor is missing from the log, or whose anchor is before the previous statement's anchor, makes the candidate's key history invalid for that index. The client rejects the candidate and keeps the held log and key history; it does not fall back to the old key and does not guess a position. The publisher must leave the bad statement out and produce a valid history, or the feed needs a fork.
- The current feed key for the DHT record remains the last valid `new-feed-key` in key history, as TOOT-19 says. The anchor only decides which entries a key may sign, and it is part of verifying a candidate index.

The operator procedure is the same head discipline as question 9. Export the head, sign the `new-feed-key` statement with `after` equal to that head, and carry it in the next index version before any new add entry. `publish` refuses to carry a `new-feed-key` statement whose `after` is not the head it is extending. If the head moved, the operator signs again with the new head. This prevents an accidental old anchor from stranding entries signed by the old key.

Operator and trustee replacements need the same care. TOOT-24 currently reports `new-operator-key` and `new-trustee` as "not applied yet", so this section does not change them. TOOT-72 must give their activation a log position, or explicitly keep the root operator and trustee set for entry authorization, before those statements are applied. Until then, entry authorization uses the root operator and trustee set, with the emergency-erase threshold that section defines.

#### What the entry kinds do (questions 3 and 4)

A dataset has one status in the log state: `listed`, `retired`, `deleted` or `voided`. `deleted` carries the delete entry's position and whether the delete is co-signed; `voided` carries the void entry's position.

**Retire (question 3).** The recommended rule is:

- A retired dataset is not wanted, so fill does not download it.
- A holder keeps seeding it. Retire is an archive's statement that it will not ask for new copies, not a takedown.
- The bytes stay on disk and stay charged to the budget exactly like any other held but unwanted dataset.
- It may be removed only by the ordinary eviction path: a verified replacement first, five other verified holders, and the weekly allowance. It may also be deleted or locally dropped. There is no retired-data exemption from any eviction gate. This is the boundary TOOT-54's allowance table reserves.

Retire therefore cannot become a one-signature mass erase, and it does not leave the junk from a stolen feed key seeding forever: that is what voiding an add is for.

**Delete.** An ordinary delete is the takedown path. On first seeing it, a client stops seeding the dataset, moves it to quarantine, and erases it 30 days later on that client's clock. A delete co-signed by the operator and three trustees is an emergency erase: it skips the wait and erases at the next feed read. A later delete of an already deleted dataset replaces the delete position and restarts the 30-day wait, which can only delay erasure.

**Void (question 4).** A void names its target by entry hash. Only an add, retire or delete can be a target; a void naming another void, an unknown kind or an entry that is not earlier in the log is well-formed but has no effect. Repeated voids of one target are idempotent.

- Voiding the add that currently lists a dataset makes the dataset **voided**. This is treated as an ordinary delete with quarantine: seeding stops at once, the data moves to quarantine, and the 30 days start when the client first sees the void entry. It is never an emergency erase, even if a void somehow carries trustee signatures. This is what makes a void of junk effective without adding a fast erase.
- Voiding a retire that is currently in force cancels it and restores the state the retire replaced, normally `listed`.
- Voiding a delete that is currently in force cancels it and restores the state the delete replaced. If the restored state is `listed` or `retired`, seeding resumes from disk when the data is still in quarantine, after verification; after erasure it is fetched normally if wanted.
- Voiding an entry that is not currently in force does not change the current status. It still cancels the target for any later restoration. If a later void reveals a state supplied by a voided add, the dataset is `voided` rather than listed.

A later add after the dataset has stopped being listed restores `listed`, whatever the earlier state, because a re-list is the explicit "lists the dataset again" action. If the data is still in quarantine it returns to active and seeds after verification. If it was erased, it is downloaded normally when wanted. This is the same restoration rule as a fork or a later add in Compromise and fork.

The fold rules are exact:

1. A voided add, retire or delete is cancelled for every later state calculation. Void entries themselves are never voided.
2. An add for a dataset that is already `listed` is ignored. It cannot change the weight, collection or name of a listed dataset; retire it and add it again to change weight. An add for a dataset that is `retired`, `deleted`, `voided`, or not yet known is effective and makes it `listed`. A re-add must repeat the same `name`, `size` and `collection` as the last effective add of that dataset; only `weight` may differ.
3. A retire applies only to a dataset that has a prior add. If the dataset is `listed`, it becomes `retired`. If it is already `deleted` or `voided`, the retire does not undo the takedown. If it is already `retired`, it only replaces the retire entry.
4. A delete applies only to a dataset that has a prior add and makes it `deleted`. A delete never needs to be preceded by a retire.
5. Voiding the current retire or delete restores the state before that entry, skipping cancelled entries. Voiding a non-current retire or delete leaves the current state alone. A later add overrides every earlier state.
6. An add, retire or delete naming an unknown dataset, and a void naming an unknown target, has no effect and is reported.

The resulting effects are:

| Entry or status | Wanted? | Seeding | Disk | Budget |
| --- | --- | --- | --- | --- |
| Effective add: `listed` | Yes, subject to `--only`/`--skip`, score and fit | Seeds while held; may be downloaded when wanted | Held or downloading; may be evicted only when unwanted under the ordinary rules | Counts in full while held, partial, or staged; no special exemption |
| Retire: `retired` | No | Keeps seeding while held; no new download | Kept until ordinary eviction, delete or local drop; no retired-data shortcut | Counts in full until gone |
| Ordinary delete: `deleted` | No | Stops at the next feed read | Moves to quarantine at once; erased 30 days after first-seen | Counts in full while in quarantine, then no longer |
| Emergency delete: `deleted`, co-signed | No | Stops at the next feed read | Erased at that feed read, with no 30-day wait | Counts until erased |
| Void of the operative add: `voided` | No | Stops at the next feed read | Treated as an ordinary delete: quarantine, then erasure 30 days after first-seen of the void | Counts in full while in quarantine, then no longer |
| Void of a retire | Returns to the prior state, normally `listed` | Continues, or resumes if it had stopped, when the restored state seeds | Unchanged | Unchanged |
| Void of a delete | Returns to the prior state | Resumes from disk after verification when the restored state seeds; an erased dataset is fetched normally only if wanted | Quarantine copy returns to active if still present; an erased copy does not return | Counts as the restored state requires |

A later add after `retired`, `deleted` or `voided` makes the dataset `listed` again, with the same disk and seeding behaviour as a void of a delete.

#### Signing operator entries offline (question 9)

**Recommended procedure, needing the maintainer's answer.** The operator key never reaches the ingest machine.

1. On the ingest machine, `trumpet publish --export-head <file>` reads the work directory and writes a versioned text handoff. It needs no network and no private key.
2. Carry that file to the offline machine. Sign with `trumpet keys entry retire|delete --dataset <dataset ID> --head <file> --key <operator key file> --out <entry file>`, or `trumpet keys entry void --entry <entry hash> ...`. The command prints the feed, the head, and the dataset name and ID, or the target entry's kind and dataset, before it writes. It refuses an unknown target and a key that is not the operator key named in the handoff.
3. For several entries in one batch, give `--previous <entry file>` for each entry after the first. The first uses the exported head; each later one chains from the previous output. The entries must be appended in that order.
4. Carry the entry files to the ingest machine. `trumpet publish --append <entry file>…` checks the current head, the chain, the operator signature, the target and the entry count, writes the new segment or segments and the new index torrent, and puts the DHT record unless `--no-seed` is given. It never reads the operator private key.
5. If the head moved, if a target is unknown, or if any entry is not signed by the current operator key, the append is refused and nothing is written. Export the head and sign again. This is the only safe answer to the race between an offline signature and a moving head.

Emergency-erase co-signatures follow the same head procedure: every signer signs the identical delete body before append, and the signature lines are gathered into one entry. The exact trustee command belongs to TOOT-72. Once appended, an entry's signature lines cannot be changed, because the append-only rule compares entry bytes.

The head handoff has this format, so an offline machine can show what it is signing without the ingest machine's private state:

```text
trumpet-head 1
feed=<root Statement ID> head=<entry hash or root Statement ID> entries=<n> next-segment=<n> operator=<public key>
dataset <dataset ID> <torrent name> <listed|retired|deleted|voided>
entry <position> <entry hash> <kind> <dataset ID, target entry hash, or ->
```

`head` is the root Statement ID when the log is empty. `entries` is the number of entries and `next-segment` is the next free segment number. `operator` is the operator key the ingest machine believes is current; it is a cross-check for the offline command, not authority. Dataset rows are sorted by dataset ID. Entry rows are sorted by position, which starts at 1; for add, retire and delete the last field is the dataset ID, for void it is the target entry hash, and for an unknown kind it is `-`. The handoff is not signed and grants no authority: the append checks every entry against the log and key history it actually holds.

#### Accepting a new index version (question 10)

**Recommended rule, needing the maintainer's answer.** A client accepts a candidate only after it verifies the root, policy, key history, every segment, the entry chain from the root Statement ID, and the authorization of each entry and key statement. Then it applies the append-only test:

1. The held entry bytes must be a prefix of the candidate entry bytes, entry for entry, including signature lines. A candidate may append entries; it may not alter, drop, reorder or re-sign a held entry. Segment boundaries do not matter to this comparison.
2. The held key statements must remain in the same order with the same Statement IDs, so the candidate's key history extends the held one. A candidate may append key statements. Signature lines for a held Statement ID may be unioned between the held copy and the candidate; the candidate need not carry every signature the client holds, but it must carry enough valid signatures for every statement. A different statement body at the same sequence is a key-history fork, not an extension.
3. The candidate must be a valid index in its own right. A broken chain, malformed line, unsupported version, missing required file or invalid root or policy is rejected.

A candidate can be internally valid and still fail the append-only test: a thief with an old feed key can sign a different history. On that failure the client keeps the held index, keeps seeding it and its datasets, changes no wanted status and erases nothing. It warns with the last common entry and the first differing entry, so a human can investigate or follow a deliberate fork under TOOT-72. A truncated candidate fails the same test. A candidate with the same entry bytes but a different segment grouping or historical file order is acceptable, because the entry history is intact and the DHT record's info hash commits the layout.

A new client has no held log to compare. It accepts the valid candidate identified by the verified DHT record and root, subject to the bootstrap checks and TOOT-72's fork rules. An empty log is valid: root, policy, key statements and no segment.

#### Worked test vector

This vector uses the real Ed25519 test keys from TOOT-19. The private seeds are public test material and must never be used for a feed. It reuses the same root statement and `policy.txt`; the root Statement ID is `l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq` and the policy hash is `5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga`. Each code block is a complete file and ends with LF; the long body and signature lines are one physical line each.

The index uses a two-statement key history for that root so that the root operator key remains the operator throughout:

- Sequence 1 is TOOT-19's updated sequence 1, `new-feed-key` for feed key 1 with `after` equal to the root Statement ID. Its Statement ID is `lnj3lkifows6fqksoom5p5aaeh5pwb6odzdu6o5zm4nbgcyyefjq`.
- Sequence 2 names feed key 2, signed by operator 1, with `after` equal to entry 6 below. Its Statement ID is `x3faymlykhlljxllmdrheaesufpfjbgpoikxbmkur46rchiat2da`.

The complete key statement files are:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq after=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q kgrxsypbkkdjh3ri54tngsbx3ysgwfzb6ngq4ymgk5tvplpsmu5gbp6yq2zgimdnv4b5pluofxk24lvkke2dmvhjerooq5abcivwyca
```

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=2 previous=lnj3lkifows6fqksoom5p5aaeh5pwb6odzdu6o5zm4nbgcyyefjq kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 7ipftn77gwxu6v3x2wcx3tgwxwyv4bpccoadk6zdhour47cksoyzfgeqrdulidi6n26cksft4vqt4ov4vi3ry7w3o5xfa7dv4vx3qai
```

The datasets are:

| Dataset | Dataset ID | Name | Size | Collection | Weight |
| --- | --- | --- | ---: | --- | ---: |
| A | `0000000000000000000000000000000000000001` | `demo-000001` | 1,048,576 | `demo` | 1 |
| B | `0000000000000000000000000000000000000002` | `demo-000002` | 2,097,152 | `demo` | 2 |
| C | `0000000000000000000000000000000000000003` | `demo-000003` | 4,096 | `demo` | 1 |

The nine entries are below, with their entry hashes. Entries 1 and 2 are signed by feed key 1. Entry 7 is signed by feed key 2, after the anchor at entry 6; a variant of entry 7 signed by feed key 1 is unauthorized and is ignored. Entries 3 through 6, 8 and 9 are signed by operator 1. Entry 9 is an emergency erase, co-signed by trustees 1, 2 and 3.

| Entry | Kind | Meaning | Entry hash |
| ---: | --- | --- | --- |
| 1 | add | List A | `y5bxb25w53vldhcjllitmcu7jowow4jtt2xdlxaksbdbdzqj3wnq` |
| 2 | add | List B | `ibj62x4w74ab223j55bwp3lzdbixgkp7jp2yru25nuki7o64m2ka` |
| 3 | retire | Retire A | `m6cvyvoqomgvdsrvebrrzlspotqpoozwvvuisujvayfdij6kb3la` |
| 4 | void | Cancel entry 3, restoring A | `gl2qqsx7wptxfk6fc5qd4yplg6eystspwuevhv3f77erwwz7w7ua` |
| 5 | delete | Delete B | `cijfoe7td6quant7fe4qmc3sl52zllgb523bvmlg4krtcy5bqcsa` |
| 6 | void | Cancel entry 5, restoring B | `i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q` |
| 7 | add | List C with feed key 2 | `egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq` |
| 8 | void | Cancel entry 7, making C voided | `swilgycsn7sqrj5q4rxs2mnt6htyft3amqxisjo4mhnkfzxml4da` |
| 9 | delete | Emergency-erase A | `ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa` |

`segments/000001` has 734 bytes:

```text
trumpet-segment 1
trumpet-entry 1
previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=add dataset=0000000000000000000000000000000000000001 name=demo-000001 size=1048576 collection=demo weight=1
signature ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq 5lrmr3vxkhphtlb33lajoqvbrdl6yk7wizof7ar3n2627kiylasjojks3cnmwn6ckyukuhughaqseavi7ln225wtc2kbu7ajremvgcq
trumpet-entry 1
previous=y5bxb25w53vldhcjllitmcu7jowow4jtt2xdlxaksbdbdzqj3wnq kind=add dataset=0000000000000000000000000000000000000002 name=demo-000002 size=2097152 collection=demo weight=2
signature ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq ngki75mhuvi3yhlwc3lrh5o3n5vwfxkvtukfvbgdz77wzplbl45xc2upiloe5chg7vzcrnv6k7m4zsabi7eknriutixueoikpwxnwaa
```

`segments/000002` has 1,258 bytes:

```text
trumpet-segment 1
trumpet-entry 1
previous=ibj62x4w74ab223j55bwp3lzdbixgkp7jp2yru25nuki7o64m2ka kind=retire dataset=0000000000000000000000000000000000000001
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q julzq3vqikv3gebhwamo3ud3oelqao3zai74cbkigcxag6avrpy5mj3pif4k5zseexka3sk26gk57yq6zjjvaettev4ie67ad5h7gaa
trumpet-entry 1
previous=m6cvyvoqomgvdsrvebrrzlspotqpoozwvvuisujvayfdij6kb3la kind=void entry=m6cvyvoqomgvdsrvebrrzlspotqpoozwvvuisujvayfdij6kb3la
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q qp66rmpbksrq3vyosm6uty6qd35c7tk2ne4dcywnuur3iwlqlrwdt5vbhl5b73ttbxmurwcgszkgjfhtb5ehq7bxesme2emtycioycy
trumpet-entry 1
previous=gl2qqsx7wptxfk6fc5qd4yplg6eystspwuevhv3f77erwwz7w7ua kind=delete dataset=0000000000000000000000000000000000000002
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q yf4drxzmkim56iihgwdiru7knbzgtxcceszw6fc7rb2rnx6ytn7hnt74xpqkjevcucunm6hqfv25u5syabw3bqiivdln7udzvxnkgcq
trumpet-entry 1
previous=cijfoe7td6quant7fe4qmc3sl52zllgb523bvmlg4krtcy5bqcsa kind=void entry=cijfoe7td6quant7fe4qmc3sl52zllgb523bvmlg4krtcy5bqcsa
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q ljixoipsq2jl4g6jhjvt35ahlwzo4ehlwn7cp2nhqu7fuufwqbzpz5xt34eh2boqtvsijf5d6x6i5urshrjhoksjy5qnlefqv4hzadq
```

`segments/000003` has 373 bytes:

```text
trumpet-segment 1
trumpet-entry 1
previous=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q kind=add dataset=0000000000000000000000000000000000000003 name=demo-000003 size=4096 collection=demo weight=1
signature klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq 6plmbepnrkiyf6zpsfzrukshncg5plti4htxtrhcvx22ohdtn4p4466l2hnrlb6y3hh5r2mxyycalqk64iam2gjyf5omzzi4g3mvaca
```

`segments/000004` has 1,139 bytes:

```text
trumpet-segment 1
trumpet-entry 1
previous=egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq kind=void entry=egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 7ibzowqdkgozqefy5tmyt2x5gkvnqh4kzhpmfrp2rumd4ao4gsabw2sfpvrotdsciucap4woeq3nw6lhoex6n274mmr3ladutp66ebi
trumpet-entry 1
previous=swilgycsn7sqrj5q4rxs2mnt6htyft3amqxisjo4mhnkfzxml4da kind=delete dataset=0000000000000000000000000000000000000001
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q x67knlsb7qb5qagt5agfj6egn3rlfxbaoyfzrxj63mbjepe3myn7kfnidr6asm52lp7pd2523ck7foliij6e3qcckb2bbsbxd33h4bi
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka vvwrn5r4234mwtywa2obig56theyk5affdejksi6uyqs6ugd2leoapxt76mcpkdxt7ibj776tygobb74ztqhwjlq4txjvufcoyqticy
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a k6vc2bpe5h35ppd4irpg23cpgnfi7sp7xisgm7sxzj4hfxmajqc7hfeedbhj2qus5ywwso5xw7u4p6rk7ndethtgy3e47un5jfl36ca
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa a7sjnglrozrxn7d5y4gyezk6w6dmnsv2lxe3drw4gg3kmlkcooizd4xuc3zr3xg6dwput6zu4nilj3ukcroe3npns5s23eqzxvxh6dy
```

The four index versions have these blocks. Every block is exactly one 16 KiB piece, so the complete index is 65,536 bytes in four pieces. Version 1 starts at byte 0; version 2 starts at byte 16,384; version 3 at 32,768; version 4 at 49,152. Adding a version downloads exactly one new piece and leaves every old piece alone.

| Version | Files in order (offset, length) | Padding |
| ---: | --- | --- |
| 1 | `root.txt` (0, 453), `policy.txt` (453, 52), `key-statements/1-lnj3lkifows6fqksoom5p5aaeh5pwb6odzdu6o5zm4nbgcyyefjq.txt` (505, 457), `segments/000001` (962, 734) | `padding/1-1`, 14,688 bytes |
| 2 | `segments/000002` (16,384, 1,258) | `padding/2-1`, 15,126 bytes |
| 3 | `key-statements/2-x3faymlykhlljxllmdrheaesufpfjbgpoikxbmkur46rchiat2da.txt` (32,768, 457), `segments/000003` (33,225, 373) | `padding/3-2`, 15,554 bytes |
| 4 | `segments/000004` (49,152, 1,139) | `padding/4-2`, 15,245 bytes |

At the end of the log, A is `deleted` with the co-signed flag, B is `listed` because entry 6 voided its delete, and C is `voided` because entry 8 voided its add. B's seeding resumes from disk if it was not already erased; C stops seeding and enters an ordinary 30-day quarantine. Catalog entries are deliberately omitted from this entry vector; TOOT-30's worked example covers catalog packing, and catalogs do not change the chain or status fold.

Datasets are fixed groups of files from one collection, published as ordinary public BitTorrent v1 torrents with 4 MiB pieces. A dataset has at most 10 GB and 10,000 files, is never changed, and is the unit a client holds. Its ID is its torrent's info hash. Its files are stored under their SHA-256 hashes, and a manifest maps those hashes back to original paths. The exact layout, packing rule, catalog and `publish` inputs are below. Where this section differs from Elephant, this section wins.

### Dataset layout (question 1)

Trumpet keeps Elephant's layout:

- A stored file lives at `<first two hex characters of its SHA-256>/<full SHA-256>`, with lower-case hex. The original name never appears in a torrent path.
- A file named `manifest` at the torrent root maps hashes to original paths, relative to the **collection root**, in `sha256sum` format.
- Two paths with the same content are two manifest lines and one stored file. This deduplication happens inside one dataset only. A new dataset always carries the bytes for every file its manifest names, so one dataset can be restored alone.
- The **torrent name** is the collection name, a hyphen and a six-digit sequence number, such as `gutenberg-000042`. Sequence numbers start at 1 and increase by 1 per dataset in a collection, in the order datasets are sealed. They are never reused, including after a retire or delete. A collection name must satisfy the exact rule under [Collection names and weight](#collection-names-and-weight-question-5): a safe path segment, never `.` or `..`, with the reserved name `catalog` used only by catalog datasets, and restricted to printable ASCII without space, `=` and the path separators so it fits an index entry. The sequence is always the final `-NNNNNN`, so the collection is recoverable from a torrent name alone.

The add entry's `name` is the torrent name. Its `collection` is the collection name and its `size` is the dataset size counted under the size cap below. A `manifest` and any `wholes` are the only files at the torrent root; every other file is under a hash directory. Original files called `manifest` or `wholes` are still stored under their hashes, so they cannot collide with the metadata.

### Size caps and units (question 3)

One GB is 10^9 bytes and one MB is 10^6 bytes. MiB keeps its binary meaning: the 4 MiB piece is 4,194,304 bytes. The size cap is 10,000,000,000 bytes. `--space 200G` is 200,000,000,000 bytes. The same decimal rule applies to every size in the design.

The size cap counts the bytes stored in the torrent:

- each distinct stored file once, even when several manifest lines name it;
- the exact bytes of `manifest`;
- the exact bytes of `wholes`, when present.

It does not count the `.torrent` metainfo, the index, or anything outside the dataset. The **file cap** is 10,000 distinct stored data files, excluding `manifest` and `wholes`. Every dataset, including a part dataset and a catalog, obeys both caps.

### Manifest format (questions 1 and 6)

A manifest line is the file's SHA-256 as 64 lower-case hex characters, two spaces, the escaped path and one LF. There is no CR and no header. The two spaces are the `sha256sum` text-mode marker; readers accept the ` *` binary marker too, so `sha256sum -c manifest` works.

Escaping is exactly GNU `sha256sum`'s. A path containing a backslash or a newline is written on a line that starts with `\`; inside the path, `\` becomes `\\` and a newline becomes `\n`. The escape is only a property of the line format; the stored path is the unescaped bytes. Paths always use `/` as the separator, on every platform. Publish on Windows converts native separators to `/` and encodes names as UTF-8; publish on Unix keeps the name bytes as the filesystem returns them.

Paths are relative to the collection root and are not Unicode-normalized. A name does not have to be valid UTF-8. A reader writes the original bytes on a filesystem that can represent them and reports an error where it cannot, such as a non-UTF-8 name on Windows. Two names that differ only by case or normalization stay distinct in the manifest and may still collide on a host filesystem; that stops the rebuild with an error rather than overwriting.

Publish never writes a path that a reader must refuse. A manifest reader refuses, and so does publish:

- an absolute path: a leading `/`, a leading `\`, a Windows drive prefix such as `C:`, or a UNC path;
- any segment `.` or `..`, checking both `/` and `\` so a path cannot become unsafe on another platform;
- an empty segment, a trailing `/`, NUL or a truncated escape.

A literal backslash is valid on Unix and is written escaped. A reader on a platform where `\` is a separator refuses such a path instead of writing a different one. A reader never overwrites a file it already wrote. It resolves all winning paths first, and if a destination already exists, including a case-insensitive collision, it stops with an error.

Lines are sorted by the unescaped path bytes in ascending order, with the hash as a tie-break. A manifest names only files in its own dataset, never itself and never `wholes`.

### Split files and the wholes file (questions 4 and 5)

A file is split when its content plus its own manifest line would exceed the size cap. Let `L(path)` be the length of that file's manifest line including LF, `s` the file size, and `cap` the size cap. The file is split when `s + L(path) > cap`. The split is deterministic:

1. Every part is stored in a dataset of its own, with no other data file beside it. The part dataset's `manifest` has one line, for the part, and its `wholes` file has one line, for the full file.
2. The part path is the original path plus `.partNNNNofMMMM`, where `NNNN` is the part number from 1 and `MMMM` is the total number of parts, both zero-padded to four digits. The suffix is reserved: publish refuses an ordinary file whose path already ends in `.part` followed by four digits, `of`, and four digits.
3. Let `P = cap - L(part path) - L(original path)`. The two line lengths include the manifest and wholes lines that the part dataset must carry. The four-digit fields make `L(part path)` the same for every part of a file. If `P <= 0`, the file cannot be represented under this cap and publish refuses it. The number of parts is `n = ceil(s / P)`. Publish refuses a file that needs more than 9999 parts, about 99.99 TB at the production cap.
4. The part length is `q = ceil(s / n)`. The first `n - 1` parts are `q` bytes and the last is `s - (n - 1)q` bytes. Every part dataset therefore fits the cap.

The `wholes` file is at the torrent root and uses the manifest line format. Its line is the SHA-256 of the full file, two spaces and the original path, not the part path. Every dataset holding a part carries the wholes line for that part's file, so each part dataset explains the file it belongs to. A dataset that holds no part has no `wholes` file. `cat` in part-number order rebuilds the file, and the wholes line checks it; fixed-width numbers make part-number order and name order the same.

### What publish packs (question 7)

`publish` walks the collection root recursively and reads regular files only. Empty files are files and are packed. Symbolic links, sockets, FIFOs and device nodes are skipped with a warning; a link is never followed, so publish cannot leave the collection root or loop. Empty directories are not represented. Permissions, ownership, modification times, extended attributes and hard-link relationships are not kept. This is a known limit: rebuild restores names, bytes and collection paths only. The archive should put anything that needs metadata into a container before ingest, as Elephant recommends for small files.

### Packing order, skipping and determinism (questions 2 and 8)

**Question 2 needs the maintainer's explicit answer. This proposal recommends option A and uses it below.**

- **Option A (Elephant, recommended):** skip a file only when the same collection, path and hash are already recorded in an active dataset. A new path is packed with its bytes even when an older dataset holds the same content. A manifest therefore names only files in its own dataset, and one dataset restores alone.
- **Option B:** skip any hash already in the index. This saves bytes across datasets but leaves a renamed or copied path recorded nowhere unless the index gains a separate path record and datasets become dependent on one another. It contradicts the self-contained dataset layout.

The present wording "a file already in the index is not packed twice" is ambiguous and is replaced by option A unless the maintainer chooses otherwise. With option A, a changed file at an existing path is packed under that path and wins by the later-wins rule; a retired or deleted path is no longer active and is packed again if it reappears.

Packing is a deterministic greedy pass. Paths are compared as unescaped bytes, shortest first when one is a prefix of another.

1. Hash every regular file, form its path relative to the collection root, and drop the files skipped by the rule above.
2. Sort the remaining files by path.
3. Keep one current dataset. For each file in order:
   - If it must be split, seal any non-empty current dataset, emit the part datasets in part order, and start a fresh current dataset.
   - Otherwise compute what adding it would cost: its bytes plus its manifest line if its hash is not already in the current dataset, or only its manifest line if it is. If the current dataset is non-empty and the file would push it past either cap, seal it and start a fresh one. Then add the file.
4. Seal the last current dataset if it is non-empty, even when it is small.

Sealing assigns the next sequence number. The final, partly filled dataset is a dataset like any other: it is published and never changed. The next `publish` run starts a new dataset and never appends to the old one, so a run that adds one small file creates one small dataset. This is the price of immutable, self-contained datasets; an archive that publishes often should batch changes. A run with no new files creates no dataset and no segment.

The same file tree, collection name and starting sequence give the same datasets and the same dataset IDs on every machine. Torrent creation is deterministic too: v1 only, 4 MiB pieces, files listed by stored path in byte order, a fixed info dictionary, and no creation date, comment, `created by` or other host-dependent field in the `.torrent`.

### Catalog (question 9)

The collection name `catalog` is reserved. Publish refuses it for ordinary data. In this section, an "ordinary" add entry is one outside the `catalog` collection.

A catalog is a dataset in the `catalog` collection. For each index segment that contains ordinary add entries, the catalog holds a copy of every added dataset's `manifest` and, when it has one, its `wholes`. Inside the catalog, these copies have the logical paths:

```
<segment number>/<torrent name>/manifest
<segment number>/<torrent name>/wholes
```

The segment number is the segment's position in the index, counting from 1, written in decimal without leading zeros. The torrent name identifies the dataset within that segment, and the add entry maps it to the dataset ID. The copies are stored under their own hashes like any other file, and the catalog's own manifest maps those hashes to the logical paths above. Two identical `wholes` copies share one stored file and keep two manifest lines. A catalog is self-contained, has no `wholes` unless it holds a split part, and obeys the same caps and packing rule as any other dataset.

A catalog cannot contain its own manifest, so it is never listed in the segment it covers. Each `publish` run appends its data segments first and then its catalog segments, each with at most 10,000 entries, as [Segments](#segments-question-6) specifies. Every catalog segment follows every data segment of the run, so the catalog add entries for a data segment are always later in the log and a catalog never names itself. A run with no ordinary add entries needs no catalog.

A catalog's weight is the largest weight among the datasets it covers, so path lookup is at least as available as the data it describes. Catalogs are placed, audited, rescued and evicted like any other dataset. `rebuild` and ordinary path restoration ignore the reserved `catalog` collection.

If one segment's copies do not fit one catalog dataset, they are packed into several catalog datasets by the same deterministic rule, and all are listed in the following catalog segment or segments. If a copied manifest would need to be split to fit a catalog, publish refuses with an error. At the production cap this cannot happen for a dataset within the file cap on a supported filesystem.

### Publish inputs and the archive's working directory (question 10)

**Question 10 needs the maintainer's explicit answer. This proposal recommends the command line and hard-link behaviour below.**

The proposed command is:

```
trumpet publish <dir> [--collection <name>] [--weight <n>]
                      [--work-dir <path>] [--feed-key <file>]
                      [--root <file>] [--key-statement <file>]...
                      [--copy]
```

- `<dir>` is the collection root. `--collection` defaults to the base name of `<dir>`. `--weight` defaults to 1 and must be in TOOT-25's range of 1 through 1,000,000.
- `--work-dir` defaults to `./trumpet-work` in the current directory. Publish refuses a work directory inside `<dir>`, so the next run cannot ingest its own output.
- `--feed-key` is required and names the online feed key that signs the add entries and the DHT record. The key is never copied into the work directory.
- `--root` names the root statement. It is required on the first publish and optional afterwards, because publish keeps it in the index. Every index version carries the root statement and all key statements so far.
- `--key-statement` is repeatable and names pre-signed key statements to add to the index. Statements already carried by the index are kept. A new `new-feed-key` statement must have `after` equal to the head being extended, or publish refuses it and leaves the index unchanged.
- `--copy` chooses copying instead of hard links, as described below.

Two other modes share the same work directory. `trumpet publish --export-head <file>` writes the offline handoff defined in [Signing operator entries offline](#signing-operator-entries-offline-question-9), and `trumpet publish --append <entry file>…` appends the entries signed from that handoff. Both modes, and a normal publish, accept `--work-dir <path>` and `--no-seed`; `--no-seed` stops before any network operation.

The work directory is the archive's equivalent of a volunteer's data directory. It is created with a marker and publish refuses a non-empty directory it did not create. Publish writes only inside it:

```
<work-dir>/
  TRUMPET-WORK                 marker file
  index/                       index segments and index torrents
  torrents/<dataset ID>.torrent
  datasets/<dataset ID>/       the dataset's torrent root, seeded in place
  state                        cache, rebuilt by scanning index/ and datasets/
```

The record of what is already published is the index plus the manifests in `datasets/`, not a separate database. `state` caches the active path-to-hash map, the next sequence number per collection and the next segment number. It is a cache: deleting it loses nothing, and publish rebuilds it by scanning the work directory. This follows decision 0002.

By default, a dataset's stored files are **hard links** to the originals, as in Elephant, so the archive does not store a second copy. This needs the work directory and the collection on one filesystem. Publish hashes a file in full before linking it, never writes through an existing link, and refuses to cross filesystems unless `--copy` is given. In copy mode it copies the bytes instead. Hard links make the published dataset share an inode with the source, so the archive must not edit published originals in place afterwards; `--copy` gives an independent snapshot. In both modes the dataset directories hold every byte their manifests name, and seeding works without the source directory.

`publish` appends the new segment or segments, signs the add entries and the DHT record, builds the new index torrent, and seeds each new dataset. The archive keeps seeding until `trumpet survey` shows 5 verified holders, as Lifecycle step 2 says.

### Rebuild layout and later wins (question 11)

`trumpet rebuild <address> <dir>` writes `<dir>/<collection>/<path>`. The collection comes from the add entry. When recovering one dataset without an index, the collection is the torrent name with its final `-NNNNNN` removed. Collection names are validated with the same rules as publish before anything is written.

Only add entries still active in the index are rebuilt; retired, deleted and voided entries are skipped. "Later wins" applies within one collection only: when two active add entries name the same collection and path, the one later in the index wins. The same path in two collections is two different files, under two collection directories. Rebuild resolves the winner for every collection and path first, then writes each file once; it never overwrites a file it already wrote, and an existing destination stops it with an error.

### Worked example: five files at a 1,200-byte cap

This is the test vector for the packing code. The cap is a parameter: 1,200 bytes here, 10,000,000,000 in production. The collection is `demo`, the index is empty and the first sequence number is 1. Create the collection root:

```
mkdir -p demo/e
printf 'A%.0s' {1..800} > demo/a.txt
{ printf 'B%.0s' {1..650}; printf 'C%.0s' {1..650}; } > demo/b.txt
: > demo/c.txt
printf 'D%.0s' {1..1000} > demo/d.txt
printf 'E%.0s' {1..30} > demo/e/f.txt
```

The sorted paths are `a.txt`, `b.txt`, `c.txt`, `d.txt`, `e/f.txt`. `b.txt` is 1,300 bytes and its manifest line is 72 bytes, so it splits. A part path such as `b.txt.part0001of0002` has an 87-byte manifest line and the full path has a 72-byte wholes line, leaving `P = 1200 - 87 - 72 = 1041` bytes per part. That gives two 650-byte parts. No other split is needed: `d.txt` is 1,000 bytes and its 72-byte line fits.

The five datasets are below. Sizes include stored bytes once per hash plus `manifest` and any `wholes`.

| Dataset | Stored files | Size |
| --- | --- | --- |
| `demo-000001` | `08/0816ce95452b2213a15648a462086688f8929c9dd7c6ce9044f6b3ee411ed91d` (`a.txt`, 800 bytes) | 872 |
| `demo-000002` | `eb/eb010007096d572acd642c62614447bcc60e931712d53b47b0adaeb3d7ae6129` (first 650 bytes of `b.txt`) | 809 |
| `demo-000003` | `96/96bce4c0f15131cedaa30ca4ee11614ef8fda4cd7757d7bb188be9561550eabd` (last 650 bytes of `b.txt`) | 809 |
| `demo-000004` | `e3/e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855` (`c.txt`, empty) and `c7/c76cd26ee5fe20a8f0bbf376a1cf15fb1f87f203d7e64ca5b650b253af3edafc` (`d.txt`, 1,000 bytes) | 1,144 |
| `demo-000005` | `4e/4e63a63be541fc6370919f51c9f83b80fa4ec1f04a761cf358d80118080b3655` (`e/f.txt`, 30 bytes) | 104 |

`demo-000001/manifest` is:

```
0816ce95452b2213a15648a462086688f8929c9dd7c6ce9044f6b3ee411ed91d  a.txt
```

`demo-000002/manifest` is:

```
eb010007096d572acd642c62614447bcc60e931712d53b47b0adaeb3d7ae6129  b.txt.part0001of0002
```

`demo-000003/manifest` is:

```
96bce4c0f15131cedaa30ca4ee11614ef8fda4cd7757d7bb188be9561550eabd  b.txt.part0002of0002
```

`demo-000002/wholes` and `demo-000003/wholes` are identical:

```
038d28386422d08087105f7cdd10bc62eb5b479b49875e9143eec033e559f116  b.txt
```

`demo-000004/manifest` is:

```
e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855  c.txt
c76cd26ee5fe20a8f0bbf376a1cf15fb1f87f203d7e64ca5b650b253af3edafc  d.txt
```

`demo-000005/manifest` is:

```
4e63a63be541fc6370919f51c9f83b80fa4ec1f04a761cf358d80118080b3655  e/f.txt
```

At the same cap, the catalog for segment 1 is one dataset. It holds seven logical files: `1/demo-000001/manifest` through `1/demo-000005/manifest`, and `1/demo-000002/wholes` and `1/demo-000003/wholes`. The two `wholes` copies are identical, so the catalog stores those bytes once and keeps two manifest lines. Its manifest is:

```
243200be297a2f5e9075b58b7e064a90b3088ce826b543fc879b7fabffba9555  1/demo-000001/manifest
3d974745392df852b1396c04e79a3708ac6250afc9f4ce80ba61ecb7ae5604d2  1/demo-000002/manifest
ab5dda8a55ee9ee6911509d9fd8ccd5cc553b16fa8d33120ef0ad4b2f4b0ff1a  1/demo-000002/wholes
1877bbd8440f95a4971975c400eaa65921cd8b112a7b19e67b57a586e43d8b7e  1/demo-000003/manifest
ab5dda8a55ee9ee6911509d9fd8ccd5cc553b16fa8d33120ef0ad4b2f4b0ff1a  1/demo-000003/wholes
81e52035b825057f524781410e0ee65480a79b06dcfcff130e591e09b60f0c2c  1/demo-000004/manifest
b62d7de8cdbdc5621add33eecb9cee7d5320cc03171c290ab7e493504bd1a41f  1/demo-000005/manifest
```

It has 536 stored bytes and a 619-byte manifest, so its size is 1,155 bytes, under the 1,200-byte cap. Its add entry, `catalog-000001` in collection `catalog`, is in segment 2.

The example can be recovered with stock tools. The shell loop handles these simple names; names with spaces or escapes need `trumpet rebuild` or a real `sha256sum`-format parser. Run this in a directory holding the five downloaded dataset directories:

```
rm -rf restored all.manifest wholes
mkdir restored
for d in demo-*; do
  while read -r hash path; do
    mkdir -p "restored/demo/$(dirname "$path")"
    cp "$d/${hash:0:2}/$hash" "restored/demo/$path"
  done < "$d/manifest"
done
cat demo-*/manifest > all.manifest
(cd restored/demo && sha256sum -c ../../all.manifest)
cat restored/demo/b.txt.part0001of0002 restored/demo/b.txt.part0002of0002 > restored/demo/b.txt
cp demo-000002/wholes .
(cd restored/demo && sha256sum -c ../../wholes)
```

The first check prints `OK` for the four whole-file paths and the two parts. The second prints `b.txt: OK`. No Trumpet code is involved.

## Placement

Each client picks its own datasets with a private, repeatable dice roll, so copies spread evenly with no coordinator and no knowledge of other clients.

1. **Score.** For each dataset the client computes a number from its own random client ID and the dataset ID, tilted by the dataset's weight. For fixed inputs, the score never changes. [Score function](#1-score-function) fixes the arithmetic and ordering.
2. **Fill.** The client computes the wanted set: the best-scoring candidates that fit the budget after the reserve and other budget charges. Across all clients, this spreads copies in proportion to weight. Fill only plans; it never downloads, stops seeding or erases.
3. **New data on a full disk.** New data changes the wanted set, with no separate swap rule. A new dataset can only displace a held dataset that ranks behind it. Removing the displaced dataset is eviction, not fill.
4. **Rescue.** For each client and dataset, seven consecutive daily holder observations must have an arithmetic mean below 3. The rescue then has its own day one on that client. On day `n`, the client joins when `u <= n / 100`, up to day 100. A rescue ends on a valid seven-day mean of 3 or more; a missed observation also ends the epoch as unknown. A client that took the dataset keeps it under the ordinary rules. [Rescue timing](#4-rescue-timing-question-4--answered) gives the exact state machine.
5. **Audit.** A holder checks another holder on a dedicated BitTorrent peer-protocol connection by requesting one random 16 KiB block, or the short final block when a dataset's tail is shorter than 16 KiB, and comparing it with its own copy. Only a passing audit run by this client creates a verified holder. The client counts one verified holder per IPv4 /24 or IPv6 /32 in the last 7 days. [The audit exchange](#6-the-audit-exchange-question-6) and [the audit schedule](#7-audit-schedule-question-7) give the wire exchange and the ledger.
6. **Eviction.** A client evicts only to make room for a verified replacement that fill wants. It downloads and verifies the replacement into the reserve first, evicts the worst-scoring unwanted datasets that pass the audits, and only then returns the reserve to free headroom. Each victim needs 5 other verified holders, and every byte of the eviction batch passes the allowance rule. [Eviction allowance](#9-the-eviction-allowance-question-9--answered) and [order of an eviction](#10-order-of-an-eviction-question-10) give the exact gates.

Holder counts come from DHT peer lookups. The DHT supplies addresses; a peer counts as a holder for rescue only when its piece set claims the complete dataset. These counts and those claims are rescue inputs only. Forged peer counts can delay a rescue. They cannot change scores and cannot trigger an eviction, which relies only on audits the client ran itself.

### Holder counts, rescue, audits and eviction

This is the TOOT-54 design proposal. The maintainer answered questions 1, 4, 5 and 9 in the ticket thread: use full-claim holder counting for accuracy; accept the recommended rescue epoch rule; let rescue use the reserve but never directly evict a fill dataset; and accept accumulated eviction credit with the large-batch exception. Those choices are applied below. The other questions have proposed answers. The section becomes settled when this pull request receives the maintainer's written approval and is merged.

The proposal uses TOOT-43's settled `u` arithmetic and rescue boundary. It also uses TOOT-43's decided reserve `R = ceil(B / 10)` inside the budget, with a minimum budget of 10 GB. Candidate status uses the `listed`, `retired`, `deleted` and `voided` rules in [Index entries, the hash chain, segments and the index torrent](#index-entries-the-hash-chain-segments-and-the-index-torrent). No rule here uses a holder estimate or a peer's claim as an eviction input.

A peer is any BitTorrent peer. A holder has the full dataset. A verified holder is another holder that this client has audited successfully itself. Those are three different sets.

#### 1. Holder versus peer (question 1 — answered)

**Maintainer's answer: a DHT peer counts as a holder only after it claims every piece.** A bare DHT peer does not count. The maintainer chose accuracy over the cheaper DHT-only estimate because Trumpet is an archival system.

For one holder sample, the client proceeds as follows.

1. It performs one DHT `get_peers` lookup for the dataset ID. The lookup supplies `IP:port` addresses only.
2. It removes its own peer ID and its own listening address. It uses an already connected BitTorrent peer's piece state when available; otherwise it opens a transient connection and performs the ordinary BitTorrent handshake and bitfield exchange. It does not need to become interested or unchoked to read a bitfield.
3. A peer counts only if the handshake is for this dataset and the piece set assembled from its bitfield and any `have` messages in the observation window contains every piece. A peer that sends `HaveNone`, leaves the set incomplete, provides no usable set, or fails the connection does not count. This is still a claim, not an audit. The expected piece count is `ceil(size / 4 MiB)`, where `size` is the add entry's exact stored-torrent byte count; the fixed dataset layout uses 4 MiB pieces, so the sampler does not download the torrent metadata.
4. Distinct addresses with the same IP count once, so two ports on one host are one holder. The client's own local complete, self-verified and currently seeding dataset adds one. A partial, quarantined or not-yet-verified local dataset adds zero.
5. After local deduplication, at most 64 distinct addresses may remain. If more than 64 remain, the sample is unknown and occupies no slot; this can delay a rescue in a very large swarm, but it prevents a hostile response from forcing unbounded connections. Otherwise the client inspects every address, so the observation is exact within the full-claim model. A lookup with zero peers is a successful observation with the local contribution only.

The 64-address bound limits a hostile DHT response's connection cost. It does not make a full piece set trustworthy. A peer may claim pieces and still not serve them; only an audit tests that.

The two choices have these costs:

| Choice | Cost | What it counts | Main error |
| --- | --- | --- | --- |
| Accept the DHT peer count (rejected) | One DHT lookup per sample; no per-peer connections | Every address returned, after only local deduplication | Downloaders and fake peers inflate the count and delay a rescue |
| Connect and require a full claim (accepted) | One lookup plus up to 64 handshakes and piece-set reads per sample; a 10-second dial and a 10-second handshake/piece-set timeout per address | Peers whose current piece set claims every piece, plus this client when it is a holder | Still trusts a claim and costs much more traffic; it cannot justify an eviction |

For 1,000 candidates with a typical small swarm, the accepted full-claim rule can mean tens of thousands of short connections per day. The sample schedule below is therefore part of the choice, not an afterthought.

#### 2. Sampling schedule and expected lookups (question 2)

Sample exactly the candidate set that fill can hold: listed datasets that pass `--only` and `--skip`, minus the local-drop list. Catalogs are included when they are candidates. The index itself is not sampled. TOOT-25 defines listed as the status produced by an effective add; a retired, deleted or voided dataset is not a candidate. This proposal needs only a function `isCandidate(dataset)`.

A slot is 24 hours. Every dataset's first successful sample starts slot zero for that dataset, so slots are elapsed-time slots, not UTC calendar days. A sample belongs to the slot in which its lookup starts. There are no holder-lookup retries: a lookup that has not completed within 60 seconds is a missed slot. A near-ramp dataset's next scheduled sample is the next day; a far-ramp dataset waits for its next weekly sample.

The schedule is:

- **Near-ramp datasets:** when `u <= 0.10`, sample once in every slot.
- **Far-ramp datasets:** when `u > 0.10`, sample once every seven slots.
- **Low observation:** if any far-dataset sample has a count below 3, start a new daily slot sequence at that sample. That sample is slot zero. The next six samples are due one per day; the old weekly samples do not fill the new window.
- **Active rescue:** sample every slot, regardless of `u`, so the end of the rescue can be observed.
- **A missed slot:** the next successful sample starts a new sequence. No sample is carried across the gap and no zero is written.

The 10% near set is the set of clients that can join during days 1 through 10 of a rescue starting now. Sampling them daily lets them observe the seven-day floor and the first ten ramp steps. The far set still gets a weekly chance to discover a low swarm; once it does, it observes daily before making any rescue decision. Weight does not enter the schedule.

For `N` candidates and a uniform `u`, the expected holder-lookup count per day, excluding audit-triggered lookups and the extra daily samples caused by low swarms, is:

| Candidates | Near, sampled daily | Far, sampled weekly | Expected lookups/day |
| ---: | ---: | ---: | ---: |
| 1,000 | 100 | 900 | `100 + 900/7 = 228.6` (about 229) |
| 10,000 | 1,000 | 9,000 | `1,000 + 9,000/7 = 2,285.7` (about 2,286) |

The exact expression is `N_near + (N - N_near) / 7`. If every far dataset observes a low swarm and is promoted, every candidate is sampled daily, giving an upper bound of 1,000 lookups/day for 1,000 candidates and 10,000/day for 10,000 candidates. These are lookups, not peer connections; the full-claim rule multiplies each lookup by the number of addresses inspected.

#### 3. The seven-day average, missed samples and this client (question 3)

**Proposed answer: use the arithmetic mean of seven consecutive successful daily observations, with no interpolation and no rescue before seven days of this client's own observations.**

For slots 0 through 6, let `h_i` be the number of holders observed in slot `i`: other full-claiming peers after IP deduplication, plus one if this client was itself a complete, self-verified, seeding holder at the start of that slot. The seven-slot estimate is:

```text
H7 = (h0 + h1 + h2 + h3 + h4 + h5 + h6) / 7
H7 < 3   exactly when   h0 + h1 + ... + h6 < 21
```

The integer sum is the test; implementations do not need a floating-point average. A holder seen in only two of the seven slots contributes 2 to the sum, or `2/7` of a copy over the week. That is how a client that is online for only part of the week counts as a fraction of a copy. The window is evaluated at the end of each slot using that slot and the previous six. Seven daily slots cover exactly seven days from the start of slot zero to the end of slot six.

A missed slot means there is no estimate at all, not an `h = 0`, not the previous value and not an average over only the slots that happened. The next successful sample starts a new seven-slot sequence. This is stricter than dropping missing values from the denominator and prevents a part-time client from turning a few lucky observations into a rescue. A client that has run for less than seven days can conclude nothing about the floor and cannot rescue. The same rule applies after a restart: observations do not have to be durable, but seven new consecutive slots do.

This client counts itself when, and only when, it is a full holder. Thus two other holders plus this client make `h = 3`; two other holders and a still-downloading local client make `h = 2`. A rescue join does not instantly end the low estimate: the new local copy contributes only from the first slot after it is complete and seeding, and old low slots leave the window one at a time.

#### 4. Rescue timing (question 4 — answered)

**Maintainer's answer: accept the recommended rule. Rescue state is local to one client and one dataset. A fresh seven-slot low estimate starts a new epoch; elapsed 24-hour periods advance the ramp; a valid mean of 3 or more, a missed slot, or loss of candidate status ends the epoch. Data already taken is kept.**

The exact state machine is:

1. **Start.** At the end of a seven-slot window with `sum(h) < 21`, the dataset becomes a rescue for this client. Let `R` be that instant. Day 1 is `[R, R + 24h)`.
2. **Ramp.** At time `t >= R`, the day number is `n = floor((t - R) / 24h) + 1`, capped at 100. At day 1 and at each later day boundary, a client that does not hold the dataset joins if `u <= n / 100`. TOOT-43 settles the exact `u` arithmetic and the `<=` boundary; day 100 includes `u = 1`. The weighted score does not enter this test.
3. **Join once.** A client that joins downloads the dataset to completion if it remains a candidate and fits under question 5. It makes no second join decision for the same epoch. If it already holds the dataset, it records the rescue state but downloads nothing.
4. **Continue.** At the end of every later slot, compute the latest seven-slot estimate. While every slot is present and the sum stays below 21, the same epoch continues and `n` keeps advancing. There is no reset when another client joins or leaves.
5. **Ordinary end.** If a complete seven-slot window has `sum(h) >= 21`, the rescue ends at the end of that slot. It may end on a day boundary before a client with a larger `u` would have joined.
6. **Unknown end.** A missed slot ends the epoch immediately. The client cannot conclude that the dataset is still a rescue. A later low observation starts a new seven-slot sequence and, if it completes, a new epoch at day 1, not the old day number.
7. **Other ends.** A local drop, delete/quarantine, or a filter/status change that makes the dataset cease to be a candidate ends the rescue state. Those mechanisms keep their own erase rules.
8. **After the end.** There is no rescue release and no special delete. A dataset this client took remains an ordinary held dataset. If it is outside fill's wanted set, it stays on disk and seeding until the ordinary eviction rules allow removal. If it is still wanted, it is simply fill again. A later low epoch can start independently, but it does not undo an eviction or force another copy. Sampling returns to the ordinary near/far schedule; a new low observation can start a new seven-slot sequence.

**Worked rescue timeline.** Client A has `u = 0.005` for dataset D and does not hold it initially. All observations below are A's own.

| Time | Observation and state | Result |
| --- | --- | --- |
| Seven slots ending at `t = 0` | `h = 2` in each slot; sum 14 | Mean 2. D becomes a rescue for A at `t = 0`. `R = 0`; day 1 begins. |
| Day 1, `0 <= t < 1 day` | A tests `0.005 <= 1/100` | A joins and starts downloading. It still contributes zero until complete and verified. |
| Before the sample at `t = 1 day` | A's copy is complete and seeding | Samples from now on include A itself, so `h = 3`. |
| Samples at `t = 1, 2, ..., 7 days` | Each has two other holders plus A | Each sample has `h = 3`; the window rolls forward one slot per day. |
| `t = 6 days` | Last seven values are `2,3,3,3,3,3,3`; sum 20 | Mean is `20/7 < 3`. D is still a rescue on day 7. |
| `t = 7 days` | Samples from `t = 1` through `t = 7` are all 3; sum 21 | Mean is 3. The rescue ends at the start of what would have been day 8. A keeps D as an ordinary held dataset. |

If A had missed the day-6 lookup, the epoch would have ended on day 6 instead. A would have kept any completed copy, but a new rescue would require seven fresh daily observations and would restart at day 1.

#### 5. Rescue and the budget (question 5 — answered)

**Maintainer's answer: rescue bytes count in full against the feed budget. A rescue may use ordinary free space and then the reserve. It never directly evicts a fill dataset or starts an eviction merely because it joined.**

Let `B` be the budget, `R` the reserve, and `X` every actual byte charged to the feed plus the reserved final sizes of other rescue downloads already planned. The two free-space quantities are:

```text
H = B - X        unallocated headroom after other rescue reservations, including the reserve
F = B - R - X    ordinary free space outside the reserve; H - R
```

Before starting a rescue of logical size `s`, the client requires `s <= H`. It reserves the final `s` bytes before downloading, so two concurrent rescues cannot spend the same bytes. It uses ordinary free space first and reserve bytes only for `s - min(s, max(0, F))`. Reserving the bytes is accounting, not a second copy: as the partial download grows, it consumes the reservation already held for it. The dataset remains inside `B`.

If later charges make the planned state exceed `B`, the client pauses the partial download. If necessary it removes only the incomplete partial files to restore the budget. A complete rescue is never removed by this budget rule; it remains an ordinary held dataset.

A rescue that does not fit `H` is wanted but not downloaded. It keeps its rescue state and may fit later. It does not jump the eviction queue and does not make an eviction happen.

**Reserve borrowing.** A rescue that uses reserve leaves `H < R` afterwards. That reserve is borrowed, not free. Ordinary eviction may still run, but only under all of its usual rules and only when its replacement fits the actual free headroom that remains. As [order of an eviction](#10-order-of-an-eviction-question-10) requires, the victim batch must free enough space both to place the replacement and to restore `H >= R`; otherwise the eviction plan is not complete. If no replacement fits the remaining headroom, no eviction starts. The reserve then stays depleted until a local drop, quarantine erase, budget increase or ordinary eviction frees space. This is the accepted cost of giving rescue access to the reserve.

A rescue that is later unwanted can itself be a victim of ordinary eviction. Its removal is not a special rescue release and still needs five fresh verified groups, the allowance, and a replacement downloaded and verified first.

The alternatives were:

- **Allow rescue itself to displace a fill dataset.** Not accepted. The rescue never starts an eviction. Any later eviction is an ordinary fill-driven eviction with the rescue merely another held dataset.
- **Allow use of the reserve.** Accepted under the borrowing rule above.
- **Count rescue outside the budget.** Rejected: it breaks the volunteer's `--space` promise and TOOT-40's accepted accounting.

Only actual evictions count toward the eviction allowance. Downloading a rescue, holding it, or deleting its incomplete partial files does not.

#### 6. The audit exchange (question 6)

**Proposed answer: use a standard BitTorrent block request on a dedicated connection, with one block asked and one block compared. Do not invent a Trumpet wire message.**

Decision 0006 result 4 found that the library's high-level `PeerConn` has no block-request API. The public `peer_protocol` package can perform `Handshake`, send `Request{Index, Begin, Length}`, and decode the reply. An audit therefore opens a dedicated connection, even when a high-level connection to that peer already exists. It does not download the rest of the piece or use the data connection for anything else.

An audit is possible only when the auditor has a complete, self-verified local copy. The peer must first show a full piece set for the same info hash, either in its bitfield or through `have` messages. A peer with an incomplete piece set is not a holder and is not audited. A full piece set selects a peer for an audit; it does not add a verified holder.

The block is chosen as follows:

1. Enumerate every block position in the torrent's pieces in piece order. A full 4 MiB piece has 256 positions of 16 KiB. A final short piece has its full 16 KiB positions and then, when its remaining length is not zero, one position for the short tail. The add entry's exact stored-torrent `size` determines the piece count and final piece length: `pieces = ceil(size / 4 MiB)` and the last piece has `size - (pieces - 1) * 4 MiB` bytes.
2. Choose one position uniformly using the injected random source. Production uses a cryptographic random source; tests use a fixed source. For piece `p` and block number `b` within that piece, `Begin = b * 16384` and `Length = min(16384, piece_length(p) - Begin)`. The request is exactly `Index = p`, `Begin = Begin`, `Length = Length`.
3. Compare exactly `Length` returned bytes with the same piece and byte range in the client's own verified copy.
4. The normal and maximum block is 16 KiB. A short final block is the only exception, and it exists so that every byte of the dataset, including a tail shorter than 16 KiB, can be audited. Without it a peer could discard the tail and still pass every audit. A dataset smaller than 16 KiB is audited as one short block. This does not change the 16 KiB starting value; it is how that value applies to a piece that is itself shorter.

The wire sequence and outcomes are exact:

1. Dial for at most 10 seconds. Perform the standard handshake and wait at most 10 seconds for the handshake and bitfield. Check the info hash and that the piece set is full, counting any `have` messages received in that window.
2. Send `interested` and wait at most 10 seconds for `unchoke`, ignoring unrelated messages. A choke or no unchoke in that window is no answer; do not send a block request.
3. After `unchoke`, send the single `Request`. Read for at most 30 seconds from that request. Ignore unrelated `have`, `bitfield` and keep-alive messages. Stop at the first `piece` message for the requested index and begin.
4. **Pass:** a matching piece message contains exactly the requested `Length` bytes and they equal the local bytes. Record the peer's network group as verified at that instant.
5. **Fail:** a matching piece message contains different bytes, including a wrong length for that position. Remove that network group's earlier verified record at once. A failure is not retried.
6. **No answer:** dial failure, timeout, wrong info hash, incomplete piece set, choke or no unchoke without a block, `reject`, disconnect or any other protocol error. It creates no verified record, but it does not count as wrong data and does not erase a still-valid earlier pass. Retry once after 60 seconds with a new connection and a new random block. After the second no-answer, stop until the scheduler's next ordinary round.

Every Trumpet client that is seeding a dataset must optimistically unchoke each incoming peer connection long enough to answer its first valid block request with one `piece` message, even when it would otherwise choke that peer. It may close after that one response of at most 16 KiB. Thus anyone, including a non-Trumpet peer, can obtain at most one block through this exception. It does not answer for incomplete, quarantined, dropped or emergency-erased data. This tiny optimistic-unchoke exception is what makes Trumpet-to-Trumpet audits work; it is not a promise of unlimited upload.

**Known weakness, next to the rule:** a peer can pass by relaying the requested block from another peer on demand. It never needs to hold the dataset. The random block and one-request limit make this less convenient but do not prevent it. Five verified groups mean five successful audits from five address groups, not proof of five independent stored copies. Enough relays can still talk clients into evicting a real copy. This weakness cannot be repaired by the schedule below.

**Worked audit timeline.** Client C holds dataset D and wants to establish other holders for a possible future eviction.

| Time | Event | Ledger result |
| --- | --- | --- |
| Day 0, 12:00 | Peer P at `45.33.22.11` claims every piece. On a dedicated connection C requests piece 3, begin 32768, length 16384. P returns C's exact bytes in 2 seconds. | Pass for `45.33.22.0/24`; one verified group. |
| Day 0, 12:01 | Peer Q at `45.33.22.200` also passes. | Same /24, so the count is still one verified group; Q's pass refreshes that group's time. |
| Day 0, 12:02 | Peer R at `151.101.1.69` chokes C and sends no block. | No answer, not a failure; R is not counted. C retries once after 60 seconds. |
| Day 0, 12:03 | The retry reaches R and returns the correct block. | Pass for `151.101.1.0/24`; two verified groups. |
| Day 0, 12:04 | Peer S at `8.8.8.8` returns a different 16 KiB block. | Failure. `8.8.8.0/24` is not counted and any earlier pass for it is removed. No retry. |
| Day 6, 12:00 | The scheduler refreshes the oldest still-valid pass. | A pass now extends that group's validity to day 13. If it gives no answer twice, the old pass remains until day 7 and then expires. |

#### 7. Audit schedule (question 7)

**Proposed answer: maintain five-plus-one verified groups for the worst-scoring held datasets and for any dataset selected by a pending eviction. Audit other held datasets at a low round-robin rate.**

The verified-holder ledger is per dataset and network group. It stores the last passing audit time; it does not store DHT estimates or claimed peers as evidence. A pass is valid while `now - pass_time < 7 days`, using the injected clock. At exactly seven days it expires. If the clock moves backwards across a pass time, that record is treated as expired until time catches up, so a clock change cannot lengthen eviction evidence.

The schedule is:

1. **Priority set.** Keep the eight worst-scoring held datasets that are eligible for eviction, worst first. Add every dataset selected as a victim for a pending replacement, even if that temporarily makes the set larger than eight. Quarantined datasets and the index are not in it.
2. **Target six, require five.** For each priority dataset, try to keep six verified groups: the required five plus one spare. The sixth does not weaken the eviction gate; it gives one expiry or failure of headroom.
3. **Top up.** While a priority dataset has fewer than six fresh groups, run an audit round immediately and then every 6 hours. A round starts with one fresh DHT lookup; if the lookup has not completed within 60 seconds, the round has no peers. Otherwise it tries at most 12 distinct not-yet-fresh network groups from that lookup and stops early at six. Peers are still required to show a full piece set before the block request.
4. **Refresh.** Refresh each passing group when its pass is 6 days old. If the refresh gives no answer twice, start a top-up round at once; the old pass remains valid only until day 7.
5. **Background.** For every other held dataset, audit one dataset per hour in round-robin order. Start with one fresh DHT lookup under the same timeout, try at most three full-claiming peers and stop after one group passes. A later promotion to the priority set uses the top-up rule to reach six. This keeps some evidence warm without auditing every holder of every dataset.

With stable peers, eight priority datasets refreshing six groups per week need about seven block audits per day, plus at most 24 background dataset rounds per day. In a swarm with no usable peers, the ordinary eight-dataset priority set has a hard bound of 8 × 4 × 12 = 384 attempts per day; each pending eviction victim outside that set adds up to another 48. Background rounds add at most 24 × 3 = 72 attempts per day. These bounds are before retries. The normal case is far below them. Peer discovery needs at most 32 priority lookups and 24 background lookups per day for the ordinary set, plus 4 per pending victim outside it. These audit lookups are separate from the holder-sampling counts in question 2.

The scheduler never treats a claimed full piece set as a pass. It also never counts a group twice. Five passing peers on one /24 give one verified holder, not five.

#### 8. What “5 other holders” means (question 8)

**Proposed answer: five fresh, successful audits of other peers, in five distinct public network groups that do not contain this client's own address.**

For grouping:

- IPv4 uses the first 24 bits (`/24`). IPv6 uses the first 32 bits (`/32`). An IPv4-mapped IPv6 address is normalized to IPv4 first.
- A group has at most one entry in the verified-holder count, regardless of how many of its peers pass. A later pass in the same group only refreshes that entry.
- This client never audits itself and never adds its own holder count to the five. Every address assigned to a local interface, and the client's observed public address when known, has its whole group excluded from the five. A second peer in the same group is therefore not “other” for this purpose.
- Loopback, private, link-local, carrier-grade NAT, multicast, unspecified, documentation, benchmarking and reserved addresses are not written to the verified-holder ledger. A private address is not evidence of a distinct public holder. The special-purpose test is part of the pure placement function, with fixed test addresses.
- A peer reached on a public address is grouped by the address actually used for the audit, not by a hostname, peer ID, DHT token or address it reports about itself.

This is deliberately stricter than “five peer IDs”. Five ports on one host, five hosts behind one public /24, or five private addresses cannot satisfy the gate.

#### 9. The eviction allowance (question 9 — answered)

**Maintainer's answer: accept the recommended accumulation. Let unused allowance accrue as credit, capped at the larger of one week's allowance and 20 GB. Spend it for a batch larger than one week's allowance only when no eviction is already in the rolling window. Ordinary batches always obey the literal rolling 5% limit.**

The three options considered were:

- **Never allow a dataset larger than 5% of the budget.** A client below 200 GB could never evict a 10 GB dataset. Its disk would eventually freeze even though it can prove five holders.
- **Allow one oversized dataset per rolling 7 days regardless of accrued credit.** This keeps the client moving but lets a 21 GB client evict 10 GB every week, far above 5%, and discards the long-run rate.
- **Accumulate unused allowance (accepted).** A small-budget client waits long enough to preserve the 5% average. A cap prevents an idle client from banking an unbounded deletion right. The cost is delay, which is the safe direction.

The accounting uses bytes, the injected clock and this feed's durable `evictions` ledger:

```text
T = 604,800 seconds                         one rolling week
W = floor(B / 20)                            5% of the budget, in bytes
K = max(W, 20,000,000,000)                  credit cap, in bytes
U = sum of bytes in evictions with t - T < time <= t
S = sum of logical sizes of all datasets in this eviction batch
```

`S` is the actual eviction cost. It is not the replacement's size and not the physical blocks a filesystem happens to free. All victims removed for one replacement are one batch, so the rule cannot be bypassed by writing several small ledger entries.

For an ordinary batch, all three conditions must hold:

```text
S <= W
U + S <= W
S <= available credit
```

For one batch larger than a week's allowance, all three conditions must hold instead:

```text
S > W
U = 0
S <= available credit
```

The second rule is the accepted large-batch exception. It permits at most one such batch in a rolling window: after it, `U > W`, so no further batch of any size passes until the large entries leave `U`.

Credit is a gate, not permission by itself. Replacement verification, space needed, worst-first victim selection and five fresh verified groups per victim are still required.

**Exact credit replay.** Credit starts at zero when the feed's credit epoch starts. The initial epoch starts at the later of client-ID creation and the first time this client follows the feed. A new client ID starts a fresh epoch for every feed. It accrues at `B / (20 * T)` bytes per second, capped at `K`. To avoid a second mutable balance, the client derives it from the append-only eviction ledger:

1. Set `c = 0` and `last = epoch`.
2. For each ledger entry `(time, bytes)` after the epoch, in file order, first accrue `c = min(K, c + floor(B * (time - last) / (20 * T)))`, then subtract `bytes`, then set `last = time`. A negative balance means the state is not trustworthy: stop automatic eviction.
3. At query time `t`, accrue once more to `t` with the same formula. The result is the available credit.

The epoch is local state. Its logical state-cache record holds both the epoch start and the budget `B` used for accrual; its byte encoding is listed under [Not yet specified](#not-yet-specified). If the current budget differs, the client starts a new epoch at zero and blocks eviction for 7 days. Losing the state cache that holds the epoch has the same effect; the block is recorded with the eviction ledger's existing `blocked-until` mechanism. Losing the eviction ledger itself uses TOOT-40's existing 7-day block and then starts a fresh epoch at the block's start; no pre-loss eviction can still be in `U` after those 7 days. A new client ID uses the existing 30-day automatic-eviction block. These resets can only delay an eviction.

The cap is two size caps, not one, because a replacement can be 10 GB and choosing indivisible victims can overshoot the required free space by almost another 10 GB. A smaller cap could make a legal replacement permanently unstageable. `K` is still finite, so a long-idle client cannot bank unlimited evictions.

For scale, these are the waits from zero credit to a 10 GB eviction, with no earlier eviction:

| Budget `B` | Weekly accrual `W` | Credit cap `K` | Time to 10 GB credit |
| ---: | ---: | ---: | ---: |
| 200 GB | 10 GB | 20 GB | 7 days |
| 100 GB | 5 GB | 20 GB | 14 days |
| 21 GB | 1.05 GB | 20 GB | `10 / 1.05` weeks = 66 days 16 hours |

Only eviction counts toward `U`, `S` or the credit subtraction:

| Operation | Counts toward the allowance? |
| --- | --- |
| Ordinary eviction after the replacement is verified | Yes, at the dataset's logical size |
| Several victims for one replacement | Yes, all of them, as one batch |
| Signed-delete quarantine erase after 30 days | No |
| Emergency erase or local drop | No |
| Retired data | No. TOOT-25 gives retired data no free-removal path: it leaves only by ordinary eviction, which counts here, or by delete or local drop |
| Replacement or rescue download, reserve staging, moving a dataset | No |
| Deleting an incomplete partial download or old index data | No |

TOOT-25's retired rule keeps retired data on the ordinary eviction path, so the table has no special retired-data allowance.

#### 10. Order of an eviction (question 10)

**Proposed answer: plan the whole batch, stage and verify the replacement in the reserve, recheck every gate, evict worst first, and only then release the reserve. A larger replacement needs a larger victim batch; it never justifies skipping a gate.**

Let `F = B - R - X`, where `X` is all non-reserve bytes currently charged to the feed, including held datasets and any rescue reservations from question 5. Let `H = B - X`, the unallocated headroom after rescue reservations, including whatever reserve remains. Let replacement D have logical size `s`. If `s <= F`, there is no eviction: fill downloads D into ordinary free space. If `s > F`, eviction needs to free at least `s - F` bytes. A negative `F` means rescue has borrowed the reserve; the batch must free enough to place D and restore `H >= R`, not merely enough for D.

The sequence is:

1. **Plan.** Choose held datasets that are absent from the current wanted set, worst score first, with equal scores ordered by the higher dataset ID first. Take enough that their logical sizes sum to at least `s - F`. If there are not enough unwanted held datasets, stop; do not evict a wanted dataset. Add every chosen victim to the priority audit set.
2. **Precheck.** Every victim must already have five fresh verified groups, and the whole batch must pass the allowance rule. If not, wait for audits or credit. Do not download the replacement merely to discover that it cannot be placed.
3. **Stage.** Require `s <= H`, then reserve D's final size before downloading so concurrent rescues and evictions cannot spend it. That reservation is visible to other operations but is not part of this section's `X` until D becomes held. Download D entirely into the free headroom as the reserve staging area. The reserve is inside `B`, so the temporary peak is `X + s <= B`, not `B + s`. If a rescue has borrowed the reserve, D may still fit in the remaining headroom, but the victim batch must restore `H >= R`. While D is partial it is not a holder and no victim is touched.
4. **Verify.** Require every piece of D to be complete and piece-hash verified, and its logical size to match the add entry. `VerifyDataContext` alone is not enough: inspect every `PieceState`, as decision 0006 result 7 requires.
5. **Recheck.** Recompute `F`, the wanted set and the victim order. D must still be wanted, and the same worst-first unwanted victims must still be needed. Recheck every victim's five groups and the allowance for the whole batch. If the plan changed, evict nothing and leave D in the reserve while a new plan is made.
6. **Evict.** Recheck each victim immediately before its removal, then evict in the planned worst-first order. Stop at the first failed recheck. An already completed eviction is not undone; an unchecked dataset is never removed.
7. **Release the reserve.** Once the evicted bytes cover `s - F`, account D as an ordinary held dataset outside the reserve. The reserve is free again. Any excess space remains ordinary free space.

A replacement larger than its victim is normal. For example, if one 4 GB victim cannot cover an 8 GB replacement, the plan selects more worst-scoring unwanted victims until their sum covers the need, and their total counts as one allowance batch. If the replacement is smaller than the victim, the extra space is simply free after the eviction.

If the process stops partway, D remains complete in the reserve and can seed, but the reserve is not free and no second replacement can be staged there. Later ordinary planning may finish making room. If D is no longer wanted, no victim is evicted; D stays under the ordinary held/eviction rules. It is never deleted just because the plan changed.

**Worked eviction timeline.** Use `B = 200 GB`, `W = 10 GB`, reserve `R = 20 GB` (10% of the budget), and assume the client has 10 GB of available credit and no eviction in the last 7 days. Dataset N (8 GB) is wanted, the non-reserve area is full (`F = 0`), and V is the worst-scoring unwanted held dataset at 8 GB. V has five fresh verified groups.

| Time | Action | Accounting and result |
| --- | --- | --- |
| Day 0, 10:00 | Plan N as replacement and V as the one victim. Prechecks pass. | Batch `S = 8 GB`, `U = 0`, credit 10 GB: ordinary batch passes. |
| Day 0, 10:01 | Download N into the 20 GB reserve; no eviction yet. | Peak use stays inside the budget; V is untouched. |
| Day 0, 10:11 | Every N piece verifies. Recheck wanted set, V's five groups and allowance. | All gates still pass. |
| Day 0, 10:12 | Evict V and record 8 GB in the eviction ledger; account N as held. | `U = 8 GB`, credit 2 GB, reserve free. |
| Day 0, 11:00 | Another 4 GB replacement needs space and a 4 GB victim is available. | Denied twice over: `U + S = 12 GB > W`, and credit is below 4 GB. No eviction. |
| Day 7, 10:12:01 | The day-0 entry is now more than 7 days old; enough credit has accrued. | `U = 0` for a new batch. The new replacement can proceed only if its own audits and all other gates still pass. |

For a larger replacement, change the example to `B = 100 GB`, `W = 5 GB`, reserve `R = 10 GB` (10% of the budget), an 8 GB replacement and two 4 GB victims. The batch is `S = 8 GB`, not two independent 4 GB evictions. From zero credit it must wait until credit reaches 8 GB (11 days 4 hours 48 minutes at 5 GB/week) and `U = 0`. It then fits the 8 GB replacement into the 10 GB reserve, verifies it, evicts both victims after their audits pass, and releases the reserve. The rolling 5 GB line is exceeded only through the large-batch exception in question 9.

#### 11. Placement parameters and their starting values

Every number used above is collected here. “Existing” means it was already in the design; a proposed new value is also added to [Starting values](#starting-values).

| Setting | Starting value | Use |
| --- | ---: | --- |
| Dataset size cap | 10 GB (10,000,000,000 bytes) | Credit-cap scale; existing |
| Dataset piece size | 4 MiB (4,194,304 bytes) | Piece count and audit block positions; existing |
| Full audit blocks per 4 MiB piece | 256 | Derived: 4 MiB / 16 KiB; existing arithmetic |
| Rescue floor | 3 holders | Rescue when the seven-slot mean is below 3; existing value made exact |
| Rescue observation window | 7 days, seven consecutive daily slots | Holder average and rescue floor; existing value made exact |
| Holder sample slot / near-ramp interval | 24 hours | Daily holder observation and near-ramp sampling; new |
| Near-ramp threshold | `u <= 0.10` | Daily rather than weekly sampling; new |
| Far-ramp sample interval | 7 days | Sampling when `u > 0.10`; new |
| Holder lookup retries | 0 | A failed lookup is a missed slot; new |
| Holder/audit DHT lookup timeout | 60 seconds | After that the lookup is failed; new |
| Addresses inspected per holder sample | 64 | Connection bound; new |
| Rescue ramp | 1% of `u` per day | Day `n` joins at `u <= n/100`; existing |
| Last ramp day | 100 | All `u` values included by day 100; derived from the 1% ramp |
| Audit block | 16 KiB (16,384 bytes), or the exact short final block | One random block compared with the local copy; existing, with tail coverage made exact |
| Verified-holder audit validity | 7 days | A pass must satisfy `age < 7 days`; existing |
| Verified holders needed to evict | 5 other network groups | Per victim; existing value made precise |
| IPv4 verified-holder group | /24 | At most one verified holder per group; existing |
| IPv6 verified-holder group | /32 | At most one verified holder per group; existing |
| Priority audit set | 8 worst-scoring held datasets | Plus pending victims; new |
| Priority verified-holder target | 6 groups | Five required plus one spare; new |
| Priority audit top-up interval | 6 hours | While below target; new |
| Priority audit attempts per round | 12 network groups | Bounds top-up work; new |
| Audit refresh age | 6 days | Refresh before the 7-day expiry; new |
| Background audit rate | 1 dataset/hour | Round-robin over other held datasets; new |
| Background peers per dataset | 3 | Stop after one pass; new |
| Background verified-holder target | 1 group | Enough to warm the ledger; new |
| Audit dial timeout | 10 seconds | Per connection; new |
| Audit handshake/piece-set timeout | 10 seconds | Per connection; new |
| Audit unchoke timeout | 10 seconds | After `interested`; new |
| Audit block response timeout | 30 seconds | From the request; new |
| Audit retries | 1, after 60 seconds | Only for no answer; new |
| Audit responses per connection | 1 | One block, then the connection may close; new |
| Eviction allowance | 5% of budget per rolling 7 days | Ordinary batch limit and credit accrual rate; existing |
| Eviction rolling window | 7 days | `U` uses entries newer than `now - 7 days`; existing |
| Eviction credit cap | `max(5% weekly allowance, 20 GB)` | 20 GB is two size caps; new |
| Reserve | 10% of the budget, rounded up to a whole byte | Replacement staging; decided by TOOT-43 |
| Minimum budget | 10 GB (10,000,000,000 bytes) | Decided by TOOT-43 |
| Automatic-eviction block after a new client ID | 30 days | Existing TOOT-40 safety rule |
| Automatic-eviction block after eviction-ledger loss | 7 days | Existing TOOT-40 safety rule |
| Automatic-eviction block after a credit-epoch reset | 7 days | Budget change or lost epoch; new |

#### 12. The eviction safety invariant

A DHT holder count, a DHT peer list, a peer's full piece set, a peer's choke state and a self-reported count may all help a client decide what to sample or whom to audit. None is an input to `mayEvict`.

The eviction function receives only local facts: the wanted set, held dataset sizes and scores, a replacement whose bytes this client has verified, fresh passing audits this client ran, the local eviction ledger and credit, the budget and reserve. In particular:

- a full piece set can nominate a peer for an audit, but cannot increment the verified-holder count;
- a passing audit requires bytes compared with the auditor's own copy, not a claim;
- a holder estimate below 3 can start a rescue, which downloads data, but can never select or authorize a victim;
- rescue end never erases data;
- no peer count can be substituted for the five verified groups when a client is offline or has not audited.

Fake peers can therefore make a rescue happen later than it should, and fake low counts can cause extra rescue copies. They cannot change scores, the allowance, the five-group gate or any other eviction input. The relay weakness above remains the way audits themselves can be fooled.

### Score, fill and the reserve

This is the TOOT-43 design proposal. The maintainer answered questions 3, 4 and 6 in the Tomrade thread on 2026-12-21: stop at the first dataset that does not fit; a 10 GB minimum budget with a reserve of 10% of the budget; and the recommended candidate and catalog rule. Those decisions are recorded below and become settled when this pull request is approved and merged. Question 5 restates the budget accounting accepted in TOOT-40. TOOT-25 supplies the weight encoding and range, and the exact status table behind question 6.

#### 1. Score function

Every client generates its **client ID** once as 32 bytes from a cryptographically secure random source and keeps it in its data directory. The score uses those raw 32 bytes, not a hexadecimal or base32 rendering. TOOT-40 owns the durable storage.

For a dataset, let `I` be its dataset ID as the raw 20-byte BitTorrent v1 info hash, not its 40-character hexadecimal text. Concatenation has no separator or length prefix:

```
H = SHA-256(client ID || I)          32 + 20 = 52 input bytes
x = unsigned big-endian 64-bit integer H[0:8]
k = (x >> 11) + 1                    integer in [1, 2^53]
u = k / 2^53                         exact rational in (0, 1]
score = -ln(u) / weight              natural logarithm; lowest is best
```

`x >> 11` keeps the top 53 bits of `x`; the other 11 bits of those eight bytes, and all later hash bytes, are unused. Adding one before the division makes `u` strictly positive. An all-zero hash prefix gives the minimum `u = 2^-53`; an all-ones prefix gives `u = 1`. Scores are weighted rendezvous hashing: a client computes them alone, and doubling a weight doubles the dataset's expected share.

The weight is the numeric weight on the dataset's add entry. TOOT-25 fixes it as a decimal integer from 1 through 1,000,000, parsed exactly into binary64. TOOT-44 must reject a value outside that range, never clamp it or silently substitute a default. The worked examples use integer weights 1 and 2.

To order two datasets, compare their scores as computed in IEEE 754 binary64 and put the lower score first. If the two scores are equal, compare the raw 20-byte dataset IDs lexicographically from the first byte and put the lower ID first; do not use an epsilon. For fixed-width lower-case hexadecimal IDs, this is also the lower hexadecimal string first. The same dataset ID occurs once in a candidate set.

#### 2. What tests compare

Scores are private to one client: a client only compares its own scores, and there is no network requirement that scores match across machines. Tests nevertheless use fixed client IDs and dataset IDs, as AGENTS.md requires.

- Compare `u` exactly from the integer formula, or bit-for-bit when the same binary64 value is intended. A decimal printed below is a readable approximation, not the definition.
- Compare a score with `-ln(u) / weight` using a tolerance on the logarithm, for example absolute difference at most `1e-12 * max(1, abs(expected))`. Do not require bit-for-bit equality of the logarithm.
- Check the resulting order, the dataset-ID tie-break, and the worked examples on every target. Also test the all-zero and all-ones hash-prefix cases so `u` cannot become 0 or exceed 1.
- Test rescue from `u`, not from the score or its logarithm.

The three examples below use this client ID:

```text
client ID = 000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f
```

Example 1, weight 1:

```text
dataset ID = 0000000000000000000000000000000000000001
SHA-256(client ID || dataset ID) = 3446ed99c2c9996705aefa228088a58f4604ff60ab562f538f2d52fcf07bce8c
k = 1839335636228404
u = 1839335636228404 / 9007199254740992 ≈ 0.20420727733543353
score = -ln(u) ≈ 1.5886197356131744
```

Example 2, weight 1:

```text
dataset ID = 0000000000000000000000000000000000000002
SHA-256(client ID || dataset ID) = c9086f641e9db1abab58d8c6c7caa16b65c8edb1115c4f8f80c576963c8b760f
k = 7073218104120247
u = 7073218104120247 / 9007199254740992 ≈ 0.7852849597389796
score = -ln(u) ≈ 0.24170862103356283
```

Example 3, weight 2:

```text
dataset ID = 0000000000000000000000000000000000000003
SHA-256(client ID || dataset ID) = 162c378c7791bf3c6336f85fd7f79e68c595356b1e053c8d16b077c711e3a6cf
k = 780133322388024
u = 780133322388024 / 9007199254740992 ≈ 0.08661219767925044
score = -ln(u) / 2 ≈ 1.2231573112663157
```

The order is example 2, then example 3, then example 1. Example 3 has the smallest `u`, but weight 2 halves its score and moves it ahead of example 1; without that weight it would sort after example 1.

The rescue ramp uses `u` without dividing by weight. For a whole-number day `d`:

- `d <= 0`: do not join;
- `1 <= d <= 99`: join when `u <= d / 100`;
- `d >= 100`: join.

The boundary is `<=`, not the proposal's original `<`, so that the permitted value `u = 1` joins on day 100 and the ramp really does reach 100%. The difference is one point in the 53-bit `u` space.

#### 3. Fill, exactly (decided: stop)

**Decided: stop at the first dataset that does not fit.**

Fill is a pure function. Its inputs are the candidate set, the budget `B` in bytes, the reserve `R` in bytes, and `A`, every other byte charged to this feed under question 5. `A` includes the index, metadata, quarantine and held datasets outside the candidate set, with shared charges counted as question 5 says. It excludes bytes staged in the reserve: those are already covered by `R`, and subtracting them again would count them twice. It also excludes the candidate datasets themselves. The space available to the wanted set is:

```
S = max(0, B - R - A)
```

A dataset's size is its add entry's `size` in bytes, the logical dataset size under the size cap. It is not the `.torrent` size or a filesystem allocation size.

With the decided stop rule, fill is these numbered steps:

1. Build the candidate set exactly as question 6 says. If it is empty, return an empty wanted set.
2. Compute `u` and score for every candidate, then sort by score ascending, with equal scores ordered by lower raw dataset ID first. No holder count, popularity or other client's score is an input.
3. Compute `S` as above and set `remaining = S`. The wanted set starts empty.
4. Visit candidates in that sorted order, once each:
   - if the candidate's size is at most `remaining`, add it to the wanted set and subtract its size from `remaining`;
   - otherwise stop immediately and do not consider any later candidate.
5. Return the wanted set. Any unused part of `S` stays unused. Fill writes nothing, removes nothing and changes no seeding state.

Stopping makes the selected candidates a prefix of the score order, cut off by the first dataset that does not fit. A later small dataset cannot buy its way in because an earlier, better-scoring dataset did not fit. This preserves the intended weight-based rendezvous choice as closely as a byte budget allows. The cost is unused space: after the first failure, later candidates are ignored even when one would fit.

The alternative, **skip**, was considered: it changes step 4's second branch to “skip this candidate and continue with the next one”, stopping only at the end of the list. Skip uses more of the budget, but it favours small datasets: a small dataset gains a chance whenever a larger, better-scoring dataset fails. Across clients that gives small datasets more copies than their weight alone would give, contrary to the purpose of weight. Stop was chosen for that reason, not because it wastes less space.

##### Worked fill example

This example uses the decided stop rule. The budget is 30 GB, so the reserve is 3 GB, and `A = 0`, so `S = 27 GB`. Six candidates are already in score order. Sizes are decimal GB.

| Order | Score | Size | Fill action | Remaining after action |
| --- | ---: | ---: | --- | ---: |
| d1 | 0.10 | 8 GB | take d1 | 19 GB |
| d2 | 0.20 | 12 GB | take d2 | 7 GB |
| d3 | 0.30 | 14 GB | does not fit: stop | 7 GB |
| d4 | 0.40 | 4 GB | not considered | 7 GB |
| d5 | 0.50 | 6 GB | not considered | 7 GB |
| d6 | 0.60 | 2 GB | not considered | 7 GB |

The wanted set is `{d1, d2}`, using 20 GB. The other 7 GB of fill space stays unused, and the 3 GB reserve remains untouched.

Under the rejected skip alternative, fill would take d1 and d2, skip d3, take d4, skip d5 because only 3 GB would remain, then take d6: `{d1, d2, d4, d6}`, using 26 GB. That fits more data, but d4 and d6 are held while the better-scoring d3 is not, which is the small-dataset bias described above.

#### 4. The reserve (decided: 10 GB minimum budget, 10% reserve)

**Decided: the minimum budget is 10,000,000,000 bytes, and the reserve is 10% of the budget.** The reserve is computed in whole bytes, rounded up so it is never less than 10%:

```
B = budget in bytes, at least 10,000,000,000
R = ceil(B / 10)
S = max(0, B - R - A)
```

At the minimum budget, `R = 1,000,000,000` bytes and fill has `9,000,000,000 - A` bytes. The reserve is headroom inside the budget, normally free but available to stage a replacement, not a charge added on top. It is not capped at the dataset size cap: a 200 GB budget has a 20 GB reserve.

This replaces the earlier recommendation of a fixed size-cap reserve and a minimum just over 20 GB. A 10 GB budget can participate, but it cannot hold a 10 GB dataset: fill stops at the first candidate that does not fit, as question 3 decides. There is no requirement that every volunteer be able to hold a largest-size dataset.

If `--space` is below 10,000,000,000 bytes, `follow` refuses to add the feed and explains the minimum. It performs no fill, dataset download or eviction for it, and leaves existing data alone. A budget equal to the minimum is accepted. For an accepted feed, a dataset larger than `S` is simply not wanted; this is not an error.

The reserve never permits erasing before the replacement is safe. If a replacement cannot be downloaded into the space available for it under the eviction rules, eviction waits. TOOT-54 owns the exact staging check, including the consequence that a replacement larger than the reserve and any other free space cannot be staged by a full client.

#### 5. What the budget counts

TOOT-40's merged question 7 supplies the answer: **the budget caps everything the client writes for the feed, with the reserve inside that cap**, not datasets alone. The charges are:

- held dataset folders at logical file size, including catalog datasets, whether listed or not; a dataset shared by several feeds counts in full against each feed; an unlisted held dataset stays charged to the feed that last listed it, or to every remaining feed if that feed is gone;
- quarantined datasets and partial downloads, with the sharing rule above;
- the index, torrent metadata, DHT record, key statements and per-feed state;
- a full share of the client-level marker, client ID, logs, eviction ledger and control files, plus unknown files found in the data directory;
- the reserve as headroom within `B`, not as an additional write.

Question 5 therefore supplies `A` to fill: every charge above except the candidate dataset folders and bytes staged in the reserve. Those staged bytes consume the reserve itself, so subtracting them again would leave the volunteer's disk underused. If TOOT-40's answer changes, `A` changes but the numbered fill steps do not. The dataset-only alternative would leave index, metadata, quarantine and partial downloads outside the volunteer's `--space` promise, so it is not recommended.

#### 6. Candidates and catalogs (decided)

**Decided: the recommended candidate and catalog rule.** TOOT-25's status table supplies the first condition below.

A dataset is a candidate only when all three conditions hold:

1. Its status in the log state is **listed**, as defined by [What the entry kinds do](#what-the-entry-kinds-do-questions-3-and-4). Retired, deleted and voided datasets are not candidates.
2. Its dataset ID is not in the volunteer's durable local-drop list.
3. Its collection passes `--only` and `--skip`. Apply `--only` first and `--skip` second, so a collection named by both is excluded. These flags filter collections, never popularity.

Catalogs are datasets, not special always-held objects. TOOT-30 already says that catalogs are “placed, audited, rescued and evicted like any other dataset”. They are therefore scored, filled and rescued like any other dataset. The reserved name `catalog` does not exempt them: `--skip catalog` excludes them, and `--only` excludes them unless `catalog` is one of the named collections. A catalog left unwanted by a filter change stays on disk until eviction, like any other dataset. `retrieve` can fetch catalogs from other peers, and `rebuild` continues to ignore them.

#### 7. The index is outside scoring

Every follower fetches, holds and seeds the current index torrent, including its segments, root statement, key statements and `policy.txt`, regardless of score, `--only`, `--skip` or fill. It has no add-entry weight and is never a candidate. Its bytes are part of `A` under question 5, so a larger index leaves less room for scored candidates. The index is not evicted by the dataset rules.

#### 8. New data on a full disk

Fill always computes a complete new wanted set from the current inputs; it does not perform an incremental swap. Compare the old and new wanted sets. A held dataset absent from the new set is only a candidate for eviction.

With every other input unchanged, a newly added dataset can make a held dataset leave the wanted set only when the new dataset ranks ahead of it: a lower score, or an equal score and a lower dataset ID. This is the precise meaning of Placement item 3. There is no separate score test in code; the set difference is authoritative.

Fill does not download the new dataset, stop the old one or erase it. Downloading and removal are governed by rescue and by the eviction rules in TOOT-11's epic: space is needed, 5 other holders were verified that week, at most 5% of the budget is evicted per week, and the replacement is downloaded first into the reserve. Which dataset is actually evicted, and when, is TOOT-11's decision, not fill's.

#### 9. Held but no longer wanted

A held dataset that leaves the wanted set because new data changed its rank, or because `--only` or `--skip` changed, stays on disk until eviction allows its removal. Fill neither erases it nor stops seeding it. Its seeding follows the index status and lifecycle rules, and its bytes stay charged to the budget until it is actually gone. Signed deletes, emergency erase and local drop keep their own rules and are not replaced by fill.

#### 10. Index size and when to sample

One full scoring pass performs exactly one SHA-256 over 52 bytes per candidate. Sorting then costs `O(C log C)` comparisons for `C` candidates; there is no sampling approximation in this design. Scores never change for fixed inputs, so a later implementation may cache them.

There is no measurement yet and no chosen latency target. As a planning estimate only, suppose a small ARM-class core sustains 1,000,000 such hashes per second: hashing alone would take about 0.1 seconds at 100,000 datasets, 1 second at 1,000,000, and 10 seconds at 10,000,000. Sorting, parsing and memory may dominate before then, particularly on ARMv7. On that estimate, 1,000,000 datasets is not obviously a hashing problem, while 10,000,000 is the first size at which computing every score is plausibly too slow for an interactive `follow`.

This is not a benchmark result or a sampling threshold. TOOT-78 in TOOT-14's epic measures verification, log folding, scoring and fill at 10,000 through 10,000,000 datasets, on named hardware and with memory figures, and replaces this estimate with the decision whether and when to sample or work incrementally. Until then every candidate is scored; no silent sampling is allowed.

## Lifecycle

The archive's work ends at step 2; everything after runs without it.

1. **Publish.** The archive runs `trumpet publish` on a directory. It hashes the files, skips those whose collection, path and hash are already in an active dataset, packs the rest into datasets, appends signed entries and updates the DHT record.
2. **Seed and leave.** The archive seeds each new dataset until `trumpet survey` shows 5 verified holders. After that it can go offline for good.
3. **Hold.** Volunteers place, audit, rescue and evict as described under Placement, and re-check every stored piece about every 30 days.
4. **Measure.** Anyone can run `trumpet survey` to estimate copies per dataset. Clients may also share self-reported stats with peers in the index swarm. Those feed dashboards and never decisions.
5. **Take down.** The operator exports the head with `trumpet publish --export-head`, signs a delete entry offline with `trumpet keys entry delete`, and appends it with `trumpet publish --append`. Each client stops seeding the dataset when it next reads the feed and erases it 30 days later. The append is refused if the head moved between export and signing. Nothing confirms that every copy is gone, and no takedown is possible once the operator key is lost.
6. **Recover.** `trumpet rebuild` restores original names under `<dir>/<collection>/<path>`. Without Trumpet, get the index torrent's info hash from any follower, download the index and the datasets with a stock client, copy each manifest line's file to `<collection>/<path>`, join split parts with `cat`, and check each SHA-256. "Later wins" applies within one collection only. The reserved `catalog` collection is metadata and is not restored.

## Retrieving one file

`trumpet retrieve <feed or dataset> <path regex> <dest folder>` fetches matching files without following the feed or storing anything else.

1. **Find.** Given a dataset, it downloads only that dataset's manifest. Given a feed, it searches the catalog. A feed path is `<collection>/<path>`; where the same collection and path appear in several datasets, the latest wins. The regex is matched against that full path.
2. **Fetch.** It downloads only the pieces that cover the matching files. For a split file it fetches every part, each from its own dataset.
3. **Assemble.** It writes each file into `<dest folder>/<collection>/<path>`, joining parts in order. For a single dataset, the collection comes from the torrent name.
4. **Verify.** It checks every file's SHA-256, and the whole-file hash for split files.

For example, `trumpet retrieve <address> 'xyz\.pdf$' ./out` pulls one PDF out of a feed. The requester is an ordinary peer, so its IP address is visible to the holders it downloads from.

## Compromise and fork

A stolen operator key can interrupt seeding but cannot destroy the archive: deletes are slow, trustees can freeze a key at once, and anyone can fork the feed without moving data.

1. **Deletes quarantine first.** On a signed delete, a client stops seeding the dataset immediately and erases it 30 days later. The only faster paths are the emergency erase and the local drop described below. A fork or a later entry that lists the dataset again restores it from disk.
2. **Freeze.** Any 3 trustees sign a notice that a key was compromised at entry N. Clients ignore that key's entries from N on. A freeze destroys nothing, so it takes effect at once and cannot be vetoed.
3. **Replace.** Any 4 trustees can name a new operator key with no delay and no veto. With only 3, the 30-day succession applies, and a thief holding the old key can veto it.
4. **Fork.** Anyone can publish a new feed with its own keys that adopts the old log up to entry N by quoting its hash. Volunteers re-run `follow` with the new address.

A fork costs volunteers nothing:

- Dataset IDs are content hashes, so the fork lists the same IDs and clients keep what is on disk.
- Scores depend only on the client's ID and the dataset's ID, so placement does not move.
- Followers of both feeds seed the same swarms, so each copy counts for both.
- A client checks the fork's cutoff against the log it already holds and the time it first saw each entry. A thief cannot rewrite that history.

A new client has no history to check, so it judges a fork by its cosigners and by where the address came from. Cosigners can be faked in bulk, which is why the channel matters more. Deletes issued legitimately after entry N must be issued again in the fork. Forking also works when the trustees themselves are lost or compromised.

The rule behind all of this: **destructive actions are slow and can be vetoed; protective actions are immediate.**

## Emergency erase and local drop

Two paths erase a dataset at once, for content that no holder should keep for 30 days.

- **Emergency erase.** A delete entry co-signed by the operator key and any 3 trustees skips the quarantine. Clients erase the dataset when they next read the feed. A thief holding one key cannot trigger it.
- **Local drop.** `trumpet drop <dataset>` erases a dataset from the volunteer's own disk immediately and never fetches it again. It needs no one's permission.

Volunteers store files under hash names and cannot easily see what they hold, so the archive's check at ingest is the only filter before publication. These two paths are the remedy when that check fails.

## Threats and known weaknesses

No single machine, domain, person or key can destroy the data. The worst a stolen key does is interrupt seeding until trustees freeze it.

| Event | Result |
| --- | --- |
| The archive's domain or servers are seized or lapse | No effect; clients use neither |
| The operator vanishes | Clients carry on; three trustees can appoint a successor after 30 days |
| Feed key stolen | Junk is appended and takes disk space at no more than 5% a week, until the operator key voids it or trustees freeze the key |
| Operator key stolen | Datasets the thief deletes stop seeding but stay on disk for 30 days; trustees freeze the key, then four trustees or a fork replace it |
| Content that breaks the feed's policy slips into a dataset | An emergency erase removes it at the next feed read, and any volunteer can drop it at once |
| Three trustees collude | A false succession is vetoed within 30 days; a false freeze blocks takedowns but erases nothing |
| Four trustees collude | They take the operator key, but ordinary deletes still wait 30 days, which leaves time to fork |
| Up to two trustees lost | Freeze, succession and emergency erase are still possible |
| Every key lost or compromised | Anyone can fork the feed, and volunteers keep their data |
| Fake peers announced in the DHT | Rescues are delayed; placement and eviction are unaffected |
| DHT lookups blocked for a client | Updates still arrive through the index swarm |

Known weaknesses:

- Volunteers seed from their own IP addresses, visible to every peer. Whoever follows a feed carries the legal exposure for everything it lists, and stays visible after the operator is gone.
- A holder can pass an audit by fetching the block from another peer on demand, as in Elephant. Enough relays on distinct networks could talk clients into evicting a real copy.
- A thief holding the operator key can stop seeding across all clients until trustees freeze the key.
- A fork is announced outside the system. A false claim that a key was stolen is a way to take over a feed's future, though not to erase its past.
- No one has an exact count of copies. Surveys estimate, and two surveys can disagree.
- Takedowns are best effort and unconfirmed.
- Volunteers behind home routers are hard to audit and may not reach each other.
- Placement ignores geography and network diversity.
- Reading the DHT record needs a tool that speaks BEP 44. Stock clients take over only from the index torrent onward.
- The DHT record lapses unless followers keep republishing it.
- A feed address with a stale feed key hint cannot bootstrap a new volunteer until it is reissued. Existing followers learn the replacement key from key statements.

## Starting values

Every number below is a first guess to be tuned against a real swarm.

| Setting | Start |
| --- | --- |
| Dataset caps | 10 GB (10^10 bytes), 10,000 stored files |
| Dataset piece size | 4 MiB (4,194,304 bytes); 256 full 16 KiB blocks per full piece |
| Index piece size | 16 KiB (16,384 bytes); version blocks end on a piece boundary |
| Trustees | 5 |
| Trustees needed to freeze a key | 3 |
| Trustees needed to replace the operator key | 3 with a 30-day delay and veto, 4 at once |
| Delete quarantine | 30 days |
| Emergency erase | Operator key plus 3 trustees |
| Feed check interval | 30 minutes |
| Rescue floor | Fewer than 3 holders over 7 days |
| Holder sample slot / near-ramp interval | 24 hours |
| Near-ramp threshold | `u <= 0.10` |
| Far-ramp sample interval | 7 days |
| Holder lookup retries | 0 |
| Holder/audit DHT lookup timeout | 60 seconds |
| Addresses inspected per holder sample | 64 |
| Rescue ramp | 1% of possible `u` values per day; all values by day 100 |
| Verified holders needed to evict | 5 other verified holders in distinct network groups |
| Verified-holder audit validity | 7 days |
| Verified-holder grouping | One per IPv4 /24 or IPv6 /32 |
| Eviction limit | 5% of budget per rolling 7 days |
| Eviction credit cap | The larger of one week's 5% allowance and 20 GB (two size caps) |
| Automatic-eviction block after a new client ID | 30 days |
| Automatic-eviction block after eviction-ledger loss | 7 days |
| Automatic-eviction block after a credit-epoch reset | 7 days |
| Reserve | 10% of the budget, rounded up to a whole byte (decided by TOOT-43) |
| Minimum budget | 10 GB (10,000,000,000 bytes) (decided by TOOT-43) |
| Audit block | 16 KiB; a final block shorter than 16 KiB uses its exact length |
| Priority audit set | 8 worst-scoring held datasets, plus pending eviction victims |
| Priority verified-holder target | 6 groups (5 required plus 1 spare) |
| Priority audit top-up interval | 6 hours |
| Priority audit attempts per round | 12 network groups |
| Audit refresh age | 6 days |
| Background audit rate | 1 held dataset per hour |
| Background peers per dataset | 3 |
| Background verified-holder target | 1 group |
| Audit dial timeout | 10 seconds |
| Audit handshake/piece-set timeout | 10 seconds |
| Audit unchoke timeout | 10 seconds |
| Audit block response timeout | 30 seconds |
| Audit retries | 1, after 60 seconds, only for no answer |
| Audit responses per connection | 1 |
| Self-check cycle | 30 days |
| Seed-and-leave threshold | 5 verified holders |

## Not yet specified

These are decided in principle but have no exact format. Do not invent one silently; propose it here first.

- The DHT keys and salts under which the record and key statements are published.
- The message peers in the index swarm use to pass the DHT record and stats to each other.
- How `survey` turns DHT lookups and audits into a count.
- The state-cache record layouts for holder observations, verified-holder ledgers, rescue epochs and eviction-credit epochs. Placement defines their logical contents and loss behaviour. TOOT-57, TOOT-56, TOOT-58 and the eviction implementation must propose the versioned records here before coding them.

## Open questions

- TOOT-30: the dataset and catalog layout and the `publish` inputs are proposed above. The maintainer must answer question 2 (the skip rule) and question 10 (the `publish` command line and hard-link behaviour) in writing on the pull request before those parts of the design are settled.
- TOOT-25: index entries, the hash chain, segments, the index torrent layout, and the effects of retire and void are proposed above. Questions 3, 4, 9 and 10 change behaviour and need the maintainer's explicit written answer on this pull request; questions 1, 2, 5, 6, 7, 8 and 11 are in the same review. The section becomes settled only when it is approved and merged.
- TOOT-54: holder counts, rescue timing, the audit exchange and the eviction allowance are proposed above. The maintainer answered the four decision questions in the ticket thread: question 1 uses full-claim holder counting for accuracy; question 4 accepts the rescue epoch rule; question 5 lets rescue use the reserve but never directly evict a fill dataset; question 9 accepts accumulated credit and the large-batch exception. The exact `u` boundary and reserve rule are settled by TOOT-43; listed/retired status and the retired-data allowance boundary are defined by TOOT-25 and take effect when that proposal is approved. The pull request still needs the maintainer's written approval before merge. Nothing in the proposal permits a DHT count or an unaudited peer claim to cause an eviction.
- Tested: [anacrolix/dht](https://pkg.go.dev/github.com/anacrolix/dht/v2) v2.25.0 handles BEP 44 mutable and immutable items in a static `CGO_ENABLED=0` build, including salted items, sequence updates, keyless re-puts and the 1000-byte bencoded limit. [Decision 0005](docs/decisions/0005-anacrolix-dht-for-the-dht-including-bep-44.md) accepts the library; Trumpet does not carry its own DHT client.
- Tested: [anacrolix/torrent](https://pkg.go.dev/github.com/anacrolix/torrent) v1.62.0 passes the eleven BitTorrent checks in [decision 0006](docs/decisions/0006-anacrolix-torrent-for-the-bittorrent-protocol.md) in loopback tests with `CGO_ENABLED=0`. Two caveats matter to the design: a one-block audit request uses the public lower-level `peer_protocol` package on a dedicated connection because `PeerConn` has no block-request API, and default file storage writes an embedded bbolt completion file, so Trumpet must use part-file/in-memory completion or make a later decision to allow it.
- To test: how large the index can grow before a client must sample scores instead of computing all of them. TOOT-43 gives an order-of-magnitude estimate under question 10; TOOT-78 owns the measurements and the decision.
- How does a volunteer verify a release? The GitHub account is the one remaining thing an attacker could hijack.

## References

- [Elephant design document](https://github.com/skorokithakis/elephant/blob/main/DESIGN.md): the design Trumpet starts from.
- [BEP 44](https://www.bittorrent.org/beps/bep_0044.html): signed mutable items in the DHT.
- [BEP 46](https://bittorrent.org/beps/bep_0046.html): a mutable item that points at the current torrent.
- [BEP 49](https://bittorrent.org/beps/bep_0049.html): signed torrent feeds, prior art for the index.
- [BEP 50](https://www.bittorrent.org/beps/bep_0050.html): prior art for passing updates between peers.
