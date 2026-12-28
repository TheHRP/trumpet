---
title: "Deletion honesty, erase confirmations and local shunning"
status: proposed
date: 2026-12-28
areas: ["deletion","wording","erase confirmations","index-swarm messages","shunning","private feeds"]
---

# Deletion honesty, erase confirmations and local shunning

This is the TOOT-102 design. It contains no production code and starts none. It is **proposed**: the maintainer's written approval is needed before it is merged, and the [questions](#questions-for-the-maintainer) say where the choice is open.

## Two things to know first

1. **Trumpet can erase your copy. It can only ask about everyone else's.** A signed delete is a request that well-behaved clients obey. Nothing makes the others obey it.
2. **A quiet copy cannot be found.** Someone who keeps the files and does not offer them looks exactly like someone who erased them. No message, check or count in this note changes that.

## Context

A signed delete stops seeding and erases after at least 30 days. An emergency erase skips the wait. A local drop erases one volunteer's copy at once. ARCHITECTURE.md already says that takedowns are "best effort and unconfirmed", but no document says what a person should read on the screen, and "delete" sounds like more than it is.

An archive that asks for a takedown also wants to hear back. An answer is useful when it comes from a friend in a private feed. It is dangerous when it looks like proof.

## Decision

1. **Every text keeps two things apart:** what this client did to its own disk, and what was asked of others. [Wording](#wording).
2. A volunteer may let their client send an **erase confirmation**: a signed message that says "I erased my copy after this entry". It is off by default. [Format](#the-erase-confirmation).
3. Whoever collects confirmations may run a **reverse audit**: a check whether the address that sent one still offers the dataset. It can show that a confirmation looks false. It can never show that one is true. [Reverse audit](#reverse-audit).
4. A person may **shun** an address: their own client exchanges no datasets with it for 30 days. The feed's index still flows. Only a person starts it, and no list is shared. [Shunning](#shunning).
5. **None of this decides anything about data.** Confirmations, silence and conflicts never affect an erase, an eviction, a rescue or a takedown. A shun does not affect a takedown either. It never causes an erase, but it can get in the way of making a new copy, as described [below](#what-a-shun-does-to-copies).

## Wording

The entry kind stays `delete`, and TERMINOLOGY.md keeps the word. What changes is what a person reads.

| Moment | Say | Never say |
| --- | --- | --- |
| The operator signs or appends a delete | "This asks everyone who follows the feed to forget `<name>`. Clients that obey stop seeding when they next read the feed, and erase their copy at least 30 days later. A client keeps its copy if another feed it follows still lists the data. Copies held by anyone else are out of reach." | "Deleted", "removed from the network", "taken down everywhere" |
| A trustee co-signs an emergency erase | "Emergency erase: this skips the 30-day quarantine. Clients that obey erase their copy as soon as they next read the feed, and cannot undo it. A client keeps its copy if another feed it follows still lists the data, is still waiting out its own delete, or cannot be read. Copies held by anyone else are out of reach." | "Erases every copy" |
| A client starts a quarantine | "The feed asked to forget `<dataset>`. Seeding stopped. Your copy is still on this disk and will be erased no earlier than `<date>`." | "Deleted" |
| A client has erased | "Erased your copy of `<dataset>` from Trumpet's folder." | "`<dataset>` is gone" |
| A volunteer drops a dataset | The line above, and "Trumpet will not fetch it again. Other people's copies are not affected." | |
| The operator looks at the answers | "7 erase confirmations, from 7 different keys. One machine can make many keys. This is not a count of people, of machines, or of the copies that are left." | "7 clients erased it", "7 of 12", a percentage, a progress bar, "complete", a green tick |
| Nobody answered | "No confirmations. That is normal, and it tells you nothing about who still has a copy." | "Nobody complied" |

"Erased" is itself a limited word. It means that the client removed the files from its data directory. It does not cover backups, disk snapshots, traces that recovery tools can find, or files that someone restored elsewhere with `retrieve` or `rebuild`. Help text for `drop` says so once.

In a private feed these lines show the label, not a real name, as [decision 0010](0010-private-feeds-encrypted-datasets-and-reader-keys.md) requires.

## The erase confirmation

### What it means

> The holder of this key says: after this entry counted on my client, I erased the copy in my data directory.

It is a statement, not proof. The signature shows which key said it and that nobody altered it. It does not show that it is true, who the person is, or that they have no other copy.

### Format

It is a text file in the [common statement encoding](../../ARCHITECTURE.md#common-statement-encoding), with its own first line, so its signature can never pass for a key statement or an index entry:

```text
trumpet-erase-confirmation 1
feed=<root Statement ID> dataset=<dataset ID> entry=<entry hash>
signature <confirmation key> <signature>
```

| Field | Meaning |
| --- | --- |
| `feed` | The feed whose entry asked for the erase |
| `dataset` | The erased dataset, 40 lower-case hex characters |
| `entry` | The delete in force on the client when it erased, or the void that cancelled the dataset's add |
| `signature` | Exactly one line. It covers the first two lines, as in every statement |

- **It holds no time, address, client ID, name, size or reason.** Each would help someone identify the volunteer, and the reader could check none of them. The collector notes when a confirmation arrived on its own clock.
- **There is no "still in quarantine" and no "I refuse" form.** The first would be a signed admission of holding data the feed wants gone. The second would invite pressure. Both cases are silence.
- **Unknown fields** may follow `entry` and are ignored. A reader rejects a version it does not know.

### The confirmation key

- It is an Ed25519 key that the client makes when the volunteer turns confirmations on, one **for each feed**. Two feeds cannot link a volunteer by it.
- It is stored in the data directory as `feeds/<feed address>/confirmation-key`, in the usual private key file format. It never doubles as any other key, gives no authority, and is never a reader key.
- **It is an exception to a rule.** Every other private key file lives outside the data directory. This one is inside because `follow` makes and uses it without asking for a key. Someone who copies the data directory can sign false confirmations with it, and nothing else.
- Losing it does no harm. The client makes a new one and looks like a different client.
- **Keys are free, so counting keys does not count people.** One machine can make a thousand.
- In a private feed two people can compare a key's text in person, and the collector can then label it with a name on its own machine. Without that step, a key is a stranger.

### When a client writes one

Only when all of these hold:

1. The volunteer turned confirmations on for this feed.
2. The dataset's status in this feed is `deleted` or `voided`, and the client held a complete copy when that entry first counted. A partial download is erased too, but it is not confirmed.
3. The client then erased it: at the end of the quarantine, by an emergency erase, or because the volunteer dropped it.
4. The store's delete function reported success, and the data directory holds no active, quarantined or partial copy.

The client writes the file after the erase. A crash between the two leaves silence, never a false confirmation. It keeps the file in `feeds/<feed address>/` for 90 days and then removes it. It removes it sooner if the entry stops counting or the client starts to fetch the dataset again. What was already sent cannot be called back, so **a confirmation can become outdated**.

A client that never held the whole dataset, evicted it or dropped it before the entry, or keeps it for another feed, writes nothing.

### How it travels

- **Over the index swarm**, as a BEP 10 extension message named `tr_erase_confirmation`. The payload is the exact bytes of the file. There is no wrapper.
- **Only a collector advertises the name.** That is a process whose person asked it to collect, normally the archive's running `publish`. A client sends to a peer that advertises the name, one message every 30 seconds while they are connected. It starts at a random place in its list, goes round once, and starts another round at a later feed check while the connection lasts. So a client with a long list makes progress, a confirmation the collector could not use yet is offered again, and the collector's limit is never reached.
- **Nobody relays them.** Relaying would spread the news that someone held the data, and would make flooding cheap. An archive that is offline hears nothing. The file can also be handed over by hand.
- **Anyone can pretend to be a collector.** A crawler in the index swarm can advertise the name and learn that an address held the dataset. That is the main cost to a volunteer and the reason the setting is off by default. The setting's text says: "Anyone in this feed's swarm can ask your client which deleted datasets it erased, and will see your IP address."

### What a collector accepts

In this order. A failure drops the message.

1. At most 1,280 bytes, at most 64 messages per peer address in 10 minutes, and the usual limits on malformed messages.
2. It parses, has a known version and has exactly one signature line, which verifies.
3. `feed` is the feed of this index swarm.
4. In the collector's own verified log, `dataset` is `deleted` or `voided` now, and `entry` is a delete of it that still counts or the void of its operative add. A void of a delete or of a retire is refused, because it restores data. So is anything about a listed or retired dataset. An entry the collector does not know yet is not an error, because the client offers the confirmation again later.
5. The same key has not already confirmed the same dataset. The recommended emergency procedure signs two deletes in a row, so the tally is per dataset and not per entry.

**Limits on the whole collector.** It keeps at most 10,000 confirmations per dataset, 1,000 per network group (IPv4 /24 or IPv6 /32) and 100,000 in all, which is at most 128 MB. When a limit is reached it drops new ones and says that the list is incomplete. Someone with enough networks can fill it with junk, and then real answers are missing. That costs information, never data. If a later entry or a freeze makes the delete stop counting, or the dataset is listed again, the collector drops its confirmations for it.

### Worked test vector

The key's seed is `SHA-256("trumpet TOOT-102 test vector: confirmation key 1")`. **It is public test material. Never use it.** The feed is the one in ARCHITECTURE.md's index test vector, and the entry is its entry 9, the emergency erase of dataset A.

```text
trumpet-erase-confirmation 1
feed=l5ytgesl7hhrzas34hugb3c7eecknymfadti5ngyvl7htlwxpfxq dataset=0000000000000000000000000000000000000001 entry=ooxxzzkt4gi4mbba2kyp52bij7aydmabrmu3eutfbtne2efiuopa
signature j7zikvke56nyqcezp2xknhi3c7lgagd454umxnc2ieuuvetpqjoa wm5gz724hgb4c3qbocerk3av32nlozezycdkaqyuuygs75nedr2rlkjyjoj7f32rw3v4cshyvcipyfwd4qclksyuwuxm445mfryyedi
```

| | |
| --- | --- |
| Seed (hex, test only) | `b23b1f07b973abd5f24fddef86fd30475a5886e6c463db0cf482be89998bdc47` |
| Signed bytes | 195, through the LF of the second line |
| Whole file | 362 bytes, SHA-256 (hex) `a5965412dfe506323af5f1eed2a29f2e877fe5922b2a6bf9d7aa21f7fe24df49` |
| On the wire | If the collector advertised ID 1: `0000016c`, `14`, `01`, then the 362 bytes |

## Reverse audit

An ordinary audit asks "do you still have it?" and hopes for yes. A reverse audit asks the same of an address that said no.

For each confirmation that came over the swarm, the collector picks up to three random moments in the next 30 days. The address to check is the sender's IP address with the listening port from its BEP 10 handshake. At each moment the collector makes one connection to it for the dataset's info hash. It claims no pieces and does not announce itself in the DHT.

The collector makes at most one such connection a minute in all, and one an hour to the same address. When more are due, it picks at random and skips the rest. A confirmation that was never checked is shown as **not checked**.

| What happens | Shown as | What it means |
| --- | --- | --- |
| No connection, or the peer does not know the dataset | **Nothing seen** | Nothing. An honest client, an offline one and a careful liar all look like this |
| The peer claims pieces of the dataset | **Conflict: still offered** | The address says it has data. A claim is not proof |
| The peer also returns a block that matches the collector's own copy | **Conflict: still served** | Someone at that address can get the data. They may be relaying it |

**The collector asks for a block only after an ordinary delete or a void, and only while it still holds its own copy to compare.** It keeps the block in memory and throws it away. After an emergency erase it never asks for content, because nobody should fetch that data again to check on someone else. It stops at the claim.

**A conflict is a question, not a verdict.** The screen names the address and the key, and always gives the harmless reasons with it:

- Another machine shares the address, or the address now belongs to someone else.
- The client erased its copy and later fetched the dataset again for another feed that lists it.
- Someone else passed on a confirmation that was not theirs. The message does not contain the sender's address, so a copy of it can arrive from anywhere. Putting the address in would fix this, but it would also create signed evidence that a certain address held the data. This note protects the volunteer instead.

So a conflict is evidence about an **address**, never about the person behind a key. Trumpet keeps no score, sends the result to nobody and suggests no action.

**What it cannot catch.** Anyone who confirms and then stops offering the data passes every check. So does anyone who offers it from another address. A reverse audit catches carelessness and broken clients. It does not catch a determined liar.

## Silence

Silence is the normal case, and it has too many causes to read anything into it:

| Cause | Still has a copy? |
| --- | --- |
| Confirmations are off, which is the default | Perhaps |
| The dataset is in quarantine. This lasts at least 30 days, from when *that client* first counted the entry | **Yes**, unseeded |
| The client is offline, or has not read the feed since | **Yes**, and it seeds again if it starts before it reads the entry |
| The client cannot complete a feed check, so the quarantine does not end | **Yes**, unseeded |
| Another feed the client follows still lists the dataset | **Yes**, and it seeds it, rightly |
| It is a stock BitTorrent client, or an old or changed Trumpet | Perhaps |
| It erased, but never met the collector while both were online | No |
| It never held the whole dataset, or evicted or dropped it earlier | No |
| Someone chose to keep it | **Yes** |

So for an ordinary delete the operator's screen adds: "Clients wait at least 30 days, so expect no answers before `<date>`. Many will come later or never." The date is 30 days after the entry was appended. A confirmation can come sooner, from a volunteer who dropped the dataset.

## Shunning

**To shun** is to tell your own client to exchange no datasets with one address.

| Question | Answer |
| --- | --- |
| Who decides | The person who runs the client, with a command, one address at a time |
| What is named | One IPv4 address, or one IPv6 /64, which is usually one home |
| What it does | In every dataset swarm, the client closes its connections with that address, opens none and accepts none. Audits and reverse audits included. It also sends it no erase confirmations |
| What it leaves alone | **The index swarm and the DHT.** Otherwise someone who shuns the only peers that have a new index would miss new datasets, deletes and emergency erases |
| How long | 30 days, then it ends by itself, because addresses move to other people. The person can end it sooner or shun again |
| Who learns of it | Nobody. The client does not announce it. The other side sees only refused connections |
| Where it is kept | In a file in the data directory. If the file is lost, the shuns are forgotten, and the client may not notice. The person can list the shuns in force |

**No automatic bans.** Nothing starts, extends or suggests a shun: not a conflict, not silence, not a failed audit, not a count. Two existing protections stay and are not shuns, because they are short, mechanical and say nothing about a person: ignoring a peer's extension messages for up to an hour after malformed ones, and the BitTorrent library's own refusal, until restart, of an address that sent corrupt pieces.

**No global blocklist.** There is no import, no export, no message that carries a shun, and no field for one in a feed. The operator and the trustees cannot shun on anyone's behalf. We cannot stop someone from writing a script around the command, but Trumpet gives such a list no format and no way to spread. A shared list would let one mistaken or hostile person cut a volunteer off from everyone, and would let a thief split a swarm.

**What it does not do.** It takes nothing back. The shunned person can change address, or get the data from anybody else. They can still read the index, also from this client.

### What a shun does to copies

**A shun never causes an erase.** A shunned address cannot be audited or counted, so this client only becomes more careful with what it holds:

- It is not a verified holder for this client. When a shun starts, the client removes the ledger entry for that address's whole network group, also in the middle of a stop-and-check. So an eviction, or the archive's seed-and-leave, gets harder and never easier.
- The holder samples miss it, so this client may join a rescue that it would otherwise have skipped.
- The shunned client cannot audit this one either, so it also keeps its copy longer.

**A shun can prevent a new copy.** This client cannot fetch from the shunned address, and that address cannot fetch from this client. If one of the two has the only copy that the other can reach, a rescue between them waits until the shun ends. In a small feed that is a real loss of safety, and the command says so before it starts.

In a small private feed a shun can also mean no eviction at all. With three machines, two others must pass. After one shun, only one can.

## Private feeds: who gets keys

Shunning an address and withholding keys are two different acts, and only the second concerns reading.

| Act | Who can do it | Effect on dataset keys |
| --- | --- | --- |
| **Shun an address** | Anyone, for their own client | **None.** Key envelopes travel in the index, which a shun leaves alone |
| **Remove a reader** | The archive, by taking their key out of its reader file | New datasets are not readable by them, from the next publish. **Everything older stays readable, for good** |
| **Ask everyone to forget a dataset** | The operator | **None.** Its key stays in the append-only index. Anyone who kept the encrypted copy and a reader key can still open it |

- **The archive alone decides, by hand.** `publish` never drops a reader because of a conflict, a missing confirmation or a shun. It also cannot connect them by itself: a confirmation key and a reader key are unrelated, and a holder need not be a reader.
- **Someone who no longer trusts a reader does both:** remove the reader for future data, and shun the address if they do not want to serve it. The screen repeats that old data stays readable.
- **History envelopes** go only to current readers, as decision 0010 says. A removed reader gets none.
- **Other readers cannot remove anyone.** They can shun, and they can ask the archive. Any reader can also still pass a key on.
- **Group size.** If the removed person's machine will no longer keep copies, the operator signs a smaller `group` number, which waits 30 days. Shunning never changes the number.
- **Not a safe place for data that must be destroyed.** Decision 0010 already says so, and confirmations do not change it.

## How it fits the delete paths

| | TOOT-51: delete, void and quarantine | TOOT-73: emergency erase |
| --- | --- | --- |
| Timing | Unchanged. At least 30 days on each client's own clock, ended by a completed feed check. Nothing here shortens it | Unchanged. Erased at the next feed read |
| Erase code | Unchanged. The erase never waits for a confirmation, a network or a collector | Unchanged. This note adds no third fast erase, and shunning erases nothing |
| Reports on screen | Use the wording above, with "no earlier than `<date>`" | Use the wording above, also in `keys entry cosign` |
| Confirmation | After the erase, not when the quarantine starts | After the erase, so perhaps within the hour. A client where the operator key is too new treats the entry as an ordinary delete and confirms 30 days later |
| Entry cancelled in time | The dataset comes back from quarantine. No confirmation was written | Usually too late. Confirmations for the cancelled entry are dropped, and a client that fetches the data again removes its own |
| Kept for another feed | No confirmation | No confirmation |
| Reverse audit | May compare one block | Stops at the claim |

TOOT-51 and TOOT-73 can be built without the rest of this note. Only the wording applies to them.

## Threats

| Who or what | What limits it | What remains |
| --- | --- | --- |
| **A client that confirms and keeps a quiet copy** | Nothing | **It cannot be detected.** The wording never claims otherwise |
| **A client that confirms and keeps seeding from the same address** | A reverse audit shows a conflict | It can switch address, or refuse the collector |
| **One machine with a thousand keys** | The screen counts keys, and says that they are not people, machines or copies. The collector's limits | A large, meaningless number, and real answers crowded out |
| **Someone who replays another client's confirmation** to make them look like a liar | A conflict names the address, lists this reason and has no automatic result | A person may still draw the wrong conclusion |
| **A crawler that collects confirmations** to learn who held deleted data | Off by default. No relay. No address, time or shared key in the message. The setting warns | A volunteer who turns it on shows their address and what they held. Someone who watched the swarm before the delete knew already |
| **Pressure on people who did not confirm** | Silence is the default and has many causes. There is no "refused" message | People can still pressure each other |
| **A stolen operator key** that deletes everything and collects the answers | The quarantine, and a freeze. No confirmation is sent before an erase | It learns nothing new during those 30 days, except from volunteers who drop the data themselves |
| **An operator who reads many confirmations as "gone"** | The wording, with no total and no percentage | They may believe it anyway |
| **A campaign to shun an honest volunteer** | No shared list, one address at a time, 30 days | Each person who joins in does stop serving them. The others still do |
| **Someone tricked into shunning many holders** | A shun never causes an erase. The index and the DHT still deliver new entries and freezes | No evictions, and new copies that wait or fail, until the shuns end |
| **A removed reader** | New dataset keys | Everything they could already read, for good |
| **A thief with a volunteer's disk** | Confirmation files go after 90 days | The confirmation key and the shunned addresses. The disk already shows which datasets were dropped or deleted |

## Alternatives considered

- **No confirmations at all.** The simplest and safest choice for volunteers. A small group of friends then asks each other in person, which works. Rejected because the ticket asks for the message. Off by default stays close to it.
- **On by default.** More answers, but it would expose people who never chose it.
- **Put the sender's address or a fresh challenge in the message.** An address stops replays but creates signed evidence against the volunteer. A challenge does not stop someone who relays it live. Rejected.
- **Send only to a peer that proves it has the feed key.** This keeps crawlers out. It needs a second message and a use of the feed key that nothing else has, and a thief with that key gets in anyway. Left as a [question](#questions-for-the-maintainer).
- **Publish confirmations in the DHT.** An offline archive could read them later, and so could everyone else. Rejected.
- **Proof of erasure.** No method exists that a client could not cheat by copying the data first. Rejected.
- **Shun by confirmation key.** A key appears only in confirmations and a new one is free, so there is nothing to refuse. Rejected.
- **Shun until further notice.** Addresses change hands, so the next person would be punished. Rejected.
- **Automatic shuns after several conflicts.** Conflicts can be staged against an honest volunteer. Rejected.

## Consequences

- Screens and help text become longer and less comforting.
- There is one new small signed format, one new index-swarm message, one new key per feed for people who opt in, and one new file for shuns. No existing format changes.
- The rule that a seeding client answers the first block request of *every* incoming peer gets one exception: a shunned address.
- An operator gets a list of what people say, and no answer to "is it gone?", because there is none.
- Nothing here may delay `follow`, TOOT-51, TOOT-73 or a release. Building confirmations or shunning needs its own tickets.

Before code, ARCHITECTURE.md must still get: the new files in the data directory layout and loss tables, the byte layout of the shun file, how a collector stores confirmations and results in its work directory, and the command names and flags.

## Questions for the maintainer

Each has a recommended answer, which the text above already uses.

1. **Are confirmations off by default in every feed, private ones included?** Recommended: yes. In a group of friends, turning it on is one flag.
2. **May any peer in the index swarm collect them?** Recommended: yes for the first version, with the warning. The alternative is the feed-key proof above.
3. **Does a client confirm only a finished erase, and stay silent during the quarantine?** Recommended: yes.
4. **Does a reverse audit never ask for content after an emergency erase?** Recommended: yes, although it makes that check weaker.
5. **Does a shun name an address and always end after 30 days?** Recommended: yes.
6. **Is "ask everyone to forget" the phrase on screen, while the entry kind stays `delete`?** Recommended: yes.
