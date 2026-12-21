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
- **State is a directory.** Datasets live in one folder beside a small state file. The state file is a cache: delete it and the client rebuilds it by rescanning the folder.
- **Unprivileged.** It runs as a normal user, opens one port, asks the router for a port mapping, and writes only inside its own folder. It refuses a non-empty folder it did not create.
- **No self-update.** The binary never replaces itself, so no update channel can wipe disks. Formats are versioned, clients ignore fields they don't know, and the protocol is kept small enough to freeze. Volunteers fetch a new release from GitHub when they choose.

| Command | Who runs it | What it does |
| --- | --- | --- |
| `trumpet follow <address> --space 200G` | Volunteer | Stores and seeds a share of the feed |
| `trumpet drop <dataset>` | Volunteer | Erases one dataset at once and never fetches it again |
| `trumpet publish <dir>` | Archive | Cuts a directory into datasets, appends them to the index, signs, seeds |
| `trumpet retrieve <feed or dataset> <path regex> <dest>` | Anyone | Fetches matching files under their original names, joining split parts |
| `trumpet survey <address>` | Anyone | Crawls the swarms and reports copies per dataset |
| `trumpet rebuild <address> <dir>` | Anyone | Restores every file to its original name |
| `trumpet keys` | Archive, trustees | Creates keys and signs statements offline |

`follow` takes `--only` and `--skip` with collection names. A volunteer can decline a collection but cannot pick datasets by popularity, which would leave obscure data with no copies. Each followed feed has its own disk budget, so one feed cannot crowd out another.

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
| `new-feed-key` | `feed-key=<public key>` | Exactly one, by the operator key in force before this statement | Names the feed key from this point in key history. The new key must differ from the old one. |
| `new-trustee` | `trustee=<new key> replaces=<old key>` | Exactly three distinct current trustee keys | Replaces one current trustee key. `replaces` must be current; `trustee` must not equal any other remaining trustee key. The set still has five keys. |
| `new-operator-key` | `operator=<new key> activation=delayed` or `activation=immediate` | Exactly three distinct current trustee keys for `delayed`, or exactly four for `immediate` | Starts a 30-day succession with the old operator's veto in the three-signature form, or replaces the operator key at once in the four-signature form. The new key must differ from the old operator key. |

The signers are checked against the keys in force immediately before the statement, not against the keys it introduces. `activation` is in the body, so the delayed and immediate forms have different Statement IDs even when they name the same operator key and carry the same signers. TOOT-72 specifies the full timer, veto and pending-replacement state tables without changing this envelope. The example uses the immediate four-signature form so that the next statement can be signed by the new operator key.

The common body and signature lines also carry later kinds. Freeze, veto and fork add their own kind-specific fields and signer rules; an emergency erase can put its operator and trustee co-signatures on the delete entry body using the same signature-line encoding. Carrying an unknown kind is not permission to guess its meaning: an unknown kind that could change key state makes the later key history unverifiable and bootstrap fails closed.

### Key history and the current feed key

The root is sequence 0 of the feed's **Key history**. Sequence 1 must be `new-feed-key`, must name the root Statement ID as `previous`, and must be signed by the operator key in the root. This is how the first feed key is named; the root itself deliberately does not name it.

Every later statement must have the next sequence number and the preceding valid statement's ID. A client verifies the complete gapless chain before it uses a current key. A statement that skips a sequence, points at another parent, names another feed, has an unauthorized signer, or has the wrong signature count is not part of the valid history.

For each valid statement, the client applies the statement to the key state produced by the statements before it. The current feed key is the key named by the last valid `new-feed-key` statement whose signer was the operator in force at that point, subject to the compromise rules defined by TOOT-72. Replaying an old feed-key statement therefore has no effect: its sequence is already occupied and it cannot extend the head of the history.

Two different valid statements with the same sequence and parent are a fork in key history. A client must not pick one by arrival order, hash order or the greater number of signatures. Bootstrap stops because it cannot establish a unique current feed key; TOOT-72 defines how a live follower handles such a conflict. A partially signed statement is not a fork: signatures for one Statement ID may be unioned until the required count is reached.

