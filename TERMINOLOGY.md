# Terminology

Use these words exactly, in code, comments, commit messages and documents. Where a term has a synonym people reach for, the last section says which word wins.

## People and roles

| Term | Meaning |
| --- | --- |
| **Archive** | The party that has files to preserve and publishes a feed. |
| **Operator** | The archive in its role as holder of the operator key. |
| **Trustee** | One of the independent parties, five to start with, who each hold an ordinary key of their own and together can freeze or replace a key. A trustee may be a person or an institution. |
| **Volunteer** | A person who runs the Trumpet client and donates disk space. |
| **Follower** | A client that follows a given feed. |
| **Holder** | A client that holds a given dataset in full. |
| **Verified holder** | Another holder that this client has audited itself in the last 7 days. Counted once per IPv4 /24 or IPv6 /32; this client's own group and non-public addresses do not count. While that own group is unknown, the count is one lower. |

## Keys and trust

| Term | Meaning |
| --- | --- |
| **Feed** | One archive's signed stream of datasets. A client follows feeds. |
| **Root statement** | The unsigned file that lists a feed's trustee keys, its operator key, its class and the hash of its content policy. A fork's root statement also names what it adopts. Its Statement ID is the hash in the feed address. |
| **Root item** | The feed key hint's BEP 44 mutable item whose value is the exact root statement file. The address hash authenticates the root; the item's BEP 44 signature only locates it. |
| **Ready-to-put item** | A complete signed BEP 44 mutable item in the version-1 item file: key, salt, transport sequence, bencoded value and signature. It can be put and re-put without a private key. The root item, DHT record and key-statement items all use this file form. |
| **Feed address** | The text a volunteer obtains. It carries the root Statement ID and a feed key hint. The hash is the feed's identity and the only trust root; the hint finds the root item. |
| **Class** | A label a feed declares in its root statement, such as `open`. `follow` refuses a class this release does not implement. `follow` and `retrieve` refuse any other class but `open` without `--accept-class`. |
| **Content policy** | The feed's written statement of what it will and will not carry. Its hash is in the root statement. |
| **Feed key** | The online key on the archive's ingest machine. It can only append add entries and sign the DHT record. |
| **Operator key** | The archive's offline key. It retires, deletes and voids entries, replaces the feed key, and vetoes a succession or a delayed trustee replacement. |
| **Trustee key** | One trustee's key. Thresholds are counted in trustee keys. |
| **Majority** | More than half of a feed's trustees: `floor(n/2) + 1`, which is 3 of 5. |
| **Four fifths** | At least four fifths of a feed's trustees, rounded up: `ceil(4n/5)`, which is 4 of 5. |
| **Key statement** | A signed statement that names a new feed key, operator key or trustee, or that freezes a key or vetoes a replacement. It carries a feed hash, sequence number, previous Statement ID, kind and one or more signatures. |
| **Statement body** | The exact bytes of a statement from its version line through the LF ending its body line. Signatures sign these bytes. A root statement's body is its whole file. |
| **Statement ID** | SHA-256 of a statement body, written in base32. Signature lines are not included, so adding a signature does not change the ID. |
| **Key history** | The gapless, hash-linked sequence of chain statements that starts at the root statement and fixes the keys in force for a feed. |
| **Chain statement** | A key statement that takes the next place in key history: `new-feed-key`, `new-trustee` or `new-operator-key`. |
| **Side statement** | A key statement that hangs from a place in key history without taking one: `freeze` or `veto`. |
| **Feed key hint** | The feed key public key carried in a feed address to locate the feed's root item. It is not trusted until the root hash and key history confirm it. |
| **Succession** | Replacement of the operator key by a majority of the trustees. It takes effect at the first completed feed check at least 30 days after a client first holds it with enough valid signatures, unless vetoed. |
| **Immediate replacement** | Replacement of the operator key or a trustee key by four fifths of the trustees. It takes effect at once and cannot be vetoed. |
| **Trustee replacement** | One trustee key taking another's seat, delayed or immediate on the same terms as the operator key. |
| **Confirmation** | An immediate replacement that repeats a delayed one, so that new clients need not wait. |
| **Pending** | Said of a delayed replacement whose 30 days are still running on this client. |
| **In force** | Said of the key that counts now on this client, and of the statement that named it. |
| **Veto** | A statement that cancels a succession or a delayed trustee replacement whose wait is still running on this client. It is signed by the operator key in force on this client before that replacement. |
| **Freeze** | A notice signed by a majority of the trustees that a feed key or operator key was compromised after entry N. Clients ignore everything that key signed after N. Immediate, permanent, and cannot be vetoed. |
| **Fork** | A new feed, with its own keys, that adopts another feed's log up to a pinned entry. |
| **Adopted log** | The part of the old feed's log, up to the cutoff, that a fork carries as its own beginning. |
| **Cutoff** | The entry N, quoted by its hash, that is the last one a freeze or fork accepts. |

