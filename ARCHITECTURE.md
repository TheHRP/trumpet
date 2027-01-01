# Architecture

This is the design of record for Trumpet. Part of it is built: the [README](README.md) says which commands work today. Words in **bold** on first use are defined in [TERMINOLOGY.md](TERMINOLOGY.md).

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
- Access control or encryption in an `open` feed, the only class that works today. Every dataset there is public. [Decision 0010](docs/decisions/0010-private-feeds-encrypted-datasets-and-reader-keys.md) (TOOT-101) defines a `private` class; nothing implements it yet.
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
| `trumpet follow <address> --space <size> [--only <collection>]... [--skip <collection>]... [--accept-class <class>] [--accept-fork-history] [--data-dir <path>] [--port <port>]` | Volunteer | Stores and seeds a share of the feed. For a [fork](#fork-what-a-client-checks), first compares it with the old feed as this client saw it. Stops seeding a dataset that the operator deletes, and erases it after a 30-day quarantine. When the budget is full, it takes a better-scoring new dataset by evicting as many of its worst-scoring unwanted ones as that needs, under the [eviction rules](#evictions) |
| `trumpet drop <dataset ID> [--data-dir <path>]` | Volunteer | Erases one dataset at once and never fetches it again. Works with or without a running `follow` on the same data directory, and needs no network |
| `trumpet publish <dir> [--collection <name>] [--weight <n>] [--work-dir <path>] --feed-key <file> [--policy <file>] [--root <file>] [--key-statement <file>]... [--copy] [--no-seed] [--port <n>]` | Archive | Packs new files, appends signed add entries and writes the new index version. `--no-seed` stops before seeding or the DHT. Without it, seeds the exact index, puts the root item, ready-made key-statement items and the DHT record, then seeds every listed dataset and keeps seeding and re-putting the items until stopped |
| `trumpet publish --seed-only --feed-key <file> [--work-dir <path>] [--port <n>]` | Archive | Skips packing. Seeds the existing index and datasets and re-puts the root item, ready-made key-statement items and the current DHT record, then keeps running. It audits other holders and prints the seed-and-leave report, as [Lifecycle](#lifecycle) step 2 says. This is the restart form after a reboot. If the root item is missing and the current key is not the address hint, seeding still starts and reports that the item must be repaired |
| `trumpet publish --seed-only --status [--work-dir <path>]` | Archive | Prints the ordinary verified-holder count of every listed dataset once and exits. It needs no key, takes no lock, writes nothing and opens no network connection, so it works while another process seeds. It never says that the archive can leave |
| `trumpet publish --repair-root-item [--work-dir <path>] --feed-key <file>` | Archive | Restores `root.item` with the address hint key after a rotation, opens no network connection, and changes neither the index nor `publish-state`. The old key is accepted for this one command; the running seeder must be stopped first |
| `trumpet publish --put-item <item file>... [--work-dir <path>]` | Anyone | Puts [ready-made key-statement items](#offline-ready-to-put-items) into the DHT with no private key. With `--work-dir`, also copies them into that archive's `dht-items/`, whose seeding process puts them again. Refuses every file if one is not a complete item whose signer signed the statement in it. Of several items for one signer and kind it puts the newest, and refuses them if their transport order would hide a later statement or if two statements take the same place in key history |
| `trumpet publish --append <entry file>... [--work-dir <path>] [--feed-key <file>] [--no-seed] [--port <n>]` | Archive | Verifies offline-signed retire, delete and void entries against the current head, operator key and targets, appends them as a new segment and writes the new index version. `--no-seed` stops before the DHT record. The online form seeds the exact new index before the record and keeps seeding until stopped |
| `trumpet publish --fork <old index directory> --root <file> --policy <file> --key-statement <file>... --feed-key <file> [--work-dir <path>] [--no-seed] [--port <n>]` | Anyone starting a [fork](#fork-what-the-archive-publishes) | Verifies the old feed's index, writes the fork's first index version in a new work directory, and lists the old feed's orders after the cutoff. It never changes the old index and needs none of its keys. Without `--no-seed` it then goes online like a first publish |
| `trumpet publish --export-head <file> [--work-dir <path>]` | Archive | Exports the head, operator key and targets for offline signing; reads no private key and opens no network connection |
| `trumpet retrieve <feed address> <path regex> <dest folder>` | Anyone | Finds matching files anywhere in the feed through its catalogs, takes the latest version of each and joins split files across datasets |
| `trumpet retrieve <dataset ID> <path regex> <dest folder>` | Anyone | Fetches matching files from one dataset under their original names, joining split parts that are all in the dataset |
| `trumpet survey <address> [--format text\|tsv] [--collection <name>]... [--piece-check] [--data-dir <dir>] [--accept-class <class>] [--all] [--lookups-per-second <n>] [--connections <n>] [--checkpoint <path> \| --resume <path>]` | Anyone | Crawls the swarms and reports peer claims, optional piece checks and local verified holders per dataset and split file |
| `trumpet rebuild [--from <folder> [--offline]] [--collection <name>]... [--overwrite] [--accept-class <class>] [--port <port>] <feed address> <dir>` | Anyone | Restores every file of a feed to `<dir>/<collection>/<original path>`, from the swarm or from datasets already on disk |
| `trumpet keys` | Archive, trustees | Creates keys and root statements, creates and co-signs key statements, and inspects them offline (`keys new`, `keys root`, `keys statement`, `keys sign`, `keys show`); writes ready-to-put key-statement items (`keys item`); signs operator entries (`keys entry`). [Commands](#commands) lists the ones for a lost or stolen key |

`trumpet keys` never opens a network connection or a data directory. Its statement commands are `keys statement feed-key`, `keys statement trustee`, `keys statement operator` and `keys statement freeze`, which each read a root statement, and `keys statement veto`, which reads the statement to veto; each writes a new unsigned statement without overwriting one. A freeze takes `--feed-key` with `--feed-after`, `--operator` with `--operator-after`, or both pairs, and always `--previous`, the last good statement, with its `--sequence`. The root names no feed key, so a freeze of one cannot follow the root. `keys sign --key <private key file> --in <statement> --out <statement>` adds one signature, prints what is being signed, and refuses to replace a file unless `--in` and `--out` are the same file and `--in-place` is given. `keys item --key <private key file> --in <statement> --out <item file>` writes that signer's [ready-to-put item](#offline-ready-to-put-items). `keys entry retire|delete --dataset <dataset ID> --head <file> --key <operator key file> --out <file>` and `keys entry void --entry <entry hash> --head <file> --key <operator key file> --out <file>` sign one operator entry offline; `--previous <entry file>` chains a batch. Each prints the feed, head, kind and dataset, or the entry being voided, before it writes, and refuses a key that is not the operator named in the handoff. `keys show <file>` prints a root statement or key statement in plain words: its kind, fields, Statement ID, feed address when a feed key hint is available, and each signature as `valid` or `INVALID`; with `--root` and any earlier `--statement` files it also reports whether the statement's threshold is met. It says in plain words what a freeze does. It also displays an entry file: kind, entry hash, previous hash, target and signature validity. The `--sequence`, `--previous`, `--after` and `--activation` flags carry the version-1 fields of the same names.

`follow` takes `--only` and `--skip` with collection names. A volunteer can decline a collection but cannot pick datasets by popularity, which would leave obscure data with no copies. Each followed feed has its own disk budget, so one feed cannot crowd out another.

`follow` starts in this order, and any failure stops it with a non-zero exit code:

1. Parse and check every argument, before touching the disk or the network. `--space` is a whole number directly followed by a decimal unit, `G` or `T` (`GB` and `TB` mean the same). A missing unit, a fraction, a binary unit such as `GiB` and a budget under the minimum are refused.
2. Open the data directory and read the durable files.
3. Load, verify and seed the index an earlier run left. The address fixes the class and the policy, so this does not look the feed up in the DHT, and the loop in step 7 looks for a newer index. With no such index, make one feed check. The [record message](#index-swarm-record-message) is registered first, so that peers met now can pass records once the loop runs. If the feed's root item, key statements or record is not in the DHT yet, or the DHT cannot be reached, wait and try again as [When the DHT is unreachable](#when-the-dht-is-unreachable) says. A record that fails its checks counts as missing, because the archive can replace it. Any other failure that leaves no verified index stops the command, because there is then no verified policy to show. If the root statement did verify and names a class this release does not implement, the error names that class: such a class can have an index layout this release refuses.
4. Print the feed address, the class and the whole content policy.
5. Apply the class gate, described under [Trust](#trust). Nothing but the index has been fetched.
6. Print what a volunteer should know: the IP address is visible to peers, the volunteer carries the responsibility for what the feed lists, and `trumpet drop` removes any dataset at once.
7. Record the budget and collection choices, then run the feed check loop until interrupted. The loop also downloads and seeds datasets, as [The hold step](#the-hold-step) describes.

An interrupt stops the client cleanly and releases the data directory. A second interrupt ends the process at once.

If a `follow` already runs on the data directory, step 2 hands the feed to it instead, as [A second `follow`](#a-second-follow) says. Steps 3 to 7 then happen there, and the new command shows what steps 4 to 6 print.

### Other programs in this repository

This document designs `trumpet`. [Decision 0008](docs/decisions/0008-brass-family-one-repository-several-static-binaries.md) (TOOT-104) says how other programs may be built beside it, and none exists yet. [Decision 0009](docs/decisions/0009-trombone-workstreams-membership-and-task-lifecycle.md) (TOOT-105) designs Trombone. Three things hold whatever is added:

- `trumpet` stays one static binary with the behaviour described here. It contains no **Trombone** package and never starts another process.
- Nothing in a feed can make a machine run code.
- Another module never opens Trumpet's data directory, and Trumpet never opens another module's.

## Data directory

Everything a volunteer's client keeps is in one data directory. This section specifies that directory, the state file, and the durable files that hold what a rescan cannot recover. The byte formats of statements, segments, DHT records and index-swarm messages belong to their own tickets.

The maintainer accepted the recommended defaults for the three cross-cutting choices: the split between the state file and durable files ("The state file is a cache"), one data directory for several feeds (question 6), and what a budget counts (question 7). The alternatives remain recorded below.

### Location and marker (questions 1 and 2)

The default data directory is `trumpet-data` in the volunteer's home directory (`$HOME`, or the platform equivalent), so it is `~/trumpet-data` on Unix. `--data-dir <path>` overrides it for every command that opens the data directory. There is no environment variable, working-directory fallback, search path or second location. A data directory in the current working directory is the alternative; it is rejected because running the same command from another folder would create a different client. A per-user OS data directory such as `~/.local/share/trumpet` or `~/Library/Application Support/Trumpet` is rejected too: it hides the folder and differs between systems. The client prints the resolved path at startup. If the home directory cannot be determined, the client asks for `--data-dir` rather than guessing.

One folder is the whole footprint. The client writes nowhere else: nothing in the home directory outside it, no OS cache or temporary directory, no config file and no helper state. To stop donating space, the volunteer stops `follow` and deletes the data directory. That removes every dataset, index, key, timer, log and preference, and there is no second copy to clean up. If the folder disappears while `follow` is running, the client stops rather than recreating it or writing a replacement. Before every operation `internal/store` checks that the path still leads to the folder it opened and that the marker is there. It creates subfolders through its open handle on that folder, not by path. `internal/swarm` makes the same folder check before it writes a downloaded block, because the BitTorrent library creates missing folders. A folder that has gone is final, not a failed check to retry, even if it comes back: `Run` returns the error when the current check ends, and a folder that disappears between two checks is noticed at the next one. The volunteer starts `follow` again.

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

`internal/store` is the one place that opens this directory and builds paths in it. It resolves every relative path against the canonical data-directory path and refuses a result outside it, including through a symbolic link or a dangling symbolic link. It validates dataset IDs as 40 lower-case hex characters before building a dataset path, and its single delete function takes a dataset ID, never a caller-built path, removes that dataset's active, quarantined and partial copies, and does not follow links. The archive's separate publish work directory belongs to TOOT-37. Private-key files are explicit output at the path the caller names, not part of this directory: `internal/keys` writes one and removes only that same new file when its write fails (TOOT-83).

### Layout (question 3)

Datasets sit directly under the data directory as `<data directory>/<dataset ID>/`, as in Elephant. A dataset ID is the 40-character lowercase hex BitTorrent v1 info hash. `<feed address>` is the canonical lower-case feed-address text, one path-safe component; a typed upper-case address or surrounding whitespace is normalized before any path is built. The root Statement ID is the feed's identity in signed data. The store rejects an address that is not a single confined component. `<hash[0:2]>` is the first two hex characters of a file's SHA-256, and `<file hash>` is the whole hash.

**D** means durable: a rescan reuses it and cannot recreate it, and losing it changes behaviour as the table below says. **R** means rebuilt by rescan: startup rediscovers or recreates it. Public data marked R is refetched if it is missing, so losing it costs time and bandwidth, not a volunteer's instruction. The quarantine payload is D because its location is the record that it must not be seeded and is waiting for erasure.

```
<data directory>/
├── trumpet-data-dir                     D  marker
├── lock                                 R  empty file; the lock itself is kernel state
├── client-id                            D  random client ID and its creation time
├── first-seen                           D  when each entry first counted here, and when each key statement was first seen
├── waits                                D  append-only erase clocks, and starts and ends of waits (TOOT-71)
├── drops                                D  append-only local drop list
├── drops.blocked                        D  fail-closed latch; exists only after drop-list loss
├── evictions                            D  append-only eviction ledger
├── state                                R  global state cache
├── state.tmp                            R  exists only during an atomic state write
├── control/                             R  short-lived command handoff
│   ├── <token>.request                  R  a follow or drop request
│   ├── <token>.ack                      R  the running client's answer
│   └── <token>.*.tmp                    R  exists only while one of them is written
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
        ├── index.torrent                R  cached metadata for the current index
        ├── index/                       R  index versions and the current pointer
        │   ├── current                  R  atomic pointer to the verified version in use
        │   ├── <index info hash>.torrent R cached metadata for one index version
        │   ├── <index info hash>/       R  one index torrent payload
        │   └── .scratch-<index info hash>/ R temporary candidate and one-shot staging
        ├── root-item                    R  cached signed root item, when held
        ├── dht-record                   R  last verified DHT record item, ready to re-put
        ├── key-statement-items/         R  complete signed statement transport items, the newest per target
        │   └── <BEP 44 target>.dht-item R  one key-statement item ready to re-put
        └── key-statements/              R  verified key-statement files by Statement ID
            └── <statement hash>         R  one key statement
```

`index/` holds one directory per index version, named by that version's 40-character lower-case info hash. Each `index/<info hash>/` is one index torrent's payload, including its root statement, segments and key statements; its internal names are specified with those formats in TOOT-19 and TOOT-25. A candidate is fetched into its own version directory while `index/current` still names the held version. The pointer is a `trumpet-index-pointer 1` line, the info hash line and a final newline. It is replaced atomically only after follow-side verification, and it is always treated as a locator rather than proof: the follow side verifies the named version's metadata and complete contents before using them. `index/<info hash>.torrent` caches the metadata of one version, so a candidate cannot corrupt the metadata of the version still in use; `index.torrent` remains the cache for the current version. Store cleanup removes only the exact version directory and its metadata sidecar, and leaves the pointer, other versions and unknown files alone. A dataset folder holds every file its torrent lists and no private staging files. Partial downloads never sit inside a complete dataset folder.

`root-item` is a rebuildable cache of the complete signed root item. Its absence never blocks a returning follower's key refresh when the root in a verified index is already held. `key-statement-items/<BEP 44 target>.dht-item` holds complete transport items, while `key-statements/<statement hash>` holds the statement files themselves; neither is trusted until the root and key-history checks accept it. The client never deletes a statement file, whatever its kind.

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
| When each entry first counted for this client, and when it first saw each key statement | `first-seen` | Fork-age checks lose their times, and so does a quarantine or succession that has no line in `waits` yet | Record a missing time as "now" when the item is next processed; for an item with a pending timer already known, record "now" when the loss is detected. Every 30-day wait without a line in `waits` restarts in full; a line in `waits` stays valid. Never use an earlier deadline from the state cache. A fork cannot prove that old history is older than the rebuild |
| When each delete or void first counted, and when each succession wait started and ended | `waits` | Erase clocks and finished waits lose their times | Write a new file holding its header and a `lost` line under a temporary name, flush it, rename it and flush the directory, and only then go on. Every erase clock starts again now. Every delayed replacement first seen before the loss is **recovering**, as the state table under [Succession, veto and trustee replacement](#succession-veto-and-trustee-replacement) says |
| Datasets the volunteer locally dropped | `drops` | A dropped dataset could be fetched again | Fail closed: create `drops.blocked`, keep seeding what is held, and download no dataset not already held. Warn on every start. No timer clears the latch |
| Whether the drop list is trustworthy | `drops.blocked` | If `drops` is still missing, the next start recreates the latch. If `drops` was restored, there is no need for it | The latch is removed only by the volunteer, after restoring `drops` or deliberately creating a valid empty list and accepting that old drops may be fetched again |
| Bytes evicted per feed in the last 7 days, and evictions whose erase is not complete | `evictions` | The 5% weekly eviction limit could reset, and a victim that a crash left on disk is served again | Disable automatic eviction for 7 days and write a new file with a `blocked-until` record: under a temporary name, flushed, then renamed, so that a crash never leaves a ledger that looks empty. Other erase paths are unaffected. A victim still on disk is an ordinary held dataset, and needs a new eviction. If no feed lists it any more, no eviction can choose it, and only `trumpet drop` removes it |
| Which datasets are in quarantine, and their bytes | `quarantine/<dataset ID>/` | If the folder is gone, the data is gone. If the reason is unavailable, the client cannot safely time the erase | Never move a quarantined dataset back to active just because state is missing. Re-read the feed indexes and `waits`; a lost erase clock restarts 30 days. If no delete entry can be verified, leave it in quarantine, unseeded, with no erase timer. A later entry that lists it again restores it from disk while it is still there; after erasure it is fetched normally |
| Which feeds have history on disk | `feeds/<feed address>/` | That feed's index, key statements and quarantine reasons disappear; the client cannot rebuild them locally | Leave every shared `<dataset ID>/` folder untouched. Re-run `follow` to follow the feed again. A feed is never followed just because its folder exists, and budgets are command-line inputs that are never guessed after a restart |

Three details keep the loss rules safe:

- A first-seen time, or a time in `waits`, in the future relative to the client's clock counts as "now" for elapsed-time calculations. Setting the clock back cannot shorten a wait.
- The state cache may hold a deadline for display, but it never overrides a durable `first-seen` or `waits` record. Losing a record can delay an erase, never bring one forward.
- A future-dated eviction-ledger entry counts as "now" in the rolling seven-day window, and a future `blocked-until` stays blocked. Setting the clock back cannot restore eviction allowance or clear a block. A block that starts while the clock is already set back is different: [question 9](#9-the-eviction-allowance-question-9--answered) says when it starts again, and where that ends. Rebuilding a damaged ledger preserves every longer `blocked-until` found in it, for the same feed or for all; a loss can only extend a block.

Audit evidence, verified-holder counts, holder samples, rescue epochs, DHT sequence numbers, last feed-check times and self-check progress are also unrecoverable by a rescan, but they are not durable. They live in the state cache. Losing them means re-auditing, re-fetching or re-checking, which can delay a rescue or eviction but cannot trigger an erase. Rescue epochs end when their samples are lost. An eviction-credit epoch also lives in the state cache; losing it starts the 7-day eviction block described under Placement rather than guessing an older epoch.

### State file layout (question 4)

The root `state` and each `feeds/<feed address>/state` use the same versioned text format. The first line is exactly:

```
trumpet-state 1
```

Each following line is one record: a record type, an optional key, then tab-separated `name=value` fields. IDs are lowercase hex, integers are decimal, and values contain no whitespace. `<entry hash>` and `<statement hash>` are the hashes defined by the entry and statement formats, written as lowercase hex; those byte layouts belong to TOOT-25 and TOOT-19. Blank lines are ignored. A later duplicate of a record replaces the earlier one. Writers sort records by type and key. These are the records defined now:

| File | Record | Fields | Meaning; rebuildable unless it says otherwise |
| --- | --- | --- | --- |
| root `state` | `dataset <dataset ID>` | `bytes=<n>`, `complete=yes` or `no`, `last-check=<unix seconds>` | Presence and size of an active dataset, and when its pieces last passed a full check. `bytes` is logical file size, which is physical size while hard links are out of scope |
| root `state` | `audit <dataset ID>` | `passed=<n>`, `failed=<n>`, `no-answer=<n>`, `priority=<unix seconds>`, `background=<unix seconds>` | How this client's audits of other holders ended, for reporting only, and when the last audit round of each kind started, `0` for never. The record exists from the first round, so without it nothing is known about the dataset, and an `audit-pass` for it is ignored. Not rebuildable: if lost, every count starts from zero |
| root `state` | `audit-pass <dataset ID>/<network group>` | `peer=<IP:port>`, `time=<unix seconds>`, `renewed=<unix seconds>` | The last audit a network group passed for the dataset, the address that passed, and when the round that was to renew the pass started, `0` for not yet. The group is written as a prefix, such as `45.33.22.0/24` or `2600:1f00::/32`, and must be the public group of `peer`. These records are the verified-holder ledger. A fail removes the group's record. Not rebuildable: the client audits again |
| root `state` | `audit-own <network group>` | none | A public network group that an audit showed to be this client's own. It is never counted. Not rebuildable: if lost, the client has to learn it again, but the `audit-pass` records are then lost too |
| root `state` | `audit-clock` | `time=<unix seconds>` | The latest clock reading of the audit ledger. If the clock is behind it, the passes move back by the difference, as [question 7](#7-audit-schedule-question-7) says. Not rebuildable: if lost, the `audit-pass` records are then lost too |
| archive work directory `state` | `leave-retry` | `time=<unix seconds>` | The earliest time of the archive's next leaving attempt, after one that failed. A time more than 7 days ahead comes from a clock that was set back, and is ignored. Not rebuildable: if lost, the next attempt may start as soon as the ordinary counts allow it, and it needs the whole post-stop check all the same |
| root `state` | `holders <dataset ID>` | `start=<unix seconds>`, `counts=<n>,<n>,...` | Holder samples of one candidate: one count for each 24-hour slot in a row, from the slot that begins at `start`, at most eight. Empty `counts` means that the slot at `start` had a lookup that gave no count. Not rebuildable: if lost, there is no estimate until seven new slots have passed |
| root `state` | `rescue <dataset ID>` | `start=<unix seconds>`, `joined=no`, `yes` or `done` | A [rescue](#rescues) of one candidate. `start` is when its day 1 began, or `0` when the rescue is over and only its download is left. `joined=yes` means that the download has begun and has to be completed. `done` means that this client held the dataset at or after its turn, so it does not join this rescue again. Not rebuildable: if lost while the estimate is still below the floor, day 1 begins again with the last seven-slot window; a download that is not complete goes on only if its turn comes again |
| root `state` | `eviction-credit <feed address>` | `start=<unix seconds>`, `budget=<n>`, `entries=<n>`, `loss=<unix seconds>`, `clock=<unix seconds>`, `behind=<yes or no>` | The feed's [eviction-credit epoch](#9-the-eviction-allowance-question-9--answered): when it started, the budget credit accrues from, and how many entries of this feed the `evictions` file held then, erase-complete entries included. `loss` is the end of the block that the ledger held for every feed when the epoch started, or 0; another value there now means that the ledger was lost since. `clock` is the latest clock reading, updated at least once an hour while the client looks for evictions. `behind` is `yes` when the epoch started while the clock was behind that reading. Not rebuildable: if lost, a new epoch starts and eviction is blocked for 7 days |
| root `state` | `eviction-replacement <feed address>` | `dataset=<dataset ID>`, `tries=<n>`, `bytes=<n>` | The replacement of the feed's next eviction, from just before its download until the reserve is free again or it is [given up](#evictions). `tries` counts the failed tries in a row that brought no new verified piece, and `bytes` is the most bytes in verified pieces that any try saw. A record without them, from an earlier build, counts as 0 and 0. Not rebuildable: if lost, a partial download is an ordinary one, and a complete replacement is an ordinary held dataset whose space the next replacement needs too |
| root `state` | `eviction-retry <dataset ID>` | `time=<unix seconds>` | The earliest time of the dataset's next stop-and-check, after one that found too few holders. A time more than 7 days ahead comes from a clock that was set back, and is ignored. Not rebuildable: if lost, the next stop-and-check may come sooner, and it needs the whole check all the same |
| root `state` | `eviction-given-up <dataset ID>` | `time=<unix seconds>` | When the dataset was last [given up](#evictions) as a replacement. It is passed over for 7 days, and then comes after the datasets that were never given up or were given up longer ago. A time in the future comes from a clock that was set back: the dataset is not passed over, but comes last. The record goes when a dataset folder of it goes. Not rebuildable: if lost, the dataset may be staged again sooner |
| per-feed `state` | `index <index info hash>` | `sequence=<n>`, `checked=<unix seconds>` | Last verified index and when it was checked |
| per-feed `state` | `record` | `key=<feed key>`, `sequence=<n>`, `fetched=<unix seconds>` | Last verified DHT record for that feed key |
| per-feed `state` | `budget` | `bytes=<n>` | The `--space` of the last `follow` that passed the class gate. A record only: `follow` never reads a budget from here |
| per-feed `state` | `only <collection>`, `skip <collection>` | none | One record for each `--only` and `--skip` of that same `follow`. A record only, replaced as a whole by the next one |
| per-feed `state` | `quarantine <dataset ID>` | `entry=<entry hash>` | Which delete entry explains a quarantined dataset for this feed; rebuilt from the index where possible |

The `key` in a `record` is the feed public key in the common base32 encoding. It makes the cached sequence specific to one feed key. A verified feed-key change leaves the old key's record in the cache but makes its sequence inapplicable to the new key.

Unknown record types and unknown fields are ignored on read and preserved verbatim when the file is rewritten. This is how audit records and later additions can arrive without a format break. A record needed for safety belongs in a durable file, not here.

A state file with an unsupported version, bad syntax or an unreadable body is treated as missing, reported, and rebuilt by rescan. It is never trusted in part. Replacing it is safe because it is only a cache.

Every write is replace-and-rename in the same directory: write `state.tmp` (or the per-feed `state.tmp`), flush it, rename it over `state`, then flush the directory. A crash leaves either the old complete file or the new complete file. Temporary files are never read as state.

The durable files also have versioned headers: `trumpet-client-id 1`, `trumpet-first-seen 1`, `trumpet-drops 1`, `trumpet-drops-blocked 1` and `trumpet-evictions 1`. A durable file with an unknown header is treated as lost under its loss rule, never as empty. `client-id` holds its header, 32 random bytes as 64 hex characters, and `created=<unix seconds>`. `first-seen` and `evictions` are append-only lines with the same tab-separated `name=value` style: `seen=<unix seconds>` with `entry=<entry hash>` or `statement=<statement hash>`, and `time=<unix seconds>` with `feed=<feed address>`, `dataset=<dataset ID>` and `bytes=<n>`. [Compromise and fork](#compromise-and-fork) adds one more append-only file, `waits`, with the header `trumpet-waits 1`. Its lines are `counted=<unix seconds>` with `entry=<entry hash>` and `signer=<operator key>`, `started=<unix seconds>` or `ended=<unix seconds>` with `statement=<statement hash>`, or `lost=<unix seconds>`. A line is flushed before the client acts on it. A torn final line is ignored; any other invalid line means the file is lost. It is a separate file so that a client that does not know it leaves it alone; `first-seen` does not change. A line `blocked-until=<unix seconds>` in `evictions` blocks eviction for every feed until then. The client writes one after the file was lost, and it also ends every feed's eviction credit. No eviction is recorded while a block is active, also when the loss is found only at that moment. A line `blocked-until=<unix seconds>` with `feed=<feed address>` blocks only that feed. The client writes one when a new eviction-credit epoch of the feed starts, and it leaves the credit of other feeds alone. A reader that does not know the `feed` field takes it for a block of every feed, which can only delay an eviction. An eviction whose files are gone gets a second line in `evictions` with the same feed and dataset, the time, `bytes=0` and `erased=yes`. It counts no bytes. Every other line has more than zero bytes. A line that breaks this rule, or one with `erased` that follows no open eviction of its dataset, means the file is damaged and so lost. Otherwise a damaged line could erase a copy that was downloaded again. The client writes it only after the removal of the folder is flushed to disk, so that a power loss cannot bring the dataset back. Windows is the exception: a directory cannot be flushed there, so after a power loss an evicted dataset may come back. The client then holds and serves it like any other until it is evicted again. The maintainer accepted this for now (TOOT-151). A dataset whose last line has no `erased=yes` was evicted, but its erase is not known to be complete, so the client completes it. Without the second line, a restart could not tell that from a copy it downloaded again later. `drops` has its header and one `dataset=<dataset ID>` line per drop. `drops.blocked` holds `created=<unix seconds>` and `reason=drops-missing`. Each append is one flushed write. A torn final line in `first-seen` is ignored; any other invalid line means that durable file is lost and its loss rule applies. A torn line in `drops` or `evictions` is treated as loss, because ignoring it could fetch a dropped dataset or permit too much eviction. Safety timestamps (`seen`, `time`, `blocked-until`, `client-id` `created`, and `counted`, `started`, `ended` and `lost` in `waits`) are nonnegative Unix seconds no greater than 9223371974719179007. A larger value is invalid and triggers the containing file's loss rule; safety-window checks use raw Unix seconds so an out-of-range `time.Time` cannot wrap and look old.

### Rescan (question 9)

A rescan never reads every piece by default. A full check of 200 GB can take hours, so it happens only when the state cache cannot vouch for a dataset or when the normal 30-day self-check is due.

On startup the client:

1. Opens and locks the data directory, then reads the durable files and applies their loss rules before any network or destructive action.
2. Reads both state files. For each root `<dataset ID>/`, it checks the expected file names and sizes from the cached torrent, without reading the file contents. If state says the dataset was complete, the files and sizes match, and the torrent metadata matches the ID, the dataset is present and may seed at once. A due 30-day piece check is scheduled in the background, as it is during normal running. The `dataset`, `audit` and `audit-pass` records of a dataset whose folder is gone are removed.
3. If the state file is missing, or its record is absent or says `complete=no`, the client marks the dataset unverified. It checks every piece in the background and does not seed that dataset or count it as a holder until the check passes. This is the slow path after state loss. It is deliberate: presence-only seeding could serve corrupt bytes, while a full check on every start would make every restart slow.
4. Refetches missing torrent metadata by dataset ID before it can check or seed that dataset. A torrent that does not match the ID is discarded. Unknown files and malformed folder names are ignored for placement but still count as disk use; they are never deleted by rescan. No dataset path may be a symbolic link or resolve outside the data directory: such a dataset is not seeded, and the client leaves it for the volunteer rather than reading, repairing or deleting through the link.
5. For `partial/<dataset ID>/`, verifies only the pieces recorded as complete before resuming. A partial dataset is never held, seeded or counted as a copy. Discarding a partial download loses bandwidth, not a dataset copy.
6. Rebuilds each per-feed state from `feeds/<feed address>/`, validating the index version named by `index/current` against its info hash and refetching what is missing. The pointer is not trusted by itself: a version it names is used only after its metadata and complete contents verify. For each `quarantine/<dataset ID>/`, it looks for the delete entry in the feed indexes. It never seeds a quarantined dataset and never moves one back to active unless a later entry lists it again. If the delete entry cannot be verified, the dataset stays quarantined with no erase timer.
7. Applies the normal timers only after the durable `first-seen` and `waits` records and the quarantine reasons agree. Rescan itself erases nothing.

A dataset that fails its piece check is incomplete, not held. The client downloads the bad pieces again and seeds it only after it verifies. This is also how silent disk damage is repaired during the ordinary 30-day cycle.

### One process, the lock, and `drop` (question 5)

There is one `follow` process per data directory. It takes an exclusive operating-system lock on `lock` for its lifetime. The lock is released by the kernel when the process exits or dies; the file remaining on disk does not mean the directory is in use. The lock holder is the only process that writes dataset state or deletes files. Short-lived commands have two narrow exceptions while it runs: they may append to `drops`, and they may write transient files in `control/`.

The implementation uses `flock(2)` on Linux, macOS and FreeBSD and `LockFileEx` on Windows, with no cgo and no helper process. On Unix the lock belongs to the open file description; on Windows it is an exclusive byte-range lock tied to the file handle. Both forms fail at once when another client holds the lock, and the kernel releases the lock on `Close`, process exit or process death.

`trumpet drop <dataset>` works in both cases:

- **No running client.** It acquires the lock, appends the dataset ID to `drops`, flushes it, then erases the active dataset, any quarantine copy and any partial download through the store's single delete function, and releases the lock. If the dataset is not held, the ID is still recorded.
- **A running `follow`.** The short-lived `drop` does not delete anything. It appends and flushes the drop list first, then writes `control/<token>.request` naming the appended offset and waits for `control/<token>.ack`. The running client notices the request (and, independently, new drop-list lines), stops seeding the dataset, erases it at once, and acknowledges the offset. Local drop is immediate by design. If the wait times out, the drop is still durable: the running client or the next startup applies it, and `drop` says so rather than reporting a false success.

The details, fixed by TOOT-53:

- **Time.** The running client looks for drops when it starts and then every second, also while it still waits for its feed. A drop first ends a running download or piece check of that dataset. `drop` waits up to 30 seconds for the answer. While it waits it also tries the lock, so it does the work itself if the other process has stopped.
- **What a drop names.** One dataset ID, in lower case; not a name, a collection or a pattern. A catalog is a dataset and can be dropped. An index cannot: the ID of an index version on disk is refused before anything is written.
- **What it erases.** `<dataset ID>/`, `quarantine/<dataset ID>/` and `partial/<dataset ID>/`. The cached public metadata, `torrents/<dataset ID>.torrent`, stays.
- **Data directory.** `drop` never creates one. A folder that is missing, empty or not Trumpet's is refused.
- **An erase that fails.** The running client tries it again every second, and at once when a download or piece check ends. It answers with the reason after three failed tries that are each at least a second apart. `drop` then prints it and exits with code 1. A later start of `follow`, or the same drop again, also finishes it.
- **Overlapping drops.** The client keeps the result of an erase until its first look for drops that is at least a second later, so every `drop` that overlaps the erase gets the same answer.
- **A lost drop list.** With a client running, `drop` refuses, because only the lock holder may replace the list. With no client running it records the drop in a new list and leaves `drops.blocked` in place.
- **No way back.** There is no command that takes a drop back.

Both control files are text: a header line, then `name=value` lines in which the value runs to the end of the line. Readers ignore names they do not know. Each file is written under a temporary name and renamed. `<token>` is 32 random lowercase hex characters.

| File | Header | Lines |
| --- | --- | --- |
| `<token>.request` of a drop | `trumpet-control-request 1` | `dataset=<dataset ID>`; `offset=<n>`, the size of `drops` in bytes once it holds the drop |
| `<token>.ack` of a drop | `trumpet-control-ack 1` | `offset=<n>`, copied from the request; `found=yes` or `no`, whether any file of the dataset was on disk; `freed=<bytes>`; and `problem=<text>` only when the erase failed |
| `<token>.request` of a follow | `trumpet-control-request 1` | `follow=<feed address>`; `space=<bytes>`; and, only when given, `only=` and `skip=` with collection names separated by spaces, which no name can hold, `accept-class=<class>` and `accept-fork-history=yes` |
| `<token>.ack` of a follow | `trumpet-control-ack 1` | `state=waiting`, `following` or `refused`; `problem=<text>`, the reason of a wait or a refusal; and `class=<class>` with `policy=<base64>`, the exact bytes of the content policy, and `report=<base64>` and `warnings=<base64>`, the lines of the [fork check](#fork-what-a-client-checks) for standard output and standard error, once the feed has verified |

A request with a `dataset` is a drop, and one with `follow` is a feed. A client that does not know `follow` skips it. A drop request is not an instruction by itself: the client erases only what `drops` names. The client removes the request it has answered, and the command removes the answer it has read. A command that crashed can leave a file behind, so the client removes files in `control/` that are older than an hour when it starts.

The append happens before the erase in both cases. A crash can therefore leave a dropped dataset on disk, but it can never make the client fetch it again. Two concurrent drops append whole lines with one flushed append each. The dataset ID is validated as one dataset ID before any path is built; a path-like ID is refused before anything is written.

#### A second `follow`

A second `follow <address> --space <budget>` while one is running uses the same handoff: it writes a request, the running client adds or updates that feed and acknowledges, and the short-lived process exits. This is how one process follows several feeds without a config file. After a restart the volunteer repeats the `follow` commands; the data directory supplies the history, not the budgets.

The details, fixed by TOOT-125:

- **Who does what.** The running client has the swarm client, so it looks the feed up, verifies it and applies the class gate and the fork check, with the `--accept-class` and `--accept-fork-history` of the request. The command has the volunteer's terminal, so it shows the class, the whole content policy, the result of the fork check and the notes of step 6. All of these but the notes travel in the answer. The client checks every value of the request again.
- **Order.** The client writes `following` before it fetches the first dataset. If the command has taken its request back by then, the feed is not followed. A final answer that cannot be written is tried again for as long as the command waits. As with the first feed, the command asks no question.
- **Time.** The client looks for requests every second, also while it still waits for its first feed. It answers `waiting` at once, and again with each new reason, until the feed is found. The command gives up when there is no answer at all within 30 seconds, for example from an older version. After a first answer it waits until the feed is found or it is interrupted. Either end takes the request back, and the client then drops the lookup. A command that is killed cannot do that, so a waiting command writes its request again every 10 seconds, and the client ignores a request that is a minute old by the file's modification time. It also ignores one that has its final answer already.
- **A client that stops.** While it waits, the command also tries the lock. If the client has stopped, the command follows the feed itself, as a first `follow` does. A request that a starting client removed as old is written again.
- **A feed that is followed already.** The request replaces its budget and its `--only` and `--skip` lists. Two addresses with the same root statement and another feed key hint name the same feed. A changed budget starts a new eviction-credit epoch, as after a restart. While another command still looks the same feed up, the request waits for that.
- **What it cannot do.** `--port` has no effect on the running client. No command removes a feed: restart without it.
- **A feed that fails.** A feed that does not verify, or does not pass the class gate or the fork check, ends only its own command. The client goes on while it has another feed.

While more than one feed is followed, each line about one feed begins with the first 8 characters after `trumpet1-` of its address, in brackets. Lines about the handoff itself name the whole address instead.

### More than one feed (question 6)

**Decided: one data directory for all of a volunteer's feeds**, one process, datasets shared by ID, and per-feed subfolders for index and state. The alternatives were:

- **One directory per feed.** Simple isolation, but a fork no longer finds the old feed's datasets, and two feeds holding the same dataset store it twice. That contradicts "a fork costs volunteers nothing" unless the directories share hard links, which question 8 defers.
- **One shared directory, one process per feed.** Rejected. Concurrent writers would race on placement, eviction and the shared dataset folders; the single lock exists to prevent it.
- **One shared directory, per-feed dataset copies or hard links.** Rejected for the first version for the same reasons as question 8.

Under this layout:

- The client ID, first-seen log, `waits`, drop list and eviction ledger are client-wide. A local drop applies to every feed, and a fork can read the old first-seen history even if the old feed's folder is gone.
- Each feed has its own `feeds/<feed address>/` for its index, DHT record, key statements and state cache. The index is always held and seeded by every follower, outside scoring.
- A dataset listed by two feeds is stored once at `<data directory>/<dataset ID>/` and seeded in both swarms. It counts once against each feed's budget. Neither feed subsidises the other, and the sum of budgets is a conservative bound on disk use.
- A signed delete from one feed marks the dataset deleted for that feed at once. The swarm is per dataset ID, so a copy held for another feed is still seeded and counts for both. The dataset stays active while any other followed feed still lists it. It moves to `quarantine/` only when no followed feed lists it, and then seeding stops. A later entry in any of those feeds, including a fork, moves it back and verifies it before seeding. If several feeds have deletes pending, the physical erase waits for the latest applicable 30-day timer. This can only delay an erase. Local drop still acts at once. An emergency erase acts at once only when no other followed feed lists the dataset or has its own delete of it still waiting (TOOT-72, [Emergency erase and local drop](#emergency-erase-and-local-drop)). If another feed's index cannot be read, the client waits rather than guessing that the dataset is unreferenced.
- An eviction for one feed never takes a dataset that another followed feed wants. It may take one that others only list. It uses the allowance of the feed it is for.
- Until a followed feed's index is known in this run, no dataset is quarantined, erased after a delete, or evicted for another feed: it might be listed there.
- Nor is anything erased after a delete, evicted, or erased as a given-up replacement for one feed while another feed is being looked up, runs a feed check, or knows of a newer index that it has not planned with yet. A quarantine does not wait for these. It can be undone, and a lookup may never end.
- After a start, a feed whose folder is in `feeds/` but whose `follow` command has not been repeated may still come back. For the first hour of a run, while there is such a folder, nothing is erased after a delete, nothing is evicted, and no given-up replacement is erased. Otherwise a dataset that only that feed kept could be erased minutes after a restart, because the 30 days of the other feed's delete are long over. After that hour, a feed that is not followed protects nothing. A quarantine still begins at once, and ends when the feed comes back.
- The holder samples and the rescue of a dataset that no followed feed lists stay in the state cache, because after a restart its feed may not be followed again yet.
- Whether a dataset is refused for a bad torrent is decided per feed, because the size in one feed's add entry must not keep another feed from holding the dataset.
- One hold step serves all feeds. It runs the plan of one feed at a time, so two feeds never decide about the same copy at once. Announces, holder samples, audits, self-checks and stop-and-checks are shared; the 4 download places are per feed.
- A dataset no longer listed by a feed stays on disk; it is not free space just because an index dropped it. Eviction does not choose it, because it is not served and so cannot pass the stop-and-check. The volunteer can remove it with `trumpet drop`.

### What the budget counts, and the smallest budget (question 7)

**Decided: a budget is a cap on everything the client writes for that feed**, as Elephant's allocated space is, with the reserve inside the budget.

Counted against a feed's budget:

- Its held dataset folders, whether currently listed or not, at logical file size, including catalog datasets. A shared dataset counts in full against each feed that lists it. A held dataset that no feed lists stays charged to the feed that last listed it; if that feed is no longer followed, it becomes unattributed and counts against every remaining feed until it leaves the disk.
- Its quarantined datasets, in full against every feed whose delete is pending, and its partial downloads, in full against every feed that uses them.
- Its index, torrent metadata, DHT record, key statements and per-feed state.
- A conservative full share of the client-level marker, client ID, logs, ledger and control files. They are tiny, but nothing is silently outside the volunteer's disk allowance.
- The reserve as unwritten headroom: fill may use at most `budget - reserve`. It is not an extra charge on top of the budget. TOOT-43 fixes the reserve's size.

A log is append-only, so a dataset that a feed listed once stays in its log. "Listed" here therefore means named by any add entry in the log, also when it is deleted now.

Unattributed files found in a marked data directory count as disk use too, because the volunteer's disk is what matters. They are charged in full to every feed and are never deleted just because they are unknown.

At the storage layer, `internal/store` reports the logical bytes in each active dataset folder and the total across the data directory. It sums logical file sizes without following symbolic links: a link contributes only its own size, never its target's bytes. This is the raw measurement that the per-feed budget accounting above charges.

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

A client trusts keys, never a hostname. The feed address is text carrying the hash of a root statement and a feed key hint. The root statement lists the trustee keys (five to start with), the operator key, the feed's class and the hash of its written content policy. Only the hash is trusted; everything else is verified back to it. [Keys, statements and feed addresses](#keys-statements-and-feed-addresses) fixes the exact bytes and the bootstrap checks.

```mermaid
flowchart LR
    T["Trustee keys<br/>independent parties, offline"] -- "freeze at once,<br/>replace after 30 days" --> O["Operator key<br/>the archive, offline"]
    O -- "can replace" --> F["Feed key<br/>ingest machine, online"]
    F -- "signs" --> R["DHT record<br/>sequence number and<br/>index info hash"]
    O -- "signs retire,<br/>delete, void" --> I["Index torrent<br/>append-only log"]
    R -- "points to" --> I
    I -- "lists" --> D["Datasets<br/>public torrents,<br/>up to 10 GB"]
```

| Key | Held by | Kept | Can do |
| --- | --- | --- | --- |
| Feed key | The archive's ingest machine | Online | Append datasets to the index |
| Operator key | The archive | Offline | Retire or delete datasets, void entries, replace the feed key, veto a succession or a delayed trustee replacement |
| Trustee keys (5 to start with) | Independent parties, each a person or an institution | Offline | More than half can freeze a feed or operator key at once, or replace the operator key or a trustee key after a delay. At least four fifths can replace either at once. For five trustees these are 3 and 4 |

Each trustee holds an ordinary key of their own. Nothing is split or reassembled. Replacing a trustee follows the same two paths as replacing the operator key.

**The feed.** The feed key publishes one small signed record in the DHT, a mutable item as defined in [BEP 44](https://www.bittorrent.org/beps/bep_0044.html). It holds a sequence number and the info hash of the current index torrent, the pattern of [BEP 46](https://bittorrent.org/beps/bep_0046.html). Clients fetch it on a timer and republish it, which needs no private key. Peers in the index swarm also pass the record to each other, so a client cut off from the DHT still hears of updates.

**Key statements.** Statements that name a new feed key, operator key or trustee are published in the DHT under each signer's key and carried inside the index torrent. They form a gapless, hash-linked key history, so a client can order replacements without trusting a host.

**Getting the address.** The hash in the feed address is the root of all trust, so it should arrive through an offline channel: a user group, a conference, someone met in person. Key statements are small files, so trustees can sign on offline machines and exchange keys on physical media alone.

**Class.** Each feed declares a class in its root statement, such as `open`. The hash in the address commits to that statement, so the class and the policy cannot be changed or hidden later. `follow` shows both, then applies the class gate. Each release has one list of the classes it implements; today it holds only `open`. A class that is not on the list is refused, and no flag, file or environment variable changes that. A class that is on the list but is not `open` is refused unless `--accept-class` names exactly that class. Feeds of different classes use fully separate roots: their own address, operator key and trustees. [Decision 0010](docs/decisions/0010-private-feeds-encrypted-datasets-and-reader-keys.md) defines a second class, `private`, whose datasets are encrypted before they are packed. It changes no key rule and no root format.

**Succession.** If the operator is gone, more than half of the trustees sign a statement naming a new operator key. Each client starts a 30-day timer when it first holds the statement with enough valid signatures, measured on its own clock. A veto signed by the old operator key cancels it. A living operator vetoes; a dead one cannot, and the new key takes over. A client that joins mid-succession, or long after, runs its own full 30 days as well before the new key can add or take away anything. Slow is the accepted price of caution. [Compromise and fork](#compromise-and-fork) has the exact rules.

**A stolen feed key** can append junk datasets, which the operator key then voids. It cannot retire, delete or rewrite earlier entries.

## Keys, statements and feed addresses

**A change is designed.** [Post-quantum signatures](#post-quantum-signatures-not-built) replaces the Ed25519 keys and signatures in this section before the first release. Until its tickets are done, the code follows the text here.

This section is the TOOT-19 design proposal. The bootstrap construction below was decided by the maintainer on 2026-12-21. The other choices become settled when this proposal is approved and merged; they are written as exact rules so that the review judges the same bytes that the code tickets will implement. TOOT-25 keeps the entry and segment formats, and TOOT-72 keeps the freeze, veto, fork and compromise state tables.

The ten questions in TOOT-19 have these answers.

| Question | Answer |
| --- | --- |
| 1. Signature algorithm | Ed25519 from Go's standard library, using the 32-byte public key and 64-byte signature form that BEP 44 requires. |
| 2. Hash | SHA-256 over the exact statement body bytes. The root statement's Statement ID is the hash in the feed address. |
| 3. Encoding | Versioned text. Keys and hashes are lower-case, unpadded RFC 4648 base32; signatures use the same encoding. Statements have one signed body line and separate signature lines, so the field and signature parser can also serve TOOT-25's entries. |
| 4. Bootstrap | Decided, then amended by TOOT-46: the address carries the root-statement hash and a feed key hint. The client fetches the root item under the hint, verifies the root against the hash, resolves key history from key-statement items, then finds the DHT record and the index. There is no introducer server. |
| 5. First and later feed keys | Sequence 1 is a `new-feed-key` statement signed by the root operator key. A gapless, hash-linked key history orders later statements; the current feed key is the last valid one authorized by the operator key in force. |
| 6. Address text | `trumpet1-` plus 103 lower-case Crockford base32 symbols and a seven-symbol checksum: 120 characters in all. A dataset ID remains a 40-character hexadecimal info hash, so the two argument forms cannot be confused. |
| 7. Class | One to 32 ASCII characters matching `[a-z][a-z0-9-]{0,31}`. Only `open` has a defined meaning. |
| 8. Content policy | The file `policy.txt` at the root of the index torrent. Its SHA-256 is over the exact UTF-8 file bytes, with no normalization. |
| 9. Private key files | One unencrypted Ed25519 seed per file, mode 0600. There is no passphrase in the first version; this is a known limit. |
| 10. Kinds defined now | `new-feed-key` (one operator signature), `new-trustee` and `new-operator-key` (more than half of the trustees for the delayed level, at least four fifths for the immediate level). TOOT-72 adds `freeze` and `veto`. |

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

The second line is the body line. Fields are `name=value`, separated by one space. A name matches `[a-z][a-z0-9-]*`. A value is one or more printable ASCII characters other than space and `=`. Known fields appear in the order given below; unknown fields may only be appended after them. Apart from the `trustee` fields in a root statement, a name occurs at most once. Unknown fields are still part of the signed and hashed bytes, but version-1 readers give them no meaning. A new meaning that changes authorization requires a new format version. (TOOT-72 makes one exception before the first release, as point J in [Decisions and answers](#decisions-and-answers).)

The **Statement body** is the exact bytes from the start of the file through the LF ending the body line. A signature covers those bytes directly, with no JSON, bencode or other re-encoding and no Ed25519 pre-hash. Appending a signature therefore does not change the bytes already signed. The **Statement ID** is SHA-256 over the Statement body, written as 52 base32 characters. It is not a hash of the signature lines, so adding a signature does not change a statement's ID or the file name derived from it.

A root statement has no signatures and its body is its whole file. A key statement has one or more signature lines after its body:

```text
signature <52-character signer public key> <103-character signature>
```

Each signature is over the same Statement body. Signature lines may arrive in any order. A client may union valid signature lines from copies with the same Statement ID, which lets signers pass one file around offline and also lets each publish the body under its own DHT key. Verification checks each line independently: a line that is not `signature <key> <signature>` makes the file malformed; a signer key or signature that does not decode is kept as an invalid signature, reported and ignored; and a signer that appears more than once counts once. One bad co-signature therefore cannot spoil a valid threshold.

TOOT-25 must reuse this field and signature grammar for index entries: an entry has one `name=value` body line, followed by signature lines when co-signatures are needed. Its “one signed line” is therefore still one line even for an emergency erase. TOOT-25 chooses the entry fields, kinds and chain hash, not a second encoding.

Keys, Statement IDs and signatures use lower-case RFC 4648 base32 with `=` padding removed. A 32-byte key or hash is 52 characters and a 64-byte signature is 103 characters. Decoders require the exact length and zero padding bits, then re-encode and compare so there is only one text form.

### Root statement

The root statement is the file `root.txt` at the root of the index torrent. It has exactly the fields shown in this order:

```text
trumpet-root 1
trustee=<key> trustee=<key> trustee=<key> trustee=<key> trustee=<key> operator=<key> class=<class> policy=<policy hash>
```

The five trustee keys must be distinct. Their order is fixed by the bytes but has no priority. Thresholds count trustee keys, never signatures by one key repeated. The operator key is separate from the five. There is no feed key, sequence number, timestamp, signature or policy text in this file. Unknown fields follow the common rule: they have no version-1 meaning and cannot alter the key set. Adding a field with authorization meaning needs a new root format and therefore a new feed identity. `trumpet-root 2`, for forks and for 3 to 9 trustees, is defined under [Thresholds](#thresholds).

The class matches `[a-z][a-z0-9-]{0,31}` and is case-sensitive. Only `open` is implemented today. `follow` shows the class and refuses one this release does not implement, whatever `--accept-class` says, as described under [Trust](#trust).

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
| `new-feed-key` | `feed-key=<public key>`, plus `after=<entry hash>` for sequence 2 and later | Exactly one, by the operator key in force before this statement | Names the feed key from this point in key history and the entry after which it signs index entries. The new key must differ from the old one. Sequence 1 has no `after` field and is anchored at the root Statement ID by definition; a later anchor must be an entry in the log. |
| `new-trustee` | `trustee=<new key> replaces=<old key> activation=<delayed or immediate> after=<entry hash>` | More than half of the trustees for `delayed`, at least four fifths for `immediate` | Replaces one trustee key, after 30 days with the operator's veto or at once. `replaces` names the seat and `trustee` is a new key, under the rules in [Statement formats](#statement-formats). The number of trustees does not change. |
| `new-operator-key` | `operator=<new key> activation=<delayed or immediate> after=<entry hash>` | The same two levels | Starts a 30-day succession with the old operator's veto, or replaces the operator key at once. The new key must differ from the old operator key, except in a confirmation. |
| `freeze`, `veto` | See [Statement formats](#statement-formats) | More than half of the trustees; the operator key | Side statements that take no place in the chain. |

The signers are checked against the keys in force immediately before the statement, not against the keys it introduces. `activation` is in the body, so the delayed and immediate forms have different Statement IDs even when they name the same operator key and carry the same signers. The authorization library computes both levels from the number of trustees, as [Thresholds](#thresholds) says. Its names for them are still the ones for five trustees, `3 trustees` and `4 or more trustees`; TOOT-71 renames them. It does not apply the statement or start a timer. [Compromise and fork](#compromise-and-fork) specifies timers, vetoes and pending replacements within this envelope, and adds `after` to both kinds, `activation` to `new-trustee`, and an optional `includes` to every chain statement after sequence 1. The example uses the immediate four-signature form so that the next statement can be signed by the new operator key.

`after` is the entry-hash anchor defined in [Index entries, the hash chain, segments and the index torrent](#index-entries-the-hash-chain-segments-and-the-index-torrent). It is required for sequence 2 and later; sequence 1 omits it and is anchored at the root Statement ID by definition. The anchor does not change key-history ordering: the statement is still authorized by the operator key in force immediately before it. It decides which index entries the new feed key may sign, so old-key entries at or before the anchor stay valid. The anchor was added to this version-1 kind by TOOT-25 before any implementation.

The common body and signature lines also carry later kinds. Freeze and veto add their own fields and signer rules, and a fork is a new root statement; an emergency erase can put its operator and trustee co-signatures on the delete entry body using the same signature-line encoding. Carrying an unknown kind is not permission to guess its meaning: an unknown kind that could change key state makes the later key history unverifiable and bootstrap fails closed.

### Key history and the current feed key

The root is sequence 0 of the feed's **Key history**. Sequence 1 must be `new-feed-key`, must name the root Statement ID as `previous`, and must be signed by the operator key in the root. This is how the first feed key is named; the root itself deliberately does not name it.

Every later statement must have the next sequence number and the preceding valid statement's ID. A client verifies the complete gapless chain before it uses a current key. A statement that skips a sequence, points at another parent, names another feed, has an unauthorized signer, or has the wrong signature count is not part of the valid history.

For each valid statement, the client applies the statement to the key state produced by the statements before it. The current feed key is the key named by the last valid `new-feed-key` statement whose signer was the operator in force at that point, subject to the compromise rules defined by TOOT-72. Replaying an old feed-key statement therefore has no effect: its sequence is already occupied and it cannot extend the head of the history.

The `after` anchor is checked against the index log when key history is used to authorize entries. Sequence 1 is anchored at the root Statement ID by definition. For sequence 2 and later, an anchor that is missing or is before the previous statement's anchor makes the candidate's key history invalid for that index. The client rejects the candidate and keeps the held log; it does not fall back to the old key. The signature and sequence chain can be valid on its own while the index is still unusable for entry authorization.

Two different valid statements with the same sequence and parent are a fork in key history. A client must not pick one by arrival order, hash order or the greater number of signatures. [How the key set is worked out](#how-the-key-set-is-worked-out) says which one goes first when the signers have different roles. If that leaves two, bootstrap stops because it cannot establish a unique current feed key, and a follower keeps the state before them. A partially signed statement is not a fork: signatures for one Statement ID may be unioned until the required count is reached.

### The key set resolver (TOOT-24)

`internal/keys` computes the current key set as one pure function. Its inputs are the root statement, a list of key statements each with the time this client first saw it, and the current time. Its result is the current feed key (or none, when no key is named yet or the last one named is frozen), the current operator key, the five current trustee keys, the freezes in force with their cutoffs, the ignored statements with a reason for each, and the valid feed-key terms in key-history order. The first-seen times and the clock reading are parameters: the resolver reads no clock, file or network and does not mutate its inputs. TOOT-71 adds the recorded starts and ends of waits as inputs, timers and pending state, and returns one key per trustee seat, 3 to 9 of them, in place of five. [How the key set is worked out](#how-the-key-set-is-worked-out) has those rules.

This version applies `new-feed-key` and `freeze` statements. A `new-trustee`, `new-operator-key` or `veto` statement is recognised and reported as "not applied yet", with its authorization detail, and changes nothing. Until TOOT-71 applies replacements and vetoes, the operator key and trustee set stay at the root's values. A statement for another feed, a malformed statement, one with no valid signature, one with an unauthorised signer, or one of an unknown kind is ignored with a reason a person can read.

For the key history, sequence 1 must be a `new-feed-key` statement that names the root Statement ID as `previous` and is signed by the root operator key. Each later statement must take the next sequence and name the preceding valid statement's ID. The resolver walks that gapless chain; a statement that skips a sequence, names another parent, or meets a fork does not become current by arrival order. The current feed key is the key named by the last valid `new-feed-key` statement in the chain, so replaying an older statement cannot undo a newer one.

The resolver also keeps every valid feed-key term. Sequence 1 is anchored at the root Statement ID, or at the cutoff in a fork; a later term carries its `after` entry hash. A term's key signs entries strictly after its anchor and up to the next term's anchor, as [Key statements and positions in the log](#key-statements-and-positions-in-the-log-question-8) specifies. An index verifier can therefore keep accepting an earlier feed key's entries at or before the replacement's anchor, and can ask whether a given public key was ever a valid feed key and which statement named it. A feed key that is no longer current stays in this history.

A [freeze](#freeze) is in force from the moment it is in the list with a majority of the root's trustees, whenever it arrives and whatever a veto says. It must hang from the root or from a statement that links to the root, on either branch of a fork, and every key it names must be named there or before; otherwise it has no effect at all. "Signed after the freeze's `previous`" is counted by sequence: a `new-feed-key` that a frozen operator key signed has no effect when its sequence is the freeze's or a later one. A freeze of the operator key that hangs from the root therefore cuts sequence 1 too, and leaves the feed without a feed key. An index on disk that lacks the freeze does not bring that key back.

### Publishing statements in BEP 44

A key statement is published under each signer's DHT key as a BEP 44 mutable item. The item's bencoded `v` is one byte string containing the complete statement file, including the signature lines available to that publisher. The BEP 44 signature is a transport check made by that signer's key. The signatures inside the file are the lasting, offline authorization checked again when the statement travels in the index. Neither replaces the other.

The BEP 44 sequence number is independent of the key statement's `sequence`; TOOT-35 specifies the DHT keys, salts and transport sequence numbers. A statement's file bytes, not a re-encoding, are what goes into `v`.

BEP 44 allows at most 1000 bytes in bencoded `v`, not in the raw file. A statement of 100 to 996 bytes therefore has a four-byte bencode prefix (`NNN:`). Every statement intended for the DHT is limited to 996 raw bytes. The largest version-1 kind, with a 20-digit sequence, is:

| Kind and signature count | Raw statement file | Bencoded `v` |
| --- | ---: | ---: |
| `new-feed-key`, one operator signature | 476 bytes | 480 bytes |
| `new-trustee`, three trustee signatures | 811 bytes | 815 bytes |
| `new-operator-key`, four trustee signatures | 943 bytes | 947 bytes |

The 943-byte case leaves 49 raw bytes below the 996-byte transport limit. The size includes the version line, all common fields, the kind-specific fields, four signer keys and four 103-character signatures. Unknown fields count against the same limit. These sizes predate the fields TOOT-72 adds; its [longest files](#worked-test-vector-for-key-compromise) are listed there. A body with one signature always fits. A file with more signatures than fit travels whole in the index and in parts in the DHT, as [How statements travel](#how-statements-travel) says.

### Feed address text

A feed address carries two things: the 32-byte root Statement ID and a 32-byte **Feed key hint**. The hash is the feed's identity and the only trust root. The hint locates the feed's root item; its BEP 44 signature is only a transport check. It is not trusted as the current feed key until key history says so.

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

`trumpet keys root` builds a root statement and its address offline. It takes five `--trustee <public key>` flags, `--operator <public key>`, `--class <class>`, `--policy <file>` and `--out <file>`, plus the required `--feed-key <public key>` that supplies the address's feed key hint; the root statement itself deliberately does not name that key. The command hashes the policy file's exact bytes, writes the root file without overwriting an existing one, and prints the address, class and policy hash. The same keys, class and policy bytes always produce a byte-identical root file and the same address.

A dataset ID is the 40 lower-case hexadecimal characters of its BitTorrent v1 info hash. The prefix, length, hyphens and alphabet make the forms disjoint. `retrieve` first tries the complete feed-address grammar, then the 40-character dataset-ID grammar, and rejects anything else; it never guesses from a substring.

Two address strings with the same root hash but different hints name the same feed. A client stores and keys the followed feed by the hash, not by the whole string. The hint can be replaced without changing the feed's identity.

### Bootstrap from a feed address

The chosen construction avoids the bootstrap gap without another trusted service. TOOT-46 implements steps 1 to 4; the record and index steps belong to the feed loop.

1. Parse the address and checksum. Keep the root hash as the identity and the feed key hint as an untrusted locator.
2. Fetch the root item under the hint key and the root salt. Check the BEP 44 signature, then require SHA-256 of the exact root file in the value to equal the root hash in the address. If the item is missing after the three approved lookup tries, report "feed not found in the DHT yet" and wait or retry. If an item is present but its root does not match, report a possible attack and stop; never retry with relaxed checks. The hint cannot make a wrong root verify.
3. Fetch key-statement items: `new-feed-key` and `veto` under the root's operator key, and `new-trustee`, `new-operator-key` and `freeze` under each root trustee key. Then ask the same way for the keys that the statements found name, at most eight more items. Merge them with statements already held from an earlier run or an index directory. A missing item does not erase a held statement.
4. Rebuild key history with the key-set resolver. Verify the gapless sequence and `previous` links, the signer thresholds, the feed field and every signature, and apply any due succession and compromise rules. An unknown key-changing kind, a fork that leaves no unique current key, or a missing step fails closed. If the history names no current feed key, report "no feed key named". The current feed key may differ from the hint; key history decides it.
5. Fetch the current feed key's DHT record, verify it, and read its index info hash. The record is not used until the root and key history checks have passed.
6. Fetch that index torrent from BitTorrent peers. Read `root.txt` and require its exact bytes to equal the root verified in step 2, read the key statements and repeat the key-history checks, then read `policy.txt` and require its exact bytes to hash to the root's policy field. Show the class and policy. Only then use the index entries.

A wrong or forged hint can make step 2 fail. It cannot make a client accept a root statement that does not hash to the address. A malicious index can repeat the real root while lying about key history, but it cannot produce operator or trustee signatures it does not have.

The root item can lapse if nobody re-puts it; BEP 44 permits storage nodes to expire it after two hours. Existing followers re-put it about once an hour. If a new client's lookups find nothing, it waits and retries, asks the archive or a follower to republish it, or obtains the index and key statements out of band and performs the same checks. There is no fallback to an unsigned host, an introducer server or a different root. An ordinary DHT bootstrap node at a memorable address may be added beside the public bootstrap nodes, but it carries no trust and is not part of this format.

The alternatives considered for the bootstrap construction were:

| Option | Cost and reason not chosen |
| --- | --- |
| (a) Hash plus the target of the root as a BEP 44 immutable item | Needs a target in the address, a second DHT object and a second lookup, a longer address, and continual re-putting of both objects. The current address carries a root hash and a feed key hint, not an immutable target. |
| (b) Embed the whole root statement in the address | Makes a several-hundred-character address much harder to read and type. It still does not name a current feed key, so the key-history problem remains. |
| (c) Hash plus the operator public key | Uses an offline key as an online lookup service or needs delegation, and operator replacement makes the hint stale. The current feed key would still have to be found afterwards. |

The chosen root item is mutable under the feed key hint, with a salt derived from the root hash. This uses the two values the address already carries: the hint gives the target, and the hash authenticates the value. It adds one lookup and no new address field. Because a feed has exactly one root, the transport sequence is 1 and the value never changes; the complete signed item can be re-put without the feed key.

**Known limit: a stale hint.** If the feed key is frozen and replaced, address strings already handed out still contain the old hint. Existing followers are not affected: they hold the root, follow key statements and learn the new feed key. A new volunteer using an old string can still bootstrap while the old hint's root item remains available: the root hash verifies the same root, and key history names the current feed key. Once that root item has expired or the old key's holder will not serve it, the old string stops working. New volunteers then need the reissued string, which has the same hash and a new hint. A reissued string also keeps a compromised old key from denying bootstrap. This limit cannot be repaired by trusting the hint more.

### DHT keys, records and lookups (TOOT-35)

[Post-quantum signatures](#post-quantum-signatures-not-built) changes the item values, the salts in use, the message size and the acceptance rules before the first release.

This section is the TOOT-35 design proposal. It fixes the BEP 44 targets, salts, values and sequence numbers used by the feed, the offline files that carry signed items, the lookup order, and the index-swarm message. It becomes settled when the pull request receives the maintainer's written approval and is merged. TOOT-46 re-opens the bootstrap construction and adds the root item; decision 0007 records that amendment. No statement or record gains authority from this section alone: the root hash in the feed address and the key history remain the trust root.

`internal/feed` implements the root item, the DHT record value, all three salts, the ready-to-put item file, record acceptance, keyless re-puts, the root and key-statement lookups, bootstrap from an address, and the bytes of the index-swarm record message. It starts no timer and holds no private key on a follower path. The root statement is also `root.txt` in the index torrent; `internal/keys` verifies its exact bytes against a feed address. `internal/follow` owns the timers, the index download, and when a record message is sent and accepted.

The ten questions in TOOT-35 have these answers.

| Question | Answer |
| --- | --- |
| 1. Record value and sequence | `v` is exactly BEP 46's `d2:ih20:<info hash>e`, with no version-1 Trumpet field. The BEP 44 `seq` counts index versions under one feed key and the feed's root-derived record salt: it starts at 1 and increases by exactly 1 for each new index info hash. Re-putting the same index keeps the same item. |
| 2. Record salt | A 50-byte, domain-separated salt derived from the root Statement ID. It is not empty. A BEP 46 tool that accepts BEP 44 salts can still follow the value. |
| 3. Root statement | A BEP 44 mutable root item under the feed key hint and the 48-byte root salt holds the exact root file. The address hash authenticates it. It is also `root.txt` in every index torrent and is republished by seeding that torrent. The archive and followers re-put the root item about hourly. |
| 4. Key statements | The salt is 54 bytes: a domain prefix, the root Statement ID and a one-byte kind code. There is one item per signer and kind, holding the newest statement of that kind signed by that signer. A statement appears under every key that signed it. The full history stays in the index. |
| 5. Offline item and sequence | `trumpet keys` writes a `trumpet-dht-item 1` file with every field needed for a keyless put. A record sequence is the index-version counter in the previous record item. A key-statement transport sequence is independent of key history: it is chosen offline as `max(previous transport sequence + 1, Unix seconds)` for that signer, feed and kind. |
| 6. Lookups | A new client makes up to three root-item lookups, then 17 key-statement lookups, plus at most eight for keys that the statements found name, then one record lookup, then fetches the index. The root comes from the root item and is checked again in the index. A steady-state feed check makes 18 BEP 44 lookups: one record, two operator items and 15 trustee items, plus at most eight for keys that are pending or replaced. The cost is 864 logical lookups per feed per day, at most 1,248 with those eight, plus index peer lookups and holder sampling. |
| 7. Republishing | The archive and every follower re-put the current record and the root item about once an hour. A signer's online putter and followers that hold the complete transport item re-put current key-statement items about once an hour, and freezes and vetoes for as long as they run. Superseded items and records under an old feed key are not re-put. |
| 8. Acceptance | Sequence numbers are per BEP 44 target. A lower sequence is ignored; an equal sequence with the same value refreshes the item; an equal sequence with a different value is a conflict and never replaces a verified item by arrival order. A record under a key that key history no longer calls current is not used or re-put. Every record still has to pass the index, root and key-history checks. |
| 9. Index-swarm message | BEP 10 name `tr_dht_record`, version 1 by that name. The payload is the complete signed BEP 44 item, including `k`, `salt`, `seq`, `sig` and `v`. It is sent on connect and after a newer record is adopted, at most once per peer address per 30 seconds. `tr_stats` is reserved; its payload belongs to TOOT-68. |
| 10. DHT unreachable | A new client with no verified root waits and retries the root-item lookup, or imports an out-of-band index and performs the same checks. A returning follower uses its cached verified index, root and key history and keeps seeding. Later, a client keeps the last verified state, accepts verified records from the index swarm, and retries the DHT; it never falls back to a host or an unsigned record. |

#### Item keys, salts and values

A BEP 44 mutable target is `SHA-1(k || salt)`, where `k` is the signer's raw 32-byte Ed25519 public key and `salt` is at most 64 bytes. All salts below are binary, not their base32 text. `root` means the raw 32-byte root Statement ID carried in the feed address, not its 52-character encoding.

| Salt | Exact bytes | Length |
| --- | --- | ---: |
| Record | `"trumpet-record-v1\x00" || root` | 18 + 32 = 50 bytes |
| Root | `"trumpet-root-v1\x00" || root` | 16 + 32 = 48 bytes |
| Key statement | `"trumpet-statement-v1\x00" || root || kind-code` | 21 + 32 + 1 = 54 bytes |

The prefixes include the final NUL. The kind codes are part of format version 1:

| Kind code | Statement kind | Which keys can sign the item |
| --- | --- | --- |
| `0x01` | `new-feed-key` | The operator key in force before the statement |
| `0x02` | `new-trustee` | Each signing trustee key |
| `0x03` | `new-operator-key` | Each signing trustee key |
| `0x04` | `freeze` (TOOT-72) | Each signing trustee key |
| `0x05` | `veto` (TOOT-72) | The operator key that signs it |

A later statement kind needs a new code and a row here before it is put in the DHT. The root hash in the salt separates two feeds even if they reuse a key, and the prefixes separate a record from a statement signed by the same key.

**DHT record value.** The bencoded `v` is exactly the BEP 46 dictionary:

```text
d2:ih20:<20-byte index torrent info hash>e
```

It is 29 bytes. Version-1 writers add no Trumpet field. Readers require exactly one `ih` byte string of 20 bytes and ignore unknown dictionary fields under rule 9; a missing, duplicate or wrongly typed `ih` is invalid. A generic BEP 46 consumer can therefore follow the value when it is given the key and salt, including BEP 46's `s` magnet parameter. Such a consumer does not perform Trumpet's root or key-history checks and is not a trusted bootstrap path.

The BEP 44 sequence number counts index versions published under that feed key and the feed's root-derived record salt. The first record under a key and salt has sequence 1. A record naming a different index info hash has exactly the previous sequence plus one, whether the publish added one segment or two. A re-put of the same info hash uses the same sequence, value and signature. It is not a clock, a put counter or a segment count. A replacement feed key has its own target and starts again at 1; another root under the same key has a different salt and therefore a different target. Sequence numbers are never compared across BEP 44 targets.

**Key-statement value.** `v` is one bencoded byte string containing the complete statement file, including its required signature lines when they fit. [How statements travel](#how-statements-travel) covers files that do not. It is not a dictionary and the file is not re-encoded. Every signer puts the statement under its own key: the same canonical bytes when the whole file fits, or its own selection of signature lines when it does not. A non-signer cannot make a valid item under its key.

For the DHT only, signature lines in the value are sorted by raw signer public key in ascending order. Signature lines may arrive in any other order in the index, and the Statement ID does not depend on their order. The canonical order makes copies with the same signer set byte-identical, so equal transport sequence numbers cannot produce different values merely because signers assembled the lines in a different order. Different valid signer sets can still produce different values for one Statement ID; a signer packs one complete file and does not switch it at the same transport sequence.

The item under one signer's key and one kind salt is the valid statement with the greatest key-history `sequence` that this signer signed. A freeze takes no place in key history, so its slot holds the newest one the signer made, whatever its `sequence`. It is not necessarily the newest statement of that kind in the feed: another signer set may have made a newer one. Each item holds only the newest statement for that signer and kind, because several statements do not fit in 1000 bytes. The complete gapless history remains in the index torrent.

**Root-item value.** `v` is one bencoded byte string containing the complete root statement file, not a dictionary and not a re-encoding. The root file is at most 996 bytes, so `v` is at most 1000 bytes. The root item's transport sequence is 1 because a feed has exactly one root. Its key is the address's feed key hint, not a key named by the root, and its salt is the root salt. The BEP 44 signature is only a transport check: a client accepts the root only when SHA-256 of the exact file equals the address's root hash. A different valid root at the same target is a possible attack and is never retried with relaxed checks.

| Item kind | DHT key and salt | Value layout | Signer | Who re-puts it | Size (defined fields; ceilings below) |
| --- | --- | --- | --- | --- | --- |
| DHT record | Current feed key; record salt | BEP 46 `d2:ih20:<ih>e` | Feed key | Archive and every follower, about hourly | `v` 29 B; complete item 229 B |
| `new-feed-key` | Operator key that signs it; statement salt with code `0x01` | Bencoded byte string containing the complete statement file | The same operator key, both inside the file and on the BEP 44 item | The operator's online putter and followers holding the item, about hourly | File 417 B; `v` 421 B; complete item 625 B |
| `new-trustee` | Each signing trustee key; code `0x02` | Same statement-file byte string | Each signing trustee key | Each signer's online putter and followers holding the item, about hourly | File 811 B; `v` 815 B; complete item 1,019 B |
| `new-operator-key`, delayed or immediate | Each signing trustee key; code `0x03` | Same statement-file byte string | Each signing trustee key | Each signer's online putter and followers holding the item, about hourly | File 943 B; `v` 947 B; complete item 1,151 B |
| `freeze` | Each signing trustee key; code `0x04` | Same statement-file byte string | Each signing trustee key | Each signer's online putter and every follower holding the item, about hourly | At most 996 B; `v` at most 1,000 B; complete item at most 1,204 B |
| `veto` | The operator key that signs it; code `0x05` | Same statement-file byte string | The same operator key | The operator's online putter and every follower holding the item, about hourly | File 347 B; `v` 351 B; complete item 555 B |
| Root statement | Feed key hint; root salt | Bencoded byte string containing the exact root file | The feed key hint, transport only; the address hash authenticates the root | Archive and every follower, about hourly | File 481 B; `v` 485 B; complete item 665 B (max 1,180 B with unknown fields) |

The complete-item sizes include the outer bencoded dictionary with `k`, `salt`, `seq`, `sig` and `v`, a 19-digit sequence and the full salt. They are the payload sizes before any BEP 10 framing; only the record uses that framing. The `v` sizes are the ones that must fit BEP 44's 1000-byte limit. Statement-file sizes are the maxima from [Publishing statements in BEP 44](#publishing-statements-in-bep-44), before TOOT-72 adds fields to the two replacement kinds, whose items can then reach the 996-byte limit; unknown fields count against the same limit. With unknown fields, a DHT-publishable statement file is at most 996 bytes, so `v` is at most 1000 bytes and a complete item at most 1,204 bytes for any statement kind. A record value with unknown fields has the same 1000-byte `v` ceiling and a 1,200-byte complete-item ceiling. A root item uses sequence 1, so its complete item is 665 bytes with the defined fields and at most 1,180 bytes with unknown fields. The root file is also `root.txt` in the index torrent, so an index can carry a root larger than the DHT ceiling; a new client then needs that index out of band because no root item can carry it.

#### Offline ready-to-put items

A BEP 44 signature covers the salt, transport sequence and exact bencoded value, so a statement's offline authorization signatures are not enough to put it. A machine with no private key must receive a complete transport item, not just a statement file. `trumpet keys` writes that item without network access.

A version-1 item file has two LF-terminated lines and no blank line:

```text
trumpet-dht-item 1
target=<40 lower-case hex> key=<52 base32> salt=<base32> sequence=<decimal> value=<base32> signature=<103 base32>
```

- `target` is `SHA-1(key || salt)`, checked before use.
- `key` and `signature` use the common unpadded lower-case base32. `salt` is the raw salt and `value` is the exact bencoded `v`, both base32-encoded only for this text file.
- `sequence` is the BEP 44 transport sequence, from 1 through 9223372036854775807, with no leading zero.
- The decoded `value` is already bencoded. A putter must not marshal it a second time. For a statement it begins with the bencode byte-string length; for a record it begins with `d2:ih`.
- The file is public. It contains no private key and can be copied to an online machine, which puts and re-puts it without being able to change it.

The standard key-statement file name is `<Statement ID>-<signer public key>-<transport sequence>.dht-item`. `trumpet keys item` writes exactly the file its `--out` names and prints the standard name, because the sequence is not known before it runs. The name must end in `.dht-item`, or `publish` would ignore the file; nothing reads the rest of the name. The record file is `dht-record.item`; `publish` keeps the current one in its work directory and replaces it atomically. An offline command refuses to overwrite an existing item file. A newer item gets a new name; the record is the deliberate exception because it is the archive's current-state cache.

Transport sequence rules are independent of the statement's key-history `sequence`:

- **Record.** The sequence is the index-version counter above. `publish` reads the previous record item and adds one for a new index info hash. If that item is lost, it obtains the last sequence from the DHT or a saved copy before signing; it never guesses. The same info hash reuses the previous item unchanged.
- **Key statement.** For each signer key, feed and kind, the next sequence is `max(previous + 1, now)`, where `previous` is the greatest sequence this signer has already emitted for that target, or 0 for the first, and `now` is the current Unix time in seconds, clamped to at least 1. A result above 9223372036854775807 is refused. The offline machine keeps the emitted item files in one folder, and `trumpet keys item` finds `previous` among the `.dht-item` files beside `--out`. It refuses to continue if one of them cannot be read, and says so when it finds none for that target. If that history is lost, it obtains the current sequence from its online putter before signing rather than risking a collision. The rule needs no network while the history is present and is strictly increasing even for two items in one second.
- For one signer and kind, key-history order and transport order must not be reversed. A signer must not publish a statement with a lower key-history `sequence` after a higher one under the same salt. A conflicting statement at the same key-history sequence is a fork, not an automatic replacement; publishing it needs the fork rules, not a higher transport sequence. `trumpet keys item` refuses both when an item beside `--out` shows them. A freeze and a veto take no place in key history, so two at one sequence are not a fork. The newest freeze a signer makes takes the slot, whatever its `sequence`. A veto with a lower `sequence` after a higher one is still refused, because the later veto also cancels the earlier waiting statements and must keep the slot.

`trumpet keys item` refuses a key that has not validly signed the statement. The item then reaches the DHT in one of two ways. Any machine can put it with `trumpet publish --put-item <item file>`, which needs no key, feed address or work directory; followers find it at their next check and re-put it. Or it is copied into the archive's work directory, or its `dht-items/` folder, where a running `trumpet publish` finds it at its next re-put; `--put-item --work-dir <path>` does both.

#### Lookup order

Trust is checked from the address to the root, then to key history, the current feed key, the record and finally the index. The wire lookups follow the same order: the hint's root item locates the root, and the root's signer keys locate the key statements.

A new client performs these steps:

1. **Parse the feed address.** Decode the root hash and feed key hint and check the version, length and checksum. On failure, stop; no lookup is made and no key is guessed. The error suggests a typing error.
2. **Fetch the root item.** Derive the root salt from the root hash and the target from the hint key and salt. Perform up to three BEP 44 `get` operations. Verify the item's key, salt, bencoded value and BEP 44 signature. If it is missing after three tries, report "feed not found in the DHT yet" and retry with backoff capped at the 30-minute feed-check interval. If an item is found but its root file does not hash to the address, report a possible attack and stop; never retry with relaxed checks. The volunteer may ask for a reissued address or an out-of-band index; there is no fallback to a host, an introducer or a different root.
3. **Fetch key statements.** Query the operator key under the `new-feed-key` and `veto` salts and each trustee key under the `new-trustee`, `new-operator-key` and `freeze` salts. Merge the parsed statements with statements already held from an earlier run or an index directory. A missing or invalid item does not erase a held statement.
4. **Rebuild key history.** (When DHT items alone leave a gap, see [How statements travel](#how-statements-travel).) Verify the gapless sequence and `previous` links, the signer thresholds, the feed field and every signature, and apply the succession and compromise rules. An unknown key-changing kind, a fork that leaves no unique current key, or a missing step fails closed: stop bootstrap with no current feed key. If no feed key is named, report that distinct result. The current feed key may differ from the hint.
5. **Fetch the record.** Derive the record target from the current feed key and the root, perform one BEP 44 `get`, verify the BEP 44 signature and read `ih`. A record under the hint is not used unless the hint is also the current feed key. If `ih` is malformed, keep the record unverified and retry.
6. **Fetch the index torrent.** Fetch the metadata and payload from BitTorrent peers, using a DHT `get_peers` for the index info hash when peers are not already known. Nothing in the torrent is trusted yet.
7. **Check the index.** Read `root.txt` and require its exact bytes to equal the root verified in step 2; read `key-statements/` and repeat the key-history checks; then read `policy.txt` and require its exact bytes to hash to the root's `policy` field. If any check fails, discard the candidate and keep the previous verified state.
8. **Use the index.** Only now adopt its entries and cache the verified record, root, key statements and index. Cache the complete transport items so they can be re-put.

An existing follower's 30-minute feed check is:

1. **Fetch the current record and the key-statement targets.** Derive the current feed key's record target and perform one `get`. Also query the operator key and each trustee key under the same salts as a new client, and up to eight slots of keys that are pending or replaced, which take turns. A missing or invalid item leaves the last verified state in place and is retried at the next check; it is not evidence of a delete, freeze or key change.
2. **Apply verified statements.** A valid statement extends key history and starts its timers. A new freeze ends the check here: the hold step acts on it first, and the next check starts at once. Otherwise a slow index download could hold the freeze up for hours, and whoever has the frozen key could arrange that. When the current feed key is frozen there is no record to fetch, and the check is complete without one. If it changes the current feed key, derive the new record target and fetch that record. If the new record is unavailable, keep seeding the last verified index and retry; the old feed key's record is no longer accepted for updates.
3. **Fetch a changed index.** If the verified record names a new info hash, fetch it and repeat steps 6 and 7 above, including the requirement that the record's key is the current feed key. If any check fails, keep the previous index and the previous verified record sequence and retry. A signed record is not adopted merely because its sequence is high.
4. **Refresh and re-put.** Record the fetch time, schedule the hourly re-puts, and continue with the ordinary feed checks. A record and a swarm copy with the same item cause one index download, not two.

The steady-state cost for a feed with `n` trustees is `3n + 3` logical BEP 44 `get` operations per check: one record, two operator items and three items per trustee. That is 18 for five trustees, or 36 per hour and 864 per day, and 30 for nine. Keys that are pending or replaced add at most eight per check, so at most 26 for five trustees and 1,248 per day. A feed-key change adds one record lookup for the new target in that check. A cold bootstrap makes up to three root-item lookups and `3n + 2` statement lookups, plus at most eight for keys that the statements it finds name. These counts do not include the `get_peers` for a changed index, holder sampling, or the UDP RPCs inside one logical lookup.

#### One-shot bootstrap and adoption

`internal/follow` implements one bootstrap/adoption pass, `CheckOnce`, and the loop that repeats it, described under [The feed check loop](#the-feed-check-loop). A pass parses the address, loads the rebuildable root-item, DHT-record, key-statement and first-seen caches, and verifies the current pointer's directory before using it as the held log. A typed address is stored under its canonical lower-case text; the root Statement ID remains the feed's storage identity. When a verified root is already held, key refresh does not depend on the root-item cache. Otherwise the client performs the root-item bootstrap from TOOT-46. Missing metadata is refetched without re-downloading the payload. A pointer whose directory does not verify blocks adoption of a different history until that same version is repaired or verified; the failed load is retried on the next check, as [Startup and recovery](#startup-and-recovery) describes.

A record fetched under the resolved feed key names a candidate index. The follower downloads that candidate into a new version directory, reusing the held version's immutable files, and verifies the root, policy, key history, log and append-only extension before adopting it. A candidate must name a feed key, and its complete authorized key-statement history must extend the history already verified, including replacement statements and every fork alternative; a divergent or fork-settling history is not adopted. An index for another feed, a rewritten history, a truncated log, a malformed layout or an index over the configured size limit is rejected and the held version stays current. A deterministic rejection, including a deterministic torrent-layout error, is remembered in the follower so the same candidate is not downloaded again; network, timeout and local filesystem failures are not remembered. A record with the held sequence and a different value is reported as a conflict.

An index download ends when 5 minutes pass without 4 MiB of new data that passed its piece hashes, not after a fixed total time, so a slow link can finish a large index. The minimum is about 14 kB/s, and the largest index accepted takes at most 11 hours. An index smaller than 4 MiB must arrive within the 5 minutes. The held index stays current and seeding meanwhile, and due DHT items are re-put as the download advances, at most once per 30-minute check interval. The rest of the check waits, so a key statement published meanwhile is seen at the next check. What the index carries is first seen when its download ends, not when the check began. A download that times out is discarded and starts again at the next check.

A key statement can arrive from the DHT before an index that carries it. The follower then applies the new feed-key terms to the held log before it returns that log as current, so an add by the old key after a new anchor inside the held log is ignored. If an anchor is not in the held log, or is before the previous anchor, only the terms before that statement are applied: entries already held keep their effect, and the exact rule applies once the client holds a log with the anchor. A one-shot copy of the index a running follower holds, and a repair of the version `index/current` names, follow the same rule; a new candidate without the anchor is still rejected.

After verification the follower records a first-seen time for every new key statement, and for every new entry that counts under the keys and freezes it goes by, through the store's batch API. An entry that does not count gets no time. It then seeds the candidate from its verified metadata, and only then atomically replaces `index/current`. Seeding verifies every piece before the pointer moves. The previous version is stopped and removed only after the new pointer is in place, and stays open up to a minute longer while peers that take the [record message](#index-swarm-record-message) are connected to it. No unverified index is ever made current. When a verified held index is reloaded after first-seen loss, the missing entry and key-statement times are restored at the restart time through the same batch API. The store keeps one shared first-seen snapshot per process, so a follower does not retain a full copy of the global log.

`OneShot(ctx)` performs exactly one adopting check and returns the verified log without starting a loop. `OneShot(ctx, dir)` is the retrieve/rebuild/survey form: it requires an absent or empty destination, fetches and verifies in a confined staging directory, copies the verified files without replacing anything, returns the verified log, leaves `index/current` untouched and releases the fetched torrent so it is not left seeding. A failed one-shot removes only the files it created, and a destination inside the source index or reached through a symbolic link is refused. Statement copies with one Statement ID are merged by signature before caching, so a restart cannot lose a co-signature, and a lower transport sequence never replaces a verified item. Event callbacks run after the follower lock is released, so a caller may safely call back into it.

#### The feed check loop

`Run` makes one check at once and then one check 30 minutes after each check ends, on the injected clock. One check, in order: loads the held index if it is not loaded, refreshes the key set, fetches the record, adopts a newer index, re-puts the DHT items that are due, and removes old index versions. A failed check changes nothing that was verified. The held index stays current and seeding, and the next check tries again; there is no faster retry. Only a data directory that has disappeared ends the loop ([Location and marker](#location-and-marker-questions-1-and-2)).

Between checks, `Run` also passes the DHT record to and from the peers of the index swarm, as [Index-swarm record message](#index-swarm-record-message) describes. A newer record from a peer goes through the same acceptance check, download, verification and adoption as one from the DHT, under the key set the last check resolved. It needs no DHT lookup, so it works while a check cannot complete. It waits for a running check to end. If its index cannot be downloaded, the record is kept in memory and tried again after the next check, or sooner when another peer sends it.

Every DHT lookup and put in a check is bounded at 60 seconds, and every metadata fetch at the 5-minute index timeout. A payload download ends after 5 minutes without 4 MiB of new data. A stalled network therefore cannot stop the loop. A re-put round stops at its first timeout and leaves the rest for the next check.

What happened is reported through a callback, never printed: `index-adopted`, `index-repaired`, `candidate-rejected` once for each candidate that failed verification, `check-failed` for anything that will be retried, `freeze-applied` once in each run for every freeze, and `upkeep-failed` when a re-put or the removal of an old version failed. The hold step adds `dataset-started`, `dataset-completed`, `dataset-stalled`, `dataset-checked`, `dataset-damaged`, `dataset-repaired`, `dataset-quarantined`, `dataset-restored`, `dataset-erased` for a local drop, at the end of a quarantine or for a complete replacement that was given up, `hold-problem` and, after each check, `hold-summary`. `index-checked` reports the index's own [self-check](#the-self-check).

The time of each item's last successful put is kept in memory only. A restart therefore puts each held item once more; it does not wait for an hour it cannot prove. If the clock is set back, the item is due again.

#### The hold step

The hold step is how a follower comes to hold data. It runs beside the loop, so a slow check does not hold up a download, and a long download does not hold up a check. It runs once at the start if an index is held, after every check, and when a peer's record brings a newer index. It uses the verified log only.

1. The first run [rescans](#rescan-question-9) the data directory. Then it completes the erase of every eviction that is in the ledger, before anything is served.
2. The operator's entries are applied to what is on disk, as [Retire, delete and void on a client](#retire-delete-and-void-on-a-client) describes. This happens before anything is seeded or downloaded.
3. Every dataset in a dataset folder that the log shows as `listed` or `retired`, and that was not dropped, is seeded, wanted or not. The rescan's rules decide whether its pieces are checked first. A dataset on disk that is not in the log is reported once and left alone. So is a dataset folder that is or holds a link. One whose piece check fails is damaged, and is [repaired](#the-self-check). A dataset folder that disappears while the client runs is no longer seeded, and fill may fetch the dataset again. One that comes back has every piece checked first.
4. [Fill](#3a-what-fill-reports-alongside-wanted) runs with what is on disk now. The datasets in "to fetch now" are downloaded in score order, and after them the [rescues](#rescues) whose turn it is, 4 at once. Then one step of an [eviction](#evictions) is taken, if a wanted dataset waits for space. Steps 2 to 4 run again each time a download ends, so each choice uses the real disk use. While the drop list is lost, no download starts and no new eviction is started or decided. An eviction that is already in the ledger is still completed in step 1.
5. A summary is reported: datasets held, bytes used of the budget, wanted datasets waiting for space, candidates with a holder estimate, how many of those are below the rescue floor, rescues that are not this client's turn yet, rescues it would join if they fitted, and the number of verified holders of the worst-scoring held dataset, or `unknown` when no audit round for it is on record. That number is left out when nothing is held, and while the addresses of this computer cannot be read, because the count could then include the client's own group.
6. After every run, and once a minute, [announces and holder samples](#announces-and-holder-samples) that are due are started. A due [audit round](#audits) is looked for once a minute. After every feed check, a due [self-check](#the-self-check) is started.

One download, in order:

1. **Metadata.** `torrents/<dataset ID>.torrent` is used if it is valid, or else fetched from a peer by dataset ID. It is refused unless it is a v1 torrent with a hash for every piece, its info hash is the dataset ID, its file paths are safe, and unique even when case is ignored, it is at most 16 MiB itself, it obeys the file cap, and its files total no more than the size in the add entry. It is saved, and fill runs again before any file is downloaded.
2. **Files.** They download into `partial/<dataset ID>/`, which must hold no link. Pieces an earlier attempt left there are kept.
3. **Check.** Every piece is checked. Bad pieces are downloaded again, once.
4. **Move.** The files are flushed, then the folder is renamed to `<dataset ID>/`, seeded from there and recorded in `state` as complete.

A download that gets no new verified data for 5 minutes, or whose metadata does not arrive in 5 minutes, stops and gives its place to another. This is not an error. The dataset stays wanted, its partial files stay, and it is tried again after the next check, behind the datasets that have not been tried as recently. A refused torrent is reported and not tried again until the client restarts. Until then fill leaves it out of the candidates, so it keeps no space from the datasets that score after it.

A dataset that no entry lists any more because of a [freeze](#freeze) is treated as a retired one, with one difference: a replacement staged for an [eviction](#evictions) is erased when it is retired, but not when it is frozen. A download of it that is running stops, and its partial files stay.

The hold step deletes files in four cases only: at the end of a quarantine; for a [local drop](#one-process-the-lock-and-drop-question-5), which it applies once a second and also before the first index is held; for an [eviction](#evictions); and when it [gives up a replacement](#evictions) that is still staged. The space a drop frees is filled at the next plan.

#### Retire, delete and void on a client

A client reads the feed at each [feed check](#the-feed-check-loop): once when it starts, then 30 minutes after each check ends. It also reads a newer index that a peer's record names. The hold step acts on the entries as soon as such an index is adopted. When it starts, it also acts on the index already held, before any lookup, so a deleted dataset is not seeded again after a restart.

For each dataset on disk, its status in the log decides:

- **`deleted` or `voided`.** Seeding stops and a running download or piece check of it is ended. The dataset folder is renamed to `quarantine/<dataset ID>/`, so its files stay exactly as they are. A partial download is never seeded, so it stays in `partial/` and follows the same clock. Both keep counting against the budget. A co-signed delete is treated as an ordinary one until TOOT-73.
- **`listed` or `retired`, and in quarantine.** The folder is renamed back, every piece is checked, and seeding resumes with no download. The quarantine is over. A dataset the volunteer dropped is not brought back, nor is any while the drop list is lost. While `quarantine/` cannot be read, no download starts, because a dataset in there would look absent.
- **`retired`.** Nothing changes: a held copy keeps being seeded, and no new download starts.

The quarantine starts at the `first-seen` time of the delete or void in force. That is when the order first counts, because this build applies no operator-key replacement, and a freeze only takes the effect of an entry away. An entry gets its `first-seen` time when it first counts, and none before, so one that [waits for the cutoff of a freeze](#freeze) has none yet. An entry of the held index that begins to count later, because a key statement arrives by itself, gets its time before the next hold step. A delete or void that a freeze ignores loses its time: if it ever counts again, as in a fork that leaves the freeze out, the 30 days run again in full. While it counts in another followed feed that the client has read since it started, it keeps its time. A feed that is not read yet does not keep it, so after a restart the 30 days of a delete that counts only in a fork can start again. That only delays the erase. TOOT-71 adds the `waits` file, whose lines then take over. If the `first-seen` record is lost, the 30 days start again and the new date is reported. A held log whose entries the current keys cannot authorize is not acted on.

The dataset is erased when 30 days have passed both now and at the start of the last **completed** check. A check is completed when every lookup gave an answer, "not found" included, and the index the current record names is held, or was fetched and refused. A failed check, a newer record from a peer whose index could not be fetched, an index adopted from a peer since the check, or no check yet since the start, all delay the erase. A completed check counts only for the hold step that follows it directly, not when that step runs again after a download. A client that was off for 40 days therefore erases at its first completed check, not before it, and one that meets an old delete today waits its own 30 days. The check must also have an answer from the `freeze` slot of every trustee who is or was in force: an item with a good BEP 44 signature, or "not found". An item that the trustee did not sign is no answer. A trustee in force must have answered in that same check. The slots of replaced trustees take turns, so the time that counts is that of the oldest of these answers, when it is older than the check. These times are kept in memory only. After a restart every slot is asked again before anything is erased. A quarantine that rests on an operator key whose freeze has a cutoff that is not in the held log does not end.

One function erases, and it reads the first-seen time and the clock again just before it does. It erases nothing when a newer index has been adopted since, when another feed check has started since, or when a peer has named one that the client could not get yet. It removes every copy: the quarantine copy, any partial download, and the active folder if it could not be moved. This is not an eviction: it needs no verified holders and uses none of the eviction allowance.

With [more than one feed](#more-than-one-feed-question-6), a dataset is taken down only when no followed feed still lists it. It is erased when the wait of every feed that took it down has ended and each of these feeds has completed a check since, with nothing newer known. A folder under `feeds/` that an earlier run left does not make a feed followed, and holds back an erase only in the [first hour](#more-than-one-feed-question-6) of a run. A dataset in quarantine that no followed feed's log knows is reported once and left alone, with no erase timer.

#### Announces and holder samples

**Announces.** The hold step announces each dataset it holds in full, and has checked and is seeding, to the DHT every 15 minutes, because DHT nodes commonly forget a peer after 30. At most 16 announces run at once, each bounded at 60 seconds. A failed one is reported as `upkeep-failed` and waits for its next turn. The times are kept in memory only, so a restart announces everything again. The hold step never announces a dataset it holds only partly.

The BitTorrent library also announces, on its own timer, every torrent it has open, and that includes a dataset that is still downloading. This lets a holder behind a home router find and dial a downloader it could not otherwise meet. It cannot raise a holder count, because a sample counts only peers that claim every piece, but such an address does take one of a sample's 64 places.

**Holder samples.** `internal/holderestimate` implements [questions 1 to 3](#holder-counts-rescue-audits-and-eviction) of the holder count rules, and the hold step runs its plan. One round a minute starts at most 60 lookups, 4 samples at once, with at most 32 peer connections between them. Datasets in a daily sequence go first, then the weekly ones, each in order of `u`. At most a seventh of the far datasets, rounded up, get a weekly sample in any 24 hours, so a new client's first lookups spread over a week. A held dataset that is still waiting to be seeded after a restart is not sampled until it is, so that this client does not leave itself out. Nor is one that is stopped for a final check.

A lookup that no DHT node answers is a missed slot, like one that times out. It is never a count of zero, so a client that is offline does not see every dataset as rare.

#### Rescues

After every fill, the hold step applies the [rescue timing](#4-rescue-timing-question-4--answered) rules to every candidate. `DecideRescue` in `internal/place` is the pure decision; the `rescue` record in the state cache holds the start of day 1.

- **Turn.** A rescue whose turn has come is downloaded if the dataset is not on disk and fill does not already fetch it. The start of its download is recorded and reported, and that is the one join of this rescue.
- **Room.** The bytes still missing must fit the [headroom](#5-rescue-and-the-budget-question-5--answered) `H`. The full sizes of running downloads and of everything fill fetches now are taken from `H` first. Rescues that have begun come before new ones, and then a lower `u` comes first. One that does not fit is counted in the summary, and a later one that fits is still taken. Nothing is evicted for a rescue.
- **Places.** Rescues share the 4 download places and the retry order with fill's datasets.
- **Completion.** A download that has begun is completed after stalls and restarts, also when the rescue is over, as long as the dataset is a candidate and fits.
- **Pause.** When other charges leave `H` below zero, running rescue downloads are stopped until it is not, the last in the order above first. Their partial files stay. Removing them when the disk use itself is over the budget, which question 5 allows, is not built yet.

A rescue changes neither scores nor the wanted set. A copy that fill does not want is "held but not wanted", like any other.

#### Audits

Beside the downloads, the hold step looks once a minute for a due round of the [audit schedule](#7-audit-schedule-question-7) and runs one round at a time, one peer at a time. Only a dataset that is complete, `listed` or `retired`, and being seeded is audited. Each result is saved in the ledger as it arrives, and the start of a round is saved before its first audit, so restarts do not add audits. A round whose start cannot be saved has not started: it stays due, with its renewals, and is looked for again once a save succeeds. When a dataset is dropped, quarantined or erased, or its folder is gone, its audit records go too, as in a rescan. No round starts while the addresses of this computer cannot be read, because a peer in the client's own network group could then count as another holder. If an audit shows that the client's own copy is damaged, because a piece fails its hash or a file is missing, short, a link or a folder, nothing is held against the peer: the dataset is recorded as not complete, reported, no longer seeded, and [repaired](#the-self-check). A save of `state` that fails is reported and repeated once a minute, and once more when the client stops, because the old file may still vouch for that copy. A local drop, delete or void of the dataset ends its round at once, so the round does not hold back the erase or the move to quarantine. The victims chosen for a replacement are in the schedule's priority set until the plan changes.

#### Evictions

After every fill, the hold step takes at most one step of the [order of an eviction](#10-order-of-an-eviction-question-10) (TOOT-60). There is one replacement and one stop-and-check at a time.

- **Choice.** The replacement is the best-scoring wanted dataset that waits for space and can be staged now. One that does not fit the [free headroom](#10a-reserve-staging-which-free-space-may-hold-the-replacement-toot-82), or that needs more victims than there are, is passed over and stays wanted. The victims are the worst-scoring datasets that fill does not want, as many as are needed to free the space on disk, and each must score worse than the replacement. Only a dataset that is complete, `listed` or `retired`, and being seeded can be a victim. One in quarantine cannot, and it keeps its own clock. A dataset that this feed no longer lists may still be seeded for another feed; it is not in this feed's log, so an eviction for this feed does not choose it. A copy taken by a rescue can. After a start, nothing is chosen until the held datasets have been checked and are served again, because the worst may be among them.
- **Before the download.** The precheck asks `MayEvict` about each victim with the ordinary ledger. If it refuses one, nothing is downloaded. A dataset that scores worse than everything held is not wanted, so it causes no download.
- **The feed's own index.** No victim is stopped, and none is evicted, while the feed runs a feed check or knows of a newer index that it does not have yet, because that index may want the victim. A victim that is stopped by then is served again. When the end of every feed check for 24 hours has left such an index, this no longer holds: a record whose index nobody serves would otherwise block every eviction.
- **Replacement.** It is recorded in `state`, its full size is charged to the budget, and it downloads like any other dataset. Until its eviction is finished or it is given up, as the next two points say, no other replacement is downloaded, also after a restart. A replacement whose files total less than its add entry says is refused, because more would be evicted than it needs. The client reads that total from the file in `torrents/` or, when that is lost, from the open torrent. While it can read neither, a complete replacement does not count as verified, and nothing is evicted for it.
- **A replacement that nobody serves.** It is given up after 48 failed tries in a row that brought no new verified piece. Each completed feed check lets one failed try count, so that is about 24 hours. It counts also when a newer index from a peer starts a hold step during the try, so a feed that publishes all the time cannot stop the count. A new verified piece starts the count again, and so does the end of the download. A try with no completed feed check since the one before it does not count, so a client that is offline gives nothing up, and neither does the time it is off. A complete replacement is given up in the same way when it is damaged and nobody serves the missing pieces, or when it cannot be opened after a start because its file in `torrents/` is lost and nobody serves the metadata.
- **A replacement that is no longer wanted.** Nothing is evicted for it, and it is given up at once, complete or not. Only a complete one waits first, because a newer index may want it again: until a feed check has completed and the client knows of no newer index that it does not have yet, but no longer than 24 hours. The limit is there because a record whose index nobody serves would otherwise block every eviction. No other replacement is staged meanwhile. If a delete or void took it out, it follows the quarantine clock instead. After a start, that waits until its piece check has ended. A complete one that has passed its check becomes an ordinary held dataset in two cases: when it no longer needs the reserve, because other space became free; and when its holder estimate is below 3, because a rescue would only fetch it again.
- **Giving up.** The partial files, or the complete copy, are erased at once, and the reserve is free. This is not an eviction: it needs no verified holders and uses no allowance. Only the partial files of a rescue that has begun stay, because the rescue goes on with them. If a complete copy cannot be erased, it is not served, it is reported, and the next start tries again unless another replacement has been staged. The dataset stays a candidate, but it is passed over as a replacement for 7 days. After those 7 days it gets a turn only when no dataset that was never given up, or was given up longer ago, can be staged. So a stolen feed key that lists many datasets nobody serves can delay each new dataset by a day for each of them, but cannot keep it out for good. A dataset that was refused, for example because of a bad torrent, has no such pause: it is not tried again until the client restarts.
- **Final check.** The client stops serving the worst victim and keeps its files. It runs one audit round, which first asks the peers that passed last, no more of them than it needs if all pass, and then those of a fresh lookup. The passes also go into the ordinary ledger, but only those of this round are counted for the eviction. If the round ends with an error, none of them are. The client itself does not announce, sample or audit the victim as a held dataset meanwhile. The BitTorrent library may still announce it, as it does every open torrent. That can take one of the 64 places in a sample, but no estimate causes an eviction. Then the plan runs again with the new count. It evicts the victim, or the victim is served again at once.
- **Commit and erase.** Right after `MayEvict` allows it, the eviction is written to `evictions`, and one function erases every dataset whose eviction is there and not complete. If the erase fails, the dataset is not served, and the erase is tried again at every plan and at the next start.
- **Reports.** An eviction is reported with the replacement, the number of other verified holders and the allowance used. A refusal is reported once for each distinct reason of a pair, with the count or the allowance that was too small.

A client that was off for weeks evicts no faster. Its passes have expired, so it has to audit again, and the allowance is the same as for a client that was on.

#### The self-check

Disks damage data silently, so the client reads every piece it stores again about every 30 days (TOOT-52).

**When.** After each feed check the hold step asks a pure scheduler which held dataset to check next and whether it is due. A dataset's deadline is one cycle after its `last-check` in `state`. The dataset with the earliest deadline goes first, early enough for all of them to meet their deadlines one step apart, where a step is the cycle divided by the number of held datasets. So 30 datasets that arrived on one day are checked about one a day, and a new dataset never delays the others. A dataset with no `last-check`, one with a time in the future, and one already overdue when the client started get a place in the cycle that starts at that moment: the first is due at once, the rest a step apart. Among them, those never checked go first and then the one checked longest ago, so a client that only ever runs for an hour still reaches every dataset in the end. If the clock is set back, or the computer slept for more than a day, the cycle starts again at the new time. A client that is behind, because it was off for part of a cycle, checks one dataset at once and then goes only as fast as the deadlines need. A late feed check can delay a self-check by the same time.

Losing the state file does not change step 3 of the [rescan](#rescan-question-9): every dataset is still checked in full before it is seeded again, one at a time. That check counts, and the scheduler spreads the next ones over the cycle that follows.

**How.** One dataset is read at a time, one piece after another, while it and the others are still seeded. A dataset that is not seeded is not checked. That covers one in quarantine and one that is not in this feed's index. A local drop, delete or void ends the check or repair of its dataset at once. A dataset is not checked while an audit round of it runs.

**Damage.** When a piece fails, in a self-check, in the check before seeding or in an audit, the client closes the torrent and records `complete=no` at once. The dataset is then not held for any purpose: it is not seeded, it answers no audit and the summary does not count it. It is repaired in its own folder: files that match stay as they are, only pieces that fail are downloaded again, every piece is checked, and the files are flushed before the dataset is recorded as held and seeded again. While a repair downloads, the client shows peers an incomplete piece set, as for any download. A damaged file carries the ending `.part` until it is whole.

A repair takes one of the 4 download places and goes before new downloads, but repairs never take the last place. It does not start while the drop list is lost, and ends under the same 5-minute rule as a download. If it fails, the client reports that this copy is damaged and could not be repaired yet, and tries again after the next feed check. Meanwhile the dataset keeps its full size in the budget. If the volunteer has lowered the budget so far that missing bytes no longer fit, the repair waits; other files in the folder do not count as part of the dataset. Repairs that wait longest go first. A restart checks the dataset again first. A check that ends with an error, not a failed piece, proves nothing; the dataset stays held and the check is tried again.

**The index.** The feed check reads every piece of the held index again when a cycle has passed since the last full check, while the index is still served. That time is kept in memory only, because every start checks the index in full. A damaged index is given up and rebuilt as [Startup and recovery](#startup-and-recovery) says.

#### Startup and recovery

`index/current` is never trusted by itself. A version is used as the held log, and its first-seen times are restored, only after its log verifies, its metadata hashes to the info hash, its files are exactly the ones the metadata names, and every piece matches. Loading a version ends in one of three ways:

- **Verified.** It is held and seeded.
- **Proven damaged.** The directory is missing, its file set is wrong, or a piece fails its hash. That exact version is rebuilt in scratch from the files that still match and from peers, whether or not the DHT record still names it. The damaged copy stays in place until the replacement has verified. If no peer has that version, the follower keeps the damaged copy, holds nothing, reports the failure and tries again at the next check. It does not adopt a newer version in the meantime, because it could not show that the newer log extends the one it lost.
- **Unresolved.** The metadata is unavailable, the client could not seed, or a file could not be read. Nothing is proven, so nothing is used, downloaded or removed, and the next check tries again. The same holds when the bytes are exactly the ones the info hash names but the log does not verify.

While running, only a failed piece or file check clears the held index; a transient seeding error does not. The held files are hashed when they are loaded, when seeding has to be started again and once per [self-check](#the-self-check) cycle, not at every check, so damage that happens in between is found within 30 days.

If `index/current` is missing or malformed, the follower looks at every version directory, and at a scratch or previous copy whose version directory a crash left missing. It picks the version whose log and key history extend all others that verify, and writes the pointer again. If two verified versions do not extend one another, or a copy is unresolved, it adopts nothing and keeps them all; a person must remove the wrong one. Copies proven damaged, and partial downloads that have no metadata and are not a valid index, do not count. If none is left, the follower starts as a new client does. A pointer that exists but cannot be read is an I/O error, not a lost pointer, and is retried.

Old versions are removed only while a verified version is held and the pointer names it. Every other version directory, scratch or previous copy and metadata sidecar in the feed's `index/` is then removed, including those an earlier crash or a failed removal left; names that are not index versions are left alone. One follower owns a feed's `index/` folder.

#### What a client accepts

All items first pass the BEP 44 checks: target, public key, salt, sequence, bencoded value and signature. A root item then passes the root check: its value must be the exact root file whose SHA-256 is the address's root hash. A key-statement item passes the statement checks and the key-history checks. The BEP 44 signature is only the transport check; the signatures inside a key statement are the offline authorization.

The per-target sequence rules are:

- **Lower sequence.** Ignore it and keep the verified item. It may be an old copy or a replay.
- **Equal sequence, identical value.** Accept it as a refresh of fetch and re-put state. For the same key and value the Ed25519 signature is deterministic, so a different signature is invalid.
- **Equal sequence, different value.** Do not replace a verified item by arrival order, hash order or peer preference. Keep the verified item and report a conflict. For a root item, a different value at sequence 1 is a possible attack and is never accepted by arrival order: the root hash decides. For a record with no verified value yet, wait for a consistent answer or for an index that resolves the conflict; for a key statement, a same-sequence conflict in key history follows [How the key set is worked out](#how-the-key-set-is-worked-out) rather than a DHT race.
- **Higher sequence.** Verify it fully. For a record, update the last verified sequence only after the index it names passes the root, policy and key-history checks. For a key statement, the statement's own `sequence` and `previous` fields, not the transport sequence, decide its place in key history.

A record under a feed key that is no longer current is not used for updates and is not re-put, even if its sequence is higher. During bootstrap the record target is derived from the current feed key named by key history, so a record under the hint is used only when the hint is also current. After a verified key change, the client keeps its old index for continuity but accepts new records only under the new current key. Sequence state is per key, so a later return to a key does not revive an old record without the normal verification.

A follower also treats the index as the authority for statement history. A DHT item can be missing, expired or stale without erasing a statement already verified in an index. Conversely, a DHT item that is signed correctly but does not fit the verified chain does not change key state.

#### Republishing

BEP 44 lets a storage node expire an item after two hours, and TOOT-15 observed an item still retrievable at two hours but not later. One put is therefore not publication. Every current item is re-put about once an hour, measured from its last successful put, with the 30-minute feed check supplying retries. A failed re-put is retried at the next check, leaving time before the two-hour expiry. A put the DHT refuses because it holds a higher sequence is not a failure. When no storage node accepts the item, one such refusal is enough to count the put as refused, whatever the other nodes answered. A refused put is not a successful one either, so it is tried again at the next check.

`internal/publish` also bounds each of its DHT lookups and puts at 60 seconds. A timeout counts as a failed lookup or put, so the usual 30-minute retry applies. Unlike a follower's round, the archive's round goes on to its next item after a timeout, so one stalled item cannot keep the record from being put.

- **Record.** The archive and every follower re-put the current verified record under the current feed key. The re-put uses only `k`, `salt`, `seq`, `v` and `sig`; it needs no feed private key.
- **Key statements.** The online machine that received a ready-to-put file re-puts it about hourly for as long as that signer's statement is current or its succession or protective timer is still live. Followers that hold the complete transport item do the same. A follower re-put uses the same keyless fields. A statement file in the index alone is not enough to reconstruct the transport signature.
- **Superseded or unauthorized items.** Do not re-put a record under an old feed key, a statement replaced by a newer statement under the same signer and kind, or a statement that is not part of the verified key history or a pending succession or protective action. Let those expire. A freeze or a veto is never superseded in this sense, and neither is a statement of an unknown kind: both are re-put for as long as the item is held.
- **Root item.** The archive and every follower that holds the complete signed item re-put it under the address's hint key. It needs no private key. Keep the current index torrent seeded as well, because it carries `root.txt`.

A follower may apply BEP 44's load-reduction rule: skip a re-put when the lookup found more than eight copies and all eight closest eligible storage nodes have the current sequence. Otherwise it re-puts. This keeps a large follower set from multiplying every item by every follower while preserving the hourly floor when copies are scarce.

The per-feed cache stores the complete transport item, not only the statement text. `dht-record` holds the record's five transport fields; the key-statement cache holds the same fields beside each verified statement, one per signer and kind; the root-item cache holds the root's five fields. Losing this rebuildable cache costs a refetch, not a key or a timer.

#### Index-swarm record message

The record message is BEP 10 extension version 1 named `tr_dht_record`. The name is the version: an incompatible later payload gets a new name. Unknown BEP 10 extension names are ignored. BEP 50's publish/subscribe overlay is prior art for pushing updates, but Trumpet does not join a second DHT overlay: the index torrent already has a swarm, and rule 2 permits only BitTorrent peers and DHT nodes.

After the ordinary BitTorrent handshake and BEP 10 handshake, a client that supports the message advertises it in `m`, for example:

```text
d1:md13:tr_dht_recordi1eee
```

The integer is the extended-message ID the advertising peer wants to receive, as BEP 10 requires; it is local to that peer. The example uses 1.

The payload is the complete signed BEP 44 item as one canonical bencoded dictionary. There is no additional wrapper. The keys appear in bencode order:

```text
d
  1:k    32:<raw Ed25519 public key>
  4:salt <bencoded salt byte string>
  3:seq  i<transport sequence>e
  3:sig  64:<raw Ed25519 signature>
  1:v    <bencoded record value>
 e
```

The spaces and line breaks above are notation only. `salt` is explicit, unlike a BEP 44 `get` response, so the receiver can check the target without another channel. `v` is the 29-byte BEP 46 value. The five keys are required; unknown outer fields are ignored and are not covered by the BEP 44 signature. The receiver checks canonical bencoding, the size limit, the derived record salt and target, the signature, and then runs exactly the same acceptance rules as for a record from the DHT. A peer message is never a weaker path. A valid message grants no extra trust, and a valid but old, equal or no-longer-current record is ignored silently.

Sending rules:

- After the extension handshakes, send the current verified record once to the new peer, if this client has one.
- When this client adopts a newer record, send it to every connected peer of that index swarm. Do not send an unchanged record on every feed check.
- Coalesce to the newest record and send at most one message per peer address per 30 seconds. If an update arrives inside that interval, send the newest at the next permitted instant.
- When a newer index replaces the old one, keep the old index torrent open, without uploading, for one minute if peers that support the message are connected to it. Peers still on the old version hear of the new one only there, and a peer that was sent a message just before the adoption can be sent the next one inside that minute.
- Send only on the index torrent swarm. The message carries no key statement, root statement, stats payload or dataset list. Key statements have their own message, [`tr_key_statement`](#how-statements-travel).

Receiving limits:

| Condition | Action |
| --- | --- |
| Payload over 1,280 bytes | Drop before parsing and count as invalid |
| More than one message from one peer address less than 30 seconds after the previous one | Drop the excess; after three rate drops from that address in 10 minutes, ignore its extension messages for 10 minutes |
| Three malformed, oversized or wrongly signed messages from one peer address in 10 minutes | Ignore that address's extension messages for 1 hour |
| Valid but stale, equal, conflicting or old-key record | Apply the normal acceptance rules; do not count it as malformed |

A peer address here is the IP and port a peer accepts connections at: the port it states in the extension handshake when it dialled this client, and otherwise the port this client dialled. It is fixed for the life of a connection, and names the same client in the old and the new index swarm. A sender waits one second longer than the interval, so network jitter does not make a message arrive early. The interval is measured from the last message that was not dropped. A correctly signed record under a feed key this client has never verified counts as wrongly signed, because the client cannot tell it from a forgery.

A client downloads the index a message names from the peers that sent it as well as from any the DHT returns, so the download works without the DHT when one of them can be dialled.

Ignoring the extension does not disconnect the BitTorrent peer. The limits bound parsing and traffic only; they never feed placement, rescue, audit or eviction.

**Reserved stats name.** `tr_stats` is reserved for TOOT-68's self-reported stats. Its payload is not specified here. Until TOOT-68 is approved and implemented, clients do not advertise it and ignore it if received. Stats must never be read by a placement, rescue, audit or eviction decision.

**Byte example.** This uses the public TOOT-19 test material, never a real feed. The root Statement ID is `l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq`; the feed key is test feed key 2, `klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq`. The record has transport sequence 1 and the deliberately simple 20-byte index info hash `00 01 02 ... 13`.

```text
root (hex)  5f7133124bf9cf1c825be1e860ec5f2104a6e18500e68eb4d8aafe79aed7796f
salt (hex)  7472756d7065742d7265636f72642d763100
            5f7133124bf9cf1c825be1e860ec5f2104a6e18500e68eb4d8aafe79aed7796f
target      e9437fb67a9a7273f944f8839c17fd3957b3f12f
v (29 bytes, hex)
            64323a696832303a000102030405060708090a0b0c0d0e0f1011121365
```

The feed key signs the BEP 44 buffer for that salt, sequence and `v`. The resulting ready-to-put item file is:

```text
trumpet-dht-item 1
target=e9437fb67a9a7273f944f8839c17fd3957b3f12f key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq salt=orzhk3lqmv2c24tfmnxxezbnoyyqax3rgmjex6opdsbfxypimdwf6iieu3qykahgr22nrkx6pgxno6lp sequence=1 value=mqzdu2ligiyduaabaibqibiga4eascqlbqgq4dyqcejbgzi signature=ngfmilebsj6vnvia4yqg6e4kfhi3fw2i54kcfohudjtm6ld4h7nlw34nzeiulggob4hfpnu6ntbvtvds5fwzxkqw3janjdi7wdvpgca
```

The BEP 10 payload is the bencoded form of that item's five fields, 211 bytes:

```text
64313a6b33323a52d93056c19b48a0ea0a4cd26f9eeffe8d7b51e5fa5810ecbe766f1d28faccf3343a73616c7435303a7472756d7065742d7265636f72642d7631005f7133124bf9cf1c825be1e860ec5f2104a6e18500e68eb4d8aafe79aed7796f333a736571693165333a73696736343a698ac42c81927d56d500e6206f138a29d1b2db48ef1422b8f41a66cf2c7c3fdabb6f8dc9114598ce0f0e57b69e6cc359d472e96d9baa16da40d48d1fb0eaf308313a7664323a696832303a000102030405060708090a0b0c0d0e0f101112136565
```

If the receiver advertised extended-message ID 1, the complete wire message is the four-byte big-endian length `000000d5` (213 = 1 byte BEP 10 message ID + 1 byte extended ID + 211 bytes payload), then `14`, then `01`, then the payload:

```text
000000d5140164313a6b33323a52d93056c19b48a0ea0a4cd26f9eeffe8d7b51e5fa5810ecbe766f1d28faccf3343a73616c7435303a7472756d7065742d7265636f72642d7631005f7133124bf9cf1c825be1e860ec5f2104a6e18500e68eb4d8aafe79aed7796f333a736571693165333a73696736343a698ac42c81927d56d500e6206f138a29d1b2db48ef1422b8f41a66cf2c7c3fdabb6f8dc9114598ce0f0e57b69e6cc359d472e96d9baa16da40d48d1fb0eaf308313a7664323a696832303a000102030405060708090a0b0c0d0e0f101112136565
```

The receiver decodes the same `k`, salt, sequence, signature and `v`, checks them against the feed, and only then treats the record as it would a DHT result.

#### When the DHT is unreachable

- **At start, with no verified index.** The client has no root and cannot invent one from the hint. It retries the root-item lookup with backoff, 1 minute at first and doubling, capped at the normal 30-minute feed-check interval, and reports that bootstrap is waiting. It does not contact another host or use a stock web gateway. It may accept an out-of-band index torrent and key statements, but it performs steps 3, 4, 6 and 7 before using them and still treats currency as unproven until it verifies a record under the current feed key.
- **At start, with a cached verified index.** A returning follower loads that index, root and key history, keeps seeding, and joins the index swarm at once. It can receive a newer record from a peer even with no DHT. It retries the DHT in the background. A newer version is a new torrent with its own swarm. If every peer has already left the swarm of the cached version, nobody there can pass on the newer record, and the client waits for the DHT.
- **After running.** Keep the last verified index, key state, seeding and ordinary local behaviour. Do not interpret silence as a delete, freeze, key replacement or permission to erase. Keep the last verified record for re-put attempts, accept records received through the index swarm under the same checks, and retry the DHT at the next feed check. A later successful check resumes the normal sequence and conflict rules; it never rolls back a verified higher sequence.

### Content policy

The content policy is `policy.txt` at the root of the index torrent. TOOT-25 must preserve that path and the paths `root.txt` and `key-statements/` when it specifies the rest of the index layout. The policy file is UTF-8 without a byte-order mark. Its bytes are hashed exactly as stored: no newline conversion, Unicode normalization or trimming. The root's `policy` field is SHA-256 of those bytes.

`follow` verifies the policy before displaying it. A missing file, invalid UTF-8 or hash mismatch means the index does not satisfy its root and is rejected. The terminal display may escape control characters for safety; that is a display concern and does not alter the bytes. `follow` prints the policy byte for byte unless it holds a control character other than a tab or line break, or a character that changes text direction. It prints those as `\uNNNN` and says so.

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

Statement ID: `x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a`

File bytes: 398

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 3gnvfev3hqhzlfey6z4tv6g3gkcaktmkxpnyf76hfk2sainaia7o54b5v46y3rih76kqq3lhxubxweytig3uo6ngfk7cjgw5r7llqdq
```

#### Sequence 2: replace trustee 5 with trustee 6

Statement ID: `iinj23mpyhtarxzq6dodfgg24e5hxgu4diyw5emrgd2x3gja2d2q`

File bytes: 792

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=2 previous=x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a kind=new-trustee trustee=3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq replaces=btrvmdv3445cfngklwefbijyojackpm2dnmc7hwhs43tbiflxrpq
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka 2w7wux3wnij3326a6uhgli2qjrijkpdjjuuw4654kxc2en7dhwfwaca2qd2flnw2wc3ljqeaicp3laxpqujvkiynltcbq5qkyu2doci
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a lnchaoppk5g6xiz6zusd4hohxod2prbmit7imdcvbx6ozdpr5qjyupltuvocwcwmbwenbjlnwrubtwrndtub4ye4yrfkkiriev2cocq
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa yffo2b6ma274vw4goodljixawshvar2oe4ny5f6wzcp5qkt3lmw7h55vwwo5crgnkdhe5djn73g6hfuqycdufsayzpdzov3w4n63qdq
```

#### Sequence 3: replace operator 1 with operator 2

Statement ID: `yukjvkjk446swxvwazf4kdiil46ztyii7fpdqr3oezassbqo4osa`

File bytes: 924

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=iinj23mpyhtarxzq6dodfgg24e5hxgu4diyw5emrgd2x3gja2d2q kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=immediate
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka f5btxwfioyvpik4khlnfzqrsyuirzc3wj4zzqrjft7mn5yvdlmbhtsaie7zvtt3irqfmprrywgk5n7n7hnp4r7lqvfgnzabjrekvgcq
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a agzsor65wuocbelvoi7dlgqab3x35axo246lbyx6rhtuliamh3hdremej4gqbrazqerd52wfrk2efn7zlxmuv3icfblsnyupcgsaody
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa nimcyw6i74xeiqelsdkqdjxm2owsdqajel7nyylk5to2uqilc777hpqe3ndrrvlo5pmdgnhrfuyxwvoawkdhtz4g5m7erle2flil4ay
signature qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta o2pqof234p5zgt6i7imh5h5cehzvg5j22tfm66lwmnf6bkerlv67l33lx24t3rdm3d2vflxysnzypee67iasatou5j42z3he6d2fkdi
```

#### Sequence 4: replace feed key 1 with feed key 2

Statement ID: `kg6pkouk6ujjagduia5tf57mirtm4ulzuvyg5edcpsg2x4uxxy3q`

File bytes: 457

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=yukjvkjk446swxvwazf4kdiil46ztyii7fpdqr3oezassbqo4osa kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
signature vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla gngq5ezpwxw3vtrbigvxe5ktbmeb5jfsbhgqcxe2kehghkob5yj6jjt4tvijadvil4vpsnk4dv4mwa3n3smacedsyjnu3kxcmbguiaq
```

This vector tests encoding, signatures and chaining only. Its sequences 2 and 3 predate the `activation` and `after` fields that TOOT-72 requires, so they change no key under the rules in [Compromise and fork](#compromise-and-fork); the vector there does. The sequence-4 anchor is entry 6 of the index vector below. This statement-only vector does not carry an index, so the anchor is an opaque hash here; the index vector gives its meaning.

## Index and datasets

The index is an append-only log, published as a torrent that every follower seeds.

- **Segments.** The log is cut into segments. A new version appends a segment and never changes old ones, so an update is one small download. [Index entries, the hash chain, segments and the index torrent](#index-entries-the-hash-chain-segments-and-the-index-torrent) fixes the segment and index-torrent bytes.
- **Signed entries.** Each entry is signed by the key allowed to make it: add (feed key), or retire, delete and void (operator key). Each entry also carries the hash of the one before it, so one hash pins the whole history up to that point. [What the entry kinds do](#what-the-entry-kinds-do-questions-3-and-4) fixes their effect.
- **Weights.** An add entry carries the dataset's ID, name, size, collection and weight. The weight is an integer from 1 through 1,000,000. It is the archive's only steering control: a collection at weight 2 gets about twice the copies. Nothing is ever dropped automatically; when capacity is short, copies thin out by weight.
- **Self-proving.** The index torrent carries the root statement and every key statement since, so any copy of it proves its own authenticity. `internal/index` writes that directory and verifies it from a feed address alone: it checks that `root.txt` hashes to the address, that `policy.txt` hashes to the root's policy field, that every `key-statements/` file parses and resolves through the caller's first-seen times, and that the segments verify under the resulting key set. It reads no clock, network or state beyond its arguments. A candidate can also be checked against a held log with the append-only rule. Files the layout does not name are reported and ignored, never trusted or deleted.

### Index entries, the hash chain, segments and the index torrent

[Post-quantum signatures](#post-quantum-signatures-not-built) changes how entries are signed before the first release: one signature for a run of entries.

This is the TOOT-25 design proposal. It becomes settled when this pull request is approved and merged. Questions 3, 4, 9 and 10 change behaviour and need the maintainer's explicit answer on the pull request; the recommendations are written below as exact rules. Questions 1, 2, 5, 6, 7, 8 and 11 are proposals in the same review.

The eleven questions have these answers. The later subsections give the byte rules and the reasons.

| Question | Answer |
| --- | --- |
| 1. Entry bytes | An entry has one `trumpet-entry 1` magic line, one `name=value` body line and signature lines, reusing TOOT-19's grammar. The signature covers the magic line and body line, including both LFs. The entry hash is SHA-256 over those same body bytes, without signature lines. The entry number is implied by position. The first entry's `previous` is the root Statement ID: the feed identity carried by the address, not the address text with its replaceable hint. |
| 2. Time | None. Every timer uses the client's own clock: `first-seen` for when something arrived, and `waits` for when an erase clock started, and when a wait started or ended (TOOT-72). |
| 3. Retire | **Recommended, needs the maintainer's answer:** a retired dataset leaves every wanted set. A held copy keeps seeding and stays charged to the budget. It can leave only by the ordinary eviction rules: a verified replacement, a final stop-and-check with 5 post-stop verified holders, and the 5% weekly allowance; by delete; or by local drop. Retire is not a fast removal path. |
| 4. Void | **Recommended, needs the maintainer's answer:** a void names its target by entry hash and may target an add, retire or delete, not another void. A voided operative add makes the dataset **voided**, which is treated as an ordinary delete with quarantine, never as an emergency erase. Voiding a retire or delete cancels it and restores the state that entry replaced; if that state was listed, seeding resumes from disk when the data is still there. |
| 5. Weight and collection | Weight is a decimal integer from 1 through 1,000,000 on each add entry. "A collection at weight 2" means the adds made for that collection carry 2; there is no separate collection-wide weight. A collection is a safe path segment of 1 to 248 printable ASCII bytes other than space, `=`, `/` and `\`, not `.` or `..`; ordinary data may not use the reserved `catalog`, which is exactly the collection of a catalog dataset. |
| 6. Segments | A segment is one publish or append batch, split at 10,000 entries. Files are `segments/000001` through `segments/999999`. The chain crosses a segment boundary exactly as it crosses an entry boundary: the first entry of the next segment names the last entry hash of the previous one. Empty segments are not written. |
| 7. Index torrent | Version 1, 16 KiB pieces, torrent name `trumpet-index-<root Statement ID>`. Files are appended in per-version blocks at the end of the file list, with a zero-filled padding file at the end of each block. The block starts and ends on a piece boundary, so adding a segment or key statement changes no earlier piece. `root.txt`, `policy.txt` and `key-statements/<sequence>-<Statement ID>.txt` keep the paths fixed by TOOT-19. |
| 8. Key positions | `new-feed-key` gains `after=<entry hash>` for sequence 2 and later. The new feed key signs entries strictly after that anchor; the old key remains valid for entries up to and including it. Sequence 1 has no `after` field and is anchored at the root Statement ID by definition. The anchor must be the head when the statement is first published, before any further add. |
| 9. Offline operator entries | Approved in TOOT-25 and implemented by TOOT-39: `trumpet publish --export-head <file>` writes the head and targets; `trumpet keys entry retire|delete|void` signs offline; `trumpet publish --append <entry file>...` appends. If the head moved, the append is refused and nothing is written. `--no-seed` stops after the index write; the online form seeds the exact new index before the DHT record and keeps seeding. |
| 10. A new index version | **Recommended, needs the maintainer's answer:** accept only a candidate whose entry bytes and key history extend the held ones. On a valid but divergent or truncated candidate, keep the held log, warn, and keep seeding the held index and datasets. |
| 11. Limits | A body line is at most 4096 bytes including LF; an entry has at most four signature lines, which TOOT-73 raises to ten; a segment has 1 to 10,000 entries. A dataset ID may be added again after it is no longer listed, but not while it is already listed. |

#### Choices that need the maintainer's answer

The four behaviour-changing choices are listed here with their options. The recommendation is the exact rule used in the rest of this section; the alternative is not the rule unless the maintainer selects it.

- **Question 3, retired data.** Option A (recommended): keep seeding, keep charging the budget, and allow removal only through the ordinary eviction gates. Option B: let retired data leave without the 5-holder and 5% checks, either at once or when space is needed. Option B is rejected because it would be a new one-signature erase path, contrary to rule 5, and because a retired dataset may still have no other holders.
- **Question 4, voided adds.** Option A (recommended): treat the operative voided add as an ordinary delete with a 30-day quarantine. Option B: treat it as retired. Option B is rejected because junk from a stolen feed key would keep seeding and could never meet the 5-holder eviction gate. Voiding a delete restores the prior state in either option.
- **Question 9, operator commands and head race.** Option A was approved in TOOT-25 and is implemented by TOOT-39: `publish --export-head`, `keys entry`, and `publish --append`, with append refusing a moved head and writing nothing. Option B was a separate top-level `trumpet index` command family for the same three operations; the head rule and offline keys stay the same.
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

An entry has at most ten signature lines: one operator and nine trustees. (The code still allows four; TOOT-73 raises it.) Only distinct, valid signatures count as signers. A line with malformed key or signature encoding, a repeated signer key, or a bad signature is preserved in the entry bytes but does not count; it does not make the entry or the log malformed. This keeps junk from stopping the chain. Add, retire and void need exactly one valid signer. Delete needs a valid signature by the operator key; with valid signatures from more than half of the trustees as well it can be an emergency erase, and with fewer it is an ordinary delete. (The code still ignores a delete with only one or two trustee signatures instead of quarantining it; TOOT-73 changes that.) A signer set that does not match its kind is well-formed but unauthorized and is ignored, not treated as a broken chain. An add signed by the operator, or a delete signed by the feed key, is unauthorized and has no effect.

Syntax and validity are separate. An entry with a parseable magic line and `name=value` field syntax is signature-checked even when a known field is missing, repeated, out of order, or outside its range. Such an entry is invalid, is carried and is ignored, and later entries still verify through it. An unknown kind is treated the same way. A line with bad field syntax or an unsupported magic/version is unparseable and stops verification from that point, as TOOT-27 specifies. Every entry, valid or invalid, must carry a `previous` that matches the preceding entry hash; a missing or different `previous` is a broken chain and also stops verification.

The common body fields are `previous` then `kind`. The kind-specific fields are:

| Kind | Body fields after `kind=` | Signer |
| --- | --- | --- |
| `add` | `dataset=<dataset ID> name=<torrent name> size=<bytes> collection=<collection> weight=<weight>` | The feed key in force at that position |
| `retire` | `dataset=<dataset ID>` | The operator key in force at that position |
| `delete` | `dataset=<dataset ID>` | The operator key in force at that position; an emergency erase also needs more than half of the trustee keys in force there |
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

1. On the first version only, `root.txt` and `policy.txt`. In a fork they are followed by the [adopted folder](#fork-what-the-archive-publishes): `adopted/root.txt`, then `adopted/key-statements/` in sequence order and then by Statement ID, then the same two for `adopted/adopted/`, and so on inwards. `K` in a padding name counts only the fork's own key statements, not adopted ones.
2. Every key-statement file new in this version in key-history sequence order, then every segment file new in this version in numeric order. Segment names are six digits, so their numeric order is also their path-byte order. Key statements use sequence order so 9 comes before 10; a lexical path sort would put `key-statements/10-…` first.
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

The directory writer adds one block per version: `root.txt` and `policy.txt` in the first block, then the new key-statement files in key-history sequence order and the new segment files in numeric order, then the padding file. It creates new files with exclusive create and never rewrites an earlier segment, statement or padding file. The verifier confines every read to the directory it was given, rejects a layout path that is a symbolic link rather than following it, and reports unknown names without touching them. The publisher creates the index torrent with the writer's historical file-order list; it does not use a lexical walk of the payload directory, because that would put later blocks before earlier ones. When a valid existing `index.torrent` or `index-order` describes the index directory, its file list is authoritative and the publisher appends the new block to it; the list is checked against the directory's payload files, not trusted blindly. Directory reconstruction is the fallback when neither file survives, and key statements are reconstructed in sequence order so the result does not depend on lexical name order. A work directory written by an older publisher may have used path-byte order inside a version block, so the fallback also tries the legacy block order and the older lexical reconstruction. When `publish-state` or the DHT record names an info hash, the candidate that reproduces it wins; otherwise a cache repair could change the index identity. If `publish-state` names an index and no candidate reproduces it, publish refuses to rewrite the torrent. Verification errors name the failed step: root, policy, key statements or log.

Readers locate files by their paths, not by position in the file list. A candidate with a different historical file order is still readable, but a publisher must use this order so followers get the reuse guarantee. The entry and key-history checks below decide whether the candidate is accepted.

#### Key statements and positions in the log (question 8)

`new-feed-key` gains one field for sequence 2 and later, after `feed-key`:

```text
feed=<root Statement ID> sequence=<n> previous=<Statement ID> kind=new-feed-key feed-key=<public key> after=<entry hash>
```

Sequence 1 omits `after`; its anchor is the root Statement ID by definition. This is a coordinated amendment to TOOT-19's version-1 statement, made before any implementation. TOOT-19's table and worked vector carry it. `after` is the entry after which the new feed key signs. It is an entry hash. A statement after sequence 1 must name an entry that exists in the log.

For new-feed-key statements `S1` through `Sn` in key-history order, let `A1` through `An` be their anchors. `A1` is the root and the anchors must be non-decreasing in log order. The feed key named by `Si` signs entries at positions strictly after `Ai` and up to and including `A(i+1)`; the last key signs every entry after `An`. Therefore:

- Entries by the old key at or before the anchor stay valid. An add by the old key after the anchor is unauthorized and ignored.
- A statement whose anchor is missing from the log, or whose anchor is before the previous statement's anchor, makes the candidate's key history invalid for that index. The client rejects the candidate and keeps the held log and key history; it does not fall back to the old key and does not guess a position. The publisher must leave the bad statement out and produce a valid history, or the feed needs a fork. After a freeze, an anchor may also be repeated; see [How the key set is worked out](#how-the-key-set-is-worked-out).
- The current feed key for the DHT record remains the last valid `new-feed-key` in key history, as TOOT-19 says. The anchor only decides which entries a key may sign, and it is part of verifying a candidate index.

The operator procedure is the same head discipline as question 9. For sequence 2 and later, export the head, sign the `new-feed-key` statement with `after` equal to that head, and carry it in the next index version before any new add entry. `publish` refuses to carry a `new-feed-key` statement whose `after` is not the head it is extending; sequence 1 is checked against the root Statement ID instead. If the head moved, the operator signs again with the new head. This prevents an accidental old anchor from stranding entries signed by the old key.

Operator and trustee replacements carry an `after` anchor too. [Which key counts where in the log](#which-key-counts-where-in-the-log) gives the rules. Until TOOT-71 implements them, `new-operator-key` and `new-trustee` are reported as "not applied yet" and entry authorization uses the root operator and trustee set.

#### What the entry kinds do (questions 3 and 4)

A dataset has one status in the log state: `listed`, `retired`, `deleted` or `voided`. `deleted` carries the delete entry's position and whether the delete is co-signed; `voided` carries the void entry's position.

**Retire (question 3).** The recommended rule is:

- A retired dataset is not wanted, so fill does not download it.
- A holder keeps seeding it. Retire is an archive's statement that it will not ask for new copies, not a takedown.
- The bytes stay on disk and stay charged to the budget exactly like any other held but unwanted dataset.
- It may be removed only by the ordinary eviction path: a verified replacement first, a final stop-and-check with five post-stop verified holders still younger than seven days, and the weekly allowance. It may also be deleted or locally dropped. There is no retired-data exemption from any eviction gate. This is the boundary TOOT-54's allowance table reserves. A replacement that is still staged in the reserve is not covered: when it is retired, it is [given up](#10-order-of-an-eviction-question-10).

Retire therefore cannot become a one-signature mass erase, and it does not leave the junk from a stolen feed key seeding forever: that is what voiding an add is for.

**Delete.** An ordinary delete is the takedown path. When it first counts, a client stops seeding the dataset, moves it to quarantine, and erases it at the first completed feed check at least 30 days later on that client's clock. [Compromise and fork](#compromise-and-fork) defines when an order [first counts](#which-key-counts-where-in-the-log) and what a [completed check](#how-the-key-set-is-worked-out) is; the same clock applies to a void. A client that can never complete a check keeps the data in quarantine. A delete co-signed by the operator and more than half of the trustees is an emergency erase: it skips the wait and erases at the next feed read, under the conditions in [Emergency erase and local drop](#emergency-erase-and-local-drop). A later ordinary delete of an already deleted dataset replaces the delete position and restarts the 30-day wait, which can only delay erasure. A later emergency erase replaces it too, and ends the wait at once. An ordinary delete after an emergency erase changes nothing.

**Void (question 4).** A void names its target by entry hash. Only an add, retire or delete can be a target; a void naming another void, an unknown kind or an entry that is not earlier in the log is well-formed but has no effect. Repeated voids of one target are idempotent.

- Voiding the add that currently lists a dataset makes the dataset **voided**. This is treated as an ordinary delete with quarantine: seeding stops at once, the data moves to quarantine, and the 30 days start when the void first counts. It is never an emergency erase, even if a void somehow carries trustee signatures. This is what makes a void of junk effective without adding a fast erase.
- Voiding a retire that is currently in force cancels it and restores the state the retire replaced, normally `listed`.
- Voiding a delete that is currently in force cancels it and restores the state the delete replaced. If the restored state is `listed` or `retired`, seeding resumes from disk when the data is still in quarantine, after verification; after erasure it is fetched normally if wanted.
- Voiding an entry that is not currently in force does not change the current status. It still cancels the target for any later restoration. If a later void reveals a state supplied by a voided add, the dataset is `voided` rather than listed.

A later add after the dataset has stopped being listed restores `listed`, whatever the earlier state except an emergency erase, because a re-list is the explicit "lists the dataset again" action. If the data is still in quarantine it returns to active and seeds after verification. If it was erased, it is downloaded normally when wanted. This is the same restoration rule as a fork or a later add in Compromise and fork.

The fold rules are exact:

1. A voided add, retire or delete is cancelled for every later state calculation. Void entries themselves are never voided.
2. An add for a dataset that is already `listed` is ignored. It cannot change the weight, collection or name of a listed dataset; retire it and add it again to change weight. An add for a dataset that is `retired`, `deleted`, `voided`, or not yet known is effective and makes it `listed`, except that an add after an emergency erase has no effect until that delete is voided (TOOT-72; TOOT-73 implements it). A re-add must repeat the same `name`, `size` and `collection` as the last effective add of that dataset; only `weight` may differ.
3. A retire applies only to a dataset that has a prior add. If the dataset is `listed`, it becomes `retired`. If it is already `deleted` or `voided`, the retire does not undo the takedown. If it is already `retired`, it only replaces the retire entry.
4. A delete applies only to a dataset that has a prior add and makes it `deleted`. A delete never needs to be preceded by a retire.
5. Voiding the current retire or delete restores the state before that entry, skipping cancelled entries. Voiding a non-current retire or delete leaves the current state alone. A later add overrides every earlier state except an emergency erase, as rule 2 says.
6. An add, retire or delete naming an unknown dataset, and a void naming an unknown target, has no effect and is reported.

TOOT-28 is the one implementation of these rules. Its input is the ordered entries with the ignored marks from TOOT-27; it does not verify signatures, read files or use a clock. Its output has one row per dataset that has an effective add, in first-effective-add log order, with the current add's fields and position, the current status, and the delete or void position where the status needs it. A deleted row also carries the delete's co-signed flag. A later re-add updates the row's fields and add position without moving the row in the list. The output has no time field: the client's `waits` records drive the erase clocks. TOOT-73 replaces the co-signed flag, which today means the operator plus at least a majority of the trustees, with the set of valid trustee signers that count at that position, so that the erase rule can compare it with the majority of `n`.

The fold reports an operation it cannot apply, including an unknown dataset or target entry and a re-add that changes the name, size or collection. Helpers return collections in first-appearance order with their datasets, the datasets whose current add position is in a given segment (for the catalog builder), and add-position order for "later wins" resolution. The fold, not each caller, is where log entries acquire their meaning; placement, publish, retrieve, rebuild and survey read its result.

The resulting effects are:

| Entry or status | Wanted? | Seeding | Disk | Budget |
| --- | --- | --- | --- | --- |
| Effective add: `listed` | Yes, subject to `--only`/`--skip`, score and fit | Seeds while held; may be downloaded when wanted | Held or downloading; may be evicted only when unwanted under the ordinary rules | Counts in full while held, partial, or staged; no special exemption |
| Retire: `retired` | No | Keeps seeding while held; no new download | Kept until ordinary eviction, delete or local drop; no retired-data shortcut | Counts in full until gone |
| Ordinary delete: `deleted` | No | Stops at the next feed read | Moves to quarantine at once; erased at the first completed check at least 30 days after the delete first counts | Counts in full while in quarantine, then no longer |
| Emergency erase: `deleted`, and every condition in [Emergency erase and local drop](#emergency-erase-and-local-drop) holds | No | Stops at the next feed read, unless another followed feed lists it | Erased at that feed read, with no 30-day wait; kept if another followed feed lists it or has its own delete still waiting. If the signatures or the age of the operator key fall short, the ordinary-delete row applies | Counts until erased; no longer counts for this feed if another feed keeps it |
| Void of the operative add: `voided` | No | Stops at the next feed read | Treated as an ordinary delete: quarantine, then erasure on the same clock, from when the void first counts | Counts in full while in quarantine, then no longer |
| Void of a retire | Returns to the prior state, normally `listed` | Continues, or resumes if it had stopped, when the restored state seeds | Unchanged | Unchanged |
| Void of a delete | Returns to the prior state | Resumes from disk after verification when the restored state seeds; an erased dataset is fetched normally only if wanted | Quarantine copy returns to active if still present; an erased copy does not return | Counts as the restored state requires |

A later add after `retired`, `deleted` or `voided` makes the dataset `listed` again, except after an emergency erase, with the same disk and seeding behaviour as a void of a delete.

#### Signing operator entries offline (question 9)

**The approved two-machine procedure.** The operator key never reaches the ingest machine, and `publish` never reads it.

1. On the ingest machine, `trumpet publish --export-head <file> [--work-dir <path>]` reads the work directory and writes a versioned text handoff. It needs no network and no private key.
2. Carry that file to the offline machine. Sign with `trumpet keys entry retire|delete --dataset <dataset ID> --head <file> --key <operator key file> --out <entry file>`, or `trumpet keys entry void --entry <entry hash> ...`. The command prints the feed, the head, and the dataset name and ID, or the target entry's kind and dataset, before it writes. It refuses an unknown target and a key that is not the operator key named in the handoff. `trumpet keys show <entry file>` displays the signed entry.
3. For several entries in one batch, give `--previous <entry file>` for each entry after the first. The first uses the exported head; each later one chains from the previous output. Repeat `--previous` to make every earlier batch entry available as a void target, with the last `--previous` naming the immediately preceding entry. The entries must be appended in that order.
4. Carry the entry files to the ingest machine. `trumpet publish --append <entry file>... [--work-dir <path>] [--feed-key <file>] [--no-seed] [--port <n>]` checks the current head, the chain, the operator signature, the target and the entry count, writes the new segment or segments and the new index torrent. `--no-seed` stops there and opens no network connection. It never reads the operator private key. `--feed-key` is the online half's feed key. Without `--no-seed`, the online half seeds the exact new index, puts the root item and key-statement items, puts the DHT record and then keeps seeding. If the new index cannot be seeded, the command reports that and stops without putting any item or checking the datasets; the append itself is already written, and `publish --seed-only` continues from it.
5. If the head moved, if a target is unknown, or if any entry is not signed by the current operator key, the append is refused and nothing is written. The error says to export again with `--export-head` and re-sign the entries. This is the only safe answer to the race between an offline signature and a moving head.

The online half reconciles the final log state: every deleted or voided dataset stops seeding, and every listed or retired dataset the archive holds is seeded again. This also picks up takedowns and restorations that an earlier `--no-seed` append left pending. It seeds the exact new index before the DHT record. It does not erase the dataset's files from the archive's working directory, and it says so.

Emergency-erase co-signatures follow the same head procedure: every signer signs the identical delete body before append, and the signature lines are gathered into one entry. The trustee command is `keys entry cosign`, and [Emergency erase and local drop](#emergency-erase-and-local-drop) gives the order of steps. Once appended, an entry's signature lines cannot be changed, because the append-only rule compares entry bytes.

The head handoff has this format, so an offline machine can show what it is signing without the ingest machine's private state:

```text
trumpet-head 1
feed=<root Statement ID> head=<entry hash or root Statement ID> entries=<n> next-segment=<n> operator=<public key>
dataset <dataset ID> <torrent name> <listed|retired|deleted|voided>
entry <position> <entry hash> <kind> <dataset ID, target entry hash, or ->
```

`head` is the root Statement ID when the log is empty. `entries` is the number of entries and `next-segment` is the next free segment number. `operator` is the operator key the ingest machine believes is current; it is a cross-check for the offline command, not authority. Dataset rows are sorted by dataset ID. Entry rows are sorted by position, which starts at 1; for add, retire and delete the last field is the dataset ID, for void it is the target entry hash, and for an unknown kind it is `-`. A known kind whose target field is not a valid dataset ID or entry hash, as can happen for an invalid entry that is still carried in the chain, also uses `-`; that row is only a chain reference, not a target an offline command can name. An entry with no usable kind uses `-` as its kind for the same reason. The handoff is not signed and grants no authority: the append checks every entry against the log and key history it actually holds.

#### Accepting a new index version (question 10)

**Recommended rule, needing the maintainer's answer.** A client accepts a candidate only after it verifies the root, policy, key history, every segment, the entry chain from the root Statement ID, and the authorization of each entry and key statement. Then it applies the append-only test:

1. The held entry bytes must be a prefix of the candidate entry bytes, entry for entry, including signature lines. A candidate may append entries; it may not alter, drop, reorder or re-sign a held entry. Segment boundaries do not matter to this comparison.
2. The held key statements must remain in the same order with the same Statement IDs, so the candidate's key history extends the held one. A candidate may append key statements. Signature lines for a held Statement ID may be unioned between the held copy and the candidate; the candidate need not carry every signature the client holds, but it must carry enough valid signatures for every statement. A different statement body at the same sequence is a key-history fork, not an extension. TOOT-72 adds the exceptions for a freeze and for side statements under [Freeze](#freeze).
3. The candidate must be a valid index in its own right. A broken chain, malformed line, unsupported version, missing required file or invalid root or policy is rejected.

A candidate can be internally valid and still fail the append-only test: a thief with an old feed key can sign a different history. On that failure the client keeps the held index, keeps seeding it and its datasets, changes no wanted status and erases nothing. It warns with the last common entry and the first differing entry, so a human can investigate or follow a deliberate fork under TOOT-72. A truncated candidate fails the same test. A candidate with the same entry bytes but a different segment grouping or historical file order is acceptable, because the entry history is intact and the DHT record's info hash commits the layout.

A new client has no held log to compare. It accepts the valid candidate identified by the verified DHT record and root, subject to the bootstrap checks and TOOT-72's fork rules. An empty log is valid: root, policy, key statements and no segment.

TOOT-27's verifier reads segment files in numeric order and requires their names to run contiguously from `000001`. It reports one status per entry. A parseable entry that is invalid for its kind or lacks the required signer is reported as ignored with its 1-based position and reason, and later entries still chain through it. An unparseable line, unsupported version or broken `previous` hash stops verification at that entry. A feed-key anchor that is missing from the log or precedes the previous anchor makes the candidate's key history invalid. The append-only comparison uses complete entry bytes, including signature lines, and reports the last common entry and the first difference; it does not compare segment boundaries. Segment writers use exclusive creation and refuse an existing file. Append verifies the whole new batch chains from the current head before writing, splitting batches at 10,000 entries.

#### Worked test vector

This vector uses the real Ed25519 test keys from TOOT-19. The private seeds are public test material and must never be used for a feed. It reuses the same root statement and `policy.txt`; the root Statement ID is `l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq` and the policy hash is `5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga`. Each code block is a complete file and ends with LF; the long body and signature lines are one physical line each.

The index uses a two-statement key history for that root so that the root operator key remains the operator throughout:

- Sequence 1 is TOOT-19's sequence 1, `new-feed-key` for feed key 1, anchored at the root Statement ID by definition. Its Statement ID is `x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a`.
- Sequence 2 names feed key 2, signed by operator 1, with `after` equal to entry 6 below. Its Statement ID is `pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za`.

The complete key statement files are:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=1 previous=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq kind=new-feed-key feed-key=ovwev5dnlx2npgq7q6ndmx46m4qcy3ayanryxrdcyg74i3mfgsmq
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q 3gnvfev3hqhzlfey6z4tv6g3gkcaktmkxpnyf76hfk2sainaia7o54b5v46y3rih76kqq3lhxubxweytig3uo6ngfk7cjgw5r7llqdq
```

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=2 previous=x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q fl5dlm4jzlwyk6rdgxb7x6xppgpahx4bu6m7iqp4q2ixdbz627gisucszt3p2uuuw3qisncjcyxdorvoyehtnkrb3fxgznlrndxjsda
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
| 1 | `root.txt` (0, 453), `policy.txt` (453, 52), `key-statements/1-x4i32lllmqpogmz2pbrwmr732dhxjlfikhn74qbojplu5pdl5e6a.txt` (505, 398), `segments/000001` (903, 734) | `padding/1-1`, 14,747 bytes |
| 2 | `segments/000002` (16,384, 1,258) | `padding/2-1`, 15,126 bytes |
| 3 | `key-statements/2-pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za.txt` (32,768, 457), `segments/000003` (33,225, 373) | `padding/3-2`, 15,554 bytes |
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

Paths are relative to the collection root and are not Unicode-normalized. A name does not have to be valid UTF-8. A reader writes the original bytes on a filesystem that can represent them and reports an error where it cannot, such as a non-UTF-8 name on Windows. Two names that differ only by case or normalization stay distinct in the manifest and may still collide on a host filesystem; `rebuild` then reports the second file as missing rather than overwriting the first, and restores the rest.

Publish never writes a path that a reader must refuse. A manifest reader refuses, and so does publish:

- an absolute path: a leading `/`, a leading `\`, a Windows drive prefix such as `C:`, or a UNC path;
- any segment `.` or `..`, checking both `/` and `\` so a path cannot become unsafe on another platform;
- an empty path, an empty segment, a trailing `/`, NUL or a truncated escape;
- a backslash anywhere in the path, so the rule is the same on every target.

A literal backslash is valid in the line format and is escaped there. A reader refuses it anyway so that a restored name cannot change meaning on a platform where it is a separator; publish therefore refuses to emit one. A reader never overwrites a file it already wrote. It resolves all winning paths first. `retrieve` stops with an error if a destination already exists, including a case-insensitive collision; `rebuild` follows [its own rule](#rebuild-layout-and-later-wins-question-11) and goes on with the other files.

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

The approved skip rule is option A.

- **Option A (Elephant):** skip a file only when the same collection, path and hash are already recorded in an active dataset. A new path is packed with its bytes even when an older dataset holds the same content. A manifest therefore names only files in its own dataset, and one dataset restores alone.
- **Option B:** skip any hash already in the index. This saves bytes across datasets but leaves a renamed or copied path recorded nowhere unless the index gains a separate path record and datasets become dependent on one another. It contradicts the self-contained dataset layout.

The earlier wording "a file already in the index is not packed twice" was ambiguous and is replaced by option A. With option A, a changed file at an existing path is packed under that path and wins by the later-wins rule; a retired or deleted path is no longer active and is packed again if it reappears.

Packing is a deterministic greedy pass. Paths are compared as unescaped bytes, shortest first when one is a prefix of another.

1. Hash every regular file, form its path relative to the collection root, and drop the files skipped by the rule above.
2. Sort the remaining files by path.
3. Keep one current dataset. For each file in order:
   - If it must be split, seal any non-empty current dataset, emit the part datasets in part order, and start a fresh current dataset.
   - Otherwise compute what adding it would cost: its bytes plus its manifest line if its hash is not already in the current dataset, or only its manifest line if it is. If the current dataset is non-empty and the file would push it past either cap, seal it and start a fresh one. Then add the file.
4. Seal the last current dataset if it is non-empty, even when it is small.

Sealing assigns the next sequence number. The final, partly filled dataset is a dataset like any other: it is published and never changed. The next `publish` run starts a new dataset and never appends to the old one, so a run that adds one small file creates one small dataset. This is the price of immutable, self-contained datasets; an archive that publishes often should batch changes. A run with no new files creates no dataset and no segment.

The same file tree, collection name and starting sequence give the same datasets and the same dataset IDs on every machine. Torrent creation is deterministic too: v1 only, 4 MiB pieces, files listed by stored path in byte order, a fixed info dictionary, and no creation date, comment, `created by` or other host-dependent field in the `.torrent`.

`internal/dataset` makes the dataset torrent through `internal/swarm`. The info dictionary's `name` is the dataset's torrent name, passed independently of the directory's on-disk name, so the two names need not match. The metainfo contains the info dictionary and nothing else: no announce URL, announce list, DHT node, web seed, private flag, creation date, comment or `created by`. Those optional fields are omitted, not merely set to zero. The pieces are 4 MiB (4,194,304 bytes), and the file list is sorted by slash-joined stored path using byte comparison, not locale collation, so a directory copied to another target keeps the same dataset ID. The torrent is saved at `<work-dir>/torrents/<dataset ID>.torrent`; the dataset ID is the info hash written as 40 lower-case hexadecimal characters. Metadata received for a dataset ID is accepted only when the SHA-1 of its exact info-dictionary bytes equals that ID; the same check rejects a torrent whose name, file order, piece length or piece hashes differ.

### Catalog (question 9)

The collection name `catalog` is reserved. Publish refuses it for ordinary data. In this section, an "ordinary" add entry is one outside the `catalog` collection.

A catalog is a dataset in the `catalog` collection. For each index segment that contains ordinary add entries, the catalog holds a copy of every added dataset's `manifest` and, when it has one, its `wholes`. Inside the catalog, these copies have the logical paths:

```
<segment number>/<torrent name>/manifest
<segment number>/<torrent name>/wholes
```

The segment number is the segment's position in the index, counting from 1, written in decimal without leading zeros. The torrent name identifies the dataset within that segment, and the add entry maps it to the dataset ID. The copies are stored under their own hashes like any other file, and the catalog's own manifest maps those hashes to the logical paths above. Two identical `wholes` copies share one stored file and keep two manifest lines. A catalog is self-contained, has no `wholes` unless it holds a split part, and obeys the same caps and packing rule as any other dataset.

A catalog cannot contain its own manifest, so it is never listed in the segment it covers. Each `publish` run appends its data segments first and then its catalog segments, each with at most 10,000 entries, as [Segments](#segments-question-6) specifies. Every catalog segment follows every data segment of the run, so the catalog add entries for a data segment are always later in the log and a catalog never names itself. A run with no ordinary add entries needs no catalog.

A catalog's weight is the largest weight among the datasets it covers, so path lookup is at least as available as the data it describes. Catalogs are placed, audited, rescued and evicted like any other dataset. `rebuild` and ordinary path restoration do not restore the reserved `catalog` collection.

If one segment's copies do not fit one catalog dataset, they are packed into several catalog datasets by the same deterministic rule, and all are listed in the following catalog segment or segments. If a copied manifest would need to be split to fit a catalog, publish refuses with an error. At the production cap this cannot happen for a dataset within the file cap on a supported filesystem.

`internal/catalog` builds the logical tree above and passes it through `internal/dataset`'s ordinary packer, with catalog mode refusing to split any copied file. A reader recovers dataset IDs by joining each `<segment number>/<torrent name>` to the verified log's add entries; the catalog bytes carry no IDs, so a read without that log order returns names, collections and copies only. The packer may place one dataset's `manifest` and `wholes` copies on opposite sides of a catalog boundary, so path search joins a segment's catalog set by dataset ID before it resolves "later wins" within a collection.

### Publish inputs and the archive's working directory (question 10)

The command is:

```
trumpet publish <dir> [--collection <name>] [--weight <n>]
                      [--work-dir <path>] [--feed-key <file>]
                      [--policy <file>] [--root <file>] [--key-statement <file>]...
                      [--copy] [--no-seed] [--port <n>]

trumpet publish --seed-only --feed-key <file> [--work-dir <path>]
                            [--port <n>]

trumpet publish --put-item <item file>... [--work-dir <path>]
```

- `<dir>` is the collection root. `--collection` defaults to the base name of `<dir>`. `--weight` defaults to 1 and must be in TOOT-25's range of 1 through 1,000,000.
- `--work-dir` defaults to `./trumpet-work` in the current directory. Publish refuses a work directory inside `<dir>`, so the next run cannot ingest its own output.
- `--feed-key` is required and names the online feed key that signs the add entries, the root item when this machine holds the address hint, and the DHT record. It is the only private key `publish` reads; the operator and trustee keys stay offline. The key is never copied into the work directory. Ready-made key-statement items are public files: the online half reads `*.dht-item` files directly in the work directory and in its optional `dht-items/` folder. If either cannot be listed, it says so on stderr, puts the items it could read and retries sooner. It re-puts every freeze, veto and unknown kind. Of the chain statements it re-puts only the newest authorized one per signer and kind in the verified key history, and a trustee-signed one that continues that history, itself or after other held ones. Its other signatures may still be on their way. A superseded, ignored or foreign-feed statement is not re-put. The next index version also takes the statements in these items, as [How statements travel](#how-statements-travel) says. `root.item` caches the signed root item for keyless re-put. It never supplies the feed address: that comes from `publish-state` or `feed-address`, as described below. Offline publish and append write it when they hold the hint key, so a first `--no-seed` run leaves the item new clients need even after a later rotation. The write happens before `publish-state` advances and fails the run if it cannot be completed; a run that changes the feed key without the old hint key is refused when `root.item` is missing or invalid. After the change, a lost item is a warning, so it never blocks a publish or a signed delete. `publish --repair-root-item --feed-key <old key>` restores it offline, and `--seed-only` keeps seeding while the item is missing or cannot be written, but logs that new clients need the repair. A first publish is refused when the work directory already holds a `root.item` that does not verify for the new feed address: that file may be the last signed copy for the old address, so the operator restores the old work directory or moves the file away. The first publish uses the current feed key as the hint, and every later run, `--seed-only` included, keeps the hint from `publish-state` or `feed-address` and stops when both are lost.
- `--policy` names the content policy text. It is required on the first publish, because its exact bytes must hash to the root statement's `policy` field and become `index/policy.txt`; it is optional afterwards, and a supplied file must equal the policy already in the index.
- `--root` names the root statement. It is required on the first publish and optional afterwards, because publish keeps it in the index. Every index version carries the root statement and all key statements so far.
- `--key-statement` is repeatable and names pre-signed key statements to add to the index. Statements already carried by the index are kept. A statement for another feed, or with too few signatures for its kind and activation, is refused, because its file in the index could never gain more. So are two that fork the key history, also behind a gap in it, because new clients would stop there. A new `new-feed-key` statement must have `after` equal to the head being extended, or publish refuses it and leaves the index unchanged. The key statements, including those already in the index, must name the `--feed-key` key as current.
- `--copy` chooses copying instead of hard links, as described below.
- `--no-seed` stops after the index directory and index torrent are written and opens no network connection. It cannot be combined with `--seed-only`. Without it, the online half opens one BitTorrent/DHT client on `--port`, seeds the exact current index, puts the root item, every ready-made key-statement item and the DHT record, then seeds every listed dataset the work directory holds and keeps seeding and re-putting those items about hourly until interrupted. The record is put only after the index is being seeded. `--port` defaults to 42069 and is shared by BitTorrent TCP and DHT UDP. `--seed-only` skips packing and runs only this online half against the work directory, which is how an archive restarts after a reboot. It first finishes an interrupted index replacement under the writer lock and rebuilds a stale `index.torrent` from the verified index directory, so it cannot serve or record the old index by mistake.
- `--status` is used only with `--seed-only`. It prints the count of each listed dataset from the ledger in the work directory's `state`, then exits. `--feed-key` is not needed. [Lifecycle](#lifecycle) step 2 says what the number means.

`trumpet publish --put-item <item file>…` needs no work directory. It checks every file, starts a DHT client, puts the items once and exits. Given `--work-dir`, it first copies the items into `dht-items/` without taking the lock, so it works beside the seeding process, and refuses an item for another feed.

`trumpet publish --fork <old index directory>` replaces the first `publish <dir>` when the root statement is a fork's, and a plain first publish refuses such a root. It takes `--root`, `--policy`, `--key-statement` and `--feed-key` as a first publish does, and no `<dir>`: the fork's own files are published afterwards in the usual way. The old index directory is a follower's `index/<info hash>` folder or an archive's `index` folder, and the new work directory may not be inside it. The command puts no dataset in the work directory. A dataset folder placed in `datasets/<dataset ID>/` is checked and seeded like any other. Adding files to an adopted collection needs the folders of all its listed datasets there, because publish reads their manifests to see what is already published; another collection name needs none.

Three other modes share the same work directory. `trumpet publish --export-head <file>` writes the offline handoff defined in [Signing operator entries offline](#signing-operator-entries-offline-question-9), `trumpet publish --append <entry file>…` appends the entries signed from that handoff, and `trumpet publish --seed-only` skips packing and runs only the online half. All modes accept `--work-dir <path>` and the online forms accept `--port <n>`. `--no-seed` stops before any network operation. `--seed-only` takes no collection directory.

The work directory is the archive's equivalent of a volunteer's data directory. It is created with a marker and publish refuses a non-empty directory it did not create. `TRUMPET-WORK` is a regular file containing exactly these two lines and a final newline:

```
trumpet archive work directory
format 1
```

A missing or empty directory gets the marker. A directory whose only entry is a regular `TRUMPET-WORK` whose contents are a strict prefix of the marker is an interrupted first write: publish removes the prefix and completes the marker. An empty marker file is such a prefix. A truncated marker beside any other entry is not recognized and is refused with the rest of that directory left untouched. A non-empty directory with the exact marker is opened and unknown files are left alone. Any other non-empty directory is refused and left untouched. Publish writes only inside it:

```
<work-dir>/
  TRUMPET-WORK                 marker file
  index/                       the current index torrent payload
    root.txt
    policy.txt
    segments/
    key-statements/
    padding/
  index.torrent                the current index torrent's metainfo
  index-order                  exact index file order, a repair cache
  publish-state                online-half handoff, in the format below
  feed-address                 durable feed address copy, in the format below
  publish.lock                 the writer lock, present while a command runs
  root.item                    complete signed root item, ready to re-put
  dht-record.item              current signed record item, ready to put
  dht-items/                   optional folder for ready-made key-statement items
  <Statement ID>-<signer>-<transport sequence>.dht-item
                               ready-made key-statement items, directly or in dht-items/,
                               put by the online half
  torrents/<dataset ID>.torrent
  datasets/<dataset ID>/       the dataset's torrent root, seeded in place
  state                        cache, rebuilt by scanning index/ and datasets/
  .publish-tmp/                staging, commit and dataset-torrent temporary files, present only during a run
    TRUMPET-TMP                temporary-directory ownership marker
```

Publish's recovery-managed staging and commit files live in `.publish-tmp/`. The directory is created with mode 0700 and its `TRUMPET-TMP` marker is a regular file containing exactly these two lines and a final newline:

```
trumpet publish temporary directory
format 1
```

Publish builds the marked directory under a unique `.publish-tmp-init-*` name, flushes that directory, renames it to `.publish-tmp` and flushes the work directory, so neither a crash nor a power loss can leave a markerless `.publish-tmp`. If either flush fails, the write that needed the directory fails too. Cleanup renames it to a unique `.publish-tmp-old-*` name before removing it. Recovery removes those init and old siblings only when they carry the exact marker.

Dataset `.torrent` writes stage their temporary `.torrent-*` file in `.publish-tmp/` and rename it into `torrents/`, so a crash during the write leaves it in the recovery-managed directory rather than in `torrents/`. A `.torrent-*` file that an older publisher left directly in `torrents/` is unknown data: recovery leaves it alone.

One `publish`, `publish --export-head` or `publish --append` runs at a time
in a work directory. Each takes the kernel lock on `publish.lock` before it
reads the index for a run, holds it through the index replacement, and
releases it on exit, including a crash. A second writer is refused rather
than allowed to overwrite a concurrent append or publish. `--export-head`
and `--append` also run the interrupted-commit recovery under that lock
before they verify the index.

Recovery removes `.publish-tmp/` only when it is a real directory with that exact marker. When a crash between the two index renames left `index/` missing, recovery first restores the newest `index-old-*` backup from inside the managed directory, then retires it. A successful publish removes it too. A `.publish-tmp` without the exact marker is unknown data: it is left alone and publish refuses to reuse it. Every other temporary-looking name outside the managed directories, such as `.index-tmp-notes/` or a `.torrent-*` file in `torrents/`, is also unknown data: recovery never restores, renames or deletes it.

`index/` is replaced as one version: the new payload is built under a temporary name, verified from the feed address, and renamed into place only after every dataset and catalog directory is ready. The previous index version is kept until that rename. `index.torrent` is built with the historical version-block file order that `internal/index` reports, not with a lexical directory walk.

`index-order` is a versioned cache of that exact file order, written by replace-and-rename with the index version:

```
trumpet-index-order 1
<one payload path per line, in index.torrent order>
```

It exists so that losing `index.torrent` does not require guessing a historical order. A complete `index-order` (or `index.torrent` file list) is authoritative. An earlier version's list is also authoritative when the info hash computed from it matches `publish-state` or the DHT record; the files added since are appended in canonical order. If neither file survives, publish tries the canonical order and the legacy orders, and refuses to rewrite when `publish-state` names an index that none of them reproduces. A legacy index whose statements arrived out of sequence has no unambiguous directory-only reconstruction, so it also requires one of the two order files.

`publish-state` is a rebuildable cache, written by replace-and-rename after `index.torrent` and followed by a directory flush. A directory-flush failure after the rename is reported as a warning, not as a failed write: the file is already in place, and the index must not roll back to a state the cache no longer names. A missing, malformed or wrong-feed file is rebuilt from the verified index, `feed-address` and the signed record. Offline publish and append create `root.item` while the current key is still the hint, so the original address stays bootstrappable after a rotation. A failed write stops the run. A failed flush of a complete `root.item`, whether just written or already in place, also stops a publish or a repair, but an append only warns and continues: it never changes the feed key, and the flush must not block a signed delete. A rotation without the old hint key is refused when the item is missing or invalid. The repair command restores the item with the old key; seed-only remains available for existing followers while that repair is pending. An interrupted index replacement is recovered under the writer lock before the index is read, and a stale `index.torrent` is rebuilt from `index/` before seeding. `root.item` and `dht-record.item` are replaced the same atomic way, so a crash leaves the old complete file or the new one, never a truncated file:

```
trumpet-publish-state 1
address=<feed address>
feed-key=<current feed public key>
index=<40 lower-case hex index info hash>
next-record-sequence=<n>
last-record-sequence=<n>
last-record-index=<40 lower-case hex index info hash>
next-record-index=<40 lower-case hex index info hash>
```

`next-record-sequence` is the sequence the online half must put next under the named feed key and this feed's root-derived record salt. The offline half writes its floor: it starts at 1, and is one above the sequence in `dht-record.item` only when that file was signed by the same key under this feed's record salt; a record under another root's salt is another feed's item and is ignored. The online half pairs it with `next-record-index` when it reserves an exact sequence before a put. A lost state file never lowers it. A state file that cannot be parsed counts as lost: publish derives the sequence from the signed record and rewrites the file. A record at the largest BEP 44 sequence has no valid next sequence, so publish refuses to advance instead of overflowing.

`next-record-index` is the index for which the online half reserved `next-record-sequence` immediately before a put. The reservation is written first, and the put does not happen unless that write succeeds, so a crash or a later save failure cannot make a different index reuse a sequence that may already have been put. A retry for the same index uses the same sequence, whether the put failed or succeeded; a different index uses one above the reserved sequence. After a successful put the online half clears the reservation. Before signing a record for a new index, the online half also reads the current record target from the DHT: a real not-found answer is the only evidence that the sequence is free, and a failed lookup leaves the new index unsigned and retried rather than guessing. A same-index re-put first tries the same lookup so it can adopt a higher sequence; if the lookup fails but the saved record names this index, that saved record is re-put anyway. A record already signed for this index at that sequence, in the DHT or in `dht-record.item`, is re-put byte for byte, including any field this version does not know, because the DHT refuses different bytes at the same sequence. A missing or stale `dht-record.item` is repaired from the DHT before a new index is signed. When `publish-state` and `dht-record.item` name different indexes at the same highest sequence, either may already be in the DHT, so the online half signs neither there again: it puts the current index one sequence higher, and waits for a working lookup first. An empty `last-record-index` means the index is unknown, not different: the saved record or the DHT may supply it.

`last-record-sequence` and `last-record-index` are the sequence and index of the record the online half last put successfully. They are written only after a successful put, never before it. A failed put leaves them untouched, so the retry uses the same sequence. The online half re-puts an unchanged index at its saved sequence and gives a new index one above the last successful put. It never lowers the sequence. The signed record itself is `dht-record.item`, written after the put and before the sequence fields. The offline half preserves both the reservation and the last-put fields; a replacement feed key starts a new record target, so neither carries over to it.

The feed key hint in `address` is not derivable from the verified index after a key rotation. `feed-address` is its durable second copy, written by replace-and-rename with `publish-state`:

```
trumpet-feed-address 1
address=<feed address>
```

Version 1 readers ignore unknown fields. On a later run, publish uses a `publish-state` address that matches the index root; a missing or unparseable state file falls back to this copy, and a no-op repair restores both files. A copy for another root is ignored when the other file matches the index, but two matching copies with different feed key hints are an error rather than a silent address change. If neither file yields an address for the existing index, a normal publish or `publish --append` fails before writing a new index, torrent or state, and the operator must restore one of the files. `publish --export-head` is read-only and can still export the verified head without a hint. An existing work directory without `feed-address` gains it on the next successful publish while `publish-state` is usable.

A first publish stages its new address copy in `.publish-tmp/` before the index swap. Interrupted-commit recovery installs that staged copy only when a real index with `root.txt` is present, including an index restored from its backup, and discards it when no index survived. A crash can therefore leave either the old recoverable state or the new index with its address, never a new index with no way to recover the hint.

The record of what is already published is the index plus the manifests in `datasets/`, not a separate database. `state` caches the active path-to-hash map, the next sequence number per collection and the next segment number. It is a cache: publish rebuilds these by scanning the work directory. This follows decision 0002. (A [private feed](#private-feeds-not-built) would need a reader key for that rebuild.) This build scans at each run and does not cache them yet.

`state` also holds the archive's verified-holder ledger, in the [state cache format](#state-file-layout-question-4): the `audit`, `audit-pass`, `audit-own` and `audit-clock` records, and `leave-retry`. A scan cannot rebuild these. If the file is lost or damaged, every count starts again from zero, so the archive leaves later and never too early.

By default, a dataset's stored files are **hard links** to the originals, as in Elephant, so the archive does not store a second copy. This needs the work directory and the collection on one filesystem. Publish hashes a file in full before linking it, never writes through an existing link, and refuses to cross filesystems unless `--copy` is given. In copy mode it copies the bytes instead. A split file's parts are always copied, because a part is a byte range rather than an existing file and cannot be hard-linked. Hard links make the published dataset share an inode with the source, so the archive must not edit published originals in place afterwards; `--copy` gives an independent snapshot. In both modes the dataset directories hold every byte their manifests name, and seeding works without the source directory.

`publish` appends the new segment or segments, signs the add entries and the DHT record, builds the new index torrent, and seeds each new dataset. The archive keeps seeding until its seed-and-leave report shows 5 verified holders in a post-stop check for every dataset, as Lifecycle step 2 says.

### Rebuild layout and later wins (question 11)

`trumpet rebuild <address> <dir>` writes `<dir>/<collection>/<path>`. The collection comes from the add entry. When recovering one dataset without an index, the collection is the torrent name with its final `-NNNNNN` removed. Collection names are validated with the same rules as publish before anything is written.

Only add entries still active in the index are rebuilt; retired, deleted and voided entries are skipped. "Later wins" applies within one collection only: when two active add entries name the same collection and path, the one later in the index wins. The same path in two collections is two different files, under two collection directories. Rebuild resolves the winner for every collection and path first, then writes each file once; it never overwrites a file it already wrote.

- **Index.** With the network, rebuild fetches and verifies the current index with the one-shot check and applies the class gate exactly as [retrieve from a feed](#from-a-feed) does. `--offline` opens no network connection, so there is no gate. The index must then be in the `--from` folder: the version named by `feeds/<feed address>/index/current`, else `index/`, else a folder with the index torrent's name, `trumpet-index-<root Statement ID>`. It is verified from the feed address, as a client that sees the feed for the first time would.
- **Datasets.** Every dataset's own `manifest` and `wholes` are read first, from the `--from` folder when it has the dataset and from the swarm otherwise. In the folder, a dataset is `<dataset ID>/` or `<torrent name>/`, directly or under `datasets/`, which covers a client's data directory, an archive's work directory and a stock client's downloads. A copy counts only when `manifest`, any `wholes` and the stored files the manifest names are all there and hash to the dataset ID; extra files are ignored. The folder is only read. Rebuild refuses a folder that contains the destination or is inside it.
- **A dataset that cannot be read.** The feed's catalogs are not restored, but when a dataset is unavailable or its manifest is refused they name the files it holds. Those files are reported as missing with the dataset each needs, and an older version is not restored in their place. If no catalog covers the dataset, rebuild says that its files are unknown and that a later version may be missing. One bad dataset does not stop the others.
- **Existing files.** A file that is already present with the right hash is skipped, so running the same command again continues an interrupted rebuild. A file with other content is reported and kept unless `--overwrite` is given. Two names that the filesystem treats as one are reported, and even `--overwrite` does not replace one with the other.
- **Split files.** Each part is written beside its file under its part name. When every part is present and verified, rebuild checks the whole-file hash over the parts, then appends them in order to the first part's file, removes each part after its bytes are on disk, and gives the result the original name. If a part is missing, or the whole-file hash does not match, the parts stay under their part names, so a later run or `cat` can finish. A run stopped during a join is recognised by the hashes of the parts already appended.
- **Disk space.** Datasets are downloaded one at a time, only the stored files that are needed, and erased after use. A rebuild needs the size of the restored files plus about one dataset.

For a feed published from a directory with no retires, deletes or voids, the restored collection is identical to that directory, except for what [publish does not pack](#what-publish-packs-question-7): empty directories, links, permissions and times.

Exit codes: 0 every file is in place and verified, 1 another failure, 2 wrong usage, 4 some files are missing or were kept with other content, 5 the feed could not be verified, 130 interrupted.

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

The example can be recovered with stock tools. The tested procedure is [Recovery without Trumpet](docs/recovery-without-trumpet.md), and `scripts/recover.sh` restores it with:

```
sh scripts/recover.sh index/ datasets/ restored/
```

Here `index/` is the downloaded index payload and `datasets/` holds the five downloaded dataset folders, named by dataset ID or torrent name. The script restores `demo/a.txt`, `demo/c.txt`, `demo/d.txt` and `demo/e/f.txt`, joins the two `b.txt` parts into `demo/b.txt`, and checks every SHA-256. It refuses absolute and `..` paths. Names with escapes need `trumpet rebuild` or a real `sha256sum`-format parser. No Trumpet code is involved.

### Private feeds (not built)

[Decision 0010](docs/decisions/0010-private-feeds-encrypted-datasets-and-reader-keys.md) defines a `private` class. Nothing implements it yet. The rules above are written for `open` feeds, and these would differ in a private one:

| Rule for an `open` feed | In a `private` feed |
| --- | --- |
| A stored file is named by the SHA-256 of the original, and `manifest` maps it to the original path | The hash is of the encrypted file, and `manifest` gives only encrypted names. The real manifest is an encrypted file inside the dataset |
| An entry's collection is the collection's name | It is a random label, and the real name is encrypted inside the dataset. Catalogs keep `catalog` |
| The same files give the same dataset ID everywhere | Keys are random, so they do not |
| A dataset hard-links the originals | The work directory holds an encrypted copy |
| Publish rebuilds a lost `state` cache alone | The rebuild needs a reader key. Without one, publish stops |
| Catalogs hold readable manifests | Catalogs are encrypted too |
| The index payload is the list under [The index torrent layout](#the-index-torrent-layout-question-7), with `padding/<S>-<K>` | It also has `envelopes/<NNNNNN>.age`, and padding is `padding/<S>-<K>-<E>` |
| The append-only test compares entries and key statements | It also compares envelopes |
| `follow` needs no flag for the class `open` | A release that does not implement `private` refuses the feed, whatever `--accept-class` says. One that does needs `--accept-class private` |
| `retrieve` and `rebuild` need no key | They need `--identity <file>` to restore original files |
| Eviction and seed and leave need 5 other verified holders, and audits aim for 6. The final check is stop-and-check: stop serving the dataset, audit answers included, audit the others again, and erase or leave only if 5 pass | They need two thirds of the group, rounded up and at least 2, and audits aim for one more if the group has that many other machines. The same stop-and-check applies before erasing or leaving |
| Entry kinds are `add`, `retire`, `delete` and `void` | `group` is added. It states the size of the group, and the operator key signs it |

Trust, key statements, placement, how an audit works, rescue and quarantine do not differ.

## Placement

Each client picks its own datasets with a private, repeatable dice roll, so copies spread evenly with no coordinator and no knowledge of other clients.

1. **Score.** For each dataset the client computes a number from its own random client ID and the dataset ID, tilted by the dataset's weight. For fixed inputs, the score never changes. [Score function](#1-score-function) fixes the arithmetic and ordering.
2. **Fill.** The client computes the wanted set: the best-scoring candidates that fit the budget after the reserve and other budget charges. Across all clients, this spreads copies in proportion to weight. Fill only plans; it never downloads, stops seeding or erases.
3. **New data on a full disk.** New data changes the wanted set, with no separate swap rule. A new dataset can only displace a held dataset that ranks behind it, and one that ranks behind every held dataset is not downloaded. Removing the displaced dataset is eviction, not fill.
4. **Rescue.** For each client and dataset, seven consecutive daily holder observations must have an arithmetic mean below 3. The rescue then has its own day one on that client. On day `n`, the client joins when `u <= n / 100`, up to day 100. A rescue ends on a valid seven-day mean of 3 or more; a missed observation also ends the epoch as unknown. A client that took the dataset keeps it under the ordinary rules. [Rescue timing](#4-rescue-timing-question-4--answered) gives the exact state machine.
5. **Audit.** A holder checks another holder on a dedicated BitTorrent peer-protocol connection by requesting one random 16 KiB block, or the short final block when a dataset's tail is shorter than 16 KiB, and comparing it with its own copy. Only a passing audit run by this client creates a verified holder. The client counts one verified holder per IPv4 /24 or IPv6 /32 in the last 7 days. [The audit exchange](#6-the-audit-exchange-question-6) and [the audit schedule](#7-audit-schedule-question-7) give the wire exchange and the ledger.
6. **Eviction.** A client evicts only to make room for a verified replacement that fill wants, one replacement at a time. It first checks that its ledger already has 5 other verified holders of each victim and that the allowance is enough. Then it downloads and verifies the replacement into actual free headroom (the reserve plus any genuinely free ordinary space) first, evicts the worst-scoring unwanted datasets that pass the audits, and only then releases the reserve. Each victim needs 5 other verified holders in a final stop-and-check: the client stops serving that victim, audit answers included, audits the others again, and erases only if five distinct groups pass using audits started after the stop. A failed check resumes service and waits a random 1 to 7 days. Every byte of the eviction batch also passes the allowance rule. [Eviction allowance](#9-the-eviction-allowance-question-9--answered), [order of an eviction](#10-order-of-an-eviction-question-10), [the hold step's part](#evictions), [concurrent evictions](#10b-concurrent-evictions-and-the-copy-floor-toot-114) and [reserve staging](#10a-reserve-staging-which-free-space-may-hold-the-replacement-toot-82) give the exact gates.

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
4. Distinct addresses with the same IP count once, so two ports on one host are one holder. A connected full-claim peer at that IP counts whichever port it used, because a peer that dialled this client shows a port the DHT does not know. The client's own local complete, self-verified and currently seeding dataset adds one. A partial, quarantined or not-yet-verified local dataset adds zero.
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

A slot is 24 hours. Every dataset's first successful sample starts slot zero for that dataset, so slots are elapsed-time slots, not UTC calendar days. A sample belongs to the slot in which its lookup starts. There are no holder-lookup retries: a lookup that fails, that no DHT node answers or that has not completed within 60 seconds is a missed slot. So is a sample with too many addresses. A near-ramp dataset's next scheduled sample is the next day; a far-ramp dataset waits for its next weekly sample.

The schedule is:

- **Near-ramp datasets:** when `u <= 0.10`, sample once in every slot.
- **Far-ramp datasets:** when `u > 0.10`, sample once every seven slots.
- **Low observation:** if any far-dataset sample has a count below 3, start a new daily slot sequence at that sample. That sample is slot zero. The next six samples are due one per day; the old weekly samples do not fill the new window. A low sample inside a daily sequence asks for the six slots after it in the same way, and the sequence goes on.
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

For slots 0 through 6, let `h_i` be the number of holders observed in slot `i`: other full-claiming peers after IP deduplication, plus one if this client was itself a complete, self-verified, seeding holder when that slot's sample was taken. The seven-slot estimate is:

```text
H7 = (h0 + h1 + h2 + h3 + h4 + h5 + h6) / 7
H7 < 3   exactly when   h0 + h1 + ... + h6 < 21
```

The integer sum is the test; implementations do not need a floating-point average. A holder seen in only two of the seven slots contributes 2 to the sum, or `2/7` of a copy over the week. That is how a client that is online for only part of the week counts as a fraction of a copy. The window is evaluated at the end of each slot using that slot and the previous six. Seven daily slots cover exactly seven days from the start of slot zero to the end of slot six.

A missed slot means there is no estimate at all, not an `h = 0`, not the previous value and not an average over only the slots that happened. The next successful sample starts a new seven-slot sequence. This is stricter than dropping missing values from the denominator and prevents a part-time client from turning a few lucky observations into a rescue. A client that has run for less than seven days can conclude nothing about the floor and cannot rescue. The same rule applies after a restart: observations do not have to be durable, but seven new consecutive slots do.

This client counts itself when, and only when, it is a full holder. Thus two other holders plus this client make `h = 3`; two other holders and a still-downloading local client make `h = 2`. A rescue join does not instantly end the low estimate: the new local copy contributes only from the first sample after it is complete and seeding, and old low slots leave the window one at a time.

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

A rescue that is later unwanted can itself be a victim of ordinary eviction. Its removal is not a special rescue release and still needs a verified replacement, the allowance, and a final stop-and-check with five post-stop verified groups.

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

The verified-holder ledger is per dataset and network group. It stores the last passing audit time; it does not store DHT estimates or claimed peers as evidence. A pass is valid while `now - pass_time < 7 days`, using the injected clock. At exactly seven days it expires. The ledger keeps the latest clock reading it has seen. If the clock is behind that reading, it was set back, and every pass moves back by the same difference: it keeps the age it had, and one that has expired stays expired. So a clock change cannot lengthen eviction evidence. A clock that ran ahead for a while can only make passes expire early. The ledger reads the clock at every count and, between audit rounds, once a minute. The reading is saved with every ledger record, when a pass expires or moves, and at least once an hour while there are passes. A clock that is set back while the client is off is therefore noticed only as far as it falls behind the saved reading.

The schedule is:

1. **Priority set.** Keep the eight worst-scoring held datasets that are eligible for eviction, worst first. If there are fewer than eight, the worst-scoring held datasets that fill wants take the places that are left, because newer datasets push those out next. Add every dataset selected as a victim for a pending replacement, even if that temporarily makes the set larger than eight. Quarantined datasets and the index are not in it.
2. **Target six, require five.** For each priority dataset, try to keep six verified groups: the required five plus one spare. The sixth does not weaken the eviction gate; it gives one expiry or failure of headroom. Six is the count that [question 8](#8-what-5-other-holders-means-question-8) defines. While that count leaves a group out because the client's own is unknown, six groups that pass would leave no spare, so the aim rises by one, to seven groups that pass.
3. **Top up.** While a priority dataset has fewer than six fresh groups, run an audit round immediately and then every 6 hours. A round starts with one fresh DHT lookup; if the lookup has not completed within 60 seconds, the round has no peers. Otherwise it tries at most 12 distinct not-yet-fresh network groups from that lookup and stops early at six. Peers are still required to show a full piece set before the block request.
4. **Refresh.** Refresh each passing group when its pass is 6 days old. If the refresh gives no answer twice, start a top-up round at once; the old pass remains valid only until day 7.
   The renewal asks the address that passed, without a lookup, and once per pass. It counts toward the 12 groups of its round. A round renews no more passes than it needs to reach six, the first to expire first; the others wait for the next top-up round. If it gives wrong data or no answer, the lookup follows in the same round. While the renewals alone cannot bring the dataset to six groups, they wait for its next top-up round, at most 6 hours, so they do not put that round off. A dataset that already has six groups with passes younger than 6 days needs no renewal of a seventh.
5. **Background.** For every other held dataset, audit one dataset per hour in round-robin order. Start with one fresh DHT lookup under the same timeout, try at most three full-claiming peers and stop after one group passes. A later promotion to the priority set uses the top-up rule to reach six. This keeps some evidence warm without auditing every holder of every dataset.

With stable peers, eight priority datasets refreshing six groups per week need about seven block audits per day, or eight while each aims for seven groups, plus at most 24 background dataset rounds per day. In a swarm with no usable peers, the ordinary eight-dataset priority set has a hard bound of 8 × 4 × 12 = 384 attempts per day; each pending eviction victim outside that set adds up to another 48. Background rounds add at most 24 × 3 = 72 attempts per day. Where holders did pass before, each failed renewal can bring one round forward, which adds at most 12 attempts and one lookup. These bounds are before retries. The normal case is far below them. Peer discovery needs at most 32 priority lookups and 24 background lookups per day for the ordinary set, plus 4 per pending victim outside it, and one for each round that a failed renewal brings forward. These audit lookups are separate from the holder-sampling counts in question 2.

A round picks its groups from the lookup in random order, one address per group, so a few dead addresses cannot keep the others from being asked. It asks no group twice.

The scheduler never treats a claimed full piece set as a pass. It also never counts a group twice. Five passing peers on one /24 give one verified holder, not five.

#### 8. What “5 other holders” means (question 8)

**Proposed answer: five fresh, successful audits of other peers, in five distinct public network groups that do not contain this client's own address.**

For grouping:

- IPv4 uses the first 24 bits (`/24`). IPv6 uses the first 32 bits (`/32`). An IPv4-mapped IPv6 address is normalized to IPv4 first.
- A group has at most one entry in the verified-holder count, regardless of how many of its peers pass. A later pass in the same group only refreshes that entry.
- This client never audits itself and never adds its own holder count to the five. Every address assigned to a local interface, and the client's observed public address when known, has its whole group excluded from the five. A second peer in the same group is therefore not “other” for this purpose. A client learns its public address when a lookup returns it and the audit's handshake answers with the client's own peer ID: that audit has no result, the group's passes go, and the group is left out from then on. The state cache keeps it, so a restart does not forget it. A peer ID is not a secret, so another peer can answer with this client's. That can take away only a group in which the peer has an address, and there it can already remove the pass by sending wrong data. That can only delay an eviction, while counting a group that may be the client's own could allow one. It also makes the client take the wrong group for its own, which ends the subtraction in the next point. If a neighbour in the real one has passed too, the count is then one too high; TOOT-142 covers the copied peer ID. No answer over the network proves more, because a peer could relay the question to this client.
- **While the client does not know its own public group, the count is one group lower, and never below 0.** A neighbour in that group can pass an audit, and nothing shows that it is not another holder. So six groups that pass give a count of 5. Once the group is known, it is left out and nothing more is subtracted. The ledger applies this inside the count it gives out, so the summary, `survey`, eviction and the seed-and-leave report all use the same number.
  IPv4 and IPv6 are separate here, because a client can have a public group of each and a neighbour in each. The group of a family is known when a local interface has a public address of that family, or an audit has shown one. One group is subtracted for each family in which a group passed and the client's own is not known. So knowing only one of the two never makes the count too high, a client with IPv4 alone loses only one group, and with passes in both families and neither group known it loses two. A background round still ends at one pass.
  A known group can become out of date: when the provider gives the client a new public address, or the computer moves to another network, the client does not know the new group until an audit shows it, and it cannot tell that the old one is wrong. Until then the count can be one too high.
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

Credit is a gate, not permission by itself. Replacement verification, space needed, worst-first victim selection, the final stop-and-check with five post-stop verified groups per victim, and the allowance are still required.

**Exact credit replay.** Credit starts at zero when the feed's credit epoch starts. An epoch starts when the client looks for one and finds none: at the first run for the feed, or after the state cache was lost. The client cannot tell these apart, so both block eviction for 7 days. It accrues at `B / (20 * T)` bytes per second, capped at `K`. To avoid a second mutable balance, the client derives it from the append-only eviction ledger:

1. Set `c = 0` and `last = epoch`.
2. For each ledger entry `(time, bytes)` after the first `entries` ones, in file order, first accrue `c = min(K, c + floor(B * (time - last) / (20 * T)))`, then subtract `bytes`, then set `last = time`. A negative balance means the state is not trustworthy: stop automatic eviction.
3. At query time `t`, accrue once more to `t` with the same formula. The result is the available credit.

The epoch is local state. Its state-cache record is `eviction-credit`, under [State file layout](#state-file-layout-question-4). It holds the epoch start, the budget `B` used for accrual and the number of ledger entries before the epoch. If the current budget differs, the client starts a new epoch at zero and blocks eviction for 7 days. Losing the state cache that holds the epoch has the same effect; the block is a `blocked-until` line with this feed's address in the eviction ledger, so a change of one feed's budget leaves the credit of another feed in the same data directory alone. Losing the root `state` loses the epochs of all feeds. Losing the eviction ledger itself uses TOOT-40's existing 7-day block and then starts a fresh epoch with a block of its own, also for 7 days; no pre-loss eviction can still be in `U` after them. An epoch starts at the time the client notices the need for it. Every loss changes the block for all feeds, by one second more if a longer one was there, so each feed notices it from `loss`, whatever the clock said.

An epoch may have to start while the clock is behind the latest reading in `eviction-credit`. When the clock is corrected, the block would then be over too early. So the client marks the epoch as `behind`. When the clock reaches that reading again, a new epoch starts, with a new 7-day block. If the clock never does, because the reading came from a clock that ran ahead, the 7 days count from the epoch as usual. The reading is in the state cache, so it does not help when that is lost too. It also does not help when the clock is corrected to a time after the block but still before that reading, which needs a clock that first ran ahead and was then set back too far. The wait can then be too short. This limit is kept on purpose (TOOT-152). To the client, a clock that is corrected looks the same as a computer that was off for as long. A rule that waits for the old reading, or that starts the 7 days again after every such jump, could block a client for years after one wrong clock. The weekly limit, the credit and the five holders after the stop still apply, but the credit then counts the time the clock jumped over, and after a lost ledger the weekly limit does not know the evictions from before the loss. A new client ID uses the existing 30-day automatic-eviction block. These resets can only delay an eviction.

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

**Decided: plan the whole batch, stage and verify the replacement in the reserve staging area, recheck every gate, stop and re-audit each victim, evict worst first, and only then release the reserve. A larger replacement needs a larger victim batch; it never justifies skipping a gate.**

Let `F = B - R - X`, where `X` is all non-reserve bytes currently charged to the feed, including held datasets and any rescue reservations from question 5. Let `H = B - X`, the unallocated headroom after rescue reservations, including whatever reserve remains. Let replacement D have logical size `s`. If `s <= F`, there is no eviction: fill downloads D into ordinary free space. If `s > F`, eviction needs to free at least `s - F` bytes. A negative `F` means rescue has borrowed the reserve; the batch must free enough to place D and restore `H >= R`, not merely enough for D.

The sequence is:

1. **Plan.** Choose held datasets that are absent from the current wanted set, worst score first, with equal scores ordered by the higher dataset ID first. Take enough that their logical sizes sum to at least `s - F`. If there are not enough unwanted held datasets, stop; do not evict a wanted dataset. Add every chosen victim to the priority audit set.
2. **Precheck.** Every victim must already have five fresh verified groups, and the whole batch must pass the allowance rule. If not, wait for audits or credit. Do not download the replacement merely to discover that it cannot be placed. This precheck only decides whether to stage; it cannot authorize the final erasure.
3. **Stage.** Require `s <= H`, then reserve D's final size before downloading so concurrent rescues and evictions cannot spend it. That reservation is visible to other operations but is not part of this section's `X` until D becomes held. Download D entirely into the free headroom as the reserve staging area. The reserve is inside `B`, so the temporary peak is `X + s <= B`, not `B + s`. If a rescue has borrowed the reserve, D may still fit in the remaining headroom, but the victim batch must restore `H >= R`. While D is partial it is not a holder and no victim is touched. Question 10a fixes exactly which free bytes may be used and what happens when `s > H`.
4. **Verify.** Require every piece of D to be complete and piece-hash verified, and its logical size to match the add entry. `VerifyDataContext` alone is not enough: inspect every `PieceState`, as decision 0006 result 7 requires.
5. **Recheck.** Recompute `F`, the wanted set and the victim order. D must still be wanted, and the same worst-first unwanted victims must still be needed. Recheck every victim's five groups and the allowance for the whole batch. If the plan changed, evict nothing and leave D in the reserve while a new plan is made.
6. **Stop and check each victim.** Immediately before a victim's removal, stop serving it, including closing its audit-answer connections, but keep its bytes. Start an immediate priority audit round. Only audits started after this stop and still younger than seven days count for this final check; the ordinary seven-day ledger remains useful for the precheck, but its earlier passes do not. Audit the target of six groups where they exist and require at least five distinct groups to pass. Recheck the wanted set, victim order and allowance. A client that passed must not resume serving before it erases. If fewer than five pass, resume serving the victim at once, keep D staged, and wait a random 1 to 7 days before another stop-and-check for that victim. If another gate fails, resume serving and handle the refusal under the existing rule. Process a multi-victim batch one victim at a time, worst first.
7. **Evict.** Remove a victim only after its own stop-and-check passes. Stop the batch at the first failed check. An already completed eviction is not undone; an unchecked or failed victim is never removed. If the client resumes a victim, restarts before the eviction ledger write, or otherwise ends the stop episode, a later eviction needs a new stop-and-check; passes from the ended episode do not carry over. Once the ledger entry is written, the eviction is committed: a restart completes the erase without first serving the victim, so the committed eviction cannot be counted twice or turned into a serving copy that other clients count.
8. **Release the reserve.** Once the evicted bytes cover `s - F`, account D as an ordinary held dataset outside the reserve. The reserve is free again. Any excess space remains ordinary free space.

A replacement larger than its victim is normal. For example, if one 4 GB victim cannot cover an 8 GB replacement, the plan selects more worst-scoring unwanted victims until their sum covers the need, and their total counts as one allowance batch. If the replacement is smaller than the victim, the extra space is simply free after the eviction.

If the process stops partway, D remains complete in the reserve and can seed, but the reserve is not free and no second replacement can be staged there. Later ordinary planning may finish making room.

**Giving up a staged D (TOOT-149).** The reserve is a place to stage, not a place to keep data. **The maintainer decided: a D that is still staged may be erased at once, also when it is complete.** D is given up, and the next-best replacement gets its turn, when:

- **Nobody serves it.** 48 tries in a row, one for each completed feed check and so about 24 hours, brought no new verified piece.
- **It is no longer wanted.** No victim is evicted for it.

D is not given up when a delete or void took it out: partial or complete, it follows the quarantine clock. A complete D that no longer needs the reserve, or whose holder estimate is below 3, becomes an ordinary held dataset, and from then on only the ordinary held/eviction rules apply. [The hold step's part](#evictions) gives the details, and how a dataset that was given up waits for its next turn.

**The cost.** A complete D is served while it waits, so other clients and the archive may have counted this client as one of their 5 verified holders. No stop-and-check protects D when it is given up, so those counts can be too high for up to 7 days. If many clients staged the same D and a newer index makes it unwanted, they can all erase it in the same week. The floor of 3 limits this only where the client has seven days of holder samples. A peer that sends one new piece a day can also keep D staged for as long as D has pieces.

**Worked eviction timeline.** Use `B = 200 GB`, `W = 10 GB`, reserve `R = 20 GB` (10% of the budget), and assume the client has 10 GB of available credit and no eviction in the last 7 days. Dataset N (8 GB) is wanted, the non-reserve area is full (`F = 0`), and V is the worst-scoring unwanted held dataset at 8 GB. V has five fresh verified groups.

| Time | Action | Accounting and result |
| --- | --- | --- |
| Day 0, 10:00 | Plan N as replacement and V as the one victim. Prechecks pass. | Batch `S = 8 GB`, `U = 0`, credit 10 GB: ordinary batch passes. |
| Day 0, 10:01 | Download N into the 20 GB reserve; no eviction yet. | Peak use stays inside the budget; V is untouched. |
| Day 0, 10:11 | Every N piece verifies. Recheck wanted set, V's five groups and allowance. | All gates still pass. |
| Day 0, 10:11:30 | Stop serving V and audit the others again. All five groups pass using audits started after the stop. | Post-stop check passes; V is still on disk. |
| Day 0, 10:12 | Evict V and record 8 GB in the eviction ledger; account N as held. | `U = 8 GB`, credit 2 GB, reserve free. |
| Day 0, 11:00 | Another 4 GB replacement needs space and a 4 GB victim is available. | Denied twice over: `U + S = 12 GB > W`, and credit is below 4 GB. No eviction. |
| Day 7, 10:12:01 | The day-0 entry is now more than 7 days old; enough credit has accrued. | `U = 0` for a new batch. The new replacement can proceed only if its own audits and all other gates still pass. |

For a larger replacement, change the example to `B = 100 GB`, `W = 5 GB`, reserve `R = 10 GB` (10% of the budget), an 8 GB replacement and two 4 GB victims. The batch is `S = 8 GB`, not two independent 4 GB evictions. From zero credit it must wait until credit reaches 8 GB (11 days 4 hours 48 minutes at 5 GB/week) and `U = 0`. It then fits the 8 GB replacement into the 10 GB reserve, verifies it, stops serving and re-audits each 4 GB victim, evicts both after their post-stop checks pass, and releases the reserve. The rolling 5 GB line is exceeded only through the large-batch exception in question 9.

#### 10a. Reserve staging: which free space may hold the replacement (TOOT-82)

**Decided: a replacement may be staged in the reserve and in any other space that is actually free. Unused fill space is staging space only when it is free on disk. Fill capacity occupied by held datasets is not staging space. A replacement that does not fit the actual free headroom is not downloaded for eviction, and no victim is evicted.**

For one replacement D, define:

```text
X = every non-reserve byte charged to the feed or reserved for another
    planned download: held datasets, index, metadata, quarantine, partial
    downloads, and other rescue or eviction reservations; measured before
    D's own staging reservation
F = B - R - X    actual free space outside the reserve; may be negative
H = B - X        actual free headroom, including the reserve that remains
                 H = F + R
s = D's logical size from its add entry
```

`X` includes other operations' reservations so two downloads cannot spend the same bytes. D's own new reservation is the `s` being tested; it is not also subtracted from `X`. The staging check is exactly:

1. **`s <= F`: no eviction.** Download D into ordinary free space through the normal fill path.
2. **`F < s <= H`: stage, then evict.** Reserve D's final size before downloading. The download uses `min(s, max(0, F))` bytes of ordinary free space and the rest from the reserve. The whole temporary peak stays inside the budget: `X + s <= B`. Let `v` be the logical-size sum of the selected victims. The victim batch must satisfy `v >= s - F`, which both makes room for D and restores `H >= R` after D becomes held. No victim is touched until every piece of D is complete and piece-hash verified, its logical size matches the add entry, and every eviction gate has been rechecked. If `F` is negative because rescue borrowed the reserve, the same inequality also restores the reserve.
3. **`s > H`: refuse staging.** Do not start the eviction download and do not evict anything. Report D's size `s`, the available headroom `H`, its split into `F` outside the reserve and `R` of reserve, and the shortfall `s - H`. Keep D wanted and every victim held and seeding. D does not hold back the others: the next-best replacement that can be staged gets its turn. A later ordinary plan may retry after actual headroom grows, for example through a local drop, a quarantine erase or a larger budget. Eviction must never create staging room by erasing first.

A staged D holds its reservation until its eviction is finished or it is given up. [Question 10](#10-order-of-an-eviction-question-10) says when: after 48 tries in a row with no new verified piece, or at once when it is no longer wanted. Its bytes are then erased, complete or not, and leave `H` free for the next replacement. A complete D that became an ordinary held dataset instead counts in `X`.

A client whose non-reserve area is full has `F = 0`, so `H = R`. A replacement larger than the reserve is then refused even when fill reports unused fill space. That unused capacity is not free: it is occupied by held datasets awaiting eviction. Evicting one of them before D is verified would break the rule this design exists to keep.

The options considered were:

| Option | Safety rule | Budget cap | Fill behaviour | Eviction and small-budget effect | Decision |
| --- | --- | --- | --- | --- | --- |
| Stage only in the reserve: require `s <= R` | Safe: victims wait for verification | Stays inside `B` | Leaves genuinely free ordinary space idle | Blocks even when `H >= s`; at the 10 GB minimum budget no replacement larger than 1 GB can be staged | Rejected: unnecessary stalls, worst for small volunteers |
| Stage in the reserve plus actual free headroom: require `s <= H` | Safe: no victim is touched before verification | `X + s <= B` at the peak | May use ordinary free space that fill left unused, but never capacity occupied by held data | Victim batch frees `s - F` and restores the reserve; a full client with `s > H` evicts nothing and reports the shortfall | **Accepted** |
| Use fill capacity by erasing or moving planned victims before D is verified | Breaks the rule that eviction waits | May stay inside `B` | Makes occupied fill capacity available | Lets a full client evict when no staging headroom exists | Rejected: an unverified replacement can be lost while real data is already gone |
| Enlarge the reserve to the 10 GB size cap | Safe | Stays inside `B` but leaves no fill space at the minimum budget | A minimum-budget volunteer cannot hold any dataset | Reduces the frequency of staging refusals but does not remove them when rescue has borrowed the reserve | Rejected by TOOT-43; the minimum budget exists to let small volunteers take part |

**Worked staging example.** Use `B = 30 GB`, `R = 3 GB` and `A = 0`. The candidates in score order are P (12 GB), D (8 GB), Q (14 GB), V1 (4 GB) and V2 (4 GB). Fill takes P and D, then stops at Q because only 7 GB remains. The wanted set is `{P, D}`; 7 GB of fill capacity stays unused. The client holds P, V1 and V2 from an earlier index, so `X = 20 GB`, `F = 7 GB` and `H = 10 GB`. D is 8 GB, larger than the 3 GB reserve, but it fits `H`. The client reserves 8 GB, downloads D using 7 GB of ordinary free space and 1 GB of reserve, and verifies it. One 4 GB victim is enough because `v = 4 GB >= s - F = 1 GB`. The client evicts V1, the worse-scoring of V1 and V2, after the rechecks. Peak use is 28 GB. Afterwards `X = 24 GB` and `H = 6 GB >= R`, so the reserve is free again and V2 remains an ordinary held dataset.

**Worked full-client refusal.** Use the minimum `B = 10 GB`, so `R = 1 GB`, and `A = 0`. The score order is D (3 GB), Q (7 GB), V (9 GB). Fill takes D, stops at Q with 6 GB unused, and does not want V. V is held from an earlier index, so the non-reserve area is full: `X = 9 GB`, `F = 0`, `H = 1 GB`. D is 3 GB, so `s > H` by 2 GB. The client does not download D for eviction and does not evict V. It reports that 3 GB of staging headroom is needed, 1 GB is available (0 outside the reserve and 1 GB of reserve), and the plan is 2 GB short. The 6 GB of unused fill capacity is occupied by V and is not staging space. The plan waits for a local drop, a quarantine erase, a larger budget or another real increase in headroom.

#### 10b. Concurrent evictions and the copy floor (TOOT-114)

**Decided: the seven-day ledger may nominate peers for the precheck, but it cannot authorize the final erasure. Stop-and-check applies to every open-feed eviction and to seed-and-leave. The model is in `internal/audit/open_feed_model_test.go`; run `go test ./internal/audit -run 'TestOpenFeed|TestSeedAndLeave' -count=1 -v`.**

The model gives each client its own allowance, credit, replacement state and audit ledger, and uses the real `MayEvict` gate. It tracks the actual serving holders separately. Every client is in a distinct public network group. The ordinary case has `B = 200 GB`, `W = 10 GB`, a 10 GB victim and a verified replacement at each client, with 10 GB credit and no prior eviction in the window. The large-batch case has `B = 100 GB`, `W = 5 GB`, a 10 GB victim, 10 GB credit and `U = 0`, so the accepted large-batch exception applies. Audits are six days old, hence still fresh.

| Case | Holders of the dataset | Fewest copies left: current rule, all evict at once | Fewest copies left: current rule, evictions one after another | Fewest copies left: stop-and-check |
| --- | ---: | ---: | ---: | ---: |
| Ordinary 10 GB batch, `B = 200 GB` | 6, 7, 12, 30 | 0 | 0 | 5 |
| Large 10 GB batch, `B = 100 GB` | 6, 7, 12, 30 | 0 | 0 | 5 |

The result does not need a simultaneous instant. Once a peer has passed an audit, its later eviction does not remove that pass from the ledger. A sequence of evictions can therefore continue through the seven-day window until the last holder counts five peers that have already gone. At exactly seven days the old audits expire and the current gate refuses; the scheduler refreshes at six days, so the dangerous fresh-ledger state is normal rather than an edge case. The model's replacement-first check also confirms that no client can evict before its replacement is verified, but that does not stop all clients from reaching that state together.

**Why the other safeguards do not supply a floor.** The 5% weekly allowance is per client; it does not count what other clients evict. One victim per client in the same window can be entirely within every client's allowance, including the large-batch exception. Replacement-first proves that each evictor's new dataset is safe, not that anyone keeps the old one. A larger holder population makes a unanimous decision to evict less likely, but the rules still permit it, and falling below five needs fewer evictions than reaching zero. Rescue needs seven consecutive low daily observations and then a ramp of up to 100 days. It cannot react to a same-week cascade, and a rescue cannot fetch a dataset after the last copy has gone.

**How likely this is in practice.** The model proves feasibility, not a field probability: there is no swarm measurement of how often one dataset becomes unwanted for many holders. If `p` were the independent chance of one holder evicting it in a week, all six would evict with probability `p^6` (1.6% at `p = 0.5`, and 0.0001% at `p = 0.1`). Independence is not the case that matters: every follower reads the same new index at about the same time, and a large new batch can displace the same old dataset for many clients together. Replacement downloads and different budgets spread the evictions over hours or days, but the seven-day audit window keeps them coupled. Once a common batch makes the dataset unwanted and replacements are ready, no further coincidence is needed. Small holder sets are the most exposed.

**Seed-and-leave has the same flaw and needs the same fix.** The archive's report counts its own audits for seven days, whether or not those holders still serve. The model checked an archive and five volunteers:

| Eviction rule | Seed-and-leave rule | Serving copies left |
| --- | --- | ---: |
| Current | Current, archive leaves first | 0 |
| Current | Current, volunteers evict before the report | 0 |
| Current | Stop-and-check for the archive only | 0 |
| Stop-and-check | Current report | 4 |
| Stop-and-check | Stop-and-check | 5 |

The two middle rows rule out a one-sided fix. With the old volunteer rule, the archive's post-stop check can pass and then all five volunteers can still count their old audits of the now-offline archive. With the old report, the archive can still count fresh audits of a volunteer that has already evicted, and leave only four copies behind.

With both changes, the archive stops serving a dataset and audits again before its report may call that dataset safe. During one leaving attempt it keeps passed datasets stopped while it checks the rest. Only post-stop audits count for that attempt, and each must still be younger than seven days when the archive leaves. If any dataset has fewer than five post-stop verified holders, the archive resumes every dataset and retries the whole attempt after a random 1 to 7 days; a resumed dataset needs a new post-stop check. If an attempt lasts long enough that a pass would reach seven days, the archive re-audits that dataset while it is still stopped; a failed refresh fails the attempt. Only when every dataset has five fresh post-stop verified holders in the same attempt may the archive leave them stopped and report that it can go. A report from the ordinary ledger, including `publish --seed-only --status`, cannot by itself authorize leaving.

**Cost.** Each eviction attempt adds one immediate post-stop audit round. Five passes are required; where a sixth group exists, it is audited as the spare. Normal traffic is therefore **5-6 answered block audits, 80-96 KiB of block payload**, plus handshake, bitfield, request and connection overhead. One answered audit has up to 60 seconds of existing timeout budget. A no-answer peer is retried once after 60 seconds, so a fully serial 12-peer round has a worst-case bound of about **36 minutes** under the existing timeouts. A failed check resumes service and delays that eviction by 1-7 days; the replacement remains staged and blocks another eviction replacement, as the refused-pair rule already says.

Seed-and-leave pays the same cost per dataset before the archive can leave. For 1,000 datasets that is about 5,000-6,000 post-stop block audits, or **82-98 MB of block payload**, plus overhead and retries. An attempt that lasts longer than seven days also refreshes each dataset's passes before they expire, adding another 5-6 audits per dataset per week of the attempt. The archive stays online until every dataset passes, so an unreachable volunteer set can delay departure by the same 1-7 day retry wait. This is the price of a copy floor that does not depend on a coordinator.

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
| Holder sample rounds | 1 a minute, at most 60 lookups | Lookup rate; new |
| Holder samples at once | 4, with 32 peer connections | Connection bound; new |
| Held dataset announce interval | 15 minutes, 16 at once | Keeps this client in the lookups of others; new |
| Rescue ramp | 1% of `u` per day | Day `n` joins at `u <= n/100`; existing |
| Last ramp day | 100 | All `u` values included by day 100; derived from the 1% ramp |
| Audit block | 16 KiB (16,384 bytes), or the exact short final block | One random block compared with the local copy; existing, with tail coverage made exact |
| Verified-holder audit validity | 7 days | A pass must satisfy `age < 7 days`, including when the archive leaves or a victim is erased; the final check also uses only the current stop episode |
| Verified holders needed to evict | 5 other network groups | Per victim, all passing audits started after the victim stopped serving and still younger than seven days |
| IPv4 verified-holder group | /24 | At most one verified holder per group; existing |
| IPv6 verified-holder group | /32 | At most one verified holder per group; existing |
| Priority audit set | 8 worst-scoring held datasets, those eligible for eviction first | Plus pending victims; new |
| Priority verified-holder target | 6 groups | Five required plus one spare; one more has to pass while the client's own group is unknown; new |
| Priority audit top-up interval | 6 hours | While below target; new |
| Priority audit attempts per round | 12 network groups | Bounds top-up work; new |
| Audit refresh age | 6 days | Refresh before the 7-day expiry; new |
| Final eviction/seed-leave audit | Post-stop audits only | Stop serving first; five passes from the current stop episode, each younger than seven days at use; new |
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
| Failed final-check retry wait | Random 1-7 days | Resume serving at once; new |
| Reserve | 10% of the budget, rounded up to a whole byte | Stages a replacement in the reserve plus actual free headroom; decided by TOOT-43 and TOOT-82 |
| Minimum budget | 10 GB (10,000,000,000 bytes) | Decided by TOOT-43 |
| Automatic-eviction block after a new client ID | 30 days | Existing TOOT-40 safety rule |
| Automatic-eviction block after eviction-ledger loss | 7 days | Existing TOOT-40 safety rule |
| Automatic-eviction block after a credit-epoch reset | 7 days | Budget change or lost epoch; new |

#### 12. The eviction safety invariant

A DHT holder count, a DHT peer list, a peer's full piece set, a peer's choke state and a self-reported count may all help a client decide what to sample or whom to audit. None is an input to `mayEvict`.

The eviction function receives only local facts: the wanted set, held dataset sizes and scores, a replacement whose bytes this client has verified, fresh passing audits this client ran, the local eviction ledger and credit, the budget and reserve. In particular:

- a full piece set can nominate a peer for an audit, but cannot increment the verified-holder count;
- a passing audit requires bytes compared with the auditor's own copy, not a claim;
- for the final eviction check, only audits started after this client stopped serving the victim count; a fresh earlier pass cannot satisfy it;
- a holder estimate below 3 can start a rescue, which downloads data, but can never select or authorize a victim;
- rescue end never erases data;
- no peer count can be substituted for the five verified groups when a client is offline or has not audited.

Fake peers can therefore make a rescue happen later than it should, and fake low counts can cause extra rescue copies. They cannot change scores, the allowance, the five-group gate or any other eviction input. The relay weakness above remains the way audits themselves can be fooled.

TOOT-59 implements this invariant in `internal/place` as `MayEvict`, with `PlanEviction` as the one-step planner over fill's two lists. `MayEvict` is pure: its `EvictionInput` holds the candidate, the space-needed and replacement-verified facts, an opaque `VerifiedHolderCount` minted only inside `internal/audit`, the eviction history or its rolling sum, the whole batch's byte total and recheck context, replayed credit, the store's automatic-eviction block end, the budget, and the injected `now`. Its five refusal reasons are the five conditions above. `EvictionCreditFrom` replays the question 9 credit arithmetic from the caller's persisted epoch ledger position; both ordinary and large batches require usable credit. The [hold step](#evictions) mints the final count from a ledger that holds only the current post-stop audit round, not from the ordinary pre-stop ledger. An import-graph test fails if `internal/place` ever reaches DHT, swarm, or holder-estimate code.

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

#### 3a. What fill reports alongside wanted

Fill also reports three caller-facing lists. The caller supplies the budget `B`, the reserve `R` and every non-dataset charge in `A`: the index, metadata, quarantine and control files. Fill adds the on-disk sizes of held datasets outside the candidate set to `A`. Candidate folders are not in `A`, because the wanted set accounts for them; this lets a wanted replacement use the space of a held candidate that eviction may later remove. That is target-set accounting only: it is not permission to stage the replacement in occupied space. Eviction staging needs actual free headroom under [reserve staging](#10a-reserve-staging-which-free-space-may-hold-the-replacement-toot-82), and the held candidate is not evicted until the replacement is verified.

- **To fetch now** is the wanted datasets that are not held and fit in the space free right now without touching the reserve, in score order. That free space is `B - R - A` minus the on-disk sizes of held candidates, which are the only dataset charges not already in `A`. Each fetched dataset takes its logical size from the space left for the next. A dataset that does not fit is skipped while later datasets are still considered; this is not the stop rule, which belongs to the wanted set. [The hold step](#the-hold-step) fetches them.
- **Waiting for eviction** is the unheld wanted datasets that did not fit in that free space. They stay wanted and are reported; fill does not fetch them and does not start an eviction.
- **Held but not wanted** is every held dataset outside the wanted set, worst score first, with equal scores ordered by the higher dataset ID first. It is a list of eviction candidates, not a decision; only the listed or retired ones that are served can be [victims](#evictions). A held dataset that leaves wanted because of a new dataset, `--only` or `--skip` stays on disk and keeps seeding until the eviction rules allow removal.

The caller charges each partial download once. One that is running is passed as held, at the size in its add entry. An idle one that is in "to fetch now" costs nothing extra, because fill already sets its full size aside. Any other idle one is passed as held, at its size on disk; if it is wanted, it is still reported as waiting. A dataset folder that is not complete is passed as held at the size it has after a repair.

A dataset that is both wanted and held is in none of the last three lists. The index is always held, charged through `A` and never a candidate; catalogs are candidates like any other dataset.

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

The reserve never permits erasing before the replacement is safe. A replacement may stage in the reserve and in any other space that is actually free, but not in unused fill capacity occupied by held datasets. If it does not fit the actual free headroom, eviction waits: a full client downloads nothing for the eviction, evicts nothing and reports the shortfall. [Reserve staging](#10a-reserve-staging-which-free-space-may-hold-the-replacement-toot-82) gives the exact check, the options and worked examples.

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

Catalogs are datasets, not special always-held objects. TOOT-30 already says that catalogs are “placed, audited, rescued and evicted like any other dataset”. They are therefore scored, filled and rescued like any other dataset. The reserved name `catalog` does not exempt them: `--skip catalog` excludes them, and `--only` excludes them unless `catalog` is one of the named collections. A catalog left unwanted by a filter change stays on disk until eviction, like any other dataset. The feed form of `retrieve` will fetch catalogs from other peers, and `rebuild` never restores them; it reads them only to name the files of a dataset it cannot read.

#### 7. The index is outside scoring

Every follower fetches, holds and seeds the current index torrent, including its segments, root statement, key statements and `policy.txt`, regardless of score, `--only`, `--skip` or fill. It has no add-entry weight and is never a candidate. Its bytes are part of `A` under question 5, so a larger index leaves less room for scored candidates. The index is not evicted by the dataset rules.

#### 8. New data on a full disk

Fill always computes a complete new wanted set from the current inputs; it does not perform an incremental swap. Compare the old and new wanted sets. A held dataset absent from the new set is only a candidate for eviction.

With every other input unchanged, a newly added dataset can make a held dataset leave the wanted set only when the new dataset ranks ahead of it: a lower score, or an equal score and a lower dataset ID. This is the precise meaning of Placement item 3. There is no separate score test in code; the set difference is authoritative.

Fill does not download the new dataset, stop the old one or erase it. Downloading and removal are governed by rescue and by the eviction rules in TOOT-11's epic: space is needed, the replacement is downloaded first into actual free headroom, the victim is stopped and re-audited with five post-stop verified groups, and at most 5% of the budget is evicted per week. Which dataset is actually evicted, and when, is TOOT-11's decision, not fill's.

#### 9. Held but no longer wanted

A held dataset that leaves the wanted set because new data changed its rank, or because `--only` or `--skip` changed, stays on disk until eviction allows its removal. Fill neither erases it nor stops seeding it. Its seeding follows the index status and lifecycle rules, and its bytes stay charged to the budget until it is actually gone. Signed deletes, emergency erase and local drop keep their own rules and are not replaced by fill.

#### 10. Index size and when to sample

One full scoring pass performs exactly one SHA-256 over 52 bytes per candidate. Sorting then costs `O(C log C)` comparisons for `C` candidates; there is no sampling approximation in this design. Scores never change for fixed inputs, so a later implementation may cache them.

TOOT-78 measured the current code with a test-only generator and benchmarks (`make bench`). The fixture has N add entries plus three retires and two deletes, fixed keys and seed, segments of at most 10,000 entries, and realistic names, sizes and weights. No network or DHT lookup is involved; the timed cases call the production functions named below.

Each operation cell below is wall time / allocated bytes / measured process peak RSS. Index disk is allocated file blocks in the index directory. `verify` is `VerifyDirectory` from the feed address, including parsing, the chain and signature authorization. `fold` times `FoldLog` over the log read from that verified fixture. `score+fill` times `place.Fill`, which scores every candidate and sorts them. `+100 full` is the 30-minute case: a new 100-entry segment arrives, then the current code verifies the extended directory from the feed address, applies the append-only check, folds the whole log and fills again. Allocation figures are Go's total bytes allocated; peak RSS is the process high-water mark, including fixture setup in that one-case process. Each row is one `-benchtime=1x` run, not a median; later cases can benefit from a warm file cache.

| Hardware | N datasets | Index disk | verify | fold | score+fill | +100 full |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Apple M3 Pro, native arm64 | 10,000 | 3.52 MiB | 0.797s / 112 MiB / 70 MiB | 6.68ms / 14 MiB / 72 MiB | 10.1ms / 20 MiB / 72 MiB | 0.790s / 154 MiB / 118 MiB |
| Apple M3 Pro, native arm64 | 100,000 | 34.99 MiB | 8.32s / 1142 MiB / 484 MiB | 82.8ms / 137 MiB / 485 MiB | 125ms / 207 MiB / 521 MiB | 7.94s / 1561 MiB / 1038 MiB |
| Apple M3 Pro, native arm64 | 1,000,000 | 349.6 MiB | 1m20.17s / 11366 MiB / 3691 MiB | 1.43s / 1480 MiB / 4559 MiB | 2.28s / 2180 MiB / 4243 MiB | 1m52.51s / 15759 MiB / 5381 MiB |
| ARMv7 emulated, GOARM=7 | 10,000 | 3.52 MiB | 28.51s / 85 MiB / 64 MiB | 107.8ms / 9 MiB / 66 MiB | 142.3ms / 14 MiB / 65 MiB | 25.04s / 119 MiB / 109 MiB |
| ARMv7 emulated, GOARM=7 | 100,000 | 34.99 MiB | 4m05.07s / 867 MiB / 407 MiB | 903ms / 92 MiB / 363 MiB | 1.372s / 139 MiB / 374 MiB | 4m14.15s / 1171 MiB / 773 MiB |
| ARMv7 emulated, GOARM=7 | 1,000,000 | 349.6 MiB | not measured | 14.40s / 970 MiB / 3397 MiB | 27.46s / 1899 MiB / 3529 MiB | not measured |

The native machine is an Apple M3 Pro with 18 GiB RAM, macOS arm64 (Darwin 25.6.0) and Go 1.26.0. The second run is Linux ARMv7 userland in a 9 GiB OrbStack/QEMU container on that same machine, with Go 1.26.12. QEMU is an emulation, not a small physical ARM device; its numbers are indicative only. A physical ARM machine was not available. The pull request carries the raw `go test -bench` output for both machines, including `B/op` and `allocs/op`, and the repository keeps it in `docs/benchmarks/TOOT-78-native-arm64.txt` and `docs/benchmarks/TOOT-78-armv7-emulated.txt`. Set `TRUMPET_BENCH_HARDWARE` to an explicit machine label when measuring; the report groups by that label and Go version, not by a container's transient hostname.

The raw logs were collected while the harness was being hardened, so their test-file line numbers differ from the final test files. The fixtures are nevertheless identical: `diff -qr` found no differences between the measurement fixture trees and the final regenerated trees at 10,000, 100,000 and 1,000,000 datasets. The generator uses the same fixed seed and format, and every one of these fixtures is below the 2 GiB boundary where the 32-bit padding fix matters. Production code is unchanged by this pull request. The later harness edits add validation, atomic fixture replacement, result naming and provenance grouping; they do not change the timed production calls. The two ARMv7 1,000,000 rows predate that hardening: their `FoldLog` and `place.Fill` timed calls are unchanged, and each would require about 23 minutes of emulated fixture setup to repeat, so they were not rerun. All other rows are from the final timed path.

Ten million datasets was not run to completion on either setup, and no 10,000,000 number is claimed. The 1,000,000 full path already peaked at 5.25 GiB natively, and the ARM container has 9 GiB; a 10,000,000 run was not practical to measure here. `make bench` therefore defaults to the three measured sizes; 10,000,000 remains available explicitly with `make bench BENCH_SIZES=10000000` on a machine with enough memory. ARMv7 verification and the +100 full path at 1,000,000 were also left unmeasured: the 100,000 full runs already took over four minutes, and each 1,000,000 fold or fill process took about 23 minutes of emulated fixture setup. Nothing is extrapolated for those cases.

**Measured answer.** The scoring pass itself is fine through about 100,000 datasets on the smallest target: about 0.142s at 10,000 and 1.37s at 100,000. At 1,000,000 it is 27.46s, too slow for an interactive `follow`. That is 1,000 TB (1 PB) of data at the 10 GB size cap for 100,000 datasets, and 10,000 TB (10 PB) at 1,000,000. **Beyond about 100,000 datasets, a client must sample or work incrementally.**

The measurements also show that verification, not SHA-256 scoring, is the first wall. A 100-entry arrival still re-verifies and re-scores the whole index: on the M3 Pro at 1,000,000 it takes 1m52.51s, while the +100 path re-verifies every entry, performs the append-only comparison, folds every entry and scores every candidate again. There is no incremental verification, folding or cached-score path in the measured code.

The cheapest change that raises the limit is therefore to cache each score by the fixed inputs `(client ID, dataset ID, weight)`, reuse the verified/folded prefix, verify and fold only new segments, and merge the newly scored entries into the cached order. Sampling scores alone would leave full verification as the bottleneck and would change fill's exact ordering; it is not a silent option in the current design.

## Lifecycle

The archive's work ends at step 2; everything after runs without it.

1. **Publish.** The archive runs `trumpet publish <dir> --feed-key <feed key file> --no-seed` on a collection root, with `--root`, `--policy` and `--key-statement` on the first run and `--collection`, `--weight`, `--work-dir` and `--copy` as needed. It hashes the files, skips those whose collection, path and hash are already in an active dataset, packs the rest into datasets, creates their torrents, appends signed add entries and the catalog, and writes the new index directory and index torrent in the archive's working directory. `--no-seed` stops there and opens no network connection.
   Without `--no-seed`, the same command then starts the online half on `--port`. It seeds the exact index torrent first, puts the root item and the ready-made key-statement items, and only then puts the DHT record. After those first puts it seeds every listed or retired dataset the work directory holds, so a large dataset pass does not delay the index or the record. It prints the feed address, index info hash, record sequence, listening port and dataset count at start and when any changes. It re-puts the items about hourly and keeps seeding until interrupted. Each reconciliation fingerprints dataset names, sizes, modes and modification times; an unchanged dataset is not re-hashed, and a changed or missing one is verified again before it keeps seeding. The fingerprint is always taken before the verification it stands for. When a dataset's saved torrent is lost, the rebuilt one is seeded only if its info hash is the dataset ID. If the DHT is unreachable it keeps seeding, reports the failure on stderr and retries 30 minutes later; the stored sequence never goes down. `--seed-only` skips packing and runs the online half alone, which is how an archive restarts after a reboot.
2. **Seed and leave.** The archive seeds each new dataset. The running `trumpet publish` (or `publish --seed-only`) audits other holders and prints the seed-and-leave report: the verified-holder count per dataset and the summary. Before the report may say that a dataset is safe to leave, the archive stops serving that dataset, audit answers included, and audits the others again. Only audits started after that stop and still younger than seven days count for the leaving attempt. During one leaving attempt, the archive keeps passed datasets stopped while it checks the rest. If any dataset has fewer than five post-stop verified holders, the archive resumes every dataset and retries the whole attempt after a random 1 to 7 days; a resumed dataset needs a new post-stop check. If an attempt lasts long enough that a pass would reach seven days, the archive re-audits that dataset while it is still stopped; a failed refresh fails the attempt. When every listed dataset it seeds has at least 5 verified holders from stop-and-check in the same leaving attempt, with every pass still younger than seven days, the archive may leave them stopped and print that it can stop seeding. Until then, the process keeps seeding every dataset that has not passed. The operator still stops the process; it never exits by itself. `publish --seed-only --status` prints the current ledger table once, but the ordinary ledger does not authorize leaving: only the running seeding process can perform the post-stop check. A read-only `trumpet survey --data-dir <work-dir>` can display the same ledger counts, but it is not the seed-and-leave report. After that report, the archive can go offline for good.

   **Where the archive reads the number.** The ordinary number is in the output of the running `trumpet publish`, and `--status` prints it from the ledger in the work directory. It counts the other network groups whose copy this machine audited in the last 7 days. It is not a count of all copies, and it is not enough to leave. **The final check runs in the same `trumpet publish` process, by itself**, as soon as every listed dataset it seeds has 5 in the ordinary ledger. The answer is one line on standard output: `every dataset has 5 verified holders from the post-stop check; the archive can stop seeding`. It is printed once, and again only after the check has failed or gone out of date and has then passed again.

   **What the process prints.** At the start and every 6 hours: a line for each dataset below the threshold, such as `dataset <dataset ID> <name>: 3 of 5 verified holders`, the summary, such as `412 of 420 datasets have 5 verified holders`, and what the number means. When a count changes: the line of that dataset and the summary. It also says when a leaving attempt starts, and when one fails, why and when the next may start.

   **Which datasets.** Every `listed` dataset that the archive seeds. A `retired` dataset is still seeded and audits are still answered, but volunteers may let it go, so the archive does not wait for it. A listed dataset whose files are in the work directory but that is not seeded, for example because they are damaged, blocks the attempt. One that is not in the work directory at all is counted in the report and does not block it: this archive cannot be the one that keeps it.

   **How it audits.** It uses the [audit schedule](#7-audit-schedule-question-7), one round at a time, with one difference: a dataset below the threshold, or that will be within a day, comes first, and the one that has waited longest first of all. The others get only the background rate and the renewals. In the final check, the holders the ledger knows are asked first; they only nominate, and each must pass again after the stop. After the report the process stays, keeps the datasets stopped and renews each check before it is seven days old. If the files of a stopped dataset change, or this computer's own addresses cannot be read, the attempt fails and everything is served again.
3. **Hold.** Volunteers place, audit, rescue and evict as described under Placement, and re-check every stored piece about every 30 days.
4. **Measure.** Anyone can run `trumpet survey` to estimate availability per dataset and per split file from DHT peers, full piece claims and optional piece checks. With `--data-dir`, it also shows verified holders from that machine's audit ledger. A survey is a snapshot, not the seven-day rescue estimate, and none of its numbers makes a placement, rescue or eviction decision. Clients may also share self-reported stats with peers in the index swarm. Those feed dashboards and never decisions.
5. **Take down.** On the ingest machine the operator runs `trumpet publish --export-head <file>`. It writes the head, the operator key and the dataset and entry targets without a private key or network. The operator carries that file to the offline machine and signs `trumpet keys entry retire --dataset <dataset ID> ...`, `trumpet keys entry delete --dataset <dataset ID> ...` or `trumpet keys entry void --entry <entry hash> ...`, each with `--head`, `--key` and `--out`; `--previous <entry file>` chains several entries for one append. The command prints what it will sign and refuses an unknown target or a key other than the handoff's operator. The online seeder holds the work-directory writer lock for as long as it runs, so the operator stops it before this export, append or root-item repair and restarts it afterwards; the lock error names the running publish or online seeding. The signed entry files go back to the ingest machine, where `trumpet publish --append <entry file>... [--no-seed]` verifies the chain from the current head, the current operator signature and every target, appends a new segment and writes the new index version. It never reads the operator key. If the head moved, the append is refused with an instruction to export again with `--export-head` and re-sign the entries, and nothing is written. `--no-seed` stops there. Without it, the online half reconciles the final log state: stop seeding every dataset that is deleted or voided, seed every listed or retired dataset the archive holds, seed the exact new index before the DHT record, and keep seeding until stopped. The exact index is seeded and the record is put before the dataset pass, so a takedown does not wait for a large archive to be re-hashed. A later record put or save failure does not stop seeding; the long-lived loop retries the record and the other items. A dataset stop or seed error is reported, the other datasets keep seeding, and the loop repeats the reconciliation. A dataset whose files no longer hash to its dataset ID is not left seeding under a rebuilt info hash. A dataset whose directory disappears is stopped, and a directory that returns is seeded again. Rebuilt dataset metadata is saved back to `torrents/<dataset ID>.torrent` when it matches the dataset ID, so a later restart does not re-hash it or let an extra file change the identity. It leaves the dataset's files in the working directory and says so. Each client then applies retire, delete or void when it next reads the feed. In practice that is its next feed check, or sooner when a peer passes the new record. The next check starts 30 minutes after the last one ended, so a check that takes long, such as one that downloads a large index, delays it. A client that is off reads the delete when it next starts. A delete stops seeding at once, and the client erases its copy at the first completed check at least 30 days after it first saw the entry. A void of an operative add does the same. A retire leaves held copies seeding. Until the erase, a void of the delete or a new add brings the dataset back [from disk](#retire-delete-and-void-on-a-client). Nothing confirms that every copy is gone, and no takedown is possible once the operator key is lost.
6. **Recover.** `trumpet rebuild <feed address> <dir>` restores every listed dataset's files under `<dir>/<collection>/<path>`, joins split files and checks every SHA-256. `--from <folder>` uses datasets already on disk, such as a volunteer's data directory, and `--offline` uses nothing else; `--collection <name>` limits it. Running it again continues where it stopped. [Rebuild layout and later wins](#rebuild-layout-and-later-wins-question-11) has the rules. Without Trumpet, get the index torrent's info hash from any follower (this step needs Trumpet or a BEP 44 tool), download the index and the datasets with a stock client, fold the add, retire, delete and void entries in index order, copy each active manifest line's stored file to `<collection>/<path>`, join split parts with `cat`, and check each SHA-256. "Later wins" applies within one collection only. The reserved `catalog` collection is metadata and is not restored. [Recovery without Trumpet](docs/recovery-without-trumpet.md) is the tested step-by-step procedure, and `scripts/recover.sh` is its stock-tool implementation.

## Retrieving one file

`trumpet retrieve` fetches matching files without following the feed or
storing anything else. It has two forms, told apart by the text of the first
argument. Neither uses the volunteer's data directory or its lock; `--port`
chooses the BitTorrent and DHT port, so it can run beside a following client.
The requester is an ordinary peer, so its IP address is visible to the holders
it downloads from.

### From one dataset

`trumpet retrieve <dataset ID> <path regex> <dest folder>` searches one dataset.

1. **Find.** It downloads only the dataset's torrent metadata and accepts it
   only when its info hash equals the dataset ID. It then downloads only the
   `manifest` file and, when the dataset has one, the `wholes` file.
2. **Match.** The expression is Go's RE2 syntax, matched against each
   original path. For a split file the original path is the path before
   `.partNNNNofMMMM`, and a part path also selects that part. The expression
   is unanchored unless the caller anchors it with `^` or `$`. `--list`
   prints the matching paths and sizes and stops. Output shows a control
   character in a path as `?`. No match exits with a distinct non-zero code.
3. **Fetch.** It downloads only the stored files the matches need. Two paths
   with the same content share one stored file and therefore one download.
   A stored data file lives at `<first two hex>/<full SHA-256>` in the
   torrent.
4. **Assemble.** It writes each file into `<dest folder>/<original path>`
   with the manifest path-safety rules, creating folders as needed. When
   every part of a split file is in this dataset it joins the parts in part
   order into `<dest folder>/<original path>`; when the other parts are in
   other datasets, this dataset-only form writes each available part under
   its part name and says the full file needs the feed form. An existing
   destination file is never replaced unless `--overwrite` is given.
5. **Verify.** It checks every written file's SHA-256 against its manifest
   line, and the whole-file hash from `wholes` for a joined split file. A
   mismatch deletes that output file. Temporary download data lives in a
   temporary folder inside the destination and is removed on success,
   failure and interrupt.

### From a feed

`trumpet retrieve <feed address> <path regex> <dest folder>` searches the whole
feed. For example, `trumpet retrieve <feed address> 'xyz\.pdf$' ./out` pulls one
PDF out of the feed.

1. **Verify the feed.** It fetches and verifies the current index from the feed
   address with the one-shot check, into the temporary folder inside the
   destination. The scratch data directory that check needs is there too and is
   removed with it. It prints the class and content policy to stderr. A class
   other than `open` stops the retrieve unless `--accept-class` carries exactly
   that class. Both gates pass before any dataset or catalog is contacted.
2. **Find.** It fetches the feed's catalogs with status `listed` and matches the
   expression against `<collection>/<original path>`. `--collection` limits the
   search to one collection. Datasets that are `listed` or `retired` are
   searched, since holders keep seeding a retired dataset; `deleted` and
   `voided` ones are not. Within one collection the later add entry wins,
   also when a path was split in one version and not in another. The same
   path in two collections is two files.
3. **Fill gaps.** `publish` puts catalogs in the same index version as their
   data, but an add entry can be signed without one, and a catalog can be
   retired, deleted, voided, damaged or without a holder. Every searched dataset
   that no usable catalog covers has its own manifest fetched instead. If that
   fails too, the search is incomplete and the retrieve says which dataset could
   not be searched.
4. **Check.** A catalog only says where to look. For every match, each dataset's
   torrent metadata must hash to its dataset ID in the verified index, and the
   dataset's own manifest, and `wholes` for a part, must have the line the
   catalog gave. `--list` prints the original path, size, collection and dataset
   ID and stops after the metadata; a split file lists one dataset ID per part,
   separated by commas, and a size that cannot be learnt is `unknown`. Output
   shows a control character in a path as `?`.
5. **Fetch and assemble.** It downloads from each dataset only the stored files
   the matches need, and joins the parts of a split file in part order. It
   checks the SHA-256 of every part and of every written file, and writes to
   `<dest folder>/<collection>/<original path>`. If a part cannot be found or
   fetched, nothing is written for that file and the part and dataset are named;
   the other matches are still written. A dataset that sends no new data for the
   stall timeout in [Starting values](#starting-values) counts as unavailable.
   `--overwrite` and temporary data work as they do for one dataset.

Exit codes for both forms: 0 every match was retrieved and verified, 1 another
failure, 2 wrong usage, 3 no match, 4 some match or dataset could not be
retrieved or searched, 5 the feed could not be verified, 130 interrupted. Codes
4 and 5 come only from the feed form.

## Survey

This is the TOOT-66 design, which the maintainer merged on 2026-12-21, and TOOT-67 implements it with the recommended answer to every question. The rules that TOOT-67 added where the design was silent are in [What the implementation adds](#what-the-implementation-adds).

`trumpet survey <address>` is a read-only availability report for one feed. It verifies the feed address, DHT record and index exactly as the other one-shot commands do. It then inspects the dataset swarms and prints the evidence it actually obtained. It does not follow the feed, store a dataset as a holder, announce a dataset, refresh an audit ledger, or make a placement, rescue, eviction or seed-and-leave decision. Transient metadata and optional piece-check pieces go into a temporary folder and are removed afterwards. The report is on stdout; progress and warnings are on stderr.

### What each number means

A survey prints four evidence levels for each dataset. It never adds them together and never presents them as one number called "copies".

| Output name | How it is obtained | What it proves | What it does not prove |
| --- | --- | --- | --- |
| `peers` | Distinct IP addresses in a successful DHT peer lookup for the dataset ID. Ports do not add to the count. | Those addresses were returned by the DHT. | That any address is online, holds a piece, or holds the dataset. |
| `peer_groups` | Distinct network groups among `peers`, using question 3's grouping. | How many networks the returned addresses span. | That any network holds data. |
| `full` | Peers from the lookup that handshake for this info hash and show a complete piece set within the observation window. | The peer claimed every piece to this surveyor. | That the peer has the bytes or will serve them. A bitfield is a claim. |
| `full_groups` | Distinct network groups among `full`. This is the primary snapshot availability estimate. | The full claim was seen in that many networks. | That they are holders or independent stored copies, or that the seven-day rescue floor is met. |
| `piece_checked` | `full` peers from which the surveyor downloaded one whole piece and verified it against the piece hash in verified torrent metadata. | The peer served one correct piece. | That it served or stores the rest of the dataset. It may have relayed or cached that piece. |
| `piece_checked_groups` | Distinct network groups among `piece_checked`. | One correct piece was obtained in each such network. | Full copies, independent storage, or a holder count. |
| `verified_holders` | Fresh groups in the local audit ledger supplied with `--data-dir`. A pass is fresh for less than 7 days and uses TOOT-54's audit rules. | This machine recorded a passing block audit against its own verified copy for each group. | All copies, the current swarm size, or independence from relaying. It is ledger history, not a result of this crawl. |

Unknown is not zero. A failed or timed-out lookup makes the peer and claim fields unknown. A successful lookup that returns no addresses makes them zero. More than 64 addresses makes the claim and piece-check fields unknown, as question 1 explains. An empty field in TSV means that no number is available; text uses `?` for unknown and `-` for not measured or not covered by a ledger. Zero is printed only when the measurement ran and found nothing.

### 1. What a surveyor without the data can verify (question 1)

**Recommendation: use (b) by default, and (c) with `--piece-check`.** A raw DHT peer count is always shown as `peers`, but it is not an availability estimate.

**Default: connect and read the full piece claim.** For one dataset, the surveyor performs one DHT lookup and then, for each distinct address up to the limit, opens one BitTorrent connection, checks the info hash, and reads the piece set assembled from the bitfield and any `have` messages in the observation window. A peer counts in `full` only if that set contains every piece. The expected piece count is `ceil(size / 4 MiB)` from the add entry's exact stored-torrent byte count, so this step needs no torrent metadata. A dial timeout, a handshake timeout, an incomplete set, a wrong info hash or a protocol error does not count. The 10-second dial and 10-second handshake/piece-set limits are starting values below.

The surveyor inspects at most 64 distinct peer IPs per dataset, ignoring extra ports. If the lookup returns more than 64, it reports `peers` and `peer_groups` but leaves `full`, `full_groups` and the piece-check fields unknown rather than presenting a partial count as complete. This is the same bound as a holder sample. A lookup with no peers is a complete observation of zero, not an unknown.

**Optional: Elephant's copy test with `--piece-check`.** This step needs no local copy, but it needs the dataset's torrent metadata. The surveyor fetches the metadata once per dataset from any usable peer, verifies its info hash against the dataset ID, and uses its piece hashes. For each full-claim peer it then chooses one piece uniformly with the injected random source, downloads the whole piece from that peer on a dedicated connection, and checks it against the metadata. The final piece may be shorter than 4 MiB. A peer that returns the correct piece joins `piece_checked`; a wrong piece, a timeout or no answer does not. A metadata failure makes the piece-check fields unknown rather than zero. The verified metadata, not the peer's claim, supplies the expected piece hashes.

A piece check tests one piece per full-claim peer, so it costs about 4 MiB per peer per dataset, plus metadata. That is why it is off by default. It is stronger than a claim but weaker than a local audit: it does not compare with the surveyor's own copy, and a peer can pass by relaying or caching the one piece. It is never called a verified holder or an audit.

The rejected cheap alternative is (a), using only the DHT peer count. It cannot distinguish a holder from a downloader or a fake announcement. Option (c) is rejected as the default because a feed-wide survey would download gigabytes or terabytes from volunteers. Both remain visible as separate columns rather than being blended into an unexplained score.

### 2. What a local audit ledger adds (question 2)

**Recommendation: `--data-dir <dir>` adds a read-only `verified_holders` column from the audit ledger already in that directory.** The directory may be the archive's work directory or a volunteer's data directory. The surveyor queries the ledger's existing logical state; it does not run a new block audit, re-check the local copy, refresh a pass, create a ledger record, take the follow lock or write any file. It reads a consistent snapshot. If the ledger cannot be read consistently, the column is unknown and survey says so.

The number is exactly the ledger's fresh verified-holder count for that dataset: one per IPv4 /24 or IPv6 /32, passes younger than 7 days, this machine's own group excluded, or one group fewer while it is unknown, and non-public addresses excluded as in [What “5 other holders” means](#8-what-5-other-holders-means-question-8). It adds no holder for the local copy itself. The ledger query also says whether it covers the dataset. A covered dataset with no fresh groups prints `0`. A dataset the ledger does not cover prints `-` or an empty TSV field, not zero. A volunteer whose state cache has been lost has no ledger coverage until it audits again, not a verified count of zero. The column is omitted entirely when `--data-dir` is not given.

This is the ordinary ledger number the archive uses before its final seed-and-leave check, but `survey` is not that report and cannot authorize leaving. The archive reads the final report in the running `publish` process after it stops serving each dataset and re-audits it; `publish --seed-only --status` prints only the current ordinary ledger, as [Lifecycle](#lifecycle) step 2 says. A survey of the archive's work directory can display that ledger while `publish` keeps it current; it cannot start, stop or replace the final check.

A verified-holder number is never added to, averaged with, maximized with or substituted for `full_groups` or `piece_checked_groups`. Different columns are allowed to disagree. In particular, a fresh ledger pass to a peer absent from today's DHT lookup still counts as ledger history, while a peer seen today with no fresh pass does not become verified.

### 3. Raw peers and network groups (question 3)

**Proposal: print both.** `peers`, `full` and `piece_checked` count distinct IP addresses; `peer_groups`, `full_groups` and `piece_checked_groups` count distinct network groups. `verified_holders` is a group count only, because that is what the audit ledger stores.

An IPv4-mapped IPv6 address is normalized to IPv4 first. IPv4 uses the first 24 bits (`/24`) and IPv6 the first 32 bits (`/32`). Several ports on one IP are one peer. Grouping is by the address the surveyor actually uses, never by peer ID, hostname or an address the peer reports for itself.

Unlike the verified-holder ledger, the survey's peer, full-claim and piece-check group counts include loopback, private and other non-public groups when the surveyor can reach them. That is what makes a private or loopback swarm measurable. It also means those grouped counts are not eviction evidence. `verified_holders` always keeps TOOT-54's public-only rule. A peer's presence in two columns is not additive: `full` is a subset of the reachable peers and `piece_checked` is a subset of `full`.

### 4. One crawl is a snapshot (question 4)

**Proposal: `survey` takes one snapshot and has no `--for` option in this version.** A later repeated-sampling mode could use a new versioned output, but it is not needed for TOOT-67. A `--for 24h` flag would not reproduce a rescue decision, so the first version does not pretend to offer one.

A crawl has a start and a finish. A checkpointed crawl resumed after an interruption covers the interval between them, not one instant; the metadata records that interval. Each dataset is measured once.

The rescue floor belongs to a following client, not to survey. A rescue needs that client's own seven consecutive successful daily holder observations with an integer sum below 21, plus its candidate state and ramp rules from [Holder counts, rescue, audits and eviction](#holder-counts-rescue-audits-and-eviction). A survey's `full_groups < 3` does not mean "rescue", and `full_groups >= 3` does not mean "no rescue" or end one. Survey output is not read by `follow`, rescue or eviction. Two surveys can legitimately disagree because they see different DHT answers and peers at different times.

### 5. Per-file availability for split files (question 5)

**Proposal: list every split file and compute each evidence column independently as the minimum over the datasets holding its parts.**

The surveyor reads the active catalogs from the same verified index to learn each file's original path, whole-file SHA-256, part paths and part datasets. It downloads and verifies only the catalog pieces needed for those `manifest` and `wholes` files, into temporary storage. It does not download whole catalog datasets unless they are small enough to be the cheapest route. Catalog datasets themselves are still ordinary rows in the dataset table. If a needed catalog cannot be fetched or verified, the affected file rows are unknown rather than omitted.

For the current winning version of a split path under the later-wins rule, let `D` be the set of active listed datasets holding its parts. Parts are grouped by the whole-file SHA-256 in `wholes`, so a later version is never mixed with an older one; `file_sha256` identifies the version in the report. If any part has no active listed dataset, every availability number for the file is zero: the complete file cannot be fetched from the active feed. Otherwise, for each column independently:

```text
file peers            = min over D of dataset peers
file peer_groups      = min over D of dataset peer_groups
file full             = min over D of dataset full
file full_groups      = min over D of dataset full_groups
file piece_checked    = min over D of dataset piece_checked       (when measured)
file piece_checked_groups = min over D of dataset piece_checked_groups
file verified_holders = min over D of dataset verified_holders    (when measured)
```

If any input to a minimum is unknown, that file column is unknown. A file's verified-holder minimum uses only the verified-holder column, never a mixture with full claims. Different parts may be available from different peers; the minimum identifies the limiting part and does not claim that one swarm holds the whole file.

Every split file is listed, including healthy files. A threshold-only default would hide a part that is about to become the limit. `--collection` is the filter. Non-split files do not need separate rows: their availability is the availability of their dataset. The split-file summary uses `full_groups` and reports total files, below 3, below 5 and unknown.

### 6. Cost, politeness and resumability (question 6)

**Proposal: one rate-limited crawl, no automatic sampling, and an explicit checkpoint for long runs.** The defaults are starting values, all in [Starting values](#starting-values).

| Work | Rule and limit | Consequence for 10,000 datasets |
| --- | --- | --- |
| DHT lookups | One per dataset in scope, plus catalogs needed for split-file mapping when they are not already in scope. At most 2 lookups per second; 60-second timeout; no retries. | At least 5,000 seconds (83 min 20 s), plus catalog lookups outside a filtered scope. |
| Full-claim checks | At most 64 addresses per dataset. At most 32 peer connections at once across the whole crawl; one connection per peer IP at a time; 10-second dial and 10-second handshake/piece-set limits. No retries. | With five peers per dataset, about 50,000 connections; at 0.5 s each with 32 at once, about 13 min. |
| Piece checks | Off by default. One whole piece, normally 4 MiB, per full-claim peer, with a 120-second response limit. One metadata fetch per dataset. | With 50,000 full-claim peers, about 210 GB of piece data plus metadata, and additional connection time. |
| Catalog metadata | Only pieces covering needed catalog `manifest` and `wholes` files. Counted against the same connection limits and stored only in temporary storage. | Depends on the number and size of catalogs; never a reason to seed them. |

Thus a default 10,000-dataset crawl with five peers per dataset takes roughly 1 hour 40 minutes before catalog overhead when connections are prompt. If every dataset offers 64 unresponsive addresses, the two 10-second limits give about 4.6 days of connection work, which is why the bound and the checkpoint both matter. A piece-checked crawl of 50,000 peers downloads about 210 GB before timeouts and retransmissions; its duration is bandwidth-bound. Survey prints an estimate of remaining work on stderr, but it does not silently reduce the dataset set.

`--collection <name>`, repeatable, bounds the work and the summary scope. There is no hidden random sample. Work order is deterministic: collection and torrent name, with catalog work ordered by index position. Connections are made only to addresses returned for those datasets; survey does no network scanning, sends no DHT announcements, and uploads nothing.

`--checkpoint <path>` records every dataset in a new file as soon as it is complete. `--resume <path>` continues one. The checkpoint records the feed address, verified index info hash, scope and relevant options, completed rows, the random source state needed for piece checks, and the start time. Resume requires every one of those to match and appends new rows to the same snapshot; a mismatch is an error, never a mixed report. Without a checkpoint, an interrupted crawl has no final table. On completion the checkpoint is kept as a record but is not needed by the report.

Exit status is 0 when a crawl completes, whatever the numbers are. A non-zero status means the feed could not be verified, the class gate refused the crawl, the checkpoint could not be used, or the crawl could not run or finish. Datasets with unknown measurements do not make a completed crawl fail.

### 7. Output format and summaries (question 7)

**Proposal: a plain text table by default and a versioned, tab-separated form with `--format tsv`.**

```text
trumpet survey <address> [--format text|tsv] [--collection <name>]...
                         [--piece-check] [--data-dir <dir>] [--accept-class <class>]
                         [--all] [--lookups-per-second <n>] [--connections <n>]
                         [--checkpoint <path> | --resume <path>]
```

The text form has one section per collection and these columns:

```text
DATASET  PEERS  PEER_GRP  FULL  FULL_GRP  [CHECKED  CHECKED_GRP]  [VERIFIED]
```

`CHECKED` and `CHECKED_GRP` appear only with `--piece-check`; `VERIFIED` appears only with `--data-dir`. A legend names the columns in words. It goes to stderr, so that stdout is exactly the report. Split files have their own section with `FILE`, `PARTS`, the same evidence columns, and the minimum rule from question 5. All split files are listed.

Every collection summary and the feed summary uses `full_groups`, the default claim-based evidence, and prints:

```text
collection <name>: total <n>, below 3: <n>, below 5: <n>, unknown: <n>
feed: total <n>, below 3: <n>, below 5: <n>, unknown: <n>
```

`unknown` counts datasets whose `full_groups` is unknown; they are not counted as below a threshold. The split-file section has the same four counts. When `--piece-check` is present, separate `piece-checked` summary lines use `piece_checked_groups`; when `--data-dir` is present, separate `verified-holder` lines use `verified_holders` over ledger-covered datasets only. For those verified-holder summaries, `total` and the below counts cover ledger-covered datasets, and `unknown` counts active datasets with no coverage or an unreadable ledger. Those optional summaries are never substituted for the primary ones. A filtered run's `feed` summary covers only the selected collections and says so in the header.

The TSV form starts with `trumpet-survey` and a tab, then the format number `1`. Metadata lines are `meta`, a tab, a key, a tab and a value: `feed`, `index`, `class`, `scope`, `started`, `finished`, `complete`, `piece_check`, `local_ledger` and `collections`. Times are Unix seconds from the injected clock. The column header follows, then one tab-separated line per record. The columns are:

```text
record  collection  dataset  dataset_id  status  path  file_sha256  parts
peers  peer_groups  full  full_groups  piece_checked  piece_checked_groups
verified_holders  below_3  below_5  total  unknown
```

`dataset` records fill the dataset fields and evidence fields; `file` records fill `path`, `file_sha256`, `parts` and the same evidence fields as minima; `inactive` records carry retired or deleted rows under `--all`. Empty fields are unknown or not applicable and must never be read as zero. A row may stop after its last non-empty field; missing trailing fields are empty. `collection`, `feed`, `collection_files` and `feed_files` records fill the four summary fields. Optional `collection_checked`, `feed_checked`, `collection_verified` and `feed_verified` records fill the same fields from their own evidence only. Records are sorted by collection, then dataset name or unescaped path bytes, with summaries last. A reader rejects a different format number, reads columns by name and ignores unknown columns appended on the right. With the same injected clock, random source and unchanged swarm, two runs produce identical bytes; production timestamps and fresh piece choices may differ.

### 8. Which datasets are surveyed (question 8)

**Proposal: active listed datasets only by default; retired and deleted datasets only in separate sections under `--all`.**

The default active set comes from the current verified index under its listed/retired/delete/void rules, one row per active dataset. It includes the reserved `catalog` collection, because a catalog is a real listed dataset and its loss makes path lookup less available. The feed total includes catalogs unless a collection filter excludes them.

Retired and deleted datasets are not crawled, shown or counted by default. `--all` crawls them and prints them after the active report in separate `RETIRED` and `DELETED` sections, or as `inactive` TSV records with that status. They never enter an active summary. The exact meaning of retire and void belongs to TOOT-25; survey adds no status semantics of its own. If the index cannot supply a status, the dataset is left out of the active set and the uncertainty is reported rather than guessed.

`--collection` selects the active collections to crawl and summarize. Catalogs needed to map split files are still fetched as metadata even when not selected for the report. With a filter, the `feed` summary is explicitly the summary of the selected collections, not of the whole feed.

### 9. Feed class (question 9)

**Proposal: yes, use the same `--accept-class` gate as `follow`.** A survey under either question 1 option joins dataset swarms as a peer, so it must not do so unknowingly for a non-open feed.

Bootstrap verifies the class and content policy first and displays them; in TSV mode those displays go to stderr so the report on stdout stays parseable. If this release does not implement the class, survey stops, whatever `--accept-class` says. If it does and the class is not `open`, survey stops unless `--accept-class` carries exactly that class. A different value also stops. The gate passes before any dataset DHT lookup, peer connection, piece check or catalog data fetch; only the verified bootstrap and index work happens before it. Acceptance is per invocation and is not stored. An `open` feed needs no flag.

### 10. Self-reported stats (question 10)

**Proposal: the first `survey` does not show self-reported stats at all.** The index-swarm stats name `tr_stats` is reserved for TOOT-68 and its payload is still unspecified; TOOT-67 leaves it out, so there is nothing trustworthy to parse. A crawler must not invent fields or turn a peer's message into a dataset row.

If such stats are added later, they appear only in a separate `UNVERIFIED SELF-REPORTS` section, keyed by the peer that sent them, and in separate `self_report` TSV records with their own field names. They never enter `peers`, `full`, `piece_checked`, `verified_holders`, a file minimum, a summary, a rescue, an eviction or the seed-and-leave report. They are claims from peers, not measurements. [Lifecycle](#lifecycle) step 4's rule stands: they feed dashboards and never decisions.

### Sample output

This is a small feed with five `demo` datasets and one catalog. `demo-000002` and `demo-000003` hold the two parts of `b.txt`; the catalog holds the manifests that make that mapping readable. The command enables both optional evidence columns.

```text
$ trumpet survey <address> --piece-check --data-dir ./trumpet-work
feed: <address>
class: open
index: 0123456789abcdef0123456789abcdef01234567
scope: active listed datasets
local ledger: ./trumpet-work (read-only)

COLLECTION demo
DATASET       PEERS  PEER_GRP  FULL  FULL_GRP  CHECKED  CHECKED_GRP  VERIFIED
demo-000001       8         5     6         4        5            4         3
demo-000002       5         3     3         2        2            2         1
demo-000003       4         3     3         3        3            3         2
demo-000004       0         0     0         0        0            0         0
demo-000005       7         6     6         6        5            5         4

SPLIT FILES (availability is the minimum over the part datasets)
FILE    PARTS  PEERS  PEER_GRP  FULL  FULL_GRP  CHECKED  CHECKED_GRP  VERIFIED
b.txt       2      4         3     3         2        2            2         1

COLLECTION catalog
DATASET          PEERS  PEER_GRP  FULL  FULL_GRP  CHECKED  CHECKED_GRP  VERIFIED
catalog-000001       9         6     8         6        8            6         5

SUMMARY (full-claim network groups)
collection demo: total 5, below 3: 2, below 5: 4, unknown: 0
collection catalog: total 1, below 3: 0, below 5: 0, unknown: 0
feed: total 6, below 3: 2, below 5: 4, unknown: 0
split files: total 1, below 3: 1, below 5: 1, unknown: 0
piece-checked: feed total 6, below 3: 2, below 5: 4, unknown: 0
verified holders: total 6 (ledger-covered), below 3: 3, below 5: 5, unknown: 0
```

Here `demo-000002` is the limiting part for `b.txt`: the file has `full_groups = min(2, 3) = 2`. The file's `verified_holders` is `min(1, 2) = 1`, not a mixture with full claims. The primary summaries use `FULL_GRP`; the last two lines are separate optional summaries and never change them.

A TSV excerpt for the same feed has a header and records like these (with real tab characters):

```text
trumpet-survey	1
meta	feed	<address>
meta	index	0123456789abcdef0123456789abcdef01234567
meta	class	open
meta	scope	active listed datasets
meta	started	1797890000
meta	finished	1797890060
meta	complete	yes
meta	piece_check	yes
meta	local_ledger	./trumpet-work
meta	collections	demo,catalog
record	collection	dataset	dataset_id	status	path	file_sha256	parts	peers	peer_groups	full	full_groups	piece_checked	piece_checked_groups	verified_holders	below_3	below_5	total	unknown
dataset	demo	demo-000001	1111111111111111111111111111111111111111	active				8	5	6	4	5	4	3
file	demo			active	b.txt	2222222222222222222222222222222222222222222222222222222222222222	2	4	3	3	2	2	2	1
collection	demo			active											2	4	5	0
feed				active											2	4	6	0
feed_files				active											1	1	1	0
```

### What the implementation adds

- **One port per IP.** When a lookup returns several ports of one IP, the surveyor asks the lowest one only. A holder behind another port of that IP is then missed, never counted twice.
- **Metadata.** The 30-second metadata limit applies to each peer asked. Peers are asked one after another until one gives metadata that matches the dataset ID.
- **Withdrawn files.** A split file whose parts are all in retired or deleted datasets has no row and no place in a summary, like those datasets (question 8). A file with some parts still in listed datasets has a row of zeros, because it cannot be completed.
- **Catalog data comes from full-claim peers.** A peer that shows an incomplete piece set is not asked for catalog metadata or pieces. A catalog outside the filter, one a resumed crawl did not measure itself, and one with more than 64 addresses have their first 64 addresses asked for the claim first.
- **Several files at one path.** The later-wins rule picks the version, as in `retrieve`. When no readable catalog covers some listed dataset, that dataset could hold a later version or a missing part. Then every split file it could change is unknown.
- **`complete`.** The TSV value is `no`, and the text summary says so, when some listed dataset has no readable catalog. Split files can then be missing from the report. It says nothing about unknown numbers in the rows that are there.
- **Order.** Collections are in name order, with `catalog` last. Under `--all`, retired datasets come before deleted ones.
- **Escaping.** In TSV, a `path` and the `local_ledger` value write a backslash as `\\` and every ASCII control byte as `\x` and two lowercase hexadecimal digits. No value can then end a field or a line. Other bytes are unchanged.
- **Read-only peer.** The surveyor uses any free port, so it runs beside `follow`. It announces no torrent, asks the router for no port mapping, and uploads no torrent data, not even the index it fetched. For its lookups it runs an ordinary DHT node, which other nodes can query until the survey ends.

The checkpoint is a tab-separated text file. Its first line is `trumpet-survey-checkpoint`, a tab and the format number `1`. `meta` lines follow with the keys `feed`, `index`, `class`, `scope`, `piece_check`, `seed` and `started`. `seed` is 64 hexadecimal digits, and the piece asked of a peer is a function of it, the dataset ID and the peer's IP, so it is the whole random state. A header line then names the columns, and one line per completed dataset follows:

```text
record  dataset_id  peers  peer_groups  full  full_groups  piece_checked  piece_checked_groups
```

Each line starts with `dataset`, and an empty field is an unknown number. A line is appended and synced to disk before its dataset counts as completed. A last line without a line break was cut short by a crash; resume drops it and measures that dataset again. `--checkpoint` refuses a file that exists. `--resume` refuses another format number, a missing column header, a dataset that is not in the survey, or a `feed`, `index`, `class`, `scope` or `piece_check` that differs, and changes nothing in a file it refuses. Verified holders are not in the checkpoint: they are read from the ledger when the report is made.

## Compromise and fork

A stolen operator key can interrupt seeding but cannot destroy the archive: deletes are slow, trustees can freeze a key at once, and anyone can fork the feed without moving data.

1. **Deletes quarantine first.** When a signed delete first counts, a client stops seeding the dataset immediately, and erases it at the first completed feed check at least 30 days later. The only faster paths are the emergency erase and the local drop described below. A fork or a later entry that lists the dataset again restores it from disk.
2. **Freeze.** More than half of the trustees sign a notice that a key was compromised after entry N. Clients ignore everything that key signed after entry N, from the moment they see the notice: deletes it signed after N are undone, and datasets it listed after N are no longer wanted. A freeze erases no file and starts no timer, so it takes effect at once and cannot be vetoed or lifted.
3. **Replace.** At least four fifths of the trustees can name a new operator key with no delay and no veto. With more than half, the 30-day succession applies, and a thief holding the old key can veto it, even when that key is frozen.
4. **Fork.** Anyone can publish a new feed with its own keys that adopts the old log up to entry N by quoting its hash. `trumpet keys root --fork-of` prints the last entries to choose N from and then makes the fork's root statement, and `trumpet publish --fork` starts the feed; [Fork: what the archive publishes](#fork-what-the-archive-publishes) gives the steps. Volunteers stop `follow` and run it again with the new address and the same data directory; [Fork: what a client checks](#fork-what-a-client-checks) says what it then compares and prints.

A fork costs volunteers nothing:

- Dataset IDs are content hashes, so the fork lists the same IDs and clients keep what is on disk.
- Scores depend only on the client's ID and the dataset's ID, so placement does not move.
- Followers of both feeds seed the same swarms, so each copy counts for both.
- A client checks the fork's cutoff against the log it already holds and the time it first saw each entry. A thief cannot rewrite that history.

A new client has no history to check, so it judges a fork by where the address came from. Nothing inside the system vouches for a fork. Deletes issued legitimately after entry N must be issued again in the fork. Forking also works when the trustees themselves are lost or compromised.

The rule behind all of this: **destructive actions are slow and can be vetoed; protective actions are immediate.**

[Post-quantum signatures](#post-quantum-signatures-not-built) changes the signatures and sizes here before the first release, and one rule: which DHT slots count as answered when a wait ends.

The rest of this section is the TOOT-72 design. The maintainer accepted every recommended option on 2026-12-22, and it is settled once the pull request is merged. Forks work: TOOT-74 built the archive side and TOOT-75 the volunteer side. TOOT-69 has built what carries the statements: the two side statement formats, their commands and [the three routes](#how-statements-travel). TOOT-70 has built the [freeze](#freeze), except for what [comes after a freeze of the feed key](#freeze). No replacement or veto has any effect yet: TOOT-71 applies them, and TOOT-73 applies emergency erases.

### Decisions and answers

The maintainer decided the trustee thresholds and the trustee-replacement rule on 2026-12-21, and accepted the recommended option for points A to J on 2026-12-22. That includes the change to a TOOT-40 rule in H and the one-time exception in J. The alternatives stay on record.

| Point | Decided | Alternatives not chosen |
| --- | --- | --- |
| **A. Question 4:** a client that arrives after a succession finished | It runs its own 30 days before the new key can add or take away anything. Meanwhile it uses the pending keys only to find the index and to hold back downloads. A four-fifths confirmation ends the wait. | (i) Wait 30 days for everything: a new follower may find no index at all for that time. (ii) A majority statement that the wait is over: a new client could then be captured at once by three colluding trustees. |
| **B. Question 8:** a fork whose history differs from the held log | Refuse, unless `--accept-fork-history` is given. Warn and continue in the other cases. | Always warn and continue; or always refuse unless the cutoff is in the held log. |
| **C. Question 9:** "cosigners" of a fork | Remove the word. | Define an endorsement signed by the old feed's trustees. It fails in the case forks exist for: compromised trustees. |
| **D.** Emergency-erase threshold | The operator key plus more than half of the trustees. | The operator key plus four fifths: harder to abuse, but two lost trustees of five block it. |
| **E.** Number of trustees | 3 to 9, named in the root and fixed for the life of the feed. Five remains the starting value. | Exactly five; or let trustee statements add and remove seats, which would let a majority change its own threshold. |
| **F.** Which trustee set is counted | The keys in force on this client just before the statement in key history. A pending trustee does not count yet; the one being replaced still does. | Today's set, which would let a later replacement undo an earlier freeze. |
| **G.** An emergency erase under a newly named operator key | Treated as an ordinary delete until that key has been in force for 30 days on this client. | No limit. Then four colluding trustees of five can name an operator key and erase the whole feed the same day. |
| **H.** An emergency erase of a dataset another followed feed still lists | It ends that feed's claim only; the copy stays for the other feed. This changes the rule approved in TOOT-40. | Erase at once, as TOOT-40 says. Then a compromised old feed can erase what its fork is protecting. |
| **I.** Listing a dataset again after an emergency erase | Only after the operator voids the delete. | Any later add, as for an ordinary delete. A stolen feed key could then bring the content back. |
| **J.** Format version of the changed statements | Keep `trumpet-statement 1`. No version of Trumpet has been released, so TOOT-69 and TOOT-71 can finish version 1 before anyone depends on it. This is a one-time exception to the rule that a new authorization meaning needs a new version. | `trumpet-statement 2` for every statement that carries `activation`, `after` on a replacement, or `includes`. Safe with any reader that already exists, but every reader then supports both. |

| Question | Answer |
| --- | --- |
| 1. Freeze | One `freeze` kind names a feed key, an operator key or both, each with its cutoff. A trustee key cannot be frozen, only replaced: one stolen trustee key can do nothing alone, and freezing trustees would let a majority silence the rest. A freeze is never lifted. Entries the key signed after the cutoff are lost and must be signed again. DHT records under a frozen feed key are refused. See [Freeze](#freeze). |
| 2. How a freeze travels | As an item under each signing trustee's DHT key, as an index-swarm message, and in the next index version. See [How statements travel](#how-statements-travel). |
| 3. Succession | See [Statement formats](#statement-formats), [Which key counts where in the log](#which-key-counts-where-in-the-log) and [Succession, veto and trustee replacement](#succession-veto-and-trustee-replacement). |
| 4. Late arrivals | Point A. See [A client that arrives after a succession](#a-client-that-arrives-after-a-succession). |
| 5. Four fifths | The same kind with `activation=immediate`. It takes effect at once, and a veto of it has no effect, whenever it arrives. |
| 6. Emergency erase | Points D, G, H and I. See [Emergency erase and local drop](#emergency-erase-and-local-drop). |
| 7. Fork, archive side | The cutoff is in the fork's root statement. See [Fork: what the archive publishes](#fork-what-the-archive-publishes). |
| 8. Fork, client side | Point B. See [Fork: what a client checks](#fork-what-a-client-checks). |
| 9. Cosigners | Point C. The word is removed. |
| 10. Old feed and fork together | Two feeds with two budgets. See [Fork: what a client checks](#fork-what-a-client-checks). |
| 11. Commands | See [Commands](#commands). |

### Thresholds

For a feed with `n` trustees:

- **Majority** is `floor(n/2) + 1`. It freezes a key, starts a delayed replacement, and co-signs an emergency erase.
- **Four fifths** is `ceil(4n/5)`. It replaces an operator or trustee key at once.

| Trustees `n` | 3 | 4 | 5 | 6 | 7 | 8 | 9 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Majority | 2 | 3 | 3 | 4 | 4 | 5 | 5 |
| Four fifths | 3 | 4 | 4 | 5 | 6 | 7 | 8 |
| Trustees that can be lost with a majority left | 1 | 1 | 2 | 2 | 3 | 3 | 4 |

Code computes both numbers from `n`; it has no constant 3 or 4. Three is the smallest `n` for which one lost key does not block a majority and one stolen key is not a majority. Nine is the largest odd number for which the longest root statement still fits its DHT item.

`trumpet-root 1` stays exactly as specified: five trustees and no adoption. A feed with another number of trustees, or a fork, uses `trumpet-root 2`. It is the same file with that first line, 3 to 9 distinct `trustee` fields, and, for a fork only, three more fields after `policy`:

```text
trumpet-root 2
trustee=<key> ... operator=<key> class=<class> policy=<policy hash> adopts=<root Statement ID> statements=<set hash> cutoff=<entry hash>
```

`n` never changes. A trustee replacement swaps one key for another. An archive that wants another number of trustees forks its own feed.

### Statement formats

Every statement keeps the common fields `feed`, `sequence`, `previous` and `kind`, the signature lines and the Statement ID of [Common statement encoding](#common-statement-encoding). There are two sorts:

- **Chain statements** (`new-feed-key`, `new-trustee`, `new-operator-key`) form the key history. Each takes the next sequence.
- **Side statements** (`freeze`, `veto`) hang from the statement they name in `previous` and carry its sequence plus one, but take no place in the chain. Several may hang from one statement, and the next chain statement ignores them. A thief who keeps adding chain statements therefore cannot make a freeze or a veto stale.

**Chain statements commit to side statements.** Any chain statement after sequence 1 may end with `includes=<Statement ID>,<Statement ID>...`: one to eight different side statements that no earlier chain statement includes, sorted by their base32 text in ASCII order, where digits come before letters. `trumpet keys` adds every one it is given with `--statement`. A client does not treat the chain statement as authorised until it holds everything the statement includes. An index or a set of DHT items that leaves out an included freeze or veto therefore never reaches the current keys, and the client refuses it instead of believing a history with a hole. A client that holds a side statement nobody has included yet still applies it.

| Kind | Fields after `kind=` | Signatures | Effect |
| --- | --- | --- | --- |
| `freeze` | `feed-key=<key> feed-after=<entry hash>`, or `operator=<key> operator-after=<entry hash>`, or both pairs in that order | Majority | At once, for good |
| `veto` | none; `previous` is the vetoed statement | One operator key. For each statement it cancels, that key must be in force according to the statements before that one, at some moment before that wait ends | Cancels that delayed statement and every earlier delayed one still waiting. A veto that names an immediate statement or a freeze has no effect |
| `new-operator-key` | `operator=<new key> activation=<delayed or immediate> after=<entry hash>` | Majority for `delayed`, four fifths for `immediate` | After the 30-day wait, or at once |
| `new-trustee` | `trustee=<new key> replaces=<old key> activation=<delayed or immediate> after=<entry hash>` | The same | The same |

- **Cutoff.** `feed-after`, `operator-after` and `after` all name the last entry of the old state, so the new rule starts at the entry after it. Earlier text said both "up to entry N" and "from N on"; the cutoff is always the last entry still accepted. It can then be the current head when a key was stolen but not yet used. The root Statement ID stands for "before the first entry".
- **Freezing an operator key also cuts key history.** Any `new-feed-key` statement that key signed after the freeze's `previous` has no effect. Trustees hang the freeze from the last key statement they trust.
- **The named key** of a freeze must be a feed or operator key named in key history at or before `previous`. If several freezes name one key, the earliest cutoff counts.
- **`activation` is part of the body.** An `immediate` statement with only a majority has no effect; it does not become a delayed one. A `delayed` statement stays delayed however many trustees sign it.
- **Confirmation.** An `immediate` statement may repeat the `operator` and `after` of a delayed one before it, or the `trustee`, `replaces` and `after`. It changes nothing on a client where the delayed one is already in force, and ends the wait on every other client.
- **Names do not depend on time.** `replaces` names a trustee seat by any key that seat has been given in key history, in force or not, so two clients never disagree about which seat is meant. If two statements replace the key of one seat, the later one wins once it is in force. Apart from a confirmation, a new key must be one that key history has never named, which also means a frozen key can never come back.
- **No signer-supplied time.** Every wait runs on the client's own clock.

`after`, `activation` and `includes` are new on these two kinds, and `includes` on `new-feed-key` from sequence 2. Their encodings exist in `internal/keys`, but nothing applies them yet, and today's parser carries the new fields as unknown ones. A `new-operator-key` or `new-trustee` without them has no effect.

### How the key set is worked out

The resolver stays a pure function of the root, the statements with their first-seen times, the recorded starts and ends of waits, and the current time. It does not read the log. It returns each key with its anchors and cutoffs as entry hashes; the log check, which holds the entries, finds their places and reports one it cannot find. The "place unknown" rows below are results of that log check.

**First seen** is when this client first holds a statement body, by any route, and is written once. It starts no wait by itself. If the statement has too few signatures for its level, the client keeps the copy and unions the signature lines as they arrive.

Going through the chain from the root, each statement gets two times:

1. **Authorised:** the first moment, at or after first-seen, when it had enough valid signatures by keys in force according to the statements before it, and the client holds what it includes. Once authorised it stays so, unless a freeze cuts it. The client writes that moment once to `waits` as `started`, and a wait is counted from it, not from the `first-seen` line. Today's code writes `first-seen` even for a statement with too few signatures; that line starts no wait.
2. **In force:** the authorised time for `new-feed-key` and `immediate` statements. For a `delayed` statement, the end of its wait, unless it is vetoed.

The operator key in force is the one named by the last statement in the chain that is in force. Each trustee seat works the same way. A delayed statement that is authorised, not vetoed and not in force is **pending**.

**Statements seen late.** A client may see a statement only after one of its signers was replaced, and would then reject what others accepted. So a statement whose signers would have been enough by the keys named for their roles earlier in the chain also becomes authorised when an authorised statement is built on it: a trustee-signed one needs a trustee-signed successor, a `new-feed-key` any successor. The later signers vouch for it through the `previous` hashes. A delayed statement authorised this way still runs its full wait. A retired key gains nothing alone, because nobody in force builds on what it signs.

**When a wait ends.** A computer may sleep through the 30 days and miss a veto. So a wait ends at the first feed check completed at or after the 30-day mark, and a veto found in that check still counts. A check is complete for a given wait when the lookups that could stop it each gave an item that verifies or "not found", and the index the current record names is held, or was fetched and refused. For a succession or trustee replacement those are the `veto` slots of the operator keys that could veto it. For an erasure at the end of a quarantine they are the `freeze` slots of every trustee who is or was in force, because replaced trustees can still sign a valid freeze. Replaced ones take turns, so this can need several checks; each must have been asked at or after the 30-day mark. An item whose BEP 44 signature is good but whose content is not a valid statement counts as "not found": that signer has nothing there. Otherwise one stolen trustee key, even a retired one, could stop every erasure with junk. (TOOT-159 changes this before the first release: junk that is enough to hide a veto or a freeze is no answer. See [the rule](#if-ed25519-can-be-forged).) A genuine freeze is also in the slots of its other signers. An item with a bad BEP 44 signature, a timeout or an index that cannot be fetched is retried at the next check, and the wait goes on. It is not treated as "not found", because blocking a lookup would then be a way to hide a veto. A client whose DHT access is blocked for good therefore keeps the old key and its quarantined data, and says so; a four-fifths statement still reaches it through the index swarm and needs no wait. If someone uses a stolen feed key to keep it that way, a freeze of that key ends the obstruction: with no current feed key there is no record to follow. The client then appends `ended=<unix seconds>` and `statement=<Statement ID>` to `waits`, and later vetoes have no effect. If that file is lost, the loss rule under [Data directory](#the-state-file-is-a-cache-beside-durable-facts-the-contradiction) applies: the wait runs again, and meanwhile neither key can take anything away. The erasure at the end of a quarantine waits for a completed check in the same way, so a freeze or a void is never missed by minutes.

**Two statements in one place.** When several authorised chain statements name the same `previous`:

1. A trustee-signed statement goes before an operator-signed one.
2. Between operator-signed ones, the signer named later in key history goes first.
3. If two are left, or the loser already has a trustee-signed statement built on it, this is a fork in key history. A new client stops. A follower keeps the state up to `previous`, keeps seeding, still applies freezes and warns.

This is a rule about who signed, not about arrival, hashes or the number of signatures, so every client gives the same answer. It stops a thief with the operator key from blocking a replacement by racing for the next sequence. The cost is small: if an honest operator and the trustees sign at the same time, the operator signs the feed key statement again at the next sequence, with the same `feed-key` and `after`, and no entry is lost. `publish` accepts that repeated anchor even though it is not the head, but only if the old feed key signed no entry after it; otherwise the operator signs again with the current head. A statement cut by a freeze gives way like a loser, but keeps its place, without effect, if a trustee-signed statement is built on it.

### Which key counts where in the log

`after` gives every key a stretch of the log:

- An operator key signs entries after its own `after`, up to and including the `after` of the next operator statement in force. A trustee seat works the same way for co-signatures. Anchors for one role never go backwards.
- While a replacement is pending, the old key still counts everywhere and the new key counts nowhere. Entries the new key has already signed are kept and ignored.
- When it comes into force, both change at once. The new key's entries after the anchor count, and the old key's entries after the anchor stop counting. A delete the old key signed in that stretch is undone.
- An add, retire, delete or void that stops counting must be issued again by the new key. After a replacement that means a new entry at the head of the log, with a new hash, because a held entry never changes. Only a log that restarts at a cutoff, after a freeze of the feed key or in a fork, can carry the same entry body with a new signature and so the same hash.

**An order's 30 days start when it first counts.** The erase clock of a delete or void starts at the moment this client first treats it as valid: it holds the entry, the operator key that signed it is in force here, and the entry's place relative to every anchor and cutoff is known. That moment is written once to `waits`, by entry hash and signer. So deletes signed during a succession cannot be used up the day it ends, and hiding an anchor does not shorten a quarantine. The signer is part of the record because an entry hash does not cover signatures: a thief's delete that a new operator signs again in the same place keeps its hash, and must not inherit the thief's clock.

**An anchor or cutoff that is not in the held log.** The client may be behind, or hold a thief's version. It does not guess. Entries it already holds keep their effect, no new entry by the affected old key counts, and no quarantine that rests on that key ends. The exact rule applies as soon as the client holds a log with that entry. A missing `new-feed-key` anchor still makes a candidate index invalid, as before.

### Freeze

| What the client holds | What it believes | What it does |
| --- | --- | --- |
| A freeze with fewer than a majority of signatures | Nothing has changed | Keeps the copy and waits for more signatures |
| A freeze with a majority, cutoff in the held log | The key is frozen from the entry after the cutoff, at once and for good | Verifies the held log again now, without waiting for the next check. Datasets whose delete no longer counts leave quarantine and seed after verification. Datasets whose add no longer counts are held but unwanted, and leave only by eviction. Starts no timer and erases nothing |
| The same, cutoff not in the held log | Frozen, place unknown | Follows the missing-cutoff rule above |
| A freeze of the current feed key | No feed key is current | Refuses and stops re-putting records under it. Keeps seeding the held index. Waits for a `new-feed-key` |
| A freeze of the operator key in force | That key can only veto | Ignores its entries after the cutoff and its feed key statements after `previous` |
| A veto that names a freeze | Nothing has changed | Ignores the veto |
| A freeze of a key already replaced | That key's stretch of the log ends at the cutoff | As for a key in force |

**What `follow` does with a freeze.** It reads the held log again as soon as the freeze has enough signatures, from a check, from a peer or from an index, and prints which key is frozen, the cutoff, how many entries are now ignored and which datasets changed status.

- **An index that lacks the freeze** is read with it all the same. An index that carries one this client has not seen brings it into force, even when that index is then refused, as one under its own frozen feed key is.
- **A dataset whose add no longer counts**, also because the freeze took back the statement that named its feed key, is held, seeded and audited like a retired one, because an eviction needs that. It is not downloaded. A delete or void of it that still counts goes on with its own quarantine. This is only for an add that has counted for this client, which its `first-seen` time tells, because a copy can only come from then. A frozen add that never counted here has no effect at all, also not on a dataset that another followed feed deleted. When each freeze arrived does not matter.
- **Cutoff not in the held log.** An entry by the frozen key that has counted for this client, which its `first-seen` time tells, goes on counting. A new one is ignored until a log with the cutoff arrives. If it then counts, its 30 days start at that moment. When the first-seen records are lost, every entry by that key looks new. That erases nothing.
- **Several freezes of one key.** The earliest cutoff in the log counts. One whose cutoff is not in the log adds the rule above.
- **A fork** counts cutoffs in the whole log, but its own freezes change nothing in the adopted part.
- **`publish`** refuses to make an index version under a frozen feed key, and refuses to append an entry that would have no effect. A delete of a dataset that only the frozen key added, or a void of that add, can still be appended, because volunteers may have a copy.
- **`rebuild --offline`** has no first-seen times, so it refuses an index with a freeze whose cutoff that index lacks.

**A frozen operator key can still veto.** Otherwise a majority could freeze the operator key and then name its successor with no one able to object, which is exactly what the veto is for. The price is that a thief can veto too, so replacing a stolen operator key takes four fifths of the trustees, or a fork.

**After a freeze of the feed key**, the operator, or its replacement, names a new feed key with `after` equal to `feed-after`. The archive then continues the log from the cutoff and drops everything after it. It signs its adds again with the new feed key; operator entries go through the offline procedure again. If only the operator key was frozen, the log simply continues and the ignored entries stay in place. The restart at the cutoff is not built yet, and neither is the exception in the next paragraph: TOOT-173 has both. Until then the archive can go on only from the head of its own log: the new feed key's `after` is that head, and ignored entries before it stay. A follower that adopted a version by the thief which that log does not extend keeps the thief's version, with its entries ignored, and refuses the archive's.

**Followers may hold different versions a thief published**, and no honest index extends them all. So there is one exception to the append-only test, once per freeze. If the held index does not carry a freeze and the candidate does, the candidate only has to match the held log up to the entry before the first one that freeze makes ignored. After that the ordinary test applies again. The held key history may in the same way lose `new-feed-key` statements that a freeze cut or that gave way to a trustee-signed statement. A candidate without a side statement the client holds is acceptable; the client keeps its own copy.

### Succession, veto and trustee replacement

The same table serves the operator key and a trustee seat. The operator key holds the veto in both cases.

| State on this client | Reached when | Key in force | Entries by the new key | Ends when |
| --- | --- | --- | --- | --- |
| None | No authorised statement | Old | Ignored | A statement is authorised |
| Pending | A delayed statement is authorised | Old, with all its powers | Kept and ignored | A veto arrives, the wait ends, or an immediate statement later in the chain comes into force |
| Vetoed | A valid veto is first seen before the wait ends | Old | Ignored for good | Never. Trustees must sign a new statement |
| In force | The wait ends with no veto, or an immediate statement is authorised | New | Count after `after` | A later statement replaces the key |
| Recovering | `waits` was lost and the statement was first seen before that. The client cannot know whether the wait had ended | Operator key: neither key can stop seeding, quarantine, erase or make an emergency erase, and quarantines already running pause. The client finds the index as a new client does. Trustee seat: neither key counts towards a replacement or an emergency erase; freezes, operator orders and quarantines go on. A later statement seen before the loss that depends on a recovering one is recovering too | Kept and ignored | An immediate statement later in the chain, a confirmation included, comes into force: that key at once. A new 30-day wait ends without a veto: in force. A veto first seen within 30 days of the statement: vetoed. Any other veto seen before the new wait ends: this state stays until the trustees sign a confirmation or another replacement |
| In force, place unknown | The same, but `after` is not in the held log | New for key statements | Count once the entry is found | The held log contains the entry |

| Case, with the starting values (`n` = 5) | Result |
| --- | --- |
| Two of three needed trustees sign on day 0, the third on day 20 | The wait starts on day 20 |
| Three trustees sign; no veto | Old key on day 29. New key from the first completed check on or after day 30 |
| Veto on day 10 | Cancelled for good |
| Veto after the wait ended, or by any other key | No effect |
| The old operator key is frozen during the wait | Its later entries stop counting at once. It can still veto. The wait goes on |
| Four trustees sign `immediate` | New key at once; no veto |
| Two successions, one after the other in the chain | Each runs its own wait, and the later one wins once in force. A veto of the later one cancels it and the earlier one if that is still waiting; a succession already in force stays |
| Four trustees sign `immediate` while a delayed one is pending | The immediate one is in force. The older one no longer matters |
| A trustee who signed a pending succession is replaced | The succession stands: it was authorised by the seats before it |
| Two delayed statements replace the same trustee seat | Each runs its own wait, and the later one in the chain wins, whatever order or gap a client sees them in |
| A statement reaches its threshold only with a trustee who is still pending | It is authorised when that trustee is in force, and only then starts its own wait, if it has one. A signature by a key that is not in force never delays a statement that has enough without it |

**The two-step attack.** Three colluding trustees of five replace a fourth with their own key and then sign an immediate operator replacement with four keys. The trustee replacement has only a majority, so it waits 30 days and the operator can veto it. The second statement is not authorised until that wait ends. The operator key changes on day 30 at the earliest, exactly as if they had signed a succession directly. The test vector below contains both statements, and TOOT-71 tests them.

### A client that arrives after a succession

A client that starts following long after a succession sees the statement for the first time and has no safe way to know it is old. Any proof that the 30 days have passed would be somebody's word about a clock. Waiting for everything is not workable either: the new operator has usually named a new feed key, so the new client would find no current index for 30 days, or would download data the new operator has deleted.

So the client works out two key sets, one with only the statements in force and one that also treats pending statements as in force:

| Decision | Key set used |
| --- | --- |
| Stop seeding, quarantine, erase, restore | In force only |
| Which record and index to use, for a follower that holds an index accepted under the keys in force | In force only |
| Which record and index to use, for a client that holds no index yet or is recovering, until the wait ends | With pending |
| Download a dataset | Both: it must be listed under the keys in force **and** with pending keys |

A pending key can therefore show a new client where the index is and hold back a download. It cannot make a client download, stop seeding or erase anything. The new client starts with the datasets the old keys listed, which is usually nearly all of them, and adds the new feed key's datasets when the wait ends. If a veto arrives, it drops the index it took from the pending keys and starts again.

**Confirm a succession when you can.** Until four fifths of the trustees sign a confirmation, every new follower runs its own wait, and someone who later steals the retired operator key can veto the old succession for those new followers. Existing followers are not affected, unless they lose their `waits` file: such a veto then leaves them with no working operator key, which stops takedowns but erases nothing. A confirmation ends all of this. If four fifths can no longer be reached, a fork does.

### How statements travel

A freeze often concerns the feed key, the only key that can publish the index and the DHT record. So no statement depends on that key to arrive. Every route ends in one function, which checks a statement, stores it, and writes when it was first seen if it is new. The check asks for this feed's root Statement ID and a valid signature by a key named for that kind: an operator key for `new-feed-key` and `veto`, a trustee key for the others, either for an unknown kind. The key may be pending or replaced. It does not ask for enough signatures, because the rest can come later. The stored copy keeps the valid lines of such keys only, so nobody else can make it grow. A statement once held is never deleted by a client, and one of an unknown kind is stored and passed on but never acted on.

1. **DHT items.** Each signer puts the statement under its own key, with the salt and kind code of [Item keys, salts and values](#item-keys-salts-and-values): `0x04` for `freeze`, `0x05` for `veto`. A feed check with `n` trustees makes `3n + 3` lookups, 18 for five. It queries the operator key in force and the key in force for each trustee seat. Other operator and trustee keys named in key history, pending or replaced, and after a fork also those of the branch the client keeps, take turns: at most eight extra lookups per check, however many keys a colluding majority names. A check also asks the keys that the statements it just fetched name, within the same eight. So a freeze signed by trustees who were replaced since still arrives by DHT, only later, and at once through the index swarm. A first bootstrap queries the keys it finds along the way, the last named first, and stops when an index verifies. Older statements reach later clients in the index, where `includes` protects them. Followers re-put freezes and vetoes for as long as they follow the feed.
2. **Index-swarm message** `tr_key_statement`, a second BEP 10 extension. Its payload is one complete signed item in the same form as [`tr_dht_record`](#index-swarm-record-message), with a key-statement salt, and the same 1,280-byte limit and rules for malformed messages. A client sends the items it holds once after the handshake: first those of its key history, then freezes and vetoes, then the others. It sends each new one as soon as it has verified it. Its record goes to a peer that takes these messages only after the items of its key history, because a peer refuses a record by a key it has not heard of. A client checks at most 64 of these messages per peer address in 10 minutes and drops the rest, which are not strikes. A message with an item it already holds does not count there, because a peer that restarts sends everything again; with those, the limit is 256. It never relays a statement that did not verify. It stores what arrived and resolves the key set again before it acts on a record from a peer, so a record by a key that was just replaced is refused. Two failures are not counted as malformed, because an honest peer that knows more can cause them: a signer this client has not heard of, and a newer statement version. The last 16 messages of the first sort from each peer are checked again when the client's key set is updated, because the statement that names the signer can come right behind. A client keeps, puts and sends the newest item per signer and kind, as a DHT slot does, but an item outside the key history never takes the place of one inside it, and of two inside it the later statement goes first, whatever their transport sequences. The archive puts its own items by the same rule. It is still passed on to peers once, beside the other. A record by a key the client does not know waits while a feed check runs or a statement that came before it is being applied, because either can bring the key. It is a strike only if it fails after that.
3. **Index.** `publish`, with or without `--append`, puts every statement it holds as an item, side statements included, in the next index version as `key-statements/<sequence>-<Statement ID>.txt`. The bytes of a file in the index never change, so some wait, and `publish` says which and why, as it does for an item it cannot read: one that has too few signatures for its kind and activation, and a replacement that has a rival for its place, does not fit the key history or would put another feed key in force. A rival counts when it has enough signatures for clients to take it into the key history, also a `new-feed-key` that waits for its flag and a `new-operator-key` with `activation=immediate` that waits for its fourth signature. While seeding, the archive does not put such a replacement into the DHT either. A `new-feed-key` goes in only with `--key-statement`. A side statement can come after one with a higher sequence; its file goes in the new version block, and the earlier blocks keep their order in the torrent. After a freeze of the feed key, that is the first version under the new feed key.

**Items with many signatures.** A file with four or more signatures can exceed the 996 bytes an item holds. An item then carries as many signature lines as fit: the item's own signer first, then the others in ascending key order. The chosen lines are then sorted as usual. The client unions the lines it finds under the different signers.

**Finding the current feed key.** A DHT slot holds only the newest statement of its kind by one signer, so a new client often cannot rebuild the whole chain from the DHT, for example after a second `new-feed-key`. It then uses the newest feed key statements it found only to locate a record and an index. It accepts the index only if the complete key history inside it, from the root, verifies and names that same feed key as current. A locator carries no authority.

**What can still be hidden.** A side statement that no chain statement includes yet is protected only by its DHT item, the index swarm and the followers that hold it. If one trustee signs a second freeze before the next chain statement, the first is no longer in that DHT slot. That is why one freeze can name both keys, and why the replacement that follows a freeze should include it. A later veto covers earlier waiting statements by itself.

### Fork: what the archive publishes

The fork's root statement is a `trumpet-root 2` file, so the fork's address commits to what it adopts:

| Field | Meaning |
| --- | --- |
| `adopts` | The old feed's root Statement ID |
| `statements` | SHA-256 over the Statement IDs of all adopted key statements, side statements included. Each is followed by LF; they are all different and ordered by sequence as a number, then by the ID's base32 text in ASCII order |
| `cutoff` | The last adopted entry |

To make one:

1. Get a copy of the old feed's index: a follower's `index/<info hash>` folder is one. No key of the old feed is needed.
2. `trumpet keys root --fork-of <old index directory>` prints the last 20 entries, or `--last <n>`: position, hash, kind, what the entry names, its signers, and why it was ignored if it was. Pick the last good one.
3. Make the fork's own keys, then its root statement with `keys root --fork-of <old index directory> --cutoff <entry hash>` and the usual flags, and its sequence 1 with `keys statement feed-key` and `keys sign`.
4. `trumpet publish --fork <old index directory>` with those files. It verifies the old index again, refuses it if it does not give exactly what the root statement names, and prints the new address and the orders left out.

- **Index contents.** The fork's index torrent has its own `root.txt`, `policy.txt` and `key-statements/`. In the first version block it also has `adopted/root.txt` and `adopted/key-statements/`. If the old feed was itself a fork, its `adopted/` folder sits inside this one, at most eight deep. `segments/` starts with the old segments up to the cutoff, the last one cut there if needed, and continues with the fork's own. A copy of the index proves itself from the fork's address alone.
- **Adopted history has no timers.** The old keys decide which entries up to the cutoff count, using exactly the committed statements. A delayed replacement counts unless its veto is in the set, and freezes apply. Every adopted anchor must be at or before the cutoff. A set that does not match its hash makes the index invalid. So does an adopted statement that does not count: the hash covers Statement IDs, not signature lines, so this is how a copy with a signature line removed is found.
- **Which statements are adopted.** `keys root --fork-of` takes every statement in the old key history that is anchored at or before the cutoff, and leaves out the later ones and those with too few signatures. This release applies `new-feed-key` and `freeze`. A freeze is adopted when its cutoff is at or before the fork's cutoff, and left out when it is after it. One that names two keys with a cutoff on each side, or whose cutoff is not in the old index, is refused. A `new-feed-key` that a freeze took the effect from is adopted with that freeze, still without effect, and left out when the freeze is. If another kind counts at or before the cutoff, or two valid statements have the same place in key history there, it refuses to make the fork, and it refuses an index that adopts one, rather than read the old log wrongly. A false statement can be dropped by deleting its file from a copy of the old index and forking the copy; the fork's `statements` hash then shows that it is gone. TOOT-71 lifts the limit for the replacements and vetoes that it applies.
- **A cutoff inside an older adopted part.** If the old feed is itself a fork, the cutoff may not be before its own cutoff. Fork the older feed instead.
- **After the cutoff** only the fork's keys count. The first fork entry names the cutoff as its `previous`, and the fork's sequence 1 is anchored at the cutoff instead of the root. A later feed key of the fork may be anchored at the cutoff too, when the fork has no entry of its own yet. The fork's operator can retire, delete or void adopted datasets as usual.
- **Orders after the cutoff.** `publish --fork` lists every retire, delete and void in the old index after the cutoff. The fork's operator signs those still wanted again.

A fork needs no permission and no signature from the old feed. Its root is unsigned, like every root.

### Fork: what a client checks

An entry hash pins every entry body before it. So if the cutoff is an entry this client already holds, or one in its `first-seen` log, every entry the fork adopts is one this client saw at the time. The hash does not cover signature lines or key statements, so the client also compares what those entries do: it reads the held log up to the cutoff once with the statements it holds and once with the fork's, both without timers. The first reading leaves out vetoes that came too late here; the second uses every statement the fork commits to. It compares the whole effect: whether an entry counts, and whether a delete is ordinary or an emergency erase. `follow` prints the old feed's ID, the cutoff's number and hash, and the result:

| Result | Action |
| --- | --- |
| The cutoff is in the held log, and no effect differs | Continue. Print when this client first saw it, and how many held entries, and how many deletes among them, the fork leaves out. If signature lines differ, name those entries |
| The cutoff is only in `first-seen`, because the old feed's folder is gone | Continue with a warning that signatures and key statements could not be compared. Until `--accept-fork-history` is given, an adopted emergency erase is treated as an ordinary delete |
| The entries match, but the effect of any entry differs between the two readings | Refuse. Print each such entry and the statements that differ. `--accept-fork-history` continues. A fork that rightly drops a false freeze by the old trustees lands here |
| The cutoff is not held, the held log is the beginning of the adopted one, and no effect differs in the shared part | Continue with a warning: this client was behind, and this many entries, with this many deletes, are new to it. Their 30 days start now |
| The adopted log and the held log differ at or before the cutoff | Refuse. Print the last common entry and the first difference. `--accept-fork-history` continues |
| This client has never followed the old feed | Continue, and say that nothing here could be checked and that the address is the only evidence |
| The old feed's index is here but cannot be read, and the cutoff is not in `first-seen` | Refuse, and give the reason. `--accept-fork-history` continues |
| The fork's index does not match its own root | Refuse. No flag overrides it |

A refusal can be wrong in two honest cases: this client followed a thief's version from before the cutoff, or the fork leaves out a false statement. That is why there is a flag. None of these results erases anything.

**When and how `follow` checks.** The check runs at every start, after the class gate and before any dataset is opened or fetched. Only the fork's index, its key statements and their first-seen times are stored by then. `--accept-fork-history` is not remembered, like `--accept-class`: a volunteer who needs it gives it at each start. The check reads the old feed's folder and never changes it. A retrieve, rebuild or survey of a fork makes no such check, because it follows nothing.

- **Only this client's evidence counts.** The entries of a fork get first-seen times when the client starts to follow it, after the check. So a refused fork leaves no times that could vouch for the next one. A second `follow` command can hand a fork to the running client and end before it has its answer. The fork is then not followed, and the times written for it are taken back out of `first-seen`. Following a fork records times for the adopted entries too. The client therefore ignores an entry's time unless it is earlier than the first time it saw any of the fork's own key statements, which are always recorded before that. A clock that was set back does not change this: the entries never get an earlier time than those key statements. Without this rule, the second start of a new volunteer would report a history that came from the fork itself.
- **What it prints about entries.** Each entry has its position, hash, kind, what it names, its signers and when this client first saw it. The counts are complete, and at most 20 entries of each kind are named. The entries that the fork leaves out are printed whenever the two logs were compared, also with a refusal. When the logs differ, they are all held entries from the first difference on.
- **A fork of a fork** adopts several feeds, one inside another. The client checks each of them, and a refusal for one refuses the fork. With no refusal, it prints the result for the newest feed that it has a copy of or whose cutoff it saw. Otherwise a thief could hide a rewritten log behind a feed in between: one that nobody followed, one whose copy is damaged, or a fork that this client refused.
- **A copy that is damaged** counts as one that cannot be read. The client first checks the copy's files, all of them and no others, against the info hash that the copy's pointer names. A copy without its torrent metadata cannot be checked, so it counts as one that cannot be read too.
- **Two copies of one feed** can exist, for addresses with different feed key hints. A copy that another one contains is left out. If two are left, the fork is compared with both, and a refusal for one refuses it. A copy that cannot be read refuses the fork even beside a readable one, unless the cutoff is in `first-seen`.
- **Which statements it uses for the held log:** those in the held index and those that reached this client before an index carried them. Today both readings apply only `new-feed-key` and `freeze`, which have no timer. Until TOOT-73 every co-signed delete is treated as an ordinary one, whatever the flag says. The check compares the two kinds all the same, because a fork accepted now stays in place when a release starts to carry out emergency erases.
- **The index itself.** Whole old segments up to the cutoff are copied from the old feed's folder and not downloaded again. Every piece is still checked.

**Both feeds in one data directory** follow [More than one feed](#more-than-one-feed-question-6): each has its own budget, a shared dataset is stored once and counts in full against both, and a delete in one feed does not quarantine what the other still lists. A volunteer who wants only the fork restarts with only the fork's address. The datasets it lists are then charged to it and nothing is downloaded again.

That restart is how a volunteer moves to a fork and stops following the old feed. To follow both at once, the volunteer gives the fork's `follow` command while the old feed's client runs, as [A second `follow`](#a-second-follow) says. The check reads the old feed's folder then too. If the old feed adopts a new index at that moment, the folder can look unreadable and the fork is refused; the same command given again checks it again. Until the old feed is dropped by a restart, [More than one feed](#more-than-one-feed-question-6) decides about the datasets of both. After the restart only the fork's log decides:

- A dataset in quarantine that the fork lists is moved back, checked and seeded, and is not erased while the fork lists it. The old feed's delete has no more effect.
- A dataset that only the old feed listed stays where it is, unseeded, in its folder or in quarantine. It counts against the fork's budget. The client never erases it by itself; `trumpet drop` removes it.

### Commands

`trumpet keys` stays offline and refuses to overwrite a file. Every command prints in plain words what is about to be signed.

| Command | Does |
| --- | --- |
| `keys root ... --trustee <key>` (3 to 9 times) | Writes `trumpet-root 1` for five trustees and no fork, and `trumpet-root 2` in every other case, including every fork. Today it takes 3 to 9 only for a fork, and exactly five otherwise |
| `keys root --fork-of <old index directory> [--last <n>]` | Verifies the old index and prints its last entries, 20 by default, to choose a cutoff from |
| `keys root ... --fork-of <old index directory> --cutoff <entry hash>` | Verifies the old index, computes `adopts` and `statements`, and writes the fork's root |
| `keys show <root file>` | For a fork, also prints `fork of <old root Statement ID> at entry <hash>`. The old address itself is not in the root, because its feed key hint is not part of the feed's identity |
| `keys statement freeze --previous <ID> [--feed-key <key> --feed-after <hash>] [--operator <key> --operator-after <hash>]` | Writes an unsigned freeze |
| `keys statement operator` and `keys statement trustee`, with `--activation` and `--after` | Write an unsigned replacement |
| `keys statement veto --statement <file>` | Writes an unsigned veto of that statement |
| `--statement <file>` on any chain statement after sequence 1 | Lists that freeze or veto in `includes` |
| `keys sign` | Adds one signature to any of them. Trustees pass one file around, or sign copies |
| `keys item --key <file> --in <statement> --out <item file>` | Writes the ready-to-put DHT item for that signer |
| `keys entry cosign --key <trustee key file> --head <file> --in <entry> --out <entry>` | Adds one trustee signature to a delete. Prints how many valid signatures the entry now has, and that with the operator and a majority of the trustees it can skip the quarantine. It cannot say that it will: each client decides from key history and the age of the operator key |
| `publish --key-statement <file>` | Carries a statement in the next index version. A freeze of the current feed key also restarts the log at the cutoff, after listing what is dropped. Not built yet: today `publish` refuses until a new feed key is named |
| `publish --put-item <item file>…` | Puts items in the DHT with no private key |
| `publish --append <entry file>…` | Joins the signature lines of files that have the same entry hash, keeps one of each identical line, checks the ten-line limit, then appends |
| `publish --fork <old index directory> --root <file> ...` | Starts the fork's work directory from the old index up to the cutoff, and lists the old retire, delete and void entries after it |
| `follow <address> --accept-fork-history` | Follows a fork whose history differs from the held log, or cannot be compared with it. Needed at each start |

### Worked test vector for key compromise

These statements extend the index vector of [Worked test vector](#worked-test-vector-1): the same root, the same two key statements and the same nine entries. Keys come from the TOOT-19 table. **All of them are public test material.** Each block is a complete file. The freeze and the immediate replacement are one scenario; the succession with its veto, and the two-step attack, are two others.

**Freeze.** Feed key 2 and operator key 1 are frozen after entry 6. It hangs from sequence 2.

Statement ID `jgxnbbjpa5t2jsrwlfulifsh3usmdhjermykt2q2r5zowf5lgrxa`, 920 bytes:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=freeze feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq feed-after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q operator=3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q operator-after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka mfyjkgyysal22lfhamiebfu2kvrbtjpr7re6jns3blngz7ktnxj5ps7lwxczovwzbd7g3refqtykwlz2giqpr6ydzxaxopx5kmlfiaa
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a y6yjigvqhql72sabq77hlpoedmvken22lnqpxd4miczw7jhmqfkmnoa6ndge77ucov5y3txfsalpxbmrwed2e763fgzbattsxms2way
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa ty76sc4i4s4ujdqizd2ofvd7j467z3upo47wmwsl4pvm6kjkyqahswd3qwnrd77jd56ayrjjwknpewpwtpkimxrfumo5qsau6o4eqaa
```

Entries 7, 8 and 9 stop counting. A goes from `deleted` to `listed`, B stays `listed`, and C has no add that counts. Entry 9 carries three valid trustee signatures, but without an operator signature that counts it is not a delete at all.

The item for trustee 1 has the 54-byte salt `"trumpet-statement-v1\x00" || root || 0x04` and the target `6e3cd7d5d0245878fe5a8c4ea76db65cb49ef32a`. Its bencoded `v` is 924 bytes.

**Immediate replacement** after that freeze. Four trustees name operator key 2 after entry 6 and include the freeze.

Statement ID `2mhnt2r3y6u2rq7vpifzpdt5x7l2dgiod2uylis5dvy2qtx6m6zq`, 1045 bytes, so each DHT item carries three of the four signatures:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=immediate after=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q includes=jgxnbbjpa5t2jsrwlfulifsh3usmdhjermykt2q2r5zowf5lgrxa
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka 6f6kcr5e7thhebg3gelp3k72cocx7j5vtmiccwn2n2cpcxt4sawb5dudkxbuw2dspgkt6qjtrqegpvjxljplzq6ibbnln4pwalfweba
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a ybyppdvgdhipb635bwqlbb47k6pwph4unznshwd7pq7hfmy6kvskmrxfk3l3encur72hu55bmfovopw7yvkqq3wswao3xf3a2s4ucda
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa yjpks5unikekedebmbuwsgqu3wvizfplcwmzty65b6pxnpbwaofbrqqp5fekzeya623j6jvwe53ps3y7lgf4gxaulgqyt25h5qkj2ba
signature qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta anvowz3rvj774pjrctyojcowwvb3aumym7yy4w5472ypscd6y6zdiktthns3dlvmykgo3x6pr3ejuqjcq65ygdkiizhnweawrucrkci
```

**Succession.** Three trustees name operator key 2 after entry 9.

Statement ID `mrisudb5i3ryztopqwump4o6decvwvp2qaccaf3cauk2sccm26fq`, 814 bytes:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=delayed after=ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka bbe3wjq3fpseykq5orydcpggd7rdcvm7ugts45im57442jlfixf2wb27yzwho7iuil2aby6ckt3tbfvwlurpqiwmyhn6qjzn5n5wcdq
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a qbugztl6dzawicaytmnrwkbtict6fybmmnm6j2ggdxkzopodypplacrjgivmz6k22hz4uod2mq66mqldqoij5vp5n5tbtlpn7yrrecq
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa xlbirpuypwm7vzbomlyiutzhj5mpxtdwijsiuqyq2b3fy462flhzs7wvpexdddw5kxskjfp4cs73jolbr35m4stlomzffsq43ru7wai
```

**Veto** of that succession by operator key 1.

Statement ID `zhtd6u6frqsjjkarq7mzuszxxlv7a4ahvf7yq5oklbiqrvcnuguq`, 328 bytes:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=mrisudb5i3ryztopqwump4o6decvwvp2qaccaf3cauk2sccm26fq kind=veto
signature 3cl3egmsoia47ntztd3msownh57wqzp2ne6kjs64x5ejcsdn553q glws52bakvqdwmwltcwo2w6wptkgn5a2wbcxzpsjk62nelwmafbyl75img65nu33wchmyai5ene4zc2hebogboqrmeupwrdvbdt76dq
```

**Two-step attack.** Trustees 1, 2 and 3 replace trustee 4 with trustee 6, then sign with the new key.

Statement ID `ibfr3kocc2yoxlfqgnof7yvoa443soq6zu63qcspda2fe4xz7ima`, 870 bytes:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=3 previous=pv6fy6xu2u7jb3p62cbuckppr6b2hjrer5aratsbaeqvw5txo5za kind=new-trustee trustee=3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq replaces=qa4pzvifquuk5reljyyls2gj2c3pyugnurnc6lhl26kawhedjcta activation=delayed after=ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka r62d5u6vgf7kvoqiamnuan5z6k3k5spwrw6cjtsvbyjrlbjxneav3kbocaydufnlihg7j6j4lc4iqt2ml3kcrjaguoyexxyqzuht6ai
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a bi74p37iuskyieuixbewtkseii3jpkzs4egt7sytmx24mkkhrkuvpap2fatyvputdokpad76czrcvix4dx2rhlpc56dyjxgbsmnkmdy
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa ijeht4daqi7r2gqgpkia3azvu2rofgamxo4fa4eu4pha3hwd265hd2vs2wv2baeyh2j3hzzlxqzelwjbsjaalyilu6t47vpajcf4gba
```

Statement ID `ouayktuq3bt5eruhvzivbfusb3gla5mkhrozdvns42w5xhkrysfq`, 983 bytes:

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=ibfr3kocc2yoxlfqgnof7yvoa443soq6zu63qcspda2fe4xz7ima kind=new-operator-key operator=vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla activation=immediate after=ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa
signature fnyyleaitxfxowto75gbbtfnegp4zdpx3km7uvb4njymym4md2ka vgiuc7ipb2mky6twh7gdikq2lpxcs5gnuab43hayffh3q4pdat445ikueckqlc4e77jzfv36xlacp4c6mavbqufodi5ovy532fvgaca
signature n6ttzlzo2xd72nazjwv5slyn3zjhdckhkccjpwg3jok6ycpjvw3a fbkiyew3e5nufdz6giodz5akcifreecliuo2pl4tlaj5vjobdomhnga26w26yrffwiunszl6j6xliukusui3u4c5j5l2qtycklzwmaa
signature 6jxufkedxp7fsaedxsjbqagttoofctbl23jnymzip6orwgcyt2pa pbnlyicknyc77n2627ycuilbf4tzoybsbgfy57rzhs5shjn5ug5orsyxsxmzbqks5aar44sjxrpgczpcqiilbyi56nkhqsww2zfl4bi
signature 3pqtejylr4ji3qubgeq2uuk3ikobvvbmjqujh5y4mqqglk2czdaq 5lwhg2gyekikxyfncaeiav6355zrdxxwbc54onx33qjh7knsrgec7nqoh7dzckksfmrhuc6py3zlrvkuiz6tcjdauaptu5dmtqj7adq
```

With both seen on day 0 and no veto, the operator is operator key 1 through day 29 and operator key 2 from day 30. With a veto of the first by day 29, it stays operator key 1.

**Emergency erase.** Entry 9 of the index vector is the example: operator key 1 and trustees 1, 2 and 3. With one trustee line removed it is an ordinary delete with a quarantine.

**Fork** with three trustees, adopting entries 1 to 6 and both key statements. Seeds are `SHA-256("trumpet TOOT-72 test vector: " + role)`.

| Role | Seed (hex, test only) | Ed25519 public key (base32) |
| --- | --- | --- |
| fork trustee 1 | `78fbc9b5da56b048cef6c2d61f02d68aa699060bd0c5775354854f84ae4a49b3` | `35j5szwaeu5ouywu7u2diiiqdzumjhbye5ustigvlya64ekg74oq` |
| fork trustee 2 | `69f096ef4c27f7195ec71829d9ec54ee17b7e6333ba5af1155705e22baa97d3c` | `ajbtisgczr4cy5c6fw4xxw2774mrs5rivyctlgeyfawhjcb345mq` |
| fork trustee 3 | `56b2053f638b080a61f024d307f5a4f609b677cbd89753cab333925ea16b6c7f` | `free2bdsixmm3vszahak5wtxj5oco4u5ji3wllua2xxvist3zfpa` |
| fork operator | `4944eefb620830bd8e547bb35f78a3be2c6b48f4b178f1f39929663cbcd88d51` | `b4zlxskwnwmhygnvteww5gwpxv6kgfsc4mjcjobxp57h3ov2kmja` |
| fork feed key 1 | `2754e705ecd39173700cc15e8c6abe2d36720e53e7b4f4d63fb258543d65fc46` | `n35a72l6mrupm4qo4apq4q7rt27firulxmllndr6yyp6qyn5t7ta` |

Root Statement ID `hyaoffw3mkqqlapgjgj2xwcktjnr7ewzulhv5shy2vddxchvoalq`, 515 bytes. With fork feed key 1 as the hint, the address is `trumpet1-7r0e55pvcaggb0f6969tqp2ak9dhz4psmb7nxj7rtn33q27ne0bpxygfx5z68t7pe87e07re8frsxfjm8t5vp5nphrzcc7z8c6yszsg-apmr7m8`.

```text
trumpet-root 2
trustee=35j5szwaeu5ouywu7u2diiiqdzumjhbye5ustigvlya64ekg74oq trustee=ajbtisgczr4cy5c6fw4xxw2774mrs5rivyctlgeyfawhjcb345mq trustee=free2bdsixmm3vszahak5wtxj5oco4u5ji3wllua2xxvist3zfpa operator=b4zlxskwnwmhygnvteww5gwpxv6kgfsc4mjcjobxp57h3ov2kmja class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga adopts=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq statements=gqftoi2kd3xrguuqqczg4xmb5pz3exrtq6o6wjdjr5335v7ebhaq cutoff=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q
```

`statements` is SHA-256 of the two old Statement IDs, sequence 1 then sequence 2, each followed by LF. The fork's sequence 1:

Statement ID `paiuabrycqagor56pwzbkft36lyxfzg2rdp6o3nbytobqo4bofta`, 398 bytes:

```text
trumpet-statement 1
feed=hyaoffw3mkqqlapgjgj2xwcktjnr7ewzulhv5shy2vddxchvoalq sequence=1 previous=hyaoffw3mkqqlapgjgj2xwcktjnr7ewzulhv5shy2vddxchvoalq kind=new-feed-key feed-key=n35a72l6mrupm4qo4apq4q7rt27firulxmllndr6yyp6qyn5t7ta
signature b4zlxskwnwmhygnvteww5gwpxv6kgfsc4mjcjobxp57h3ov2kmja vdoevmyb5eur3blrt374u3yax7pfkzea62ixut742sfyhcph7kwgjsderbwz223jx3ywrfzj7b26blthz6rhcxbqrlxicjz6pvnumdy
```

The fork's entry 7 lists dataset C again:

```text
trumpet-entry 1
previous=i5knrqhhh6tdrt2nfbglqcfu3xhgvip3tpw3s5qu63w5srawtd3q kind=add dataset=0000000000000000000000000000000000000003 name=demo-000003 size=4096 collection=demo weight=1
signature n35a72l6mrupm4qo4apq4q7rt27firulxmllndr6yyp6qyn5t7ta 3rlbmucznq2yx5asm2zswge5ygqwmcgkr5assbw3aznkxqwcbrbls54lhhf2tvi547tlj7e4t7swarjtjd6f2okvr2va7c3wsnv3wby
```

Its body is the same as the old entry 7, so its hash is the same too: `egjsoogi4mxfyopbbwth6nfsyh4cvn2aki3qmxluvwagtxh3tfeq`. Only the signer differs. This is why an erase clock is kept per signer.

Longest files, with a 20-digit sequence and no `includes`. Three and four signatures are the thresholds for five trustees; five and eight are those for nine. These are file sizes: a DHT item never holds more than 996 bytes of one.

| Kind | Signatures | Bytes |
| --- | ---: | ---: |
| `freeze`, both keys | 3 / 5 | 939 / 1,273 |
| `veto` | 1 | 347 |
| `new-operator-key` | 3 / 4 / 8 | 835 / 1,002 / 1,670 |
| `new-trustee` | 3 / 4 / 8 | 891 / 1,058 / 1,726 |
| `trumpet-root 2`, nine trustees, fork, 32-character class | 0 | 909 |

`includes` adds 62 bytes for one side statement and 53 for each further one. A body with eight of them and one signature still fits in 996 bytes. A longer file uses the rule for items with many signatures.

## Emergency erase and local drop

Two paths erase a dataset at once, for content that no holder should keep for 30 days.

- **Emergency erase.** A delete entry co-signed by the operator key and more than half of the trustees skips the quarantine. Clients erase the dataset when they next read the feed. A thief holding one key cannot trigger it.
- **Local drop.** `trumpet drop <dataset>` erases a dataset from the volunteer's own disk immediately and never fetches it again. It needs no one's permission, no signature, no audit, no eviction allowance and no network. [How it works](#one-process-the-lock-and-drop-question-5).

Volunteers store files under hash names and cannot easily see what they hold, so the archive's check at ingest is the only filter before publication. These two paths are the remedy when that check fails.

**What counts as an emergency erase.** The entry must first be a valid ordinary delete: signed by the operator key that counts at that position. It must also carry valid signatures from at least a majority of distinct trustee keys that count at that position. And the operator key must be the one in the root, or have been in force on this client for 30 days. If only the first is true, it is an ordinary delete with a full quarantine. Without the operator's signature it is not a delete. Any doubt leads to the slower path.

The third condition stops four colluding trustees of five from naming their own operator key and erasing everything the same day. The cost is that a newly named operator has no emergency erase for its first 30 days. Its deletes still stop seeding at once, and any volunteer can still drop the dataset.

| Dataset on this client | What an emergency erase does |
| --- | --- |
| Held | Stops seeding and erases it in the same step. No timer, no audit, no eviction allowance |
| In quarantine | Erases it now, unless a delete in another followed feed is still in its 30 days. Then the copy stays in quarantine until that wait ends |
| Being downloaded | Stops the download and erases the partial data |
| Not held | Never fetches it |
| Still listed by another followed feed | Ends this feed's claim only. The other feed keeps the copy, and this feed's budget no longer counts it |

A later add does not list the dataset again. Only two things do: a void of the delete, signed by the operator key, or a freeze or key replacement that makes the delete itself stop counting, because the log is then read as if that delete were not there. Trustees should therefore set `after` at the current head when they can, and have rightful emergency erases issued again quickly.

**Signing it offline.** Every signature must be on the entry before it is appended, and the entry names the head of the log. With several signers that takes time, so:

1. Append an ordinary delete first. Seeding stops everywhere at the next feed read.
2. Export the head and stop publishing. The operator signs a second delete of the same dataset, and each trustee runs `keys entry cosign`, one after another or on copies.
3. `publish --append` joins the signatures and appends. If the head moved, it refuses, and everyone signs again.

### Asking others to erase (proposed, not built)

Trumpet can erase its own copy. It can only ask about everyone else's. [Decision 0012](docs/decisions/0012-deletion-honesty-erase-confirmations-and-local-shunning.md) (TOOT-102) proposes how to say that on screen, and three things around it. Nothing implements them yet.

- **Erase confirmation.** A volunteer may let their client tell the archive that it erased its copy. This is off by default. It is a signed statement, not proof.
  Its key would be the one private key kept inside the data directory.
- **Reverse audit.** The collector checks whether the address that sent a confirmation still offers the dataset. This can cast doubt on a confirmation and can never prove one. A copy that nobody offers cannot be found.
- **Shun.** A person tells their own client to exchange no datasets with one address for 30 days. The index swarm and the DHT are left alone. Nothing shuns automatically and no list is shared.

None of them changes when a deleted dataset is erased. A shunned address does not count as a holder for that client, so an eviction gets harder there and never easier. The two also cannot copy datasets from each other, which can hold up a rescue in a small feed. One rule above would change: a seeding client answers the first block request of every incoming peer, except a shunned address.

## Post-quantum signatures (not built)

This section is the TOOT-159 design. The maintainer approved it on 2026-12-31, with option B for [junk in a DHT slot](#if-ed25519-can-be-forged). It is settled once the pull request is merged. No code implements it yet: the code and the sections above still use Ed25519 alone. The first release waits for it.

On 2026-12-30 NIST [deprecated Ed25519](https://csrc.nist.gov/News/2026/accelerating-cryptographic-algorithm-transition). Signing with it is disallowed after 2027-12-31, except as [one component of a dual signature](https://csrc.nist.gov/projects/crypto-transitions/timelines) with at least one other component that is approved. Both pages were read on 2026-12-31. NIST says it will update the schedule.

**In short.** Every feed, operator and trustee key becomes a **composite key**: one ML-DSA-65 key and one Ed25519 key. A signature counts only when both halves verify. The formats name a key by a hash that is as long as today's public key, so the root statement, the feed address and every threshold stay as they are. The large parts, public keys and signatures, travel in the index, in the index-swarm messages and in extra DHT items. Ed25519 alone is left in one place, the BEP 44 envelope, where it only finds things. NIST's exception does not cover that use, and BEP 44 allows nothing else.

Nothing about thresholds, waits, vetoes, freezes, forks or erasing changes. Only what a key and a signature are, with one exception that the maintainer decided: which DHT slots count as answered when a wait ends.

### Post-quantum: the eleven answers

| Question | Decided | Not chosen, and why |
| --- | --- | --- |
| 1. Algorithm | ML-DSA-65 for all three roles | [Compared below](#which-algorithm) |
| 2. Both signatures, or ML-DSA alone | Both must verify. A forger has to break both. Ed25519 adds 64 bytes to 3,309 | ML-DSA alone saves 2% and leaves everything on one young algorithm. Ed25519 alone is disallowed for new signatures after 2027 |
| 3. What is signed in the log | One signature for each **run**: a row of entries in one segment by the same signers. One publish signs its adds once. An operator entry is a run of its own | Every entry: 566 MB at 100,000 entries, above the 512 MiB index limit. Only the head: [loses who signed what](#runs-one-signature-for-many-entries) |
| 4. How statements travel | The DHT item lists up to 40 **carrier items**, which hold the file in pieces. All signers of a statement share them. The swarm message carries the whole file | A small torrent for each statement: it needs a seeder online, so a trustee could not hand a file to someone who puts it once |
| 5. If Ed25519 can be forged | DHT items can be blocked. No entry, statement or index version can be forged. [Each effect](#if-ed25519-can-be-forged) | |
| 6. Feed key hint | A **locator key** of its own, used only for BEP 44. The address stays 120 characters | Using the key's Ed25519 half: [RFC 10073](https://www.rfc-editor.org/rfc/rfc10073.html) section 9.3 forbids using a component key alone as well |
| 7. Naming the algorithm | The version number of the signer's public key file. No field to negotiate. [The next change](#the-next-algorithm-change) needs no fork | A field in each signature line: a second place that could disagree with the key |
| 8. Private key files | Three seeds and the key name in one file. `keys new` prints the name and writes a public key file | One seed for all three: shorter, but it ties the locator to the keys that carry authority |
| 9. Stock tools | OpenSSL 3.5 or later checks a signature by hand. [Where that exists](#checking-a-signature-with-stock-tools). Fetching the data needs no signature check | |
| 10. Other signatures and SHA-1 | [Each one below](#other-signatures-and-older-hashes) | |
| 11. Version | Version 1 changes in place | Version 2 beside it: every reader would then carry a version no release ever wrote |

**Why version 1 can change.** Nothing has been released. Point J of [Decisions and answers](#decisions-and-answers) allowed this once, and this is the second and last time: after the first release, a changed format gets a new version. Any test feed made before the change must be created again with a new address. Readers reject its files, because the field names and the signature lengths differ.

### Which algorithm

A freeze is the case to look at: it needs three signatures for five trustees, and it must travel through items of at most 1,000 bytes.

| | Public key | Signature | One signature line | Carrier items for a freeze by three trustees | Index, 100,000 entries in runs of 100 |
| --- | ---: | ---: | ---: | ---: | ---: |
| Ed25519 today | 32 B | 64 B | 167 B | 0 | 36.7 MB (each entry signed) |
| ML-DSA-44 and Ed25519 | 1,344 B | 2,484 B | 4,039 B | 13 | 24.0 MB |
| **ML-DSA-65 and Ed25519** | **1,984 B** | **3,373 B** | **5,461 B** | **17** | **25.5 MB** |
| ML-DSA-87 and Ed25519 | 2,624 B | 4,691 B | 7,570 B | 24 | 27.6 MB |
| SLH-DSA-SHA2-128s and Ed25519 | 64 B | 7,920 B | 12,736 B | 39 | operator and trustee keys only |
| SLH-DSA-SHA2-192s and Ed25519 | 80 B | 16,288 B | 26,125 B | 80, more than one item can list | operator and trustee keys only |

- **ML-DSA-65** is what NIST recommends as the default. RFC 10073 defines it together with Ed25519, so Trumpet does not have to invent how the two are joined. The larger size costs little, because a run needs one signature.
- **ML-DSA-44** is approved too and saves four carrier items of 17. A feed's root keys are meant to last for decades, so the margin is worth more.
- **ML-DSA-87** has no combination with Ed25519 in RFC 10073. The RFC joins it with P-384, among others, and P-384 is itself deprecated from 2029.
- **SLH-DSA** rests only on hash functions, which makes it the most cautious choice for keys that sign rarely. Go's standard library does not have it, so it needs a new dependency. It would also give the client a second algorithm to check and make a freeze two to five times as large to send. A later release can add the 128s variant one key at a time, as [the next algorithm change](#the-next-algorithm-change) explains, if its statements still fit the limits below. The 192s variant does not fit them.

**Go.** `crypto/mldsa` is in the standard library from Go 1.27. [Decision 0014](docs/decisions/0014-go-1-27-for-crypto-mldsa.md) sets that floor. A small program that uses the package was built with cgo off for all eight targets.

**Speed.** Go 1.27.0 on an Apple M3 Pro, one short run: checking takes 0.042 ms for Ed25519 and 0.099 ms for ML-DSA-65, so 0.14 ms for a composite signature. An index of 100,000 entries in runs of 100 needs 1,000 checks instead of 100,000. ARMv7 was not measured.

### Composite keys and signatures

The algorithm is `id-MLDSA65-Ed25519-SHA512` from RFC 10073, with an empty application context. For a message `M`:

```text
M'        = "CompositeAlgorithmSignatures2025" || "COMPSIG-MLDSA65-Ed25519-SHA512" || 0x00 || SHA-512(M)
signature = ML-DSA-65.Sign(M', context = "COMPSIG-MLDSA65-Ed25519-SHA512") || Ed25519.Sign(M')
```

| Value | Bytes | In base32 |
| --- | ---: | ---: |
| Composite public key: ML-DSA-65 (1,952), then Ed25519 (32) | 1,984 | 3,175 characters |
| Composite signature: ML-DSA-65 (3,309), then Ed25519 (64) | 3,373 | 5,397 characters |

- **Both halves or nothing.** A signature with one good half is an invalid signature. Nothing reports or uses the halves separately.
- `M` is always a text that starts with its own `trumpet-` line, so a signature on one kind of file never fits another.
- Trumpet signs with the deterministic form of ML-DSA. Someone who signs the same file twice then gets the same bytes, and copies merge without two lines by one key. A reader does not depend on this: a second valid signature by the same key counts once, and the client keeps the one it has.

**The public key file** follows the common encoding, with one more line:

```text
trumpet-public-key 1
locator=<52 characters> mldsa65-ed25519-sha256=<52 characters>
public <3175 characters>
```

- `locator` is the raw public key of the locator key. `mldsa65-ed25519-sha256` is SHA-256 of the 1,984 raw bytes in the `public` line.
- The **key name** is SHA-256 over the first two lines, both LFs included, written in base32. That is the same rule as for a Statement ID. It pins all three public keys.
- A file is 3,341 bytes. A reader checks every length, the hash in the second line and the name it was looking for.

**When two keys are the same.** One composite key with two locators has two names, so different names do not prove different keys. Inside one key file, the locator must differ from the Ed25519 half, and in a private key file all three seeds must differ. Every reader refuses a file that breaks this, because the locator would then be the reuse that RFC 10073 forbids. Wherever a rule asks for different keys, none of the three public keys in one key file may appear in the other: the ML-DSA-65 key, the Ed25519 key and the locator. This covers the trustees of a root, the operator against the trustees, the signers counted for a threshold, and every rule that a new key must be one the key history has never named. A root that breaks it makes the index invalid, and `keys root` refuses to write one. A statement that breaks it has no effect. A new client compares the root's keys as soon as it has the key item.

**Where a key name stands.** Every place that holds a public key today holds a key name: `trustee`, `operator`, `feed-key` and `replaces` in root and key statements, the signer in every signature line, and `operator` in the head handoff. Both are 52 characters, so no line but a signature line changes length. A signature line is now:

```text
signature <52-character key name> <5397-character composite signature>
```

All the rules for signature lines stay. A line whose key file the reader does not have cannot be checked, so it does not count.

**From a name to a locator.** An item file and a swarm message hold the locator, and everything else holds the key name. A name cannot be turned into a locator, so code that asks whether an item belongs to a key looks it up in that key's public key file: `publish` through its feed key file, a follower through `keys/` in the index. `publish-state` keeps the key name, and beside it the locator, so that a saved record can still be matched when the cache or the DHT is gone.

**The locator key** is a plain Ed25519 key that signs BEP 44 items and nothing else. Each composite key has one. Its signature shows which slot an item belongs to. It never authorizes anything. It is still a new signature by Ed25519 alone, and no exception we found in the NIST pages covers it after 2027. BEP 44 leaves no choice. So the honest claim is: everything that carries authority meets the rule, and the DHT envelope does not.

**The private key file** holds three independent random seeds:

```text
trumpet-private-key 1
locator-seed=<52 characters>
ed25519-seed=<52 characters>
ml-dsa-65-seed=<52 characters>
key=<key name>
```

The reader derives the public keys and rejects the file if the name does not match. The other rules in [Private key files](#private-key-files) stay: mode 0600, no passphrase, never overwritten.

**Commands.** `keys new --out <private key file> --public <public key file>` writes both files, refuses if either exists, and prints the key name. Both flags are required, so the command writes only to files the user named. A flag that introduces a key takes a public key file: `--trustee`, `--operator` and `--feed-key` of `keys root`, and `--new` of `keys statement`. A flag that points at a key the feed already has takes the 52-character key name: `--replace` of `keys statement trustee`, `--feed-key` and `--operator` of `keys statement freeze`, and `--feed-key` of `keys show`. `keys show` prints the name of a key file. People compare names, 52 characters as before, and send the files.

A signature line holds only its signer's name, so checking one offline needs that signer's key file. `keys show`, `keys sign`, `keys item` and `keys entry cosign` take `--keys <folder>`, a folder of public key files such as the `keys/` folder of an index. Files whose name does not match their content are refused. A signature whose key file is missing is shown as "not checked", never as valid, and does not count. `keys item` leaves out every line that is wrong or cannot be checked and names it. It refuses only when the item's own signer has no valid line.

### Key statements and public keys in the index

- **Key files.** The index torrent gets a folder `keys/` with one file `keys/<key name>.txt` for each key that the root or a key statement names. In a version block the new key files come after `root.txt` and `policy.txt` and before the new key statements, sorted by name.
- **Where `publish` gets them.** `publish --keys <folder>` names a folder of public key files. The first publish and `publish --fork` need the files of the operator and every trustee there, and refuse to start without them, because neither the root nor sequence 1 carries them. The feed key's file comes with sequence 1. Later keys come with the statements that name them. `publish` makes the key item from the same files.
- **Verifying.** An index that lacks the file of a key named by its root or by a key statement is invalid, and so is one whose key file does not hash to its name. A key file that nothing names is reported and ignored.
- **A statement file outside the index** may end with one public key file, straight after its signature lines. A statement that names a new key always carries that key's file, so one file is enough to pass around, sign and put in the DHT. `publish` splits it: the statement goes to `key-statements/`, the key to `keys/`. The Statement ID and the signatures do not cover the key file. They cover its name, which pins it.
- **A line whose signer's key file is unknown** cannot be checked and does not count. The other lines count as usual, so an extra unknown line never spoils a statement that has enough valid ones. If no line can be checked, the client treats the statement as an item that did not verify and asks again at the next check.

| File, with a 20-digit sequence | Body | File in the index (signatures: bytes) |
| --- | ---: | --- |
| `trumpet-root 1`, class `open` | 453 B | none: 453 B |
| `trumpet-root 1`, 32-character class | 481 B | none: 481 B |
| `trumpet-root 2`, fork, nine trustees, 32-character class | 909 B, 967 B with `tail` | none: 909 B or 967 B |
| `new-feed-key` | 309 B | 1: 5,770 B |
| `freeze`, both keys | 438 B | 3: 16,821 B; 5: 27,743 B |
| `veto` | 180 B | 1: 5,641 B |
| `new-operator-key` | 334 B | 3: 16,717 B; 4: 22,178 B; 8: 44,022 B |
| `new-trustee` | 390 B | 3: 16,773 B; 4: 22,234 B; 8: 44,078 B |
| Public key file | | 3,341 B |

`includes` adds what it adds today: 62 bytes for one side statement and 53 for each further one.

### Runs: one signature for many entries

A **run** is one or more entries in a row in one segment, followed by the signature lines for all of them:

```text
trumpet-segment 1
trumpet-entry 1
previous=... kind=add ...
trumpet-entry 1
previous=... kind=add ...
signature <key name> <signature>
```

Today's format is a run of one entry. The signers do not sign the entries themselves. They sign the **run message**, 131 bytes that the reader works out and that no file holds:

```text
trumpet-run 1
after=<hash of the entry before the run> last=<hash of the run's last entry>
```

`after` is the root Statement ID when the run starts the log. The hash chain ties every entry between the two into the message. Naming both ends matters: with `last` alone, a thief could place an entry of their own in front of an operator's entry and claim that the operator had signed both.

- **Signers.** Every entry of a run has the run's signers. Whether they may make an entry of that kind at that place is decided for each entry, as today. If no signature is valid, all entries of the run are ignored and the chain goes on.
- **Limits.** A run has 1 to 10,000 entries and at most ten signature lines, and does not cross a segment. A segment that ends without signature lines is malformed.
- **Who makes which.** `publish` signs once for each segment of adds. An operator entry is always a run of its own, because operators and trustees sign offline and must see exactly what they sign. An emergency erase must be a run of one. In a longer run, a delete is an ordinary delete however many trustees signed.
- **Append-only.** The test compares runs: the same entries, grouped the same way, with the same signature lines.
- **Entry hashes, positions and anchors do not change.** Neither do voids, retires, deletes and catalogs.

**A cutoff or anchor inside a run.** Entries up to it count and later ones do not, as today. The signature can only be checked with the whole run, so the rest of the run has to stay available:

- *After a freeze of the feed key*, the archive keeps the rest of that run in the log. Those entries are ignored, as they already are when only the operator key is frozen. It drops the runs after it and goes on from there. The new feed key's `after` still equals `feed-after`.
- *In a fork*, the segment is cut at the cutoff and keeps the run's signature lines. The entries that were cut off go into `adopted/tail`, in the form of a segment without signature lines. The verifier uses them for one thing: to find the `last` hash of that run. They are not part of the fork's log. The fork's root statement then has one more field after `cutoff`: `tail=<hash of the run's last entry>`. So the fork's address pins the tail, and every client reads the same log. With the field, `adopted/tail` must be there and must chain from the cutoff to that hash, or the index is invalid. Without the field, a tail file is not read. `keys root --fork-of` adds the field whenever the run goes on after the cutoff, and `publish --fork` refuses a root that lacks it then. In the version block the order is `adopted/root.txt`, `adopted/keys/`, `adopted/key-statements/`, `adopted/tail`, and then the same inwards for an older fork, which keeps its own tail.

An honest publish and a thief's publish are never in the same run, because a run is one act of signing. So a cutoff inside a run is rare.

**Index size.** An entry without its signature is about 200 bytes, measured on the TOOT-78 fixture. Key files and key statements come on top, 30 kB to 100 kB for most feeds, and padding as today.

| Entries | Today: Ed25519 on each | Composite on each | **Runs of 10** | **Runs of 100** | **Runs of 1,000** | Head only |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1,000 | 0.37 MB | 5.7 MB | 0.75 MB | 0.25 MB | 0.21 MB | 0.21 MB |
| 10,000 | 3.7 MB | 56.6 MB | 7.5 MB | 2.5 MB | 2.1 MB | 2.0 MB |
| 100,000 | 36.7 MB | 566 MB | 74.6 MB | 25.5 MB | 20.5 MB | 20.0 MB |
| 1,000,000 | 367 MB | 5,661 MB | **746 MB** | 255 MB | 205 MB | 200 MB |

A publish makes at least two runs, one for its data and one for its catalogs, so an archive that publishes 20 datasets a day is near the "runs of 10" column. Its index is about twice as large as today. One that publishes 200 at a time gets a smaller index than today.

**The 512 MiB index limit** stays, but it is no longer above every index of 1,000,000 entries. Runs of 10 reach it at about 720,000 entries, which is more than 90 years of 20 datasets a day. Runs of 1 reach it at about 95,000 entries: an archive that publishes one dataset every hour, with its catalog, gets there in five to six years. So `publish` warns when the index passes half the limit, says how many entries each run holds on average, and refuses to write an index above the limit, because followers would reject it. The way out is to publish larger batches. Raising the limit is possible in a later release, but not free: checking 1,000,000 entries already took 5.25 GiB of memory in the TOOT-78 measurements.

**What signing only the head would lose.** The feed key makes the head, so one signature by an online key would stand for everything below it. A delete by a thief who holds only the feed key would look like the operator's. A freeze could not tell which entries the frozen key made. An emergency erase would have no place for its co-signatures. Each of these would need signatures on some entries again, which is what a run is.

### DHT items with carriers

A DHT item holds at most 1,000 bytes, and a composite signature alone is 3,373. So an item that needs a signature becomes a pointer:

- The **carried file** is a text file: a key statement with all its valid signature lines, followed by the key file of the key it names, if it names one; or the index-version statement below; or, for the [key item](#bootstrap-and-feed-checks), public key files only.
- It is cut into pieces of 996 bytes; the last may be shorter. Each piece is a bencoded byte string, put as a BEP 44 **immutable** item: a **carrier item**. Its target is SHA-1 of that value.
- The mutable item's `v` lists the targets in order: `d1:cl20:<target>20:<target>...ee`. A record also keeps its BEP 46 field: `d1:cl...e2:ih20:<info hash>e`. A generic BEP 46 tool still finds `ih`.
- A file has at most 40 carriers, so at most 39,840 bytes. That holds every statement with the signatures of a majority of up to nine trustees, and of four fifths of up to seven, `includes` counted.

A client skips the carriers only when it already holds the complete, checked file for exactly that list. Otherwise it fetches the ones it lacks. It joins them, checks the result as text, and then checks the composite signature. The key item has no signature: there each key file must hash to its name in the root. Until that succeeds the item means nothing.

For a wait, the reason for a failure matters. A carrier lookup that times out is "no answer", like any other lookup. A slot is **unusable** when its item has a good BEP 44 signature and every lookup has finished, but no valid statement comes out: a carrier was not found, or the file does not verify. [Unusable slots](#if-ed25519-can-be-forged) has the rule for them. It matters without any attack, too: the signers of a freeze share its carriers, so one carrier that lapsed makes all their slots unusable at once.

A client limits what one slot can make it fetch. In a statement slot, every fetch of a list starts a pause, whether the list was complete or not: 1 check, then 2, 4 and so on, up to a day. The pause starts over when the list has been complete and unchanged for a day. A new list waits for the end of the pause, and until it is fetched the slot is unusable. So a hostile signer costs a follower at most about 240 carrier lookups in a day for each slot, however often the list changes. The price is that a real statement can be up to a day late in a slot that changes often. The other signers' slots and the swarm are not affected. The record's slot has no pause for a new list, because an archive may publish many times a day; there only a list with a missing carrier waits. A thief of the feed's locator key can therefore cost 40 lookups a check.

Whoever puts the item puts its carriers too, on the same hourly schedule and under the same load rule. Neither needs a private key. An immutable item needs no signature because its target is its hash. Every carrier lookup and put has the 60-second limit of the other DHT calls. A re-put round starts with the item whose last attempt is the longest ago, and a timeout is an attempt. So an item that keeps timing out goes to the back and does not starve the rest.

**Every signer puts the whole statement.** `keys item` keeps the valid signature lines, sorts them by key name, and writes the same file for every signer. Equal pieces have equal targets, so the signers' items point at the same carriers, which are put once. This also means that a statement is not lost from the DHT when one of its signers signs a newer one of the same kind: the other signers' slots still hold all of it. An item made before all signatures were there works too. The client joins the lines it finds, and the signer makes a new item when the file is complete.

A file that would need more than 40 carriers carries as many lines as fit, six or seven. That happens to an immediate replacement in a feed with eight or nine trustees, and it can happen to any statement with seven or more signatures. The count of carriers decides, not the count of signers: a freeze of both keys with seven signatures still fits, in 39. The lines are the item's own signer first, then the signers that follow it by key name, starting again at the first after the last. Every line is then in at least six items, and the client joins them. The swarm messages carry the same files, so such a statement can need two or more messages. Six lines are always at least a majority. A statement so long that its body, its key file and the signer's own line need more than 40 carriers, which only large unknown fields can cause, gets no item: `keys item` refuses and says that it can travel in the index only.

| Item | Slot | Carried file | Carriers | `v` | Swarm message |
| --- | --- | ---: | ---: | ---: | ---: |
| Record | Feed key's locator; record salt | 5,618 B | 6 | 172 B | 5,998 B |
| `new-feed-key` | Operator's locator; `0x01` | 9,111 B | 10 | 237 B | 9,560 B |
| `new-trustee`, 3 signatures; 4 | Each signer's locator; `0x02` | 20,114 B; 25,575 B | 21; 26 | 490 B; 605 B | 20,817 B; 26,393 B |
| `new-operator-key`, 3 signatures; 4 | Each signer's locator; `0x03` | 20,058 B; 25,519 B | 21; 26 | 490 B; 605 B | 20,761 B; 26,337 B |
| `freeze` of both keys, 3 signatures; 5 | Each signer's locator; `0x04` | 16,821 B; 27,743 B | 17; 28 | 398 B; 651 B | 17,432 B; 28,607 B |
| `veto` | Operator's locator; `0x05` | 5,641 B | 6 | 145 B | 5,998 B |
| Root item | Hint; root salt | none | 0 | 457 B, at most 1,000 B | not sent |
| Key item, five trustees; nine | Hint; key salt | 20,046 B; 33,410 B | 21; 34 | 490 B; 789 B | not sent |

Sizes are the largest without `includes` or unknown fields. The root item is for the class `open`.

**The index-version statement.** The record alone would be an Ed25519 signature that tells clients what to download. So the feed key also signs:

```text
trumpet-index-version 1
feed=<root Statement ID> version=<number> index=<40 hexadecimal characters>
signature <feed key name> <signature>
```

- `version` follows the rule the record's sequence has today: it starts at 1 for each feed key and goes up by one with each new index. The record's BEP 44 sequence must equal it, and `ih` must equal `index`.
- A follower downloads an index only after this statement verifies under the current feed key. It orders records by `version`. The BEP 44 sequence is never used for that, so a forged one cannot make a follower ignore later records.
- The rules in [What a client accepts](#what-a-client-accepts) for lower, equal and higher sequences now apply to `version`.

**The key item.** The root names keys by hash, and a new client needs the keys themselves to find and check key statements. The key item is a second item beside the root item: under the hint, salt `"trumpet-keys-v1\x00" || root` (48 bytes), transport sequence 1. Its carried file is the public key files one after another, the operator's first and then the trustees' in root order. Each must hash to its name in the root. That is 20,046 bytes for five trustees and 33,410 for nine. The archive and followers put it again with the root item. The archive keeps it as `key.item` beside `root.item` in its work directory, and `publish --repair-root-item` restores both with the old hint key. The [known limit](#bootstrap-from-a-feed-address) of a stale hint applies to both: an old address works while both items remain in the DHT.

**The ready-to-put item file** gets one line for each carrier after its two lines, in list order. `key` is the locator public key, and `carrier` holds the bencoded value in base32:

```text
trumpet-dht-item 1
target=... key=... salt=... sequence=... value=... signature=...
carrier <base32>
```

`keys item` writes it and signs with the locator key from the same private key file. A putter checks each carrier against its target in `value`. The largest file, with 40 carriers, has about 66,200 bytes, so the reader's limit rises from 64 KiB to 128 KiB. The hand-over stays as it is: one file, and any machine can put it.

**Swarm messages.** `tr_dht_record` and `tr_key_statement` keep their names and their rules. The payload is the signed item with one more key, `1:b`, that holds the carried file. The receiver cuts it, compares the targets with `v`, and then checks it like an item from the DHT. The limit rises from 1,280 to **41,000 bytes**: a file of 40 carriers makes a message of at most 40,980. A whole statement fits in one message, except the ones with more signatures than fit, above.

### Bootstrap and feed checks

**A new client** gets the root's keys first, so it checks every signature from then on:

1. Fetch the root item under the hint. It must hash to the address.
2. Fetch the key item under the hint, with its carriers. It holds the public key files of the operator and every trustee, and each must hash to its name in the root. If one is missing, wait and try again, as for the root item.
3. Ask the statement slots of those keys and check the composite signatures. A statement that names a new key brings that key's file. The client goes on to the new key's slots only when the statement has enough valid signatures for its level, by keys it already accepted for that role: the operator for `new-feed-key`, a majority or four fifths of the trustees for the others. So one trustee cannot lead it anywhere. It asks the keys named last first, as [How statements travel](#how-statements-travel) says. After a succession, it finds the current feed key in the new operator's slot.
4. Fetch the record of the feed key named last and check the index-version statement with that key, before any download.
5. Fetch the index. Verify it from the root with the key files inside it, together with the statements from step 3, and require its key history to name that same feed key as current. Only now does the feed count as found.

Step 5 stays the final word, because the DHT can hold back a statement: a real operator key that was replaced since could still name a false feed key. An index that fails is not downloaded again, as today.

**A follower** checks each composite signature before it does anything else, with the key files of the index it holds.

**A freeze is as fast as before.** A freeze by three trustees is three mutable items and 17 carriers that they share. A follower finds it at its next check and passes it to its peers at once, in one message. It needs no BitTorrent download.

| For five trustees | Today | With carriers |
| --- | ---: | ---: |
| Lookups in a check that finds nothing new | 18 | 18 |
| More when the record is new, and no peer sent it | 0 | 6 |
| More for a new freeze by three trustees | 0 | 17 |
| Lookups for a first bootstrap, one feed key statement | 19 | 57 |
| Puts in an hour with no freeze | 3 | 41 |
| More puts in an hour for that freeze | 3 | 20 |

Lookups for carriers can run at the same time, and so can puts.

A `new-trustee` by three trustees adds 24 puts an hour. Old freezes do not add up: a slot holds one item, the newest of its signer, and an item that was replaced is [not put again](#republishing). A freeze is put for as long as it is in the slot of at least one of its signers. With five trustees in force that is at most three different freezes, 56 puts, however many were signed; slots of replaced trustees can add more. At the seven or eight seconds a put took in [decision 0005](docs/decisions/0005-anacrolix-dht-for-the-dht-including-bep-44.md), 97 puts take about 12 minutes one after another. BEP 44's rule to skip an item with enough copies lowers it for a feed with many followers.

### If Ed25519 can be forged

Suppose someone can sign for any Ed25519 key, but not for ML-DSA-65. The left column is what they can write.

| Target | Block | Misdirect | Roll back | How a client notices |
| --- | --- | --- | --- | --- |
| **DHT record** | Yes, in the DHT. With a very high sequence, storage nodes refuse the real record from then on. Followers still get new versions through the index swarm | A follower: no, nothing is downloaded without a valid index-version statement. A new client: no, it has the keys to check that statement | A follower: no. A new client: only if the real record has lapsed or the attacker also controls the storage nodes around it, because the sequence must equal `version` | The sequence differs from `version`, or the composite signature is missing or wrong. The client warns that the feed key's locator was misused |
| **Root item** | Yes: a new client cannot start from this address | No, the root must hash to the address | No, there is one root | The hash differs, or the sequence is not 1. "Possible attack", as today |
| **Key item** | Yes, the same | No, each key file must hash to its name in the root | No | The same |
| **Key-statement items** | Yes, one signer's slot at a time. Each signer has a slot, and the swarm and the index are two other routes | No, a new key is followed only with enough composite signatures | Yes, for a new client: see below. Nobody who holds the newer statement is affected | The file does not verify, or a peer sends a newer statement. A new client that meets only the attacker notices nothing |
| **Peer messages** | No, peers send to each other directly | No, the composite signature is checked before anything else | No, `version` decides | A message that fails counts as wrongly signed, and the peer is ignored under the existing limits |

**A new client can be shown the past.** After a feed key was replaced, an attacker can put the old `new-feed-key` statement back into the operator's slot, together with the old key's last record and index. All of it is real, so every composite signature is good, and the client settles on the feed as it was then. It would fetch datasets that were deleted since. Nothing in a feed proves what is current without a clock or a word from someone else. So once Ed25519 is broken, a new volunteer should start from a current index obtained out of band, or compare the index info hash with a follower. An index obtained out of band, checked from the address, is also the way out for a new client that is blocked.

If instead **ML-DSA-65 is broken** and Ed25519 is not, nothing can be forged and the DHT works normally. If both are broken, a feed's only protection is the history its followers already hold.

**Unusable slots.** Today, an item with a good BEP 44 signature but no valid content counts as "not found" [when a wait ends](#how-the-key-set-is-worked-out), so that one stolen trustee key cannot stop every erasure. But someone who can forge Ed25519 could fill the slots with junk and hide a freeze or a veto from a client that hears nothing from peers. The maintainer chose option B on 2026-12-31. The rule for a wait is now:

- **`veto` slots.** An unusable `veto` slot that could stop this wait is "no answer", so the wait goes on.
- **`freeze` slots.** They are "no answer" when a majority of one trustee set has unusable ones, whatever makes each of them unusable. Fewer than that count as "not found". They cannot hide a freeze, because the slot of each of its signers holds all of it. (Signers who have since signed a newer freeze are the limit that [What can still be hidden](#how-statements-travel) already names.)
- **An older statement that comes back.** Someone who can forge Ed25519 can put a signer's old statement back at a higher sequence, to cover a newer one. So a slot is unusable for a wait when it shows a statement it showed before, at a higher sequence and without a valid signature line that is new in this slot. A file that gained a signature is therefore fine. `keys item` changes with this: for a file it already made an item for, it writes the same bytes again instead of taking a new sequence. If `--out` already holds exactly those bytes, it says so and succeeds; it still refuses to overwrite anything else.
- **What a slot shows still counts.** The rule decides only whether the slot has answered. A real statement found in it is used as always, so an honest signer who lost the old item can delay a wait, until that signer's next statement of the kind, but loses no freeze or veto.

Nobody gains power by this. A thief who holds an operator key that can veto could sign a veto, and a majority of trustees could sign a freeze. All it can do is keep a wait open, which erases nothing.

| Not chosen | Why |
| --- | --- |
| A. Keep today's rule | After an Ed25519 break, a hidden freeze could lead to an erasure and a hidden veto to a false succession |
| B2. B, and a composite signature over each item's sequence and Statement ID | Closes the gap below, but adds about six carriers for each signer that cannot be shared: 35 instead of 17 for a freeze by three trustees |
| C. Every unusable slot is "no answer" | One stolen trustee key could stop every erasure for good |

**One gap stays.** A client that never saw the slot before cannot tell that an older real statement was put over a newer one. That takes a broken Ed25519, a signer with an earlier statement of the same kind, and a client that no peer reaches. For a freeze it takes this in the slots of a majority.

### Checking a signature with stock tools

Getting the data back needs no signature check and no Trumpet. That does not change: datasets, manifests and [the recovery guide](docs/recovery-without-trumpet.md) stay as they are, and `scripts/recover.sh` skips signature lines.

A signature can be checked by hand with OpenSSL 3.5 or later, SHA-256 and a base32 decoder. [The script beside the vectors](docs/vectors/TOOT-159/check-signature.sh) does it for one signature of a statement. It was run on macOS with OpenSSL 3.6.4 and 4.1.1, where it accepted the statements in the worked example and refused a changed one.

| Target | Tool | State on 2026-12-31 |
| --- | --- | --- |
| Linux: Debian 13 | `openssl` 3.5.10 | New enough. Not run there |
| Linux: Ubuntu 26.04 | `openssl` 3.5.5 | New enough. Not run there |
| Linux: older releases | `openssl` before 3.5 | No ML-DSA. Install a newer OpenSSL |
| FreeBSD 15.0 | `openssl` 3.5.4 in the base system | New enough. Not run there |
| macOS | The system's `openssl` is LibreSSL | Tested with LibreSSL 3.3.6: it cannot read the key. OpenSSL from Homebrew works |
| Windows | None built in that we could confirm | Install OpenSSL. .NET 10 has an `MLDsa` class, not tried |

Linux on arm64 and ARMv7 gets the same packages as amd64. `ssh-keygen` has a composite of its own, ML-DSA-44 with Ed25519, which is another algorithm and cannot check these.

Where no tool is available, the guide will say: "You can still restore every file. You cannot check by hand that the feed's keys signed this index. Compare the index info hash with someone you trust, or check it with `trumpet rebuild --from`." It will also say that checking only the Ed25519 half proves nothing.

### The next algorithm change

The version line of a file still fixes everything in it, and a reader still rejects a version it does not know. What is new is that the algorithm belongs to the key, not to the statement:

1. A new release adds `trumpet-public-key 2`, with its own fields and algorithm, beside version 1. A key name covers the version line, so nobody can present a key under another algorithm.
2. Followers upgrade. The archive waits until enough of them have.
3. The archive and the trustees replace their keys one at a time, with the statements that exist: `new-feed-key`, `new-operator-key`, `new-trustee`. A statement names the new key by its 52 characters and does not care which version the key file has. The length of a signature line follows from the signer's key file.
4. The feed keeps its address, its log and its trustees. No fork is needed.

A client that is too old finds a key file it cannot read. It keeps its last verified state, keeps seeding, and says that a newer release is needed. It never skips the unknown key.

Three things cannot change this way. An algorithm whose statements need more than 40 carriers or 41,000 bytes in a message also needs a new transport format, and followers must have that before the first key changes. SLH-DSA-SHA2-192s is an example: a freeze by three trustees takes 78,813 bytes. And the root's own keys stay named in the root for good, so a new client keeps trusting the old algorithm for the first steps of the history, unless the feed forks. Last, a new hash instead of SHA-256 changes names and IDs, so it needs new versions of all formats.

### Other signatures and older hashes

| Use | Decision | Why |
| --- | --- | --- |
| Release signature | Its own ticket: TOOT-76 | It protects the binary, not a feed. Ed25519 through `minisign`, `signify` or older `ssh-keygen` is disallowed for new signatures after 2027. Candidates that pass: OpenSSL 3.5 with ML-DSA, or OpenSSH 10.6 and later with `ssh-mldsa44-ed25519` |
| Confirmation key ([decision 0012](docs/decisions/0012-deletion-honesty-erase-confirmations-and-local-shunning.md)) | Its own ticket: TOOT-168 | Not built and not in the first release. The key has no authority, but a composite signature does not fit the note's 1,280-byte message and makes its 128 MB store several times larger |
| Family key and module key (decisions [0008](docs/decisions/0008-brass-family-one-repository-several-static-binaries.md) and [0009](docs/decisions/0009-trombone-workstreams-membership-and-task-lifecycle.md)) | The same ticket: TOOT-168 | Not built. Their byte formats are still open. TLS in Go 1.27 can use ML-DSA certificates |
| SHA-1 in BitTorrent v1 info hashes and pieces | Accepted | Rule 8 keeps datasets readable by stock clients. To replace data someone else published, an attacker needs a second preimage, and none is known for SHA-1. Someone who prepares a file for the archive can make two versions with the same piece hashes. `retrieve` and `rebuild` catch that, because the archive's manifest gives the SHA-256 of one of them. Whoever builds the whole dataset can also make two versions of the manifest, and nothing catches that. Only the archive or a thief with its feed key can do so, and either could list a false file openly. NIST deprecates SHA-1 for uses other than signatures through 2030 and disallows it after that, so look at BitTorrent v2 before then |
| SHA-1 in BEP 44 targets | Accepted | BEP 44 fixes it. A target is an address, and what is found there is checked by SHA-256 or a composite signature |
| Ed25519 on BEP 44 items | Accepted, although NIST's rule disallows it after 2027 | BEP 44 fixes it, and nothing relies on it. [What a forger can do](#if-ed25519-can-be-forged) |
| SHA-256 | Covered: stays | Approved, with no end date |

### Worked example for composite signatures

The complete files are in [`docs/vectors/TOOT-159/`](docs/vectors/TOOT-159/). A composite signature line is 5,461 characters, so the text below shortens them to `...`. ML-DSA was checked against the RFC 10073 test vector for this algorithm, and both halves of the statements with OpenSSL.

**All of this is public test material. Never use these keys for a feed.** The three seeds of a key are `SHA-256("trumpet TOOT-159 test vector: " + part + ": " + role)`, where `part` is `locator`, `ed25519` or `ml-dsa-65`. The policy is the one of TOOT-19.

| Role | Key name | Locator |
| --- | --- | --- |
| trustee 1 | `fbimya3jegnz4w26t3uelinpy3m6hz3cyjcng376jrqjz27waqiq` | `6ho35nh2sviheztn7ehi54m5yhwplkq4u6cn2kegj2kgwlsrsbvq` |
| trustee 2 | `qcwnocktbkauid7cer2ueobigsuh7lqd7des6mmphrcetwepqfoq` | `nadjstt2qjkkdd3oyqjaohdc6bxbopjpiwokud6h7zhvvqcutlca` |
| trustee 3 | `y5aqjzfd2ugd3qgahvlnpwiisimnrpygeg5mg33u4ulhjfcrhw6q` | `kovvia6pwkmqgu2dw7jxjkuqrduh6m3qjpbmwo37nlhmxhv6rfqq` |
| trustee 4 | `ns26umwcgalmnbxtm556ymjcn7sbvrnkdpaqrhldefhl7ewjtknq` | `6jfoapfri6b3exwgsi3deqdioe4f4tpqkyvduxfbzf5yvrmytukq` |
| trustee 5 | `sng4cjbidodc4b7vstwqas6yn4dqz7gaicbzxbwoi24ekjnuvbnq` | `5jj3flm5zutnrvyfxq4axcwneu2l5jksr7lhh7xlqaygpnyfzwqa` |
| operator 1 | `owukniv5fd6pdpbcbekln24znouo23zcdamyetiuclaohtnbyvdq` | `jgj6bnnvcsk2xz2smcjjkq3mlue2gytvluexu5h224jigc3jyjwq` |
| feed key 1 | `qfsnbfwznwtiy4d3mwdj7hxxp2ntipwgycjag2xzevyqoy4jlo5a` | `cwzgzz762zbrzroc3enekd54wkafkyvd6oams5yokzbmtrlykeuq` |

Private key file of feed key 1, 279 bytes:

```text
trumpet-private-key 1
locator-seed=f5dls52ig5noim6lgyqwzvb6qqwcqaqxkszfplykvo4aoiophkoq
ed25519-seed=hfmn2pulvd5ffqin2rbg4n65wpk5qq4l7pbjeqqbcsb57mctdbia
ml-dsa-65-seed=3djg5olxhlrtmjb4pgjzrm7iksrmahkl6qmarjvhuasjs4yzsk7q
key=qfsnbfwznwtiy4d3mwdj7hxxp2ntipwgycjag2xzevyqoy4jlo5a
```

Its public key file, 3,341 bytes. SHA-256 of the first two lines is the key name:

```text
trumpet-public-key 1
locator=cwzgzz762zbrzroc3enekd54wkafkyvd6oams5yokzbmtrlykeuq mldsa65-ed25519-sha256=2wanqy65jkvr5nhkhlipaizktesr55vzbvxcdjlmocsjgkzlf6nq
public ...
```

Root statement, 453 bytes. Its Statement ID is `4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq`:

```text
trumpet-root 1
trustee=fbimya3jegnz4w26t3uelinpy3m6hz3cyjcng376jrqjz27waqiq trustee=qcwnocktbkauid7cer2ueobigsuh7lqd7des6mmphrcetwepqfoq trustee=y5aqjzfd2ugd3qgahvlnpwiisimnrpygeg5mg33u4ulhjfcrhw6q trustee=ns26umwcgalmnbxtm556ymjcn7sbvrnkdpaqrhldefhl7ewjtknq trustee=sng4cjbidodc4b7vstwqas6yn4dqz7gaicbzxbwoi24ekjnuvbnq operator=owukniv5fd6pdpbcbekln24znouo23zcdamyetiuclaohtnbyvdq class=open policy=5uunn45zbowfbqokx4m3dztake73bcmads2lcxuctowpsxhnfqga
```

The address, with the locator of feed key 1 as the hint, has 120 characters: `trumpet1-w3xrfnbb4pbj1ctg8j779f90m8yeh4nc0sq3ndchkd65qchx4rahbckcwzzdcgrwrq1dj6j51yyb502ncahz7069ew75cgp9rnw52a8-e5895m0`

Sequence 1, 5,692 bytes, Statement ID `leaayzez7liqdu6logtkcss7p4jwtcmwkzsh363ithm2zch3lbmq`:

```text
trumpet-statement 1
feed=4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq sequence=1 previous=4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq kind=new-feed-key feed-key=qfsnbfwznwtiy4d3mwdj7hxxp2ntipwgycjag2xzevyqoy4jlo5a
signature owukniv5fd6pdpbcbekln24znouo23zcdamyetiuclaohtnbyvdq ...
```

`segments/000001`, 5,861 bytes: one run of two adds, signed once by feed key 1. The entry hashes are `tq5nojlaxpahjmxsmfsg6lmkhbfvw445cy7yb6ocyxjh3ksb57ca` and `wfxqbmmul4siwpm7nzn6u2v77boctxrisjarjxohl2tyttgqfjpa`.

```text
trumpet-segment 1
trumpet-entry 1
previous=4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq kind=add dataset=0000000000000000000000000000000000000001 name=demo-000001 size=1048576 collection=demo weight=1
trumpet-entry 1
previous=tq5nojlaxpahjmxsmfsg6lmkhbfvw445cy7yb6ocyxjh3ksb57ca kind=add dataset=0000000000000000000000000000000000000002 name=demo-000002 size=2097152 collection=demo weight=2
signature qfsnbfwznwtiy4d3mwdj7hxxp2ntipwgycjag2xzevyqoy4jlo5a ...
```

What feed key 1 signed, 131 bytes:

```text
trumpet-run 1
after=4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq last=wfxqbmmul4siwpm7nzn6u2v77boctxrisjarjxohl2tyttgqfjpa
```

`segments/000002`, 22,001 bytes: an emergency erase, a run of one with four signatures. The entry hash is `zz27fmek3vxh36x3fujeh2gjnxx27efn3mpbjk7n6u64ciji5zka`. All four sign the same run message, whose `after` is entry 2 and whose `last` is this entry.

```text
trumpet-segment 1
trumpet-entry 1
previous=wfxqbmmul4siwpm7nzn6u2v77boctxrisjarjxohl2tyttgqfjpa kind=delete dataset=0000000000000000000000000000000000000001
signature owukniv5fd6pdpbcbekln24znouo23zcdamyetiuclaohtnbyvdq ...
signature fbimya3jegnz4w26t3uelinpy3m6hz3cyjcng376jrqjz27waqiq ...
signature qcwnocktbkauid7cer2ueobigsuh7lqd7des6mmphrcetwepqfoq ...
signature y5aqjzfd2ugd3qgahvlnpwiisimnrpygeg5mg33u4ulhjfcrhw6q ...
```

The index torrent:

| Version | Files in order (offset, length) | Padding | Info hash |
| ---: | --- | --- | --- |
| 1 | `root.txt` (0, 453), `policy.txt` (453, 52), seven files in `keys/` (505 to 23,892; 3,341 each), `key-statements/1-leaa...lbmq.txt` (23,892, 5,692), `segments/000001` (29,584, 5,861) | `padding/1-1`, 13,707 bytes | `4b3a604e7d949406641c18e70177e24afe38a604` |
| 2 | `segments/000002` (49,152, 22,001) | `padding/2-1`, 10,767 bytes | `540393af174dec71f099c57b5f12632f107de69e` |

Five pieces, 81,920 bytes. The index-version statement for version 2 has 5,600 bytes:

```text
trumpet-index-version 1
feed=4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq version=2 index=540393af174dec71f099c57b5f12632f107de69e
signature qfsnbfwznwtiy4d3mwdj7hxxp2ntipwgycjag2xzevyqoy4jlo5a ...
```

| DHT item | Target | Sequence | Carriers | `v` | Swarm message |
| --- | --- | ---: | ---: | ---: | ---: |
| Record, `record.dht-item` | `384e90358a3841f811a11160378ce3b4993062cc` | 2 | 6 | 172 B | 5,962 B |
| Key item, `keys.dht-item` | `87033b58122142b0f3d457555b2face62090df3f` | 1 | 21 | 490 B | not sent |
| Root item, `root.dht-item` | `e06719c7dbcaba4d35db51471fc4884d440b29e8` | 1 | 0 | 457 B | not sent |
| Freeze by trustee 1, `freeze/trustee-1.dht-item` | `730bb68545e3454bcecf17086bc5c250cee9c867` | 1798675200 | 17 | 398 B | 17,274 B |

The record's `v`, in hexadecimal:

```text
64313a636c32303a01dc89f9ccacb05e412d3ba0daa831f649d8e19f32303a4ae36613555f49b0130ab7da63654f259649d36932303aefca08d1020e4ff9b8ef011db61e4d5dfdd182a432303a20d2b0b534b911ac002563b7c8946fc2239adc7532303abe6dba5e1f12cb3fd84eb48ee3a90306577c53ff32303a39d88a15226be7087274112a979d79eee600790965323a696832303a540393af174dec71f099c57b5f12632f107de69e65
```

**A freeze inside a run.** Trustees 1, 2 and 3 freeze feed key 1 after entry 1. The file has 16,672 bytes, and its Statement ID is `d2hfqkhpzcvc5s2xxvbydafjljmuwehqh5wuwv5fwtrb2zxzqloa`:

```text
trumpet-statement 1
feed=4d5ypvllewlsbm2qishhjpjaui6orevmazxdvnmrtngfxmr5eykq sequence=2 previous=leaayzez7liqdu6logtkcss7p4jwtcmwkzsh363ithm2zch3lbmq kind=freeze feed-key=qfsnbfwznwtiy4d3mwdj7hxxp2ntipwgycjag2xzevyqoy4jlo5a feed-after=tq5nojlaxpahjmxsmfsg6lmkhbfvw445cy7yb6ocyxjh3ksb57ca
signature fbimya3jegnz4w26t3uelinpy3m6hz3cyjcng376jrqjz27waqiq ...
signature qcwnocktbkauid7cer2ueobigsuh7lqd7des6mmphrcetwepqfoq ...
signature y5aqjzfd2ugd3qgahvlnpwiisimnrpygeg5mg33u4ulhjfcrhw6q ...
```

Entry 2 stops counting. It stays in the log, because the signature on entry 1 covers it.

### What this replaces, and what each ticket changes

When the tickets below are done, this section is worked into the ones it changes, and they lose their Ed25519 text.

| Section above | What changes |
| --- | --- |
| [Common statement encoding](#common-statement-encoding), [Root statement](#root-statement), [Key statement kinds](#key-statement-kinds) | Key names for public keys; the signature line |
| [Publishing statements in BEP 44](#publishing-statements-in-bep-44), [Item keys, salts and values](#item-keys-salts-and-values), [Offline ready-to-put items](#offline-ready-to-put-items) | Carriers, the key item, locator keys and all sizes |
| [Bootstrap from a feed address](#bootstrap-from-a-feed-address), [Lookup order](#lookup-order) | The key item, and composite signatures checked from the first statement on |
| [What a client accepts](#what-a-client-accepts), [Index-swarm record message](#index-swarm-record-message) | `version` instead of the sequence; the key `b`; 41,000 bytes |
| [Private key files](#private-key-files) | Three seeds and a name |
| [Entry encoding](#entry-encoding-one-signed-line-questions-1-2-and-11), [Segments](#segments-question-6), [The index torrent layout](#the-index-torrent-layout-question-7) | Runs, the run message and `keys/` |
| [Thresholds](#thresholds), [Freeze](#freeze), [Fork: what the archive publishes](#fork-what-the-archive-publishes) | A cutoff inside a run; `adopted/keys/`, `adopted/tail` and the `tail` field of `trumpet-root 2` |
| [Starting values](#starting-values) | The message limit; the index limit is no longer "above the measured 1M-entry index" for every feed |
| [Layout](#layout-question-3) of the data directory, [the archive's working directory](#publish-inputs-and-the-archives-working-directory-question-10) | A cached key item beside `root-item`; `key.item` beside `root.item`; items with their carriers; `publish --keys`; the locator in `publish-state` |

The tickets that go ahead on Ed25519 need these changes afterwards. TOOT-166 makes them, except where another ticket is named.

| Ticket | Formats and limits | Fixtures and vectors |
| --- | --- | --- |
| TOOT-69, statements | Items become pointers with carriers; `--put-item` puts the carriers too; message limit 1,280 to 41,000 bytes; every signer's item carries the whole statement; a stored statement can have a key file (TOOT-164) | The freeze and veto vectors, item and message tests, the size tests at 996 bytes |
| TOOT-70, freeze | Frozen keys are key names; a cutoff inside a run; a freeze slot has no answer while a carrier lookup has none, and slots with a file that cannot be used follow the rule for [unusable slots](#if-ed25519-can-be-forged) | The freeze vector; new cases for a cutoff inside a run, a carrier that times out and a carrier that does not exist |
| TOOT-71, succession | `waits` records a signer by key name, which has the same length; a new key needs its key file before its statement can take effect | The succession, veto and two-step vectors |
| TOOT-73, emergency erase | `keys entry cosign` signs the run message; only a run of one can be an emergency erase; ten signature lines take 54,610 bytes | Entry 9 of the index vector; a co-signed run of two stays an ordinary delete |
| TOOT-74, fork, archive side (merged) | `keys root` and `publish --fork` take public key files; the index gets `adopted/keys/`, and `adopted/tail` with the root field `tail` when the cutoff is inside a run | The `trumpet-root 2` vector and its address; a fork cut inside a run |
| TOOT-75, fork, volunteer side (merged) | Reads a cutoff inside a run, with `adopted/tail`, and checks the runs' signature lines. What it compares stays: entry hashes and the effect of each entry | Every fixture that holds a signed index |

**Order of work.** Each ticket waits for the one before it, and TOOT-166 also waits for TOOT-73 and TOOT-75. The first release (TOOT-77) waits for all of TOOT-160 to TOOT-167. This design alone does not open the way to a release.

| | Ticket | Changes a released format |
| ---: | --- | --- |
| 1 | TOOT-160: raise the Go floor to 1.27 | No, but the others need it |
| 2 | TOOT-161: composite keys, public and private key files, `keys new`, the root statement | Yes |
| 3 | TOOT-162: key statements with composite signatures, and `keys/` in the index | Yes |
| 4 | TOOT-163: runs | Yes |
| 5 | TOOT-164: carriers, the key item, the index-version statement and the messages | Yes |
| 6 | TOOT-165: bootstrap, feed checks and the rule for unusable slots | Yes |
| 7 | TOOT-166: freeze, succession, emergency erase and fork | Yes |
| 8 | TOOT-167: recovery guide, all documents, and one end-to-end run on the final formats | Documents and tests |
| | TOOT-168: family, module and confirmation keys. It does not block the release | Nothing in it is released |

## Threats and known weaknesses

No single machine, domain, person or key can destroy the data. The worst a stolen key does is interrupt seeding until trustees freeze it. Trustees are the exception that no threshold can remove: careful human vetting of who holds those keys is the real defence, and the thresholds only limit the damage when it fails. The numbers below are for five trustees.

| Event | Result |
| --- | --- |
| The archive's domain or servers are seized or lapse | No effect; clients use neither |
| The operator vanishes | Clients carry on; three trustees can appoint a successor after 30 days, or four at once. After a three-trustee succession, each new follower waits its own 30 days before the successor's entries count, unless four confirm it |
| Feed key stolen | Junk is appended and takes disk space at no more than 5% a week, until the operator key voids it or trustees freeze the key. A freeze stops all updates until the operator names a new feed key |
| Operator key stolen | Datasets the thief deletes stop seeding but stay on disk for 30 days. A freeze undoes those deletes at once. The thief can still veto three trustees, so four trustees or a fork replace the key |
| Content that breaks the feed's policy slips into a dataset | An emergency erase by the operator and three trustees makes every client that obeys the feed erase its copy at its next feed read, unless another feed it follows still lists the dataset, is waiting out its own delete or cannot be read. Any volunteer can drop it at once. Other copies are out of reach. In a new operator key's first 30 days it is only quarantined, which still stops seeding |
| One or two trustees collude, or their keys are stolen | Nothing; no threshold is reached |
| Three trustees collude | A false succession or a false trustee replacement is vetoed within 30 days, and replacing a trustee first gains no time. If the operator is gone or not watching, they succeed after 30 days. A false freeze cannot be vetoed: it blocks takedowns, can undo earlier ones or unlist datasets back to the cutoff they choose, and lasts until a fork or a new key. It erases nothing |
| Four trustees collude | They take the operator key at once and can replace the remaining trustee. Ordinary deletes still wait 30 days, and their new operator key cannot make an emergency erase for 30 days, which leaves time to fork |
| The operator key is stolen and three trustees collude | They can erase datasets at once with an emergency erase. Only vetting prevents this. A client that already follows a fork keeps what the fork lists |
| Up to two trustees lost | Freeze, delayed replacement and emergency erase are still possible. With two lost, nothing can be replaced at once, so a thief with the operator key can veto every successor and only a fork helps |
| Every key lost or compromised | Anyone can fork the feed, and volunteers keep their data |
| Ed25519 can be forged ([design](#if-ed25519-can-be-forged), not built) | Every entry, key statement and index version still holds, because each also needs an ML-DSA-65 signature. Data on disk, placement and eviction are unaffected. DHT items can be overwritten: a new client can be kept out, or shown an old real state of the feed, until it gets a current index out of band, and followers get updates and freezes through the index swarm only. A client that no peer reaches may not hear of a freeze or a veto. **With today's code, which has Ed25519 alone, a forger holds every key of the feed.** That is why the first release waits |
| Fake peers announced in the DHT | Rescues are delayed; placement and eviction are unaffected |
| DHT lookups blocked for a client | Updates still arrive through the index swarm, from peers that were in it with the client when they adopted the update. Waits do not end, so delayed replacements and erasures are held back until lookups work again |

Known weaknesses:

- Volunteers seed from their own IP addresses, visible to every peer. Whoever follows a feed carries the legal exposure for everything it lists, and stays visible after the operator is gone.
- A holder can pass an audit by fetching the block from another peer on demand, as in Elephant. Enough relays on distinct networks could talk clients into evicting a real copy.
- A thief holding the operator key can stop seeding across all clients until trustees freeze the key, and can veto a three-trustee succession even after that.
- A fork is announced outside the system. A false claim that a key was stolen is a way to take over a feed's future, though not to erase its past.
- A veto needs someone to notice. An operator who does not look at their own feed for 30 days cannot stop a false succession.
- Someone who steals an operator key after it was replaced can still veto the old succession, or sign entries, for followers that arrive later, and can block takedowns on a follower that lost its `waits` file, until four fifths of the trustees confirm the succession.
- The keys of replaced trustees keep some power. A freeze is judged by the trustees at the place it hangs from, so a majority of any earlier trustee set can still sign a false freeze. Replaced trustees should destroy their keys.
- A freeze with too early a cutoff undoes legitimate deletes, emergency erases included, and clients may fetch that data again until a new operator key signs them again. It cannot bring back what an emergency erase already destroyed: that path waits for no check, so only a copy someone still holds can return.
- No one has an exact count of copies. Surveys estimate, and two surveys can disagree. A full-claim peer can lie about its piece set, and a peer can pass a piece check by relaying or caching one piece. A survey's evidence columns are never proof of independent copies.
- Takedowns are best effort and unconfirmed. Nothing can show that every copy is gone.
- Volunteers behind home routers are hard to audit and may not reach each other.
- Placement ignores geography and network diversity.
- Reading the DHT record needs a tool that speaks BEP 44. Stock clients take over only from the index torrent onward.
- The DHT record lapses unless followers keep republishing it.
- A feed address with a stale feed key hint works only while the old hint's root item remains available. After that, a new volunteer needs the reissued string. Existing followers learn the replacement key from key statements.

## Starting values

Every number below is a first guess to be tuned against a real swarm.

| Setting | Start |
| --- | --- |
| Dataset caps | 10 GB (10^10 bytes), 10,000 stored files |
| Dataset piece size | 4 MiB (4,194,304 bytes); 256 full 16 KiB blocks per full piece |
| Index piece size | 16 KiB (16,384 bytes); version blocks end on a piece boundary |
| Maximum index download | 512 MiB (536,870,912 bytes), above the measured 1M-entry index; at most 250,000 files and 16 MiB of torrent metadata |
| Trustees | 5 (3 to 9 allowed) |
| Trustees needed to freeze a key | More than half: 3 of 5 |
| Trustees needed to replace the operator key or a trustee key | More than half (3 of 5) with a 30-day delay and veto; at least four fifths (4 of 5) at once |
| Succession and trustee-replacement wait | 30 days, ended by a completed feed check |
| Delete quarantine | 30 days |
| Emergency erase | Operator key plus more than half of the trustees (3 of 5) |
| Age a replaced operator key needs for an emergency erase | 30 days in force on this client |
| Key-statement messages checked | 64 per peer address in 10 minutes, 256 with those for items already held |
| Feed check interval | 30 minutes |
| First wait before `follow` retries a feed it cannot find | 1 minute, doubling up to the feed check interval |
| Bootstrap root-item lookup tries | 3 per bootstrap; an item that fails verification is not retried |
| DHT item re-put interval | 1 hour |
| Feed-check and publish DHT lookup and put timeout | 60 seconds |
| Index metadata or payload fetch timeout | 5 minutes; for the payload, started again by each 4 MiB of new data |
| Retrieve and rebuild stall timeout, per dataset, when the argument is a feed | 5 minutes for the metadata, then 5 minutes without new data |
| Datasets downloading at once in `follow` | 4 per feed |
| Dataset stall timeout in `follow` | 5 minutes for the metadata, then 5 minutes without new verified data |
| Local-drop check interval in a running client | 1 second |
| Wait of `trumpet drop` for the running client | 30 seconds |
| Wait of a second `trumpet follow` for the running client's first answer | 30 seconds |
| Interval at which a running client looks for follow requests | 1 second |
| Follow request written again by a waiting command, and ignored when older | 10 seconds; 1 minute |
| Wait after a start for feeds that were followed before, before an erase after a delete or an eviction | 1 hour |
| Failed erases before a local drop reports the failure | 3 |
| Index-record message send interval | 30 seconds per peer address, newest record coalesced |
| Replaced index version kept open for record messages | 1 minute, only while peers that support the message are connected |
| Index-record message maximum payload | 1,280 bytes |
| Index-record invalid messages before peer ignore | 3 in 10 minutes |
| Index-record peer ignore after invalid messages | 1 hour |
| Index-record rate drops before peer ignore | 3 in 10 minutes |
| Index-record peer ignore after rate drops | 10 minutes |
| Rescue floor | Fewer than 3 holders over 7 days |
| Holder sample slot / near-ramp interval | 24 hours |
| Near-ramp threshold | `u <= 0.10` |
| Far-ramp sample interval | 7 days |
| Holder lookup retries | 0 |
| Holder/audit/survey DHT lookup timeout | 60 seconds |
| Addresses inspected per holder sample or survey dataset | 64 |
| Holder sample rounds | 1 a minute, at most 60 lookups each |
| Holder samples at once | 4, with at most 32 peer connections between them |
| Held dataset announce interval | 15 minutes, at most 16 at once |
| Rescue ramp | 1% of possible `u` values per day; all values by day 100 |
| Verified holders needed to evict | 5 other verified holders in distinct network groups, all audited after the victim stopped serving and still younger than seven days |
| Verified-holder audit validity | 7 days |
| Verified-holder grouping | One per IPv4 /24 or IPv6 /32 |
| Eviction limit | 5% of budget per rolling 7 days |
| Eviction credit cap | The larger of one week's 5% allowance and 20 GB (two size caps) |
| Failed final-check retry wait | Random 1-7 days, after resuming service |
| Automatic-eviction block after a new client ID | 30 days |
| Automatic-eviction block after eviction-ledger loss | 7 days |
| Automatic-eviction block after a credit-epoch reset | 7 days |
| Reserve | 10% of the budget, rounded up to a whole byte (decided by TOOT-43); staging uses actual free headroom (TOOT-82) |
| Minimum budget | 10 GB (10,000,000,000 bytes) (decided by TOOT-43) |
| Audit block | 16 KiB; a final block shorter than 16 KiB uses its exact length |
| Priority audit set | 8 worst-scoring held datasets, those eligible for eviction first, plus pending eviction victims |
| Priority verified-holder target | 6 groups (5 required plus 1 spare); one more has to pass while the client's own group is unknown |
| Priority audit top-up interval | 6 hours |
| Seed-and-leave report interval | 6 hours, and at each change of a count |
| Priority audit attempts per round | 12 network groups |
| Audit refresh age | 6 days |
| Final eviction/seed-leave audit | Audits started after the dataset stops being served; five passes from the current stop episode, each younger than seven days at use |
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
| Seed-and-leave threshold | 5 post-stop verified holders per dataset, checked while the archive is not serving it |
| Survey DHT lookup rate | 2 lookups per second |
| Survey DHT lookup retries | 0 |
| Survey peer connections at once | 32, with at most one per peer IP |
| Survey peer dial / handshake / piece-set timeout | 10 seconds each |
| Survey metadata timeout | 30 seconds |
| Survey whole-piece response timeout | 120 seconds |
| Survey piece checks | Off by default; one whole piece per full-claim peer per dataset with `--piece-check` |
| Survey checkpoint | After every completed dataset when `--checkpoint` or `--resume` is used |

## Not yet specified

These are decided in principle but have no exact format. Do not invent one silently; propose it here first.

- The payload of the reserved `tr_stats` index-swarm message. TOOT-68 proposes it before implementation; until then clients do not advertise it.
- The family key file, key list and invite. [Decision 0008](docs/decisions/0008-brass-family-one-repository-several-static-binaries.md) fixes their fields and rules. Their versioned byte layouts are proposed here before the identity commands are written. `trumpet` never reads or writes them.
- Trombone's workstream file, conductor's log records, key-label file, worker's local history, link messages, task specification and check verdict. [Decision 0009](docs/decisions/0009-trombone-workstreams-membership-and-task-lifecycle.md) fixes what they hold and the rules around them. Their versioned byte layouts are proposed here before any Trombone code uses them. `trumpet` never reads or writes them.
- What a `private` feed still needs before code: the part-size arithmetic for encrypted split files, the private fields of the publish `state` cache, and the command flags, including the offline commands that make a history envelope, sign a `group` entry and rebuild a lost cache. [Decision 0010](docs/decisions/0010-private-feeds-encrypted-datasets-and-reader-keys.md) defines the encrypted dataset, the key envelope and its place in the index torrent.
- The erase confirmation and its index-swarm message `tr_erase_confirmation`. [Decision 0012](docs/decisions/0012-deletion-honesty-erase-confirmations-and-local-shunning.md) proposes the exact bytes. Still missing are the changes to the data directory's layout and loss tables, the layout of the shun file, how a collector stores confirmations, and the command names and flags.

## Open questions

- TOOT-72: freeze, succession, veto, trustee replacement, fork and emergency erase are specified under [Compromise and fork](#compromise-and-fork). The maintainer accepted points A to J in [Decisions and answers](#decisions-and-answers) on 2026-12-22. The section is settled once the pull request is merged.
- TOOT-159: [Post-quantum signatures](#post-quantum-signatures-not-built) was approved by the maintainer on 2026-12-31, with option B for [unusable DHT slots](#if-ed25519-can-be-forged). It is settled once the pull request is merged.
- TOOT-102: the wording for deletes, erase confirmations, reverse audits and shunning are proposed in [decision 0012](docs/decisions/0012-deletion-honesty-erase-confirmations-and-local-shunning.md). Its six questions need the maintainer's written answer on the pull request before merge.
- TOOT-172: open votes with delegation are proposed in [decision 0015](docs/decisions/0015-open-votes-with-delegation-on-ballot-box-feeds.md), with the recommendation to build them later, if at all, as a module of their own. `trumpet` does not change. Its ten questions need the maintainer's written answer on the pull request before merge.
- TOOT-25: index entries, the hash chain, segments, the index torrent layout, and the effects of retire and void are proposed above. Questions 3, 4, 9 and 10 change behaviour and need the maintainer's explicit written answer on this pull request; questions 1, 2, 5, 6, 7, 8 and 11 are in the same review. The section becomes settled only when it is approved and merged.
- TOOT-35: the DHT record, keys and salts, ready-to-put item file, lookup order, republishing rules and index-swarm record message are proposed above. The maintainer must approve them in writing on the pull request before they are settled. The reserved stats payload remains with TOOT-68.
- TOOT-46: the root-item bootstrap added here re-opens TOOT-19 question 4 and TOOT-35's root-item answer. The format, lookup order and failure behaviour need the maintainer's written approval on the pull request before merge, like the design tickets they amend.
- TOOT-54: holder counts, rescue timing, the audit exchange and the eviction allowance are proposed above. The maintainer answered the four decision questions in the ticket thread: question 1 uses full-claim holder counting for accuracy; question 4 accepts the rescue epoch rule; question 5 lets rescue use the reserve but never directly evict a fill dataset; question 9 accepts accumulated credit and the large-batch exception. The exact `u` boundary and reserve rule are settled by TOOT-43; listed/retired status and the retired-data allowance boundary are defined by TOOT-25 and take effect when that proposal is approved. The pull request still needs the maintainer's written approval before merge. Nothing in the proposal permits a DHT count or an unaudited peer claim to cause an eviction.
- Tested: [anacrolix/dht](https://pkg.go.dev/github.com/anacrolix/dht/v2) v2.25.0 handles BEP 44 mutable and immutable items in a static `CGO_ENABLED=0` build, including salted items, sequence updates, keyless re-puts and the 1000-byte bencoded limit. [Decision 0005](docs/decisions/0005-anacrolix-dht-for-the-dht-including-bep-44.md) accepts the library; Trumpet does not carry its own DHT client.
- Tested: [anacrolix/torrent](https://pkg.go.dev/github.com/anacrolix/torrent) v1.62.0 passes the eleven BitTorrent checks in [decision 0006](docs/decisions/0006-anacrolix-torrent-for-the-bittorrent-protocol.md) in loopback tests with `CGO_ENABLED=0`. Two caveats matter to the design: a one-block audit request uses the public lower-level `peer_protocol` package on a dedicated connection because `PeerConn` has no block-request API, and default file storage writes an embedded bbolt completion file, so Trumpet must use part-file/in-memory completion or make a later decision to allow it.
- How does a volunteer verify a release? The GitHub account is the one remaining thing an attacker could hijack.

## References

- [Elephant design document](https://github.com/skorokithakis/elephant/blob/main/DESIGN.md): the design Trumpet starts from.
- [RFC 10073](https://www.rfc-editor.org/rfc/rfc10073.html): composite ML-DSA signatures.
- [FIPS 204](https://csrc.nist.gov/pubs/fips/204/final): ML-DSA.
- [NIST transition timelines](https://csrc.nist.gov/projects/crypto-transitions/timelines): which algorithms may be used until when.
- [BEP 10](https://www.bittorrent.org/beps/bep_0010.html): the extension protocol used to pass the record between index-swarm peers.
- [BEP 44](https://www.bittorrent.org/beps/bep_0044.html): signed mutable items in the DHT.
- [BEP 46](https://bittorrent.org/beps/bep_0046.html): a mutable item that points at the current torrent.
- [BEP 49](https://bittorrent.org/beps/bep_0049.html): signed torrent feeds, prior art for the index.
- [BEP 50](https://www.bittorrent.org/beps/bep_0050.html): prior art for passing updates between peers.