### Publishing statements in BEP 44

A key statement is published under each signer's DHT key as a BEP 44 mutable item. The item's bencoded `v` is one byte string containing the complete statement file, including the signature lines available to that publisher. The BEP 44 signature is a transport check made by that signer's key. The signatures inside the file are the lasting, offline authorization checked again when the statement travels in the index. Neither replaces the other.

The BEP 44 sequence number is independent of the key statement's `sequence`; TOOT-35 specifies the DHT keys and salts. A statement's file bytes, not a re-encoding, are what goes into `v`.

BEP 44 allows at most 1000 bytes in bencoded `v`, not in the raw file. A statement of 100 to 996 bytes therefore has a four-byte bencode prefix (`NNN:`). Every statement intended for the DHT is limited to 996 raw bytes. The largest version-1 kind, with a 20-digit sequence, is:

| Kind and signature count | Raw statement file | Bencoded `v` |
| --- | ---: | ---: |
| `new-feed-key`, one operator signature | 417 bytes | 421 bytes |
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

Statement ID: `72y4ahcmibsebydlhkep5ogjv6jyofxvjzhitmzsgldphwpfjoqa`

File bytes: 398

```text
trumpet-statement 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq sequence=4 previous=yukjvkjk446swxvwazf4kdiil46ztyii7fpdqr3oezassbqo4osa kind=new-feed-key feed-key=klmtavwbtnekb2qkjtjg7hxp72gxwupf7jmbb3f6ozxr2kh2ztzq
signature vzzdtkikkdnd6jiwwpd2g5us2l6muwn5dwqxunszi3aekelexzla lsdsszfxvj56e3lh42t5qeynbwmhdd57faubcddumncnqxphuyaua24bgxgqysd5n4ozmqpbszxud4lkorfwihcbyi6mzpgkifqtkci
```

## Index and datasets

The index is an append-only log, published as a torrent that every follower seeds.

- **Segments.** The log is cut into segments. A new version adds a segment and never changes old ones, so an update is one small download.
- **Signed entries.** Each entry is signed by the key allowed to make it: add (feed key), or retire, delete and void (operator key). Each entry also carries the hash of the one before it, so one hash pins the whole history up to that point.
- **Weights.** An add entry carries the dataset's ID, name, size, collection and weight. The weight is the archive's only steering control: a collection at weight 2 gets about twice the copies. Nothing is ever dropped automatically; when capacity is short, copies thin out by weight.
- **Self-proving.** The index torrent carries the root statement and every key statement since, so any copy of it proves its own authenticity.

Datasets are fixed groups of files from one collection, published as ordinary public BitTorrent v1 torrents with 4 MiB pieces. A dataset has at most 10 GB and 10,000 files, is never changed, and is the unit a client holds. Its ID is its torrent's info hash. Its files are stored under their SHA-256 hashes, and a manifest maps those hashes back to original paths. The exact layout, packing rule, catalog and `publish` inputs are below. Where this section differs from Elephant, this section wins.

### Dataset layout (question 1)

Trumpet keeps Elephant's layout:

- A stored file lives at `<first two hex characters of its SHA-256>/<full SHA-256>`, with lower-case hex. The original name never appears in a torrent path.
- A file named `manifest` at the torrent root maps hashes to original paths, relative to the **collection root**, in `sha256sum` format.
- Two paths with the same content are two manifest lines and one stored file. This deduplication happens inside one dataset only. A new dataset always carries the bytes for every file its manifest names, so one dataset can be restored alone.
- The **torrent name** is the collection name, a hyphen and a six-digit sequence number, such as `gutenberg-000042`. Sequence numbers start at 1 and increase by 1 per dataset in a collection, in the order datasets are sealed. They are never reused, including after a retire or delete. A collection name must be one safe path segment: non-empty, no `/`, `\`, NUL or control character, and not `.` or `..`, and not the reserved name `catalog`. The sequence is always the final `-NNNNNN`, so the collection is recoverable from a torrent name alone.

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

A catalog cannot contain its own manifest, so it is never listed in the segment it covers. Each `publish` run appends at most one data segment and then at most one catalog segment. The catalog segment lists the catalogs for the data segment immediately before it; a segment with no ordinary add entries needs no catalog. The catalog add entry is therefore in the following segment, and a catalog never needs to name itself.

A catalog's weight is the largest weight among the datasets it covers, so path lookup is at least as available as the data it describes. Catalogs are placed, audited, rescued and evicted like any other dataset. `rebuild` and ordinary path restoration ignore the reserved `catalog` collection.

If one segment's copies do not fit one catalog dataset, they are packed into several catalog datasets by the same deterministic rule, and all are listed in the following segment. If a copied manifest would need to be split to fit a catalog, publish refuses with an error. At the production cap this cannot happen for a dataset within the file cap on a supported filesystem.

### Publish inputs and the archive's working directory (question 10)

**Question 10 needs the maintainer's explicit answer. This proposal recommends the command line and hard-link behaviour below.**

The proposed command is:

```
trumpet publish <dir> [--collection <name>] [--weight <n>]
                      [--work-dir <path>] [--feed-key <file>]
                      [--root <file>] [--key-statement <file>]...
                      [--copy]