## Data

| Term | Meaning |
| --- | --- |
| **Collection** | A named set of files the archive wants preserved, which grows over time. |
| **Collection root** | The directory a collection's paths are relative to: the `<dir>` argument to `publish`. |
| **Dataset** | A fixed, self-contained group of files from one collection, published as one torrent and never changed. The unit a client holds. |
| **Dataset ID** | The info hash of the dataset's torrent. |
| **Torrent name** | The dataset's torrent name and its add entry's `name`: the collection name, a hyphen and a six-digit sequence number, such as `gutenberg-000042`. |
| **Size cap** | The largest size a dataset can have: 10,000,000,000 bytes (10 GB), counting stored files once per hash plus `manifest` and `wholes`. |
| **File cap** | The largest number of distinct stored data files in a dataset: 10,000, excluding `manifest` and `wholes`. |
| **Manifest** | A text file inside each dataset, in `sha256sum` format, mapping each file's hash to its original path relative to the collection root. It names only files in its own dataset. |
| **Part** | One plain-byte slice of a file larger than the size cap, stored in a dataset of its own under the original path plus `.partNNNNofMMMM`, numbered from 1. |
| **Wholes file** | The file named `wholes` in manifest format that records the SHA-256 of the full file behind a part, against the original path. Every dataset holding a part carries it. |
| **Hard link** | A second directory entry for the same inode. `publish` uses hard links in the archive's work directory so dataset directories share bytes with the originals instead of copying them. |
| **Index** | The feed's append-only, hash-chained log of entries, published as a torrent that every follower seeds. |
| **Index version** | One immutable index torrent, named by its info hash. A follower keeps it in `index/<info hash>/`; `index/current` names the one in use after verification. |
| **Segment** | One file of the index, numbered from 1. A new index version adds a segment and never changes old ones. |
| **Entry** | One signed body line of the index: add, retire, delete or void, and `group` in a private feed. Each entry carries the hash of the one before it, and its signatures cover the magic line and body line. |
| **Retire** | An operator entry that makes a dataset unwanted while holders keep seeding it. It is not a delete and gives no shortcut around the eviction rules. |
| **Void** | An operator entry that cancels an earlier add, retire or delete by entry hash. Voiding the operative add makes the dataset voided and starts an ordinary quarantine; voiding a retire or delete restores the state that entry replaced. |
| **Catalog** | A dataset in the reserved `catalog` collection that holds copies of the manifests and wholes files of one index segment's datasets, so paths can be searched. |
| **DHT record** | The feed key's signed BEP 44 mutable item. It holds a sequence number and the info hash of the current index torrent. |
| **Record message** | The BitTorrent extension message `tr_dht_record`, with which peers of the index swarm pass the DHT record to each other. It carries the whole signed item and gets the same checks as one from the DHT. |
| **Key-statement message** | The BitTorrent extension message `tr_key_statement`, with which peers of the index swarm pass key-statement items to each other, in the same form and with the same checks as a record message. |
| **Weight** | A decimal integer from 1 through 1,000,000 on an add entry. A collection at weight 2 gets about twice the copies. |

