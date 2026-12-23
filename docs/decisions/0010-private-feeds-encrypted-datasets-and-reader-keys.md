---
title: "Private feeds: encrypted datasets and reader keys"
status: accepted
date: 2026-12-23
areas: ["private feeds","encryption","keys","class","index layout","recovery"]
---

# Private feeds: encrypted datasets and reader keys

This is the TOOT-101 design. It contains no production code and starts none. The maintainer answered its questions and accepted it on 2026-12-23; the [answers](#answers-from-the-maintainer) are worked in below.

## Two things to know first

1. **Encryption does not hide data from the people who are allowed to read it.** Each of them can copy, keep and pass on everything they can open.
2. **The encrypted copy can be kept forever, by anyone who ever fetched it.** Nothing can call it back. If a key leaks in ten years, everything that key opens is open from then on.

`trumpet` must say both, in plain words, before the first publish to a private feed and whenever a reader is added.

## Context

Today every dataset is public, and encryption is a stated non-goal. The maintainer wants a second kind of feed: for example, three friends who share the keys to one photo backup and trust each other with the photos.

The design has to fit what exists. Holders compare blocks with each other, so every holder needs the same bytes. Dataset IDs are content hashes, so a dataset can never change after it is published. Recovery has to work without Trumpet.

## Decision

1. `private` becomes the second defined class. Every dataset in a private feed is **encrypted** before it is packed.
2. Files are encrypted with [age](https://c2sp.org/age), one age file per original file. The archive picks one of age's two key types for the whole feed: **secure** (post-quantum) or **compat** (works with older `age` versions).
3. Each dataset has its own random **dataset key**. All holders store the same encrypted bytes, whoever can read them.
4. Dataset keys reach people in **key envelopes**, small age files in the index, encrypted to the **reader keys** of the people who may open them. Adding a reader adds an envelope and changes no dataset.
5. File names, hashes and real collection names are encrypted. The index itself stays readable, with random labels in place of names. Sizes, counts and timing stay visible.
6. Evicting a dataset, and telling the archive it may stop seeding, need verified copies on **two thirds of the group** instead of a fixed five.
7. Placement, audits, rescue, quarantine and every key rule stay exactly as they are. Nothing that decides what to store or erase ever needs a key.

## What a private feed is

- **The class is in the root statement**, so it cannot change later. An open feed cannot become private, or the reverse; that takes a new feed. `class=private` already fits the root format, so no root byte layout changes.
- **Everything is encrypted, catalogs included.** `publish` refuses to add an unencrypted dataset to a private feed.
- **Following still needs `--accept-class private`**, as for any class but `open`. `survey` has the same gate.
- **A holder needs no key.** `follow` stores and seeds encrypted bytes, and never asks for a reader key. The key can stay off the machine that runs all day, and decision 0008's rule that `follow` asks for no key still holds.
- **Only readers should follow a private feed.** Nobody should store encrypted files for strangers without knowing what they are. Nothing enforces this. `follow` says: "You cannot see what this feed holds unless you have a reader key. Do not follow it for someone you do not know."
- **It is not BitTorrent's "private" flag.** That flag turns off the DHT, which Trumpet depends on. Private feeds never set it.
- **One archive publishes, as in any feed.** Three friends who all want to add photos run three feeds, or one of them publishes for everyone.

**Reader** is this note's word for what the ticket calls a member. "Member" already means someone in a Trombone workstream. A reader is a person who holds a key; a holder is a client that stores a dataset. Either can exist without the other.

## Keys

| Key | One per | Kept | Opens |
| --- | --- | --- | --- |
| **Reader key** | Reader | By that person, with an offline copy | The envelopes encrypted to it |
| **Dataset key** | Dataset | Only inside envelopes. Trumpet never writes one to disk unencrypted | Every file in that dataset |

- Both are ordinary age identities of the feed's [key type](#two-key-types), as made by `age-keygen -pq` (secure) or `age-keygen` (compat).
- A reader key is not a feed, operator, trustee, family or module key, and must never double as one. It signs nothing and gives no authority.
- **Reading and authority are separate.** An operator or trustee cannot read the feed unless they are also a reader. A reader cannot publish, delete or freeze anything.
- `publish` needs only the readers' public keys. Someone who steals the ingest machine still sees whatever plain files are on it.

**A public key must be checked in person.** A secure public key is 1,959 characters, too long to compare by eye; a compat one is 62. The **fingerprint** of either is the SHA-256 of that text without a newline, in hex, so `printf %s "$key" | sha256sum` gives the same answer without Trumpet.

## Encrypting a dataset

`publish` encrypts first and packs second. The packer, the torrent and the outer manifest keep today's formats.

1. Choose the files for one dataset, by the usual order.
2. Make a new dataset key.
3. Encrypt each distinct file to that key, as one binary age file.
4. Write the name list and other metadata below, and encrypt each the same way.
5. Pack the encrypted files as an ordinary dataset.

The outer `manifest` therefore says nothing about the originals:

| Path in the outer manifest | What it opens to |
| --- | --- |
| `<SHA-256 of the encrypted file>.age` | One original file |
| `manifest.age` | The real manifest: original hash and original path, in `sha256sum` format |
| `names.age` | The **name list**: the encrypted file's hash and the original path plus `.age`, in the same format and with one line per manifest line |
| `collection.age` | The real collection name, one line ending in LF |
| `wholes.age` | The real wholes file, only when the dataset holds a part |

The two lists join by path: the name list says which stored file to decrypt, and the manifest checks the result. Paths in both obey today's path-safety rules, checked again after decryption. Because all of this is inside the dataset, the signed dataset ID covers it.

- **Size.** For an original of `p` bytes the encrypted file is `H + 16 + p + 16 × max(1, ceil(p / 65,536))` bytes, where `H` is 1,627 for secure keys and 168 for compat keys. For 10,000 tiny files that adds 16.6 MB or 2 MB. Both caps, the add entry's `size` and every budget count encrypted bytes. The metadata files count toward the file cap, so a dataset holds at most 9,997 distinct originals.
- **Split files.** The original is split first and each part is encrypted in its own dataset, under that dataset's key. Decrypt the parts, join them with `cat`, and check the result against the opened `wholes`. `publish` must choose parts that still fit the size cap once encrypted.
- **Not repeatable.** Keys are random, so encrypting the same files twice gives different dataset IDs. If `publish` is interrupted before its index is written, it throws the staged datasets away and encrypts again.
- **More disk.** The archive cannot hard-link the originals. Its work directory holds a full encrypted copy.
- **Knowing what is already published.** Publish skips a file by collection, path and original hash. For a private feed that list lives in the `state` cache, which is as private as the originals beside it. Rebuilding a lost cache needs a reader key, which should not be on the ingest machine. So `publish` stops when the cache is lost, rather than encrypting everything again under new IDs and labels. If no single reader can open everything, the others first hand that reader history envelopes, as files, for the rest. The reader rebuilds the cache on another machine from the index and the datasets, and carries the file back.

## Key envelopes

An envelope is a binary age file at `envelopes/<NNNNNN>.age` in the index torrent, numbered from `000001`. It is encrypted to the readers who may open the datasets it lists. Inside is a valid age identity file, so the `age` command can use it directly. Trumpet's own fields are comments:

```text
# trumpet-keys 1
# feed <root Statement ID>
# reader <fingerprint>
# reader <fingerprint>
# dataset <dataset ID>
AGE-SECRET-KEY-PQ-1...
# dataset <dataset ID>
AGE-SECRET-KEY-PQ-1...
```

The text is printable ASCII with LF endings. `reader` lines are sorted. Each `dataset` line is followed by exactly one key line, which starts `AGE-SECRET-KEY-1` in a compat feed. Unknown comment lines are ignored. Trumpet takes no key from an envelope whose version it does not know, and says so. One envelope holds at most 10,000 datasets.

- **Written before it is needed.** The envelope is on disk before the add entries it serves, and the same index version carries both.
- **Never encrypted to a newcomer alone.** An ordinary envelope goes to all current readers. One that shares older keys goes to the newcomer and to every current reader who can already open those datasets, so they see who has joined them. It never goes to a reader who was added without the history. Datasets with different readers therefore need separate envelopes; the `reader` lines of the old ones say who has what.
- **The reader list is the archive's statement, not proof.** An envelope does show how many keys it was encrypted to. If that differs from the number of `reader` lines, Trumpet warns.
- **An envelope gives no authority.** A key counts for a dataset only if it opens that dataset's `manifest.age`. A wrong or forged envelope can only fail to open something.
- **Position in the index.** New envelopes go after the new segments in a version block. A version may add only envelopes, which would repeat today's padding name, so in private feeds the padding file is `padding/<S>-<K>-<E>`, where `E` is the number of envelopes so far. Open feeds keep their layout.
- **Append-only.** A new index version must carry every held envelope byte for byte, or the client keeps the held index, as for entries. After a freeze of the feed key, envelopes in version blocks after the one holding the cutoff may go, like the entries there. But a history envelope there can hold the only copy of a reader's keys to older datasets. So the archive must carry over, as new envelopes, every one it published itself that still serves a surviving dataset, including those a reader made for it. It leaves out the thief's. The `state` cache records which are its own. A rebuilt cache cannot tell, so it counts every envelope it finds as the archive's: that may keep junk, but it never loses a key.
- **Forks.** A fork that adopts entries keeps the class and the key type of the feed it adopts, and clients refuse one that does not. Otherwise a "private" fork could carry an open feed's readable data. Its `envelopes/` starts with the old ones up to the cutoff, plus any later ones that the same rule carries over. A `feed` line may name this feed or one it adopts.

## Why age

| Check | Result |
| --- | --- |
| License | BSD-3-Clause for `filippo.io/age` v1.4.0 and the three modules it links: `filippo.io/hpke`, `golang.org/x/crypto` and, on amd64 only, `golang.org/x/sys`. The change that adds it repeats the check and keeps the notices |
| Rule 1 | A test program using it built for all eight targets with `CGO_ENABLED=0` and Go 1.26.0. It linked neither `os/exec` nor `net` |
| Stock tools | Two independent command-line tools, `age` (BSD-3-Clause) and `rage` (MIT or Apache-2.0). Secure feeds need `age` 1.3.0 or `rage` 0.13.0, or later |
| Published format | [Specified outside either program](https://c2sp.org/age). It checks integrity, and it does not name the recipients |
| Already here | Decision 0009 chose it for Trombone's stored files |

**Rule 8** says recovery works with stock tools, and bans new container and archive formats. This note reads age as a stock tool, and one age file per original as neither a container nor an archive. The outer layer stays a plain torrent with a `sha256sum` manifest, and split files still join with `cat`. The rule's text does not change.

### Two key types

| | **Secure** | **Compat** |
| --- | --- | --- |
| Keys | Post-quantum (`age1pq1...`) | X25519 (`age1...`) |
| Opens with | `age` 1.3.0 or `rage` 0.13.0, or later. Debian 13 ships `age` 1.2.1, which needs [an extra plugin](https://github.com/FiloSottile/age/tree/main/extra/age-plugin-pq) | Any of those, and older ones |
| Someone copies the data now and gets a quantum computer later | Protected | **Not protected** |
| Added to each file | About 1.7 KB | About 0.2 KB |
| Length of a public key | 1,959 characters | 62 characters |

- **The archive picks once per feed,** before the first publish. Trumpet explains the difference and suggests secure. It never picks compat by itself.
- **All reader keys and dataset keys in a feed have that type.** `age` itself refuses to encrypt one file to both, because the weaker key would undo the stronger. `publish` refuses a reader file with the wrong type in it and says whose key to replace.
- **No new field records it.** The key text and every envelope's header show the type, and the `state` cache remembers it.
- **Changing it takes a new feed.** What was published with compat keys can be copied and kept, so switching could not protect it.

### Recovery without Trumpet

With the index and the datasets from any BitTorrent client, a reader needs `age`, `sha256sum` and a shell. Saved as a script and run in a folder that holds `envelopes/`, the dataset's folder and `reader.key`, this restores one dataset into `out/`:

```sh
umask 077
id=<dataset ID>
dir=<dataset folder>                      # as downloaded; it holds the outer manifest
fail() { echo "stopped: $1" >&2; exit 1; }
work=$(mktemp -d "$PWD/work.XXXXXX"); trap 'rm -rf "$work"' EXIT
for e in envelopes/*.age; do age -d -i reader.key "$e" 2>/dev/null; done |
  grep -A1 "^# dataset $id\$" | grep '^AGE-SECRET-KEY-' | sort -u > "$work/key"
[ -s "$work/key" ] || fail "no key for $id"
unlock() { age -d -i "$work/key" "$dir/$(echo "$1" | cut -c1-2)/$1"; }
stored() { grep "  $1\$" "$dir/manifest" | cut -c1-64; }
unlock "$(stored manifest.age)" > "$work/manifest" || fail "manifest"
unlock "$(stored names.age)"    > "$work/names"    || fail "names"
mkdir -p out
while IFS= read -r line; do
  name=$(printf %s "$line" | cut -c67- | sed 's/\.age$//')
  [ ! -e "out/$name" ] || fail "out/$name is already there"
  mkdir -p "out/$(dirname -- "$name")"
  unlock "$(printf %s "$line" | cut -c1-64)" > "$work/part" || fail "$name"
  mv "$work/part" "out/$name" || fail "$name"
done < "$work/names"
whole=$(stored wholes.age)                # only a part of a split file has one
[ -z "$whole" ] || unlock "$whole" > "$work/part" || fail "wholes"
[ -z "$whole" ] || mv "$work/part" "wholes-$id"
cd out && sha256sum -c "$work/manifest"
```

For a split file, run it once for each part, then join the parts in order and check the result:

```sh
cd out && cat big.mov.part????of???? > big.mov && sha256sum -c ../wholes-<dataset ID>
```

The script tries every envelope, because each publish adds a new one. It stops at the first file that does not decrypt, and keeps no part of that file. It never replaces a file in `out/`; to start again, use an empty folder. Do not trust a file that the last line marks `FAILED`. It writes only this dataset's key to disk, in a private temporary folder that it removes at the end. It runs in `bash`, `sh` and `zsh`. It does not check paths for safety or handle names with escaped characters, so use it only on a feed whose archive you trust.

**What was tried.** On 2026-12-23, on macOS, with generated files:

- An empty file, a file in a folder with a space, a third file and a split file were encrypted by hand, once with secure keys and once with compat keys. Today's unchanged `trumpet publish --no-seed` packed them as three datasets under a `class=private` root.
- A second reader's key opened the three-reader envelopes. Both commands above were run as printed, in `bash`, `sh`, `zsh` and `dash`, with `age` 1.3.1. Every file came back identical, the split one included.
- With `age` 1.2.1, the version in Debian 13, the compat feed came back identical too, and the secure one was refused.
- With one byte damaged in a data file or in the manifest, the script stopped and kept nothing of that file. A key that was not in the envelope was refused.

- The [eviction order](#copies) was checked with a small model, for groups of three and four, over every order in which clients can stop, audit and erase. It never left fewer copies than the needed number. With today's order, which counts recent audits, the same model reached zero.

**What was not tried:** `rage`, a full-size dataset, the network, envelopes inside an index torrent, or `group` entries.

## What others can see

Assume the index, the envelopes and the encrypted datasets are public. DHT nodes see the info hashes people look up, and crawlers collect them. Keeping the feed address quiet helps, but it is not a lock.

| Fact | Visible to outsiders? | What the design does |
| --- | --- | --- |
| File contents, names, folders and original hashes | No | Encrypted |
| Real collection names | No | The index uses a **collection label**: `p-` and 16 random base32 characters, one per collection, such as `p-k3m7q2x5hd4w6tzn`. Torrent names follow from it. Catalogs keep the reserved name `catalog`, so clients without a key can still tell them apart |
| Which datasets belong together, and how many collections exist | Yes | Needed for `--only`, `--skip` and "later wins" |
| Exact size of every file, and how many there are | **Yes** | Nothing in the first version. A set of exact sizes can identify a known set of files. An archive that minds should combine files before publishing |
| That a dataset holds part of a split file | Yes | Only such a dataset has a `wholes.age`. Which parts belong together is not shown, but sizes and order suggest it |
| Weight | Yes | Use 1 for everything unless it matters |
| Content policy | Yes | Write a neutral one. It must not describe the contents or name anyone |
| When things are published, retired or deleted | Yes | Batching blurs it; nothing hides it |
| That the feed is private, and its public feed, operator and trustee keys | Yes | They are what clients verify |
| Number of reader keys, the key type, and when they change | Yes | An envelope shows how many keys it was encrypted to and their type, but not which keys |
| Size of the group | Yes | It is a plain number in the index, because clients without a key need it |
| IP addresses of everyone who holds or fetches | Yes | Unchanged from open feeds. For three friends, this is close to a list of who they are |

Trumpet's own log and errors must not print original names or keys, because people paste them into bug reports.

## Adding and removing readers

The archive decides who reads. It keeps a text file of public keys, one per line, in age's own recipients format, and names it on every publish. Names beside the keys are comments. The file is never published.

| Event | What happens | New data | Old data |
| --- | --- | --- | --- |
| **Reader added, from now on** | Their key joins the file | Readable | Not readable, unless another reader shares it |
| **Reader added, with the history** | Also, one or more new envelopes carry every earlier dataset key | Readable | Readable |
| **Reader removed** | Their key leaves the file | Not readable | **Still readable, for good** |
| **Reader leaves by choice** | The same. They may also stop following and erase their copy | Not readable | Still readable if they kept the key and a copy, or can fetch one |
| **Removed reader's client** | It may keep following and seeding. Nobody can stop it, and its copy still counts | Not readable | Still readable |

- **Removal works only forward.** It takes effect at the next publish, because each dataset has a new key. The `state` cache remembers the last fingerprints used, and `publish` says so when one has gone: "They can still read everything published before today."
- **Encrypting old data again does not help.** The old encrypted copy and its key are already out. It costs everyone a full download and creates a false sense of safety, so there is no command for it.
- **History is all or nothing.** A catalog lists every name in its segment, so its key goes only to someone who gets the whole history.
- **Labels last, so a real collection name can leak.** A reader who opens one dataset learns which name its label stands for. Someone added without the history can then tell which older datasets are in that collection, and a removed reader can tell which new ones are. They see no file names or contents. For a collection where that matters, start a new one.
- **Adding an old dataset again makes it new.** Its key and its catalog entry then go to every current reader, also those added without the history. `publish` says so first.
- **Any reader can pass a key on.** They could as easily pass on the files. No design prevents it.
- **A removed reader still knows the feed address,** and can watch sizes and timing. People who want to be rid of that start a new feed.
- **If the archive is gone,** no reader can be added through the feed. Any reader can still open the envelopes and encrypt the dataset keys to someone new with `age`. A successor operator or a fork gains authority, not reading: they must be a reader to give access to old data.

## Lost and stolen keys

| Event | Result | What to do |
| --- | --- | --- |
| One reader loses their key | They can read nothing, old or new | Make a new key and check its fingerprint in person. The archive, or any reader it asks, makes a new history envelope |
| **Every reader key is lost** | **The data is gone.** Clients go on storing, auditing and repairing bytes nobody can open | Nothing helps |
| A reader key is stolen | The thief can read everything encrypted to it so far | Remove it, add a new key, and tell the other readers what was exposed |
| One dataset key leaks | That dataset is open for good. No other is | Tell the readers |
| Feed key stolen | The thief can add junk and useless envelopes. They cannot read anything with it | As for any feed: void or freeze |
| Ingest machine stolen | The plain originals, the cache of names, and any reader key kept there | Keep reader keys off it |

**At least two reader keys.** `publish` refuses a private feed with only one. The second should be a **recovery key**: made once, printed or put on a drive, stored somewhere else, and never used day to day. The program can count keys; it cannot tell where they are.

**Old data needs two keys as well.** Two current keys do not help if only one of them opens the old datasets. So `publish` and every reader change warn when fewer than two current reader keys can open a listed dataset, and name the fix: a history envelope for another reader. The `state` cache knows which keys each envelope went to.

**Protecting a key file.** A reader key file is plain text with mode 0600. `age -p` can lock a backup copy with a passphrase, and stock `age` opens it again. Losing the passphrase loses that copy.

**Nothing measures keys.** Ten verified holders say that the bytes survive, not that anyone can still open them. Readers should try their backup key once a year.

## What changes for each part of Trumpet

| Part | In a private feed |
| --- | --- |
| **follow** | The class gate and the warning above. It stores, seeds and self-checks encrypted bytes, holds every envelope with the index, and needs no key. `--only` and `--skip` take labels |
| **retrieve** | Needs `--identity <file>`. The feed form opens the envelopes with a reader key. The dataset-ID form has no index, so there the file must already hold that dataset's key. Matching runs on the reader's own machine, against the opened manifest. Without a key it can still fetch the `.age` files |
| **rebuild** | Needs `--identity`. Restores to `<dir>/<real collection>/<path>`. It lists every dataset it could not open and exits with an error, because one of those may hold a newer version of a file. Each label must stand for one real name and each real name for one label, or it stops |
| **Output of both** | The restored files are plain files on that disk. Temporary downloads stay encrypted. A failed decryption or hash check deletes that output file |
| **Catalog search** | A catalog is an encrypted dataset in the `catalog` collection, with its own key. For each dataset it covers it holds copies of the opened `manifest`, name list, `collection` and `wholes`, under `<segment>/<torrent name>/`. Search downloads and opens it locally, and no search term leaves the machine |
| **survey** | Every number works without a key. "Below 5" becomes below the two-thirds number. Split files need catalogs, so without `--identity` their rows are unknown |
| **Audits** | Unchanged. Holders have identical bytes, so one block still compares with another |
| **Holder counts and rescue** | Unchanged, including the floor of three holders. Any client with all the encrypted bytes is a holder, reader or not |
| **Eviction** | Needs [two thirds of the group](#copies) as other verified holders, instead of five, and checks them again before erasing. The weekly allowance and a replacement first still apply |
| **Delete and quarantine** | Unchanged: 30 days, unseeded. A delete does not take back the key, which stays in the append-only index. Emergency erase and local drop also work as today, and only on copies held by clients that obey them |
| **Seed and leave** | The same two-thirds number, instead of five. The report counts encrypted copies and says nothing about keys |

## Small groups

### Trustees

**This note changes no key rule, threshold or root format.** The conflict is real, though:

- `trumpet-root 1`, the only root format today's code can write, needs exactly five different trustee keys. Three friends do not have five independent people.
- `trumpet-root 2`, already designed by TOOT-72, allows three to nine. It is not built; TOOT-69 carries it.

| Option | Effect | |
| --- | --- | --- |
| **Use `trumpet-root 2` with three or more trustees** | Two of three freeze a key, start a 30-day replacement or co-sign an emergency erase. All three replace a key at once | **Recommended.** A private feed with three or four trustees waits for TOOT-69 |
| Ask outsiders to be trustees | Works today with five. A trustee needs no reader key and cannot read anything | Good for any size of group |
| One person holds several trustee keys | The format cannot detect it. Whoever holds a majority of the keys acts alone, and losing one machine may lose them all | Possible, not recommended. `trumpet keys root` should warn against it |
| Lower the thresholds for private feeds | The same root would mean different things by class | Rejected |
| A new root format for one or two people, or no trustees | Changes who can replace a key | Not proposed. It needs its own ticket and the maintainer's decision |

In a group of three, one person usually holds the operator key and a trustee key as well. The numbers then mean fewer people than they seem to:

- That person and **one** friend can make an emergency erase.
- The other two can freeze the operator key at once, but the operator can veto a replacement. If they fall out for good, the two start a fork.
- If the operator dies, the other two name a successor after 30 days. If a trustee key is lost, nothing can be replaced at once any more.

### Copies

A fixed five can never be reached by three friends. So in a private feed two numbers follow the size of the group:

> **needed = two thirds of the group, rounded up, and never less than 2.**

| Group | 3 | 4 | 5 | 6 | 9 | 12 | 30 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Other verified holders needed | 2 | 3 | 4 | 4 | 6 | 8 | 20 |

- **What it decides.** A client may evict a dataset only when that many *others* hold it. `publish` says the archive may stop seeding once that many others hold every dataset it seeds.
- **Stop serving, check again, then erase.** With so few copies, a week-old audit is not enough: three friends who all need space could each count the other two, and all evict. So the last steps of an eviction change:
  1. Stop serving the dataset, but keep its bytes. The client closes its connections for it and answers no block request, **audits included**.
  2. Audit the others again. Only audits started after step 1 count.
  3. Erase if the needed number passed. If not, serve it again, and wait a random 1 to 7 days before the next try.

  Two clients that try at once each find the other gone, and both keep their copy. Of any clients that do erase, the last one to stop serving saw the needed number still serving after all the others had stopped. So that many copies are left, unless a holder disappears for another reason. The archive leaves the same way: `publish` stops serving, audits again, and only then says that it is safe to stop.
- **What the group is.** The number of machines that people have agreed will keep copies, counting the archive's own if it will stay. The archive states it, because a reader may hold two keys or no copy. Recovery keys do not count.
- **Where it is.** In a new kind of index entry that clients without a key can read. The offline operator key signs it, as for `retire`, so a thief with the feed key cannot change it. For a new feed it is signed as entry 1, before the first publish, because `previous` is then the root Statement ID:

  ```text
  previous=<entry hash> kind=group machines=<n>
  ```

  `n` is a decimal integer from 1 through 1,000,000 with no leading zero. The latest valid entry counts.
- **A larger number applies at once. A smaller one waits 30 days** on each client's own clock, because it makes eviction easier. This also gives trustees time to act if the operator key is stolen. Until then the client uses the largest number in force.
- **No number, no change.** Until a client has a `group` entry it uses five. The first publish takes the signed entry, and says how to make one if it is missing.
- **Older clients.** A client that does not know `private` would keep to five recent audits and skip the check before erasing, which is unsafe in a group of six or more. No release exists yet, so this can be ruled out: **the first release of `follow` must refuse a class it does not implement, whatever flag is given.**
- **It is a requirement, never evidence.** Each client still proves every copy with its own audits from the last 7 days, as rule 6 demands, and again at the end as above. Counts from anyone else still cannot cause an eviction. The audit target becomes the needed number plus one, or every other machine in the group if that is fewer.

What follows for a small group:

| Situation | Result |
| --- | --- |
| Three friends, all holding a dataset | One may evict it when they need the space, or the archive may stop seeding it. **Two copies are then left** |
| Two copies left | Rescue still starts below three holders. The third machine takes the dataset back when it has room. A rescue never evicts anything, so the two rules cannot chase each other |
| Two friends in one house | They count as one, because audits count one holder per network. A group of three where two share a network never evicts |
| A group of one or two | Never evicts and never gets the "you can stop" report. Rescue never ends, because it wants three copies. That costs a daily lookup for each dataset |
| A group of eight or more | Needs more than five, so it is stricter than an open feed. If the feed is much bigger than the members' disks, most datasets will never reach two thirds, and nothing is evicted |

**The cost.** With a group of three, two false or relayed audits are enough to talk a client out of a copy, where an open feed needs five. The 5% weekly allowance and the replacement-first rule still limit the damage.

## Threats

| Who | What stops them | What remains |
| --- | --- | --- |
| **A stranger or crawler** with the encrypted data | age, with a separate key per dataset | Everything marked visible above, and a copy kept until a key leaks |
| **Someone with a future quantum computer** | Post-quantum keys, in a secure feed only | **In a compat feed, everything.** In a secure one, a break in age or its algorithms |
| **A network provider** | Contents are encrypted | Which addresses share which torrents, when and how much |
| **A follower who is not a reader** | They hold no key | The same as a stranger, and their own legal exposure for data they cannot check |
| **A current reader** | Nothing but trust | They can copy and share everything they can open |
| **A removed reader** | New dataset keys | Everything they could already read, for good |
| **A thief with a holder's disk** | Encrypted data, and no key in the data directory | The feed address, sizes, and any files restored there |
| **A trustee or operator** who is not a reader | They hold no reader key | Their usual powers over the feed |
| **A thief with the feed key** | They cannot open old data, make a stranger's key work or change the group number | Junk, and envelopes that open nothing, until a freeze |
| **An archive that adds a reader in secret** | The key count shows in the envelope | The archive can hand over the files directly. Readers must trust it |
| **A lying client that says it erased a copy** | Nothing here | TOOT-102 designs what can honestly be said about that |

A private feed protects contents. It does not make anyone anonymous, and it is not a safe place for data that must one day be destroyed.

## Alternatives considered

- **Encrypt each file straight to the readers.** Adding a reader would change every file and every dataset ID. Rejected.
- **One shared key for the whole feed.** Removing someone would mean a new key for everybody, and one leak would open everything. Rejected.
- **Derive the key from the file's contents,** so equal files encrypt equally. Anyone with a copy of a file could then prove that the feed holds it. Rejected.
- **Encrypt the index too.** It would hide labels, weights and deletes, but not sizes or timing, which show in the swarms. Clients without a key could no longer verify or follow the feed, so reader keys would have to live on every always-on machine. Rejected.
- **Pad files to hide their sizes.** age has no padding. Padding the originals would need another field and a step that stock tools lack. Left out until someone needs it.
- **Send envelopes outside the index.** This hides the number of readers. But every new dataset would then need a delivery to each person, and a missed one looks like lost data. Rejected.
- **GnuPG.** It is installed in more places. It names its recipients unless told not to, has many modes to get wrong, and would be a much larger dependency. Rejected.
- **`openssl enc`.** It does not detect tampering. Rejected.
- **Encrypted zip or 7z files, or a backup tool's repository.** These are container formats, which rule 8 bans. Rejected.
- **A format of our own.** No stock tool could open it. Rejected.

## Consequences

- The number of verified holders that eviction needs becomes an input instead of a constant, and private feeds get the extra check before erasing.
- The non-goal "Access control or encryption" becomes a non-goal of the `open` class only.
- A private feed is mostly work in `publish`, `retrieve`, `rebuild` and the index layout. Of the parts that decide what to store or erase, only eviction changes.
- Trumpet gains one direct dependency when this is built.
- An archive needs disk space for a second copy of everything.
- Recovering a private feed needs `age` and a key, on top of the usual tools. A secure feed needs a recent `age`.
- Nothing here may delay `follow`, audit, rescue, eviction, `retrieve` or a release. Building it needs its own plan and tickets.

ARCHITECTURE.md lists the [existing rules that differ in a private feed](../../ARCHITECTURE.md#private-feeds-not-built). The plan must still add there: the part-size arithmetic for encrypted split files, the private fields of the publish `state` cache, and the exact command flags, including the offline commands that make a history envelope, sign a `group` entry and rebuild a lost cache. The names in this note are suggestions, except the envelope, `group` entry and encrypted-dataset formats.

## Answers from the maintainer

Given on 2026-12-23.

1. **Format.** `age`, with either key type. The archive picks secure or compat.
2. **Metadata.** The index stays readable, with random labels. Exact sizes and counts stay visible in the first version.
3. **Following.** `follow` works without a key.
4. **Trustees.** The rules stay as they are. Private feeds with three or four trustees wait for `trumpet-root 2`.
5. **Copies.** Two thirds of the group, not a fixed five.
6. **Backup.** `publish` refuses a private feed with fewer than two reader keys.
7. **Word.** "Reader".

These details follow from the answers. They were chosen here, and the main ones were put to the maintainer before the design was accepted: one key type per feed, secure as the suggestion, the `group` entry and the operator key signing it, rounding up with a least value of 2, the 30-day wait for a smaller number, the extra check before erasing, and leaving the rescue floor at three.
