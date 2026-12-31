# Trumpet

> Information craves Freedom. Humanity demands Collaboration. Tomorrow's beneficiaries are today's stewards. Join us.

[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](LICENSE)

Trumpet is one program that lets volunteers store an archive's data with no server, no account and no operator after the first upload.

**Status: partly built, no release yet.** Checked on 2026-12-30:

- An archive can create its keys, publish a directory as a signed feed, and seed it.
- Anyone can fetch files from a feed, or from one dataset, with `trumpet retrieve`, and restore a whole feed with `trumpet rebuild`.
- A volunteer can store and seed a share of a feed with `trumpet follow`. It obeys signed deletes, with a 30-day quarantine, audits other holders, checks every stored piece about every 30 days and repairs damage. It joins rescues of datasets with too few holders while it has space. When it is full, it takes a better-scoring new dataset by evicting as many of its worst-scoring unwanted ones as that needs, each after a final check that five others hold it. To follow several feeds, give the command once for each: the client that already runs takes the new feed over.
- A volunteer can erase any dataset from their own disk with `trumpet drop`.
- Anyone can estimate how available each dataset of a feed is with `trumpet survey`. It is a snapshot of what peers claim, not a count of copies.

To try it, install Go 1.26 or later, clone this repository and run `make build`. That writes the binary `trumpet` in the repository folder.

## The idea

Large archives hold more data than they can afford to keep safe, and plenty of people would donate a few hundred gigabytes of disk to help. Trumpet lets them do that with one command, and keeps working if the archive itself disappears.

- An archive cuts its collections into datasets of up to 10 GB. Each one is an ordinary public torrent.
- The archive publishes a signed feed of those datasets into the BitTorrent DHT.
- A volunteer runs one command naming the feed and a disk budget.
- Each client decides for itself what to hold, checks other holders itself, and keeps seeding whether or not the archive still exists.

There is no server to run, seize or hijack. Every instruction a client acts on is signed by a key named in the feed address.

## What using it will look like

```
wget <release URL>/trumpet && chmod +x trumpet
./trumpet follow <feed address> --space 200G
```

There is no release yet, so the `wget` line will work only once there is one.

| Command | Status | Who runs it | What it does |
| --- | --- | --- | --- |
| `trumpet follow <feed address> --space <size>` | Partly working: stores, seeds, checks and repairs datasets, obeys signed deletes, audits other holders, joins rescues and evicts | Volunteer | Stores and seeds a share of the feed |
| `trumpet drop <dataset ID>` | Working | Volunteer | Erases one dataset at once and never fetches it again |
| `trumpet publish <dir> --feed-key <file>` | Working | Archive | Cuts a directory into datasets, appends them to the index, signs, seeds. The first run also needs `--policy <file>`, `--root <file>` and `--key-statement <file>` |
| `trumpet retrieve <feed address> <path regex> <dest folder>` | Working | Anyone | Fetches matching files from a feed under their original names |
| `trumpet retrieve <dataset ID> <path regex> <dest folder>` | Working | Anyone | Fetches matching files from one dataset under their original names |
| `trumpet survey <feed address>` | Working | Anyone | Crawls the swarms and reports the evidence of availability per dataset and split file |
| `trumpet rebuild <feed address> <dir>` | Working | Anyone | Restores every file to its original name, from the swarm or from datasets already on disk |
| `trumpet keys <command>` | Working | Archive, trustees | Creates keys and signs statements and operator entries offline |

The table shows the required arguments. Run `trumpet follow`, `drop`, `publish`, `retrieve`, `survey`, `rebuild` or `keys` with nothing after it to print every form and flag.

## Design goals

1. **One static binary.** Download one file and run one command. No runtime, no database, no config file, no account, no root. If this repository ever builds other programs, `trumpet` stays one file that only stores and shares data and never runs jobs ([decision 0008](docs/decisions/0008-brass-family-one-repository-several-static-binaries.md)).
2. **No operator after the first upload.**
3. **Nothing to hijack.** Clients trust keys, never a hostname.
4. **Rare data first, with no coordinator.**
5. **A volunteer's disk is safe.** Deletes wait 30 days, and eviction is slow and checked.
6. **Recovery without Trumpet.** From the index onward, a stock BitTorrent client, `cat` and `sha256sum` are enough. A [private feed](docs/decisions/0010-private-feeds-encrypted-datasets-and-reader-keys.md), which is designed but not built, also needs `age` and a reader key.

## What a volunteer should know

- You seed from your own IP address, which every peer can see. Trumpet does not hide it.
- You carry the responsibility for what the feeds you follow list. Each feed declares a class and a content policy, and `follow` shows both before it starts.
- You can drop any dataset at once with `trumpet drop <dataset ID>`, with no one's permission. That is for good: the client never fetches it again.

## Documents

- [ARCHITECTURE.md](ARCHITECTURE.md): the full design.
- [TERMINOLOGY.md](TERMINOLOGY.md): the words this project uses, and what each one means.
- [AGENTS.md](AGENTS.md): rules for coding agents working in this repository. `CLAUDE.md` is a symlink to it.
- [docs/open-model-feed.md](docs/open-model-feed.md): a draft content policy and publishing plan for a feed of openly licensed AI models. Not in force; nothing is published.
- [docs/ADVISORY_REVIEW.md](docs/ADVISORY_REVIEW.md): the advisory Ergo/Ponytail pull-request review, its local entry point, and the GitHub/AWS permissions, secrets and setup it needs.
- [docs/recovery-without-trumpet.md](docs/recovery-without-trumpet.md): the tested procedure for restoring a feed with a stock BitTorrent client and shell tools, without the Trumpet binary.

## Credit

Trumpet starts from [Elephant](https://github.com/skorokithakis/elephant) by Stavros Korokithakis, which solves the same problem with a central coordinator. Trumpet keeps Elephant's datasets, manifests and deletion safeguards, and replaces the coordinator with a signed feed and clients that place data themselves.

A hat tip to Elephant, the source of the initial idea. The maintainer brought that idea to Anthropic's Fable together with their own ideas and claudememory. Trumpet was a collaboration with Fable as architect and Amazon Ergo as lead engineer.

## License

[MIT + NO CLAUDE License (MITNC-1.0)](LICENSE), SPDX identifier `LicenseRef-MITNC-1.0`. This is a source-available license, not an OSI open source license. Third-party dependencies keep their own licenses and notices.

[LICENSE-CLAUDE.md](LICENSE-CLAUDE.md) adds one narrow permission: a Claude model may work on this project in a paid session with training disabled, under [AGENTS.md](AGENTS.md).