## Client behaviour

| Term | Meaning |
| --- | --- |
| **Budget** | The disk space a volunteer gives one feed with `--space`. Each followed feed has its own. |
| **Reserve** | Space inside a feed's budget that fill leaves free, so a replacement downloads before eviction. TOOT-43 sets it to 10% of the budget, rounded up to a whole byte, with a 10 GB minimum budget. A replacement may stage in the reserve and in any other space that is actually free; unused fill capacity occupied by held datasets is not staging space. |
| **Score** | A fixed number a client computes for each dataset from its client ID and the dataset ID, tilted by weight. Lowest is best; equal scores use the dataset ID tie-break. The exact arithmetic is under Placement. |
| **Fill** | The wanted set: the best-scoring candidates that fit after the reserve and other budget charges. Fill is a pure plan; it never downloads, stops seeding or erases. |
| **Full-claim peer** | A peer whose current piece set claims every piece of a dataset. The claim is not proof of storage. |
| **Piece-checked peer** | A full-claim peer that has served one whole piece matching verified torrent metadata to a surveyor. It is not a verified holder. |
| **Holder sample** | The number of holders this client counts for a dataset with one DHT peer lookup: the full-claim peers, once per IP, and itself if it is a holder. It stands for one 24-hour slot. |
| **Holder estimate** | The mean of a dataset's holder samples over seven slots in a row. If any slot has no sample, there are not enough observations and no estimate. It may start or delay a rescue and never leads to an eviction. |
| **Rescue** | A dataset whose holder estimate for this client has been below 3 for seven days, and the extra holders joining it on a ramp of 1% of scores per day. The rescue state is local to the client and ending it does not erase a copy already taken. |
| **Audit** | A holder requesting one random block from another holder on a dedicated BitTorrent connection and comparing it with its own copy. The block is 16 KiB, or the exact shorter length of a final tail block. |
| **Self-check** | A client reading every piece of its own copy again, about every 30 days, to find silent disk damage. It says nothing about other holders; testing those is an audit. |
| **Eviction** | A client removing its worst-scoring unwanted dataset to make room, under the eviction rules, after the verified replacement has been downloaded into the reserve staging area. That area is the reserve plus any genuinely free space outside it; a replacement too large for it is not downloaded for eviction and no victim is evicted. Immediately before removal, the client stops serving the victim, audit answers included, and obtains five verified holders from audits started after that stop. |
| **Given up** | Said of a replacement that is still staged and that the client erases, complete or not, because nobody serves it or fill no longer wants it. It is not an eviction. |
| **Quarantine** | The time between the moment a signed delete first counts, when seeding stops, and erasure: at least 30 days, ended by a completed feed check. |
| **Emergency erase** | A delete co-signed by the operator key and a majority of the trustees that skips the quarantine. It counts as one only when the operator key is the root's or has been in force for 30 days on this client, and it never erases a copy another followed feed lists. Otherwise it is an ordinary delete. The exact conditions are in ARCHITECTURE.md. |
| **Local drop** | A volunteer erasing a dataset from their own disk with `trumpet drop`, at once and for good. |
| **Seed and leave** | The archive stopping service of a new dataset, then auditing other holders and requiring the seed-and-leave report in `trumpet publish` to show 5 verified holders from audits started after that stop before it goes offline. `survey` can display the ordinary ledger but is not that report and cannot authorize leaving. |
| **Seed** | To hold a torrent's complete data and serve it to peers. The archive seeds every listed or retired dataset it holds and the current index; a volunteer seeds the datasets it holds. |
| **Re-put** | To put an already signed BEP 44 item again before it expires. A re-put needs no private key and does not change the item's sequence or value. |
| **Survey** | A read-only crawl that reports peers seen, full-claim peers, piece-checked peers and verified holders from a local audit ledger, per dataset and per split file. Anyone can run one. It never combines those evidence levels into one count. |
| **Retrieve** | Fetching chosen files by path, under their original names, without following the feed. |
| **One-shot check** | One bootstrap and adoption pass that returns a verified index without starting a feed loop. With no destination it adopts and seeds the verified index; with a destination it verifies there for retrieve, rebuild or survey without moving `index/current` or leaving the torrent seeding. |
| **Rebuild** | Restoring every file of a feed to `<dir>/<collection>/<path>`, with the later add entry winning within one collection. It reads the datasets from the swarm, from a folder already on disk, or both. |