```

- `<dir>` is the collection root. `--collection` defaults to the base name of `<dir>`. `--weight` defaults to 1.
- `--work-dir` defaults to `./trumpet-work` in the current directory. Publish refuses a work directory inside `<dir>`, so the next run cannot ingest its own output.
- `--feed-key` is required and names the online feed key that signs the add entries and the DHT record. The key is never copied into the work directory.
- `--root` names the root statement. It is required on the first publish and optional afterwards, because publish keeps it in the index. Every index version carries the root statement and all key statements so far.
- `--key-statement` is repeatable and names pre-signed key statements to add to the index. Statements already carried by the index are kept.
- `--copy` chooses copying instead of hard links, as described below.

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
4. **Rescue.** A dataset seen with fewer than 3 holders for a week becomes a rescue. The ramp uses `u` directly, not the weighted score: on day `d`, a client joins when `u <= d / 100`. The ramp prevents a stampede.
5. **Audit.** A holder checks another holder by requesting one random 16 KiB block and comparing it with its own copy. It counts one verified holder per IPv4 /24 or IPv6 /32.
6. **Eviction.** A client evicts its worst-scoring dataset only when it needs the space, only if it verified 5 other holders that week, and at most 5% of its budget per week. It downloads the replacement first, using the reserve defined below.

Holder counts come from DHT peer lookups averaged over 7 days. DHT announcements lapse unless renewed, so a client online two hours a day counts as a fraction of a copy.

Forged peer counts can delay a rescue. They cannot change scores and cannot trigger an eviction, which relies only on audits the client ran itself.

### Score, fill and the reserve

This is the TOOT-43 design proposal. It becomes the settled placement rule when its pull request is approved and merged. The score arithmetic is exact. Questions 3, 4 and 6 need the maintainer's explicit written answer on the pull request; each recommendation below is used in the worked fill example, but is not a decision already taken. Questions 5 and 6 also quote TOOT-40 and TOOT-25, which are not approved, so those two answers are pending as well.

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

The weight is the numeric weight on the dataset's add entry. TOOT-25 has not approved its encoding or allowed range, so that part is pending. The arithmetic requires a positive, finite weight; TOOT-44 must use TOOT-25's eventual type and range and reject a value outside it, never clamp it or silently substitute a default. The worked examples use integer weights 1 and 2.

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

#### 3. Fill, exactly (maintainer decision required)

**The maintainer must choose stop or skip on the pull request. The recommendation is stop.**

Fill is a pure function. Its inputs are the candidate set, the budget `B` in bytes, the reserve `R` in bytes, and `A`, every other byte charged to this feed under question 5. `A` includes the index, metadata, quarantine and held datasets outside the candidate set, with shared charges counted as question 5 says. It excludes bytes staged in the reserve: those are already covered by `R`, and subtracting them again would count them twice. It also excludes the candidate datasets themselves. The space available to the wanted set is:

```
S = max(0, B - R - A)
```

A dataset's size is its add entry's `size` in bytes, the logical dataset size under the size cap. It is not the `.torrent` size or a filesystem allocation size.

With the recommended stop rule, fill is these numbered steps:

1. Build the candidate set exactly as question 6 says. If it is empty, return an empty wanted set.
2. Compute `u` and score for every candidate, then sort by score ascending, with equal scores ordered by lower raw dataset ID first. No holder count, popularity or other client's score is an input.
3. Compute `S` as above and set `remaining = S`. The wanted set starts empty.
4. Visit candidates in that sorted order, once each:
   - if the candidate's size is at most `remaining`, add it to the wanted set and subtract its size from `remaining`;
   - otherwise stop immediately and do not consider any later candidate.
5. Return the wanted set. Any unused part of `S` stays unused. Fill writes nothing, removes nothing and changes no seeding state.

Stopping makes the selected candidates a prefix of the score order, cut off by the first dataset that does not fit. A later small dataset cannot buy its way in because an earlier, better-scoring dataset did not fit. This preserves the intended weight-based rendezvous choice as closely as a byte budget allows. The cost is unused space: after the first failure, later candidates are ignored even when one would fit.

The alternative, **skip**, changes step 4's second branch to “skip this candidate and continue with the next one”, stopping only at the end of the list. Skip uses more of the budget, but it favours small datasets: a small dataset gains a chance whenever a larger, better-scoring dataset fails. Across clients that gives small datasets more copies than their weight alone would give, contrary to the purpose of weight. Stop is recommended for that reason, not because it wastes less space.

##### Worked fill example

This example uses the recommended stop rule, a 40 GB budget, a 10 GB reserve and `A = 0`, so `S = 30 GB`. Six candidates are already in score order. Sizes are decimal GB.

| Order | Score | Size | Fill action | Remaining after action |
| --- | ---: | ---: | --- | ---: |
| d1 | 0.10 | 8 GB | take d1 | 22 GB |
| d2 | 0.20 | 12 GB | take d2 | 10 GB |
| d3 | 0.30 | 14 GB | does not fit: stop | 10 GB |
| d4 | 0.40 | 4 GB | not considered | 10 GB |
| d5 | 0.50 | 6 GB | not considered | 10 GB |
| d6 | 0.60 | 2 GB | not considered | 10 GB |

The wanted set is `{d1, d2}`, using 20 GB. The other 10 GB of fill space stays unused, and the 10 GB reserve remains untouched.

Under the skip alternative, fill would take d1 and d2, skip d3, take d4 and d5, and skip d6 because no space is left: `{d1, d2, d4, d5}`, using 30 GB. That fits more data, but d4 and d5 are held while the better-scoring d3 is not, which is the small-dataset bias described above.

#### 4. The reserve (maintainer decision required)

**The maintainer must choose the reserve rule on the pull request. The recommendation is one size cap, inside the budget:** `R = 10,000,000,000 bytes`. Fill uses `B - R - A`, not `B - A`; the reserve is headroom within the budget, normally free but available to stage a replacement, not a charge added on top.

A fixed size cap can stage any one dataset, because no dataset can exceed that cap. It does not depend on the current index or on which candidate comes next. The cost is that 10 GB is unavailable to fill even when every listed dataset is small.

The alternatives are:

- **Largest listed dataset.** This wastes less for a feed of small datasets, but a later, larger dataset can increase the reserve after the disk is full, leaving no room to stage that dataset. The transition rule would have to be specified.
- **Next candidate.** This needs a fixed-point rule, because the reserve determines the wanted set and the wanted set determines the next candidate. It is also unstable as scores and filters change.
- **Reserve on top of `--space`.** Fill could use the whole budget and the client could write `B + R`. That breaks the volunteer's disk allowance and is not recommended.

With the recommended rule, the smallest accepted budget is:

```
R + one size cap + M = 20,000,000,000 bytes + M
```

`M` is TOOT-40's metadata allowance. If `--space` is below that value, `follow` refuses to add the feed and explains the minimum; it performs no fill, dataset download or eviction for it, and leaves existing data alone. A budget equal to the minimum is accepted. The fixed minimum makes room for one largest possible dataset plus a reserve that can stage its replacement. TOOT-40 must supply `M` and approve the same minimum before this is settled.

#### 5. What the budget counts (pending TOOT-40 approval)

TOOT-40 has not approved its question 7. TOOT-43 uses its recommended answer provisionally: **the budget caps everything the client writes for the feed, with the reserve inside that cap**, not datasets alone. In that answer, the charges are:

- held dataset folders at logical file size, including catalog datasets, whether listed or not; a dataset shared by several feeds counts in full against each feed; an unlisted held dataset stays charged to the feed that last listed it, or to every remaining feed if that feed is gone;
- quarantined datasets and partial downloads, with the sharing rule above;
- the index, torrent metadata, DHT record, key statements and per-feed state;
- a full share of the client-level marker, client ID, logs, eviction ledger and control files, plus unknown files found in the data directory;
- the reserve as headroom within `B`, not as an additional write.

Question 5 therefore supplies `A` to fill: every charge above except the candidate dataset folders and bytes staged in the reserve. Those staged bytes consume the reserve itself, so subtracting them again would leave the volunteer's disk underused. If TOOT-40 approves a different answer, `A` changes but the numbered fill steps do not. The dataset-only alternative would leave index, metadata, quarantine and partial downloads outside the volunteer's `--space` promise, so it is not recommended.

#### 6. Candidates and catalogs (maintainer decision required; TOOT-25 pending)

**The maintainer must confirm the candidate rule and whether catalogs may be filtered. The recommendation is below.**

A dataset is a candidate only when all three conditions hold:

1. Its status in the log state is **listed**. TOOT-25 owns the exact meaning of listed, retired, deleted and voided; that status table is not approved, so this condition is pending.
2. Its dataset ID is not in the volunteer's durable local-drop list.
3. Its collection passes `--only` and `--skip`. Apply `--only` first and `--skip` second, so a collection named by both is excluded. These flags filter collections, never popularity.

Catalogs are datasets, not special always-held objects. TOOT-30 already says that catalogs are “placed, audited, rescued and evicted like any other dataset”. The recommendation therefore scores them, fills them and rescues them like any other dataset. The reserved name `catalog` does not exempt them: `--skip catalog` excludes them, and `--only` excludes them unless `catalog` is one of the named collections. A catalog left unwanted by a filter change stays on disk until eviction, like any other dataset. `retrieve` can fetch catalogs from other peers, and `rebuild` continues to ignore them.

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
5. **Take down.** The operator key signs a delete entry, and each client stops seeding the dataset when it next reads the feed and erases it 30 days later. Nothing confirms that every copy is gone, and no takedown is possible once the operator key is lost.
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
| Trustees | 5 |
| Trustees needed to freeze a key | 3 |
| Trustees needed to replace the operator key | 3 with a 30-day delay and veto, 4 at once |
| Delete quarantine | 30 days |
| Emergency erase | Operator key plus 3 trustees |
| Feed check interval | 30 minutes |
| Rescue floor | Fewer than 3 holders over 7 days |
| Verified holders needed to evict | 5 |
| Eviction limit | 5% of budget per week |
| Audit block | 16 KiB |
| Self-check cycle | 30 days |
| Seed-and-leave threshold | 5 verified holders |

## Not yet specified

These are decided in principle but have no exact format. Do not invent one silently; propose it here first.

- The byte format of index entries and segments.
- The DHT keys and salts under which the record and key statements are published.
- The message peers in the index swarm use to pass the DHT record and stats to each other.
- The layout of the state file.
- How `survey` turns DHT lookups and audits into a count.

## Open questions

- TOOT-30: the dataset and catalog layout and the `publish` inputs are proposed above. The maintainer must answer question 2 (the skip rule) and question 10 (the `publish` command line and hard-link behaviour) in writing on the pull request before those parts of the design are settled.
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