## Private feeds

Defined by [decision 0010](docs/decisions/0010-private-feeds-encrypted-datasets-and-reader-keys.md). None of this is built.

| Term | Meaning |
| --- | --- |
| **Private feed** | A feed of class `private`. Every dataset in it is encrypted. Its index stays readable. |
| **Encrypted dataset** | A dataset whose files and metadata were encrypted before packing. Every holder stores the same encrypted bytes. Do not say "sealed": sealing means finishing any dataset. |
| **Reader** | A person the archive has given access to a private feed. A reader need not be a holder, and a holder need not be a reader. |
| **Reader key** | One reader's own key. It opens key envelopes, signs nothing and gives no authority. |
| **Recovery key** | A reader key kept offline as a backup. |
| **Dataset key** | The random key that opens one encrypted dataset. It is stored only in key envelopes. |
| **Key envelope** | A file in a private feed's index that holds dataset keys, encrypted to the readers who may open those datasets. |
| **Secure, compat** | The two key types an archive can pick for a private feed: post-quantum keys, or older keys that more versions of `age` can open. |
| **Group size** | The number of machines that are meant to keep copies of a private feed, as the archive states it in the index. Two thirds of it replaces the usual five verified holders. |
| **Name list** | The file inside an encrypted dataset that says which encrypted file holds which original path. |
| **Collection label** | The random name that stands for a collection in a private feed's index. |

## Post-quantum signatures

Defined in ARCHITECTURE.md under [Post-quantum signatures](ARCHITECTURE.md#post-quantum-signatures-not-built). None of this is built.

| Term | Meaning |
| --- | --- |
| **Composite key** | One ML-DSA-65 key and one Ed25519 key that always sign together. Every feed, operator and trustee key becomes one. |
| **Composite signature** | The signatures of both halves of a composite key over one message. It is valid only if both are. |
| **Key name** | SHA-256 of the first two lines of a public key file, 52 characters in base32. Statements, entries and people use it to name a key. |
| **Public key file** | The text file with a composite key's public keys and its locator. An index carries one for every key its root or key statements name. |
| **Locator key** | A third key, Ed25519, made at random beside a composite key and named in the same public key file. It is neither half of the composite key. It signs only BEP 44 items. It shows where to look and authorizes nothing. The feed key hint in an address becomes a locator key. |
| **Key item** | The DHT item beside the root item that gives a new client the public key files of the operator and the trustees. |
| **Run** | One or more entries in a row in one segment that share their signature lines. |
| **Run message** | The short text that a run's signers sign: the hash of the entry before the run and of its last entry. No file holds it. |
| **Carried file** | A statement file, or the public key files of the key item, too large for a DHT item, cut into pieces for the DHT and joined again by the reader. |
| **Carrier item** | A BEP 44 immutable item with one piece of a carried file. |
| **Unusable slot** | A signer's place in the DHT whose item is correctly signed on the envelope but gives no valid statement, because a carrier is missing or the content is wrong. Enough of them keep a wait open. |
| **Index-version statement** | The feed key's signed statement of which index torrent is version N. A follower downloads an index only after checking it. |
| **Tail** | In a fork, the entries after a cutoff that falls inside a run. They are kept only to check that run's signature. |

## Asking others to erase

Proposed by [decision 0012](docs/decisions/0012-deletion-honesty-erase-confirmations-and-local-shunning.md). None of this is built.

| Term | Meaning |
| --- | --- |
| **Erase** | To remove this client's own copy from its data directory. It says nothing about anyone else's copy, or about backups and restored files. |
| **Ask everyone to forget** | What a person reads on screen when a signed delete is published. It is a request. Clients that obey the feed erase their copies. Nothing makes the others do so. |
| **Erase confirmation** | A signed message in which a client says that it erased its copy after a given delete or void. It is a statement, not proof. Always say both words: "confirmation" alone is a key statement. |
| **Confirmation key** | The key that signs one client's erase confirmations for one feed. It gives no authority and does not identify a person. |
| **Collector** | A process whose person asked it to receive erase confirmations, normally the archive's `publish`. |
| **Reverse audit** | A collector's check whether the address that sent an erase confirmation still offers the dataset. It can find a conflict. It never shows that a copy is gone. |
| **Conflict** | A reverse audit that found the dataset still offered or served. It is evidence about an address, not a verdict on a person. |
| **Quiet copy** | A copy that nobody offers. It cannot be detected. |
| **Shun** | To tell one's own client to exchange no datasets with one address for 30 days. The index still flows. Only a person does it, only for their own client, and it is never shared. It takes back no data and no keys. |

## The Brass family

Defined by [decision 0008](docs/decisions/0008-brass-family-one-repository-several-static-binaries.md) and, for Trombone's own terms, [decision 0009](docs/decisions/0009-trombone-workstreams-membership-and-task-lifecycle.md). None of this is built.

| Term | Meaning |
| --- | --- |
| **Brass** | The family of programs built from this repository, and the planned `brass` binary that holds all of them. |
| **Trombone** | The planned module that runs trusted batch jobs. |
| **Module** | One member of the Brass family: Trumpet or Trombone today. Each has its own process, data directory and keys; Trombone has a separate set for a conductor's process and for each worker. Say "Go module" for the other meaning. |
| **Family key** | A person's own key, one for the whole family. It signs key lists and invites and is never held by a module. |
| **Module key** | A key one module uses on one machine. A Trombone conductor's process and a worker on the same machine have one each. It counts only while it is on its person's current key list. |
| **Key list** | A file signed by a family key that names every module key that person uses for one module now. |
| **Invite** | A file in which one person's family key vouches for another's after they meet. It grants no access by itself. |
| **Workstream** | One conductor's sheet music and the people admitted to work on it. |
| **Conductor** | The person who runs a workstream, and the one machine of theirs that keeps its log. |
| **Sheet music** | The conductor's list of tasks for a workstream. |
| **Section** | A circle of people who trust each other and share workstreams. |
| **Ensemble** | Sections joined together. The word is adopted; how they join is not designed. |
| **The machine's person** | The person whose machine a worker runs on. |
| **Member** | The conductor, or a person the conductor has admitted to a workstream. |
| **Worker** | A Trombone process that runs jobs for a workstream on a member's machine. |
| **Workstream file** | The file a worker's person accepts to join. It names the conductor's family key, the conductor machine's module key, the workstream and an address. The person checks its fingerprint face to face; the file itself proves nothing. |
| **Workstream fingerprint** | A hash of the conductor's family key, the conductor machine's module key and the workstream's ID, compared face to face before a workstream file is accepted. |
| **Vouch** | An invite counted inside one workstream. It counts while it traces back to the conductor through current members. |
| **Cross-signing** | A second vouch for a member, from someone else who has met them. |
| **Mute** | To end one person's membership, with a recorded reason. Only the conductor does it, and it lasts until the person is admitted again. It takes back nothing the person already received. |
| **Review** | A neutral person looking at whether a member should stay, after the only person who vouched for them was muted for bad conduct. |
| **Task** | A fixed specification of a task type, its parameters and its inputs. It is pure: inputs in, outputs out, no other effect. |
| **Task ID** | SHA-256 of a task's specification, which includes the hashes of its inputs and fetched dependencies, and its dataset IDs. |
| **Task type** | A kind of work compiled into Trombone, with its own arguments, limits and check. A conductor cannot send commands. |
| **Dependency** | A program, library or data file a task needs, installed or approved by the machine's person. |
| **Public task** | A task whose inputs and results the conductor would not mind anyone seeing. Every other task is private. |
| **Job** | One run of a task on one worker, inside the sandbox its machine can enforce. |
| **Job folder** | The folder a job is given to write in. It is in memory when the worker is sandboxed. |
| **Sandboxed** | Said of a worker that passed every test of its own sandbox. |
| **Untrusted mode** | How a worker runs when its machine cannot enforce the whole sandbox. It describes the machine's protection, not its person. |
| **Lease** | Permission for one worker to work on one task until a deadline it can renew. It is not a lock. |
| **Check** | A task type's own test of a result. It shows that a result is plausible, not that it is right. |
| **Storage key** | The key that opens the inputs and results stored on a conductor's machine. It is kept outside the data directory. |
| **Glissando** | A worker giving its machine back to the machine's person: ease, hold, hand off, and slide back up when idle. The person can stop it at once at any point. |

## Open votes

Proposed by [decision 0015](docs/decisions/0015-open-votes-with-delegation-on-ballot-box-feeds.md). Every term here is proposed. None of this is built, and the note recommends building it later, if at all. `trumpet` never parses any of it or acts on it: to `trumpet`, a ballot is a file in a dataset.

| Term | Meaning |
| --- | --- |
| **Assembly** | The voters that one set of keepers keeps a voter list for. The club or co-op behind it is a group in the everyday sense; the thing the files name is the assembly. |
| **Assembly ID** | SHA-256 of the unsigned assembly file, which names the keepers' keys and, for each ballot box, its root Statement ID and its box keeper's key. Everything a count uses verifies back to it. |
| **Keeper** | One of the parties, five to start with, who sign each voter list statement, open a vote and close it. Each act needs more than half of the keepers, which is 3 of 5. A keeper is not a trustee and uses no trustee key. |
| **Voter** | A person whose voting key is on a vote's voter list. |
| **Voting key** | The key a voter signs with, made for one assembly. It is never a family, module, feed, operator or trustee key. |
| **Voter list** | The file that names every voting key that may vote, one key name on each line, each name once. |
| **Voter list statement** | The statement, signed by more than half of the keepers, that pins one version of the voter list by its hash and names the version before it. |
| **List ID** | The Statement ID of a voter list statement. A vote pins its voters by a List ID, never by the hash of the unsigned file. |
| **Vote** | One question with fixed options, one topic and an announced closing time, opened by a statement that more than half of the keepers sign. It pins one List ID. |
| **Vote ID** | The Statement ID of the statement that opens a vote. |
| **Topic** | A label that a vote carries and a delegation names. |
| **Ballot** | A voter's signed choice in one vote: an option, `abstain`, or `none` to take an earlier ballot back. |
| **Delegation** | A voter's signed statement that, on one topic, their vote follows another voter's. It carries an end time, and it is in force for a vote only when that time is later than the vote's announced closing time, whenever the count is made. A later one that names `none` withdraws it. |
| **Delegate** | The key that a delegation names. If it is not on the vote's voter list, the delegation is a dead end. |
| **Ballot box** | An ordinary open feed that an assembly names as a place where ballots and delegations count. |
| **Box keeper** | The party that runs a ballot box: it takes statements from voters and publishes them in its feed. |
| **Promise** | A box keeper's answer, signed with the box keeper key that the assembly file names, that it holds a signed statement file and that a dataset containing that file is in its log already or will be added by one of its next two index versions after a named entry. For an empty box the named entry is `none`. It is proof against that box keeper only when the box's log has those two index versions and still no such dataset, or when the named entry is not `none` and is not in the box's log. It says nothing about a vote's cutoff, and does not show that a voter saw the newest log. |
| **Closing statement** | The statement, signed by more than half of the keepers, that ends a vote. For each ballot box it names the last entry that counts, by its hash, in the way a freeze names its cutoff, or `none` for a box with no entry. |
| **Count** | The result of the counting rule for one vote: for each voter the path of their vote, the totals, and the votes each ballot carries. Anyone can make it again, and nothing signs it. |
| **Provisional count** | A count made with no valid closing statement in hand, on the ballot boxes as they are. |
| **Not cast** | Said of a voter whose vote, followed along delegations, reaches no ballot with a choice: the path ends at someone with no ballot other than `none` and no delegation in force, at a key that is not on the list, or in a loop. A withdrawn or expired delegation is not in force. It is not an abstention. |
| **Votes carried** | The number of voters whose vote ends at one ballot, its own voter included. |

## Which word wins

| Say | Not | Why |
| --- | --- | --- |
| volunteer | provider, node, peer (for a person) | "Provider" is Elephant's word. "Peer" means any BitTorrent peer. |
| holder | seeder, replica | A holder has the full dataset and has been seen. "Seeder" is BitTorrent's looser sense. |
| verified holder | tested copy, piece-checked peer | A verified holder passed this client's own block audit against its local copy. Elephant's tested copy is closest to a piece-checked peer. |
| dataset | chunk, bundle, shard | One torrent, immutable. |
| carrier item | chunk, fragment, part | A part is a slice of a split file. |
| key name | fingerprint, key ID | A workstream has a fingerprint. |
| part | chunk, piece | "Piece" is BitTorrent's 4 MiB unit. A part is a slice of a split file. |
| feed | channel, archive (for the stream) | The archive is the party. The feed is what it publishes. |
| index | catalog (for the log) | The catalog holds manifests. The index holds entries. |
| delete | remove, purge | A signed entry with a 30-day quarantine. |
| ask everyone to forget (on screen) | delete everywhere, remove from the network | A delete is a request. Nobody can promise that every copy is gone. |
| erase confirmation | proof of erasure, receipt | Someone who kept a copy can send one too. |
| shun | ban, block, mute | A ban sounds like a rule for everyone. A mute ends a Trombone membership. |
| retire | delete | A signed entry that stops wanting new copies but keeps existing copies seeding. Use delete for a takedown. |
| emergency erase | hard delete, purge | Co-signed, immediate. |
| local drop | delete (by a volunteer) | The volunteer's own act, not a signed entry. |
| eviction | deletion, swap | A client making room. Elephant's swap rule does not exist here. |
| succession | rotation (of the operator key by trustees) | Trustees replacing the operator key. |
| reader | member, subscriber | A member belongs to a Trombone workstream. Software that reads a format is also called a reader in ARCHITECTURE.md; for a private feed, a reader is a person. |
| freeze | revoke | A freeze stops a key from a cutoff. It does not replace it. |
| conductor | owner, operator (for a workstream) | "Owner" reads as the machine's owner. The operator holds an archive's operator key. |
| lease | claim, lock | A claim is what a peer says about its pieces. A lease expires and does not stop a second worker. |
| check | audit (of a result) | An audit tests another holder's stored copy. |
| mute | remove, delete, revoke (for a person) | A delete is a signed index entry. |
| sheet music | score, task list | A score decides placement. |
| hold (Glissando) | freeze, pause a lease | A freeze is a trustee notice. Outside Glissando, "hold" means having a dataset. |
| box keeper (proposed) | collector, teller | A collector receives erase confirmations. |
| promise (proposed) | receipt | A receipt sounds like proof that a ballot counts. A promise can be broken. |
| assembly (proposed) | group (in a file or an identifier), section, electorate | A group size and a `group` entry belong to private feeds. A section is a Trombone circle. |
| keeper (proposed) | trustee, admin | A trustee holds a feed's trustee key. |
| voter (proposed) | member | A member belongs to a Trombone workstream. |
| votes carried (proposed) | weight, voting power | A weight is a number on an add entry. |
| not cast (proposed) | abstained, lost, spoilt | An abstention is a choice a voter signed. |
