---
title: "Open votes with delegation on ballot-box feeds"
status: proposed
date: 2026-12-31
areas: ["votes","delegation","Brass family","module boundaries","keys","index-swarm messages","privacy"]
---

# Open votes with delegation on ballot-box feeds

This is the TOOT-172 design. It contains no production code and starts none. It is **proposed**: the maintainer's written approval is needed before it is merged, and the [questions](#questions-for-the-maintainer) say where the choice is open.

**The recommendation is to build this later, and only if a real group asks for it.** The [last section](#recommendation-build-later) has the conditions and the tickets. Nothing here may delay the core work, the first release (TOOT-77) or the post-quantum tickets (TOOT-160 to TOOT-167).

## Four things to know first

1. **Every ballot and every delegation is public and permanent.** Anyone can see how each voter voted, whom they followed and each time they changed their mind. Copies cannot be called back.
2. **This is not for government elections or any other high-stakes vote.** Such a vote needs a secret ballot, and this design has none. [Sources](#not-for-elections).
3. **The result is advice.** It deletes nothing, changes no key and moves no data. `trumpet` never parses it or acts on it.
4. **Whoever keeps the voter list decides who the voters are.** Keys are free to make. No signature, log or count can tell one person with ten keys from ten people.

## Context

In a [liquid democracy](https://en.wikipedia.org/wiki/Liquid_democracy) each voter either votes on a question or lets someone they trust vote for them, and can take that trust back at any time. The maintainer asked on 2026-12-31 whether a group could hold such votes, in the open, on top of Trumpet's signed logs and volunteer storage.

**The first use is Trumpet itself:** volunteers vote on what an archive should keep, or delegate that vote. Co-ops, clubs and open-source projects that already vote in the open come second.

| Trumpet has | What it gives a vote | What it does not give |
| --- | --- | --- |
| A signed, append-only log that volunteers hold and audit | A record that anyone can count again after the people who ran the vote are gone | A log has one writer. A vote has one writer for each voter |
| Statements where a later one replaces an earlier one | A ballot or a delegation that its voter can change | A way to know that nobody is hiding the later one |
| A freeze cutoff signed by a majority of trustees | A way to say "the vote ended here" | A clock. The signers decide what was in time |
| Keys as the only trust root | Nobody can forge a voter's ballot | Any idea of who is a person |

The log and the storage carry over with no change to `trumpet` at all. The three hard parts of a vote are who may vote, when it ends and what pressure does to voters. Trumpet solves none of them, and neither does this note. It only says who has to be trusted for each.

## The design in short

A ballot box is an ordinary open feed. Voters sign small text files. Box keepers publish them with `trumpet publish`. A majority of keepers sign where the vote ends. After that anyone with the feeds can count, with stock tools.

```mermaid
flowchart LR
    K["Keepers<br/>sign the voter list,<br/>open and close a vote"] --> V["Vote<br/>question, options, topic,<br/>pinned voter list"]
    P["Voter<br/>voting key"] -- "ballot or delegation,<br/>index-swarm message" --> B1["Ballot box 1<br/>an open feed"]
    P --> B2["Ballot box 2"]
    P --> B3["Ballot box 3"]
    B1 -- "promise" --> P
    K -- "closing statement:<br/>one cutoff for each box" --> C["Count<br/>anyone, any time after,<br/>same result"]
    B1 --> C
    B2 --> C
    B3 --> C
    V --> C
```

| Who | Does what | Holds |
| --- | --- | --- |
| **Keepers**, five to start with | Sign each version of the voter list. Open a vote. Close it. Each act needs a majority | A keeper key each, offline |
| **Voter** | Signs ballots and delegations | A voting key, made for this assembly only |
| **Box keeper**, three to start with | Runs one ballot box: takes statements from voters, answers each with a promise, and publishes them in a feed of their own | The feed's keys as today, and a box keeper key for promises |
| **Anyone** | Follows the ballot boxes, checks them, counts | Nothing |

A majority of keepers is more than half of them, which is 3 of 5. It has nothing to do with a feed's trustees.

An **assembly** is the voters that one set of keepers keeps a list for. An unsigned assembly file names the keepers' keys and, for each ballot box, the feed and its box keeper's key. Its hash is the Assembly ID, as a root statement's hash is a feed's identity. Everything a count uses must verify back to that hash.

### The files

Every key is a composite key and every signature a composite signature, as [Post-quantum signatures](../../ARCHITECTURE.md#post-quantum-signatures-not-built) defines them (TOOT-159, [decision 0013](0013-composite-ml-dsa-65-and-ed25519-signatures.md)). That design is accepted and not built. Every file uses the common statement encoding. The lines below are **sketches for sizing and for the counting rule. They are not formats of record.** The first build ticket proposes exact bytes in ARCHITECTURE.md, as rule 10 requires. Each sketch shows the magic line and the body line. The signature lines that follow are left out.

Two things in the sketches are for that ticket to settle:

- **Repeated fields.** `keeper`, `box`, `option` and `cutoff` occur more than once, as `trustee` does in a root statement. The common encoding allows that for `trustee` only. The format ticket either widens that exception or names a list file by its hash.
- **A box is named by its root Statement ID**, not by its whole feed address. The feed key hint in an address can be replaced, and the Assembly ID must not change when it is. People pass the full address beside the assembly file; the hint finds the box and is trusted for nothing.

```text
brass-assembly 1
keeper=<key name> keeper=... box=<the box's root Statement ID>,<box keeper key name> box=...

brass-voter-list 1
assembly=<Assembly ID> sequence=<n> previous=<List ID or none> voters=<SHA-256 of the voters file>

brass-vote 1
assembly=<Assembly ID> list=<List ID> topic=<label> option=<label> option=<label> closes=<Unix seconds> question=<SHA-256 of the question text>

brass-ballot 1
vote=<Vote ID> voter=<key name> sequence=<n> choice=<option, abstain or none>

brass-delegation 1
assembly=<Assembly ID> voter=<key name> sequence=<n> topic=<label> delegate=<key name or none> until=<Unix seconds>

brass-promise 1
file=<SHA-256 of the whole signed file> box=<the box's root Statement ID> head=<entry hash or none>

brass-close 1
vote=<Vote ID> cutoff=<the box's root Statement ID>,<entry hash or none> cutoff=... cutoff=...
```

| File | Signed by | Lives in | About |
| --- | --- | --- | ---: |
| Assembly file | Nobody. Its hash is the identity | Every ballot box, and passed by hand | 0.6 kB |
| Voter list statement | A majority of keepers | Every ballot box | 16.6 kB |
| The `voters` file: one key name on each line | Pinned by the list statement | Every ballot box | 53 B a voter |
| A voter's public key file | Pinned by its name | Every ballot box | 3,341 B a voter |
| The public key file of each keeper and box keeper | Pinned by its name in the assembly file | Every ballot box, and passed by hand with the assembly file | 3,341 B each, 26.7 kB for eight |
| Vote statement, and the question text | A majority of keepers | Every ballot box | 16.6 kB |
| Ballot | Its voter | Each box that took it | 5,615 B |
| Delegation | Its voter | Each box that took it | 5,709 B |
| Promise | The box keeper | With the voter | 5,650 B |
| Closing statement | A majority of keepers | Every ballot box, after the cutoffs | 16.8 kB |

A composite signature line is 5,461 bytes. It is 97% of a ballot.

## The eight questions

| Question | Recommended | Not chosen, and why |
| --- | --- | --- |
| 1. Many writers | Three ballot boxes run by independent box keepers. A statement counts if **any** box published it before that box's cutoff. A box answers with a signed promise to publish | One box: its keeper can leave ballots out and nobody can show it. Each voter writes to the DHT: 100,000 slots to look up, and still nobody fixes the set |
| 2. Who may vote | A voter list signed by a majority of keepers. Each vote pins one version of it | Open sign-up: one person, many votes. Votes by disk space held: it would pay people to fake the evidence that eviction relies on |
| 3. Delegation | By topic, passed on, with an end date. A direct ballot always wins. Loops and dead ends are not cast | Not passed on: simpler, but it is plain proxy voting. A general delegation for everything: too much power from one signature |
| 4. Closing | A closing statement, signed by a majority of keepers, names one cutoff in each box. A keeper signs only what their own program held before the announced time | A box keeper closes its own box: one party decides. An outside time service: a new network to depend on |
| 5. Counting | [One exact rule](#5-counting), with a worked example in `sh`, `sort` and `awk` | |
| 6. Where things live | Statements are small files in ordinary datasets. The DHT carries only what a feed already puts there | Ballots in DHT items: each needs six carrier items, may expire after two hours, and shows who looks for whom |
| 7. What the result does | Advice. No program acts on it | A vote that changes weights or deletes: a second trust root beside the feed address |
| 8. Privacy | Say plainly that everything is public and permanent, and for which questions that is acceptable | Hiding ballots until the close: it breaks delegation, and it is still not a secret ballot |

### 1. Many writers

A feed has one publisher. Trumpet does not need to change that: **the voter is not a publisher**. A voter signs a statement and gives it to a box keeper, who publishes it as a file in a dataset. The signature is the voter's. The log is the box keeper's.

**Sending.** The voter's program joins the index swarm of each ballot box and sends the statement as one BEP 10 extension message, the way [decision 0012](0012-deletion-honesty-erase-confirmations-and-local-shunning.md#how-it-travels) sends an erase confirmation. It talks to BitTorrent peers and the DHT only. The message is larger than that note's 1,280-byte limit: a statement and the promise that answers it are about 5.7 kB each, close to the record message of the TOOT-159 design. Its size limit and its rate rules are for the format ticket. A statement is also just a file: a voter who cannot reach a box keeper can hand it over any other way, and anyone may pass it on, because it needs no private key to deliver.

**What a box keeper can do.** It cannot forge a statement or change one. It can leave one out. So the only question is who has to cooperate to silence a voter:

| Boxes | To leave a voter out | Cost |
| ---: | --- | --- |
| 1 | The one box keeper | Lowest. Fine among friends, and the program says what it risks |
| **3** | **All three together** | **Each voter sends three times. A volunteer who follows all three stores three copies** |
| 5 | All five together | More of both, for a small gain |

A statement counts if any one box published it before that box's cutoff. So one honest box keeper that a voter can reach is enough.

**Checking that a ballot is in.** The voter's program reads the boxes it sent to and looks for the file. Anyone else can do the same, because the boxes are open feeds. The program also shows where the voter's vote ends up, so a missing ballot shows up as a wrong [path](#3-delegation).

**Proving that it was left out.** This is the limit, and Certificate Transparency has the same one. A CT log answers a submission with a signed promise to include it, and that promise is what makes a broken one provable. Nothing in CT lets a submitter prove that a log refused: we found no such mechanism in RFC 6962, RFC 9162 or the browser log policies.

- A box keeper answers each statement it takes with a **promise**: "I hold this file. `head` is the last entry of my index now. A dataset with this file is in my log already, or one of my next two index versions will add one." The first half matters because anyone may send a published statement again, and `publish` does not pack a file twice. One `publish` run makes one index version, however many datasets it adds.
- **The promise names the hash of the whole signed file**, not the Statement ID. A Statement ID does not cover the signature lines, so a box could otherwise publish the body with the signature cut off and seem to have kept its word. For the same reason a box stores each statement under the hash of the whole file, and that is the name a voter looks for.
- **A promise is broken in two cases**, and each is proof against that box keeper that anyone can check: the box's log has two index versions after `head` and the file is nowhere in the log up to the second of them; or `head` is an entry hash that is not in the box's log at all, which means the box showed the voter another history. A `head` of `none` is not an entry and is never missing.
- A box keeper that **refuses**, or does not answer, leaves the voter with no proof. The voter has the other boxes.
- A box keeper that **stops publishing** breaks no promise. Everyone can see that it stopped.
- A box keeper that **publishes late**, after the cutoff but inside its two index versions, breaks no promise either. The ballot is in the log and does not count. A promise is about the log, not about the deadline, because the box does not set the cutoff. Like a refusal, this leaves no proof, and the voter has the other boxes and the advice to vote early.

**Two views of one box.** A box keeper could show one log to a voter and another to the keepers. Every follower already refuses an index that does not extend the log it holds, and a closing statement names each cutoff by its hash, which fixes the whole log before it. So a count stands on one log for each box. A voter who was shown a different history holds a promise whose `head` that log does not contain. A promise does not show that a voter saw the **newest** log. A box can show a voter an old part of its real log, and the voter's provisional count then misses later statements. Nothing proves that. Reading more than one box is the defence.

### 2. Who may vote

A key costs nothing. Douceur showed in 2002 that without "a logically centralized authority" one party can always present many identities. So someone has to say which keys are people, and that someone has power over every result.

| Option | Who decides | What goes wrong |
| --- | --- | --- |
| Open sign-up | Nobody | One person with a thousand keys. The count means nothing |
| One list keeper | One person | That person picks the result by picking the voters |
| **A majority of keepers** | **Three of five** | **Three people who agree can still do it. Vetting them is the real defence, as with trustees** |
| An existing register | The co-op's or club's own member list | Whoever keeps that register. The keepers only copy it |
| The voters admit each new voter by a vote | The assembly | Slow, and it needs a first list from somewhere. LiquidFeedback's authors propose it for a decentralized version |
| One vote for each holder, or votes by disk space | The client's audits | Rejected. See below |

**Recommended.** The voter list is a file with one key name on each line, sorted, each name once. A list with a line that is not a key name, or with a name twice, is not a list, and a vote that pins it opens nothing. A voter list statement pins it and is signed by a majority of keepers. Each version names the one before it, so the lists form a chain, and `diff` shows who was added and who was left out. A vote pins one version by its ID, so **the list cannot change while a vote runs**.

**How a key gets on the list.** The keepers decide, and the note cannot decide it for them. The honest minimum is that a keeper has met the person, or the person is on a register the group already trusts.

**What the public list shows, and what it does not.** The list holds key names and nothing else. `diff` shows that keys were added or left out. It does not show whose they are. A voter can check that their own key is there, and the keys of people they have compared keys with in person. A thousand new keys look like a thousand new voters to everyone who has not met them. So **the keepers' vetting cannot be audited from the list alone**. A group that wants that publishes its register of who holds which key, and pays for it in privacy. This note does not choose that for them.

**What keepers can do wrong.** Add keys for people who do not exist. Leave real people out. Drop opponents from the list just before a vote. A change in the number of keys is visible. Whether a change was honest is not, and no program can prove it false. The voters' remedy is the one every Trumpet user has: stop trusting those keys and start again elsewhere, here with a new assembly file.

**Not by disk space.** It is tempting to give each volunteer votes for the data they hold, because disk costs something. This note rejects it. A client's audits are its own evidence and cannot be shown to anyone else. More important, rule 6 lets eviction rest on those audits. If answering audits also bought votes, people would have a reason to fake being a holder, and the evidence that protects the data would get worse.

**For an archive's volunteers**, this means "the volunteers vote" really reads "the people whom the keepers accept as volunteers vote". The keepers should not be the operator alone, because the operator is the one being advised.

**The voting key** is a composite key that the voter's program makes for one assembly. It is never a family key, a module key or any feed's key. [Decision 0008](0008-brass-family-one-repository-several-static-binaries.md#one-identity-separate-keys) keeps key lists and invites out of feeds, and a voter list is public, so a family key in it would tie everything a person does in the Brass family to their votes. Two assemblies cannot link a voter by key.

### 3. Delegation

| Choice | Options | Recommended |
| --- | --- | --- |
| Scope | For everything. By topic. For one vote | **By topic only.** Each vote carries one topic label. A voter who wants one delegate for everything signs one delegation for each topic, so a new topic never moves anyone's vote without a new signature |
| Passed on | No: only the delegate's own ballot counts. Yes: it follows the delegate's delegation too | **Yes.** If it is not passed on, a vote is lost each time a delegate is away. LiquidFeedback passes it on without a limit |
| Override | | **A direct ballot always wins.** A ballot with `choice=none` takes it back, and the delegation applies again |
| Withdraw | | A later delegation with `delegate=none` |
| End date | None. Fixed. The voter's choice | **Each delegation carries `until`.** It counts in a vote only if `until` is later than the vote's `closes`. Both are signed numbers, so no clock is needed. The program suggests one year |
| Loops | Forbid them. Break them by a rule. Count them as not cast | **Not cast.** A loop exists only while nobody in it votes. Anyone in it who votes ends it |
| Delegate does not vote | Give the vote back. Pass to a second choice. Not cast | **Not cast**, and shown to the voter before the close |
| Limit on one ballot | A cap. Several delegates to spread the load. None | **No cap.** The count shows how many votes each ballot carries |

**Seeing what the delegate did.** Every statement is public, so anyone can run a count at any time on the boxes as they are: a **provisional count**. It prints one line for each voter: the path their vote takes and the ballot it ends at. The voter's program shows that line in words: "Your vote follows Ana, who follows Ben. Ben voted yes." Or: "Your vote is not cast: Ben has not voted." A voter who dislikes what they see votes directly.

**What stays unsolved.** A delegate can change their ballot in the last minute before the close, and the people behind them cannot react. That is true of every open vote with delegation.

**Lost key.** The voter cannot sign any more, so their old delegations go on counting until `until` passes, or, in votes opened later, until the keepers sign a list with a new key in place of the old one. A vote that is already open keeps its pinned list, so there the old key still counts and the new one cannot vote. Statements by a key that is not on a vote's list never count, and a delegation **to** such a key is a dead end.

**Stolen key.** The thief can vote and delegate as the voter. Both can sign higher sequence numbers. Ballots and delegations are numbered apart, and a direct ballot beats any delegation. So a voter who finds a thief's ballot must answer with a **ballot** that has a greater number: their own choice, or `none` to fall back on their delegation. A new delegation alone changes nothing. Whichever ballot is the latest before the cutoff wins. Everyone can see the changes. Inside a running vote nothing stops it, because the list is pinned. The next list does.

**A delegate with too much power.** Kling and others studied 13,836 users of the German Pirate Party's LiquidFeedback. Received delegations became more concentrated over time, and 38 voters held more than 100 each. They also found that these voters "vote in favour of proposals with the majority of voters in many cases", and that 84.9% of results would have been the same without delegation. They credit "the social control in an enforced public voting and the risk of the immediate loss of voting power by recall of delegations". Kahng, Mackenzie and Procaccia show, for questions with one correct answer, that no delegation rule which looks only at each voter's neighbours is always at least as good as voting directly. Gölz and others propose letting a voter name several delegates so that the system can spread the load. This note takes the cheap measures: topic scope, the end date, recall at any time and a public number for each ballot. It does not take a cap, because a cap silently drops the votes above it.

### 4. Closing

There is no trusted clock, so **nothing can prove that a ballot was in time**. Somebody decides, and the design can only make that somebody a group and make their decision checkable against what others saw.

- The vote statement carries `closes`, a time. It is an announcement, not something a program enforces alone.
- After that time the keepers sign a **closing statement**. It names one **cutoff** in each ballot box: the last entry that counts, quoted by its hash, as a freeze does. A majority of keepers must sign the same statement.
- **A keeper signs only what their own program saw.** Each keeper's program follows the boxes and records when it first held each entry, on its own clock. For each box, every keeper says which entry was the newest one their program held before `closes`. A box's log is one chain, so these entries are in order. The cutoff is the newest entry that a majority of keepers held before `closes`. A keeper signs it if their own record agrees that they held it in time, even if they hold later entries too. So a box that shows some keepers more than others cannot stop the close.
- **A keeper signs a cutoff only for a box they can read.** Their program must hold every dataset that the box added up to the cutoff. A box that fails this for a majority of keepers gets `none`, and so does a box that showed keepers two histories that do not extend each other. A box that lists a dataset and never serves it therefore loses its place in that vote, and cannot hold up the count.
- A box whose keeper vanished gets its last entry as the cutoff. A box with no entry at all gets `none` in place of an entry hash and counts as empty, so a box keeper who publishes nothing cannot keep a vote open. A promise from such a box has `head=none`.
- Two different closing statements for one vote, each with a majority, mean that at least one keeper signed both. The vote is then **disputed**. A count uses every closing statement it is given or finds in the boxes, prints a result for each, and names the keepers who signed more than one. A second closing statement that nobody has published yet cannot be counted. Once someone shows it, it is proof against those keepers, and every count made from then on says "disputed".
- If the keepers never sign, the vote never closes. Anyone can still make a provisional count.

**Who can cheat at the deadline.**

| Who | How | What limits it |
| --- | --- | --- |
| A box keeper | Holds statements back until after the cutoff | The other boxes. A promise does not help: the box can keep it and still publish too late |
| A box keeper with a friend | Publishes the friend's ballot after `closes` and hopes the keepers accept it | Each keeper's own record of when the entry arrived |
| A majority of keepers | Sign a cutoff that is too early and drops real ballots, or too late | Anyone who followed the boxes has their own record and can object. That record convinces nobody else |
| The last voter | Looks at the provisional count and votes at the last moment | Nothing. In an open vote the last mover always knows the standing |
| The network | A ballot sent five minutes before `closes` arrives too late | The program warns during the last day: "Vote now. A ballot sent in the last hour may miss the close" |

LiquidFeedback's authors name the same two problems for a decentralized version: reaching agreement on "who cast a vote and who was late", and tactical voting when cast ballots are visible. They call the second "a rather complex issue" without a central authority. This note does not solve it either.

### 5. Counting

A count takes the assembly file, one vote statement, the voter list it pins, every closing statement for that vote and each box's log. It uses nothing else, and no clock. With one valid closing statement the steps below give the result. With none, they give a provisional count on the logs as they are. With two or more different ones, the vote is disputed, and the steps run once for each.

A vote statement opens nothing if an option is named `none`, `abstain` or `not-cast`, or if two options have the same label. Those words always mean what this note says. A topic or option label has the grammar of a feed's class: `[a-z][a-z0-9-]{0,31}`.

**Every number is exact.** `sequence`, `until` and `closes` are decimal numbers from 1 through 9223372036854775807 with no leading zero, and they are compared as whole numbers, never as floating point.

**A count is final only on complete logs.** Each cutoff that is not `none` must be an entry in the copy of that box's log that the counter holds, and the counter must hold every dataset added up to it. Otherwise the count says "incomplete" and names the box. It is never shown as the result. The keepers held those datasets when they closed, so this fails only when data was lost afterwards, and holding data is what volunteers are for.

**A count does not judge a box's keys.** It reads the entries that chain, hash by hash, to the cutoff. Which feed key or operator key signed them, and whether a key replacement in that box had finished its wait, does not enter the count: those answers depend on a client's clock. The voters' signatures make the statements genuine, and the keepers' signatures fix the cutoff.

1. **Collect.** Take every ballot and delegation file in a dataset that a box added at or before that box's cutoff. The same bytes in several boxes are one file. A box's cutoff is the one that the closing statement gives for that box's root Statement ID; a closing statement that does not name every box of the assembly exactly once closes nothing.
2. **Drop** a statement if any of these holds: it does not parse; its `sequence`, or a delegation's `until`, is not a number as defined above; its signature does not verify against the public key file of its `voter`; its voter is not on the pinned list; it is a ballot for another vote; its choice is not one of the vote's options, `abstain` or `none`; it is a delegation for another assembly or another topic; it delegates to its own voter.
3. **Latest.** For each voter, keep one ballot and one delegation: the one with the greatest sequence number. If two have the same number, keep the one whose body line sorts last in byte order. Only the key's holder can cause such a tie.
4. **Expire.** A kept delegation whose `until` is not later than the vote's `closes` is expired.
5. **Follow.** For each voter on the list, start at that voter and repeat:
   - If this voter's kept ballot has a choice other than `none`, the vote ends here with that choice.
   - Otherwise, if this voter has no kept delegation, or it says `none`, the vote is **not cast**.
   - Otherwise, if that delegation is expired, the vote is not cast.
   - Otherwise move to the delegate. If the delegate is not on the list, the vote is not cast. If the path has been at this delegate before, it is a loop and the vote is not cast.
6. **Report** for each voter the path and where it ended; for each option, `abstain` and not cast, the number of voters; and for each ballot at which a vote ends, the number of votes it carries. The totals add up to the size of the list.

A program need not walk every path from its start. It can work out where each voter's vote ends once, reuse that for everyone who delegates to them, and print the next step and the end in place of the whole path. The result is the same. The worked example prints whole paths, which is fine for 15 voters and not for 100,000 in one chain.

The rule names no winner. A vote on two options ends in two numbers, and a tie stays a tie. What majority is needed is for the question text to say and for people to read.

**Nothing signs a count.** Anyone can make it again, so a signature would add only a party to trust.

#### Worked example

[`docs/vectors/TOOT-172/`](../vectors/TOOT-172/) holds a list of 15 voters, 30 statements and the count, in 70 lines of `sh`, `sort` and `awk`:

```text
sh docs/vectors/TOOT-172/count.sh | diff - docs/vectors/TOOT-172/expected.txt
```

The example starts after step 2's signature check: `statements.txt` has one body line for each statement, with its kind in front. Names such as `ana` stand for 52-character key names, `a1` for the Assembly ID and `v1` for the Vote ID. The vote has the topic `collections`, the options `yes` and `no`, and `closes=1800000000`.

| Voter | Statements that count | Path | Result |
| --- | --- | --- | --- |
| ana | Delegates to ben | ana, ben | yes |
| ben | Ballots 1 (yes), 9 (no) and 10 (yes). 10 is the greatest, although "9" sorts after "10" as text. A ballot numbered 9223372036854775808 is dropped as out of range | ben | yes |
| cai | Delegates to ana. A ballot for `maybe`, which is not an option, is dropped | cai, ana, ben | yes |
| dee | Ballot 1 (yes), then ballot 2 (no). A ballot numbered `03` is dropped for its leading zero | dee | no |
| eli and fay | Delegate to each other | A loop | not cast |
| gus | Delegates to ben, and votes no directly | gus | no |
| hal | Delegates to ben, then withdraws it | hal | not cast |
| ivy | Delegates to zed, who is not on the list | ivy, zed | not cast |
| jo | Abstains | jo | abstain |
| kim | Two ballots numbered 3. The line ending `choice=yes` sorts last | kim | yes |
| lou | Delegates to dee. Votes yes, then takes the ballot back with `none` | lou, dee | no |
| mia | Delegates to ben. A later delegation to dee with `until=soon` is dropped | mia, ben | yes |
| ned | Delegates to ben with `until=1800000000`, which is not later than the close | ned | not cast |
| oz | Delegates to themselves, which is dropped | oz | not cast |

`zed` also signed a ballot. It is dropped, because `zed` is not on the list. So are ben's delegation on the topic `money` and cai's ballot in vote `v2`.

```text
total abstain 1
total no 3
total not-cast 6
total yes 5
```

Ben's ballot carries four votes and dee's two.

**From real files to that input.** Checking a composite signature by hand needs OpenSSL 3.5 or later, as [Checking a signature with stock tools](../../ARCHITECTURE.md#checking-a-signature-with-stock-tools) describes. After that, one input line is the kind from the file's first line, a space, and the file's second line:

```text
printf '%s %s\n' "$(sed -n '1{s/^brass-//;s/ .*//;p;}' "$file")" "$(sed -n 2p "$file")"
```

The example script was run on macOS with the system `awk`. It was not run on the other seven targets.

### 6. Where things live

**In the swarm, as ordinary files.** A box keeper's program writes each statement it accepted into a folder that its person names, as one small text file named by the hash of the whole file. That folder is outside the program's data directory, because `trumpet` never opens another module's directory. The program writes a file elsewhere first and moves it into the folder whole, so that `publish` never packs half a statement, and it signs the promise only after that. The box keeper's person runs `trumpet publish` on that folder, by hand or on a timer. Each run adds a dataset with the new files and a `manifest` in `sha256sum` format. Volunteers hold and audit those datasets like any others. Recovery needs a BitTorrent client and `cat`.

**In the DHT, nothing new.** A ballot box puts what every feed puts: its root item, its record and its key statements. There is no item for a voter, a ballot or a vote. So a DHT node near a lookup learns that someone reads a ballot box. It does not learn which voter they are or whose ballot they want. A ballot would not fit anyway: with a composite signature it needs six carrier items, and each may expire after two hours unless someone puts it again.

**Sizes**, for one ballot box, in decimal units:

| Voters | Voter list with key files | One vote, one ballot from every voter | One delegation from every voter |
| ---: | ---: | ---: | ---: |
| 100 | 0.36 MB | 0.56 MB | 0.57 MB |
| 10,000 | 34 MB | 56 MB | 57 MB |
| 100,000 | 339 MB | 562 MB | 571 MB |

- Add about 6% for manifests, the catalog and torrent metadata. This is an estimate, not a measurement.
- A voter who changes their mind adds another 5.6 kB each time. Replaced statements stay in the log.
- With three boxes, a volunteer who follows all of them stores three times this. At 100,000 voters, that is 4.4 GB for the lists, one full vote and one delegation each, and 1.7 GB more for each further vote.
- A dataset holds at most 10,000 files, so 100,000 ballots need at least ten datasets. The 10 GB size cap is far away.
- Checking one composite signature took 0.14 ms in TOOT-159's measurement, so 100,000 ballots take about 14 seconds on that machine.
- Each `publish` run with new files adds at least two entries to the index, one for the dataset and one for its catalog, and in the TOOT-159 design one signature for the run: about 6 kB. Each index version is also padded to a whole 16 KiB piece, which costs 8 KiB on average. A box that publishes every hour for two weeks adds about 5 MB to its index.

**What does not scale.** Every voter connects to each box keeper's program. A few hundred voters are no load. At 100,000, a rush in the last hour before the close would overwhelm one machine on a home line. Passing statements from peer to peer would spread that load. It is not designed here.

**Who has to be online.** Box keepers, until the close. Keepers, to sign. After the closing statement is published, nobody: the datasets live as long as volunteers hold them, and a count needs only the datasets.

### 7. What the result does

| Option | What it means | Verdict |
| --- | --- | --- |
| **Advice** | The count is a text file. The operator reads it and acts, or does not | **Recommended** |
| A promise outside the software | An operator or keepers say in advance that they will follow the result | Their business. No program knows about it |
| Votes change weights or list datasets | `trumpet` would read counts and act | Rejected. Every `trumpet` client would then obey the keepers of a voter list. That is a second trust root beside the feed address inside `trumpet`, and rule 4 allows one |
| Votes delete, skip the quarantine or change keys | | Never. Rule 5 stands. A majority of anything is not a reason to erase faster |

So a vote that says "keep the maps collection" changes nothing. The operator may then raise that collection's weight with a signed entry, as today. If the operator ignores the vote, the vote is still public, and volunteers can follow another feed or fork this one. That is all the force it has.

### 8. Privacy

**In plain words: if you vote here, everyone can see how you voted, for as long as anyone keeps a copy. So can anyone who asks later. You cannot take it back.**

What is public, to anyone who fetches the ballot boxes:

- every ballot, including ones the voter replaced later, so each change of mind;
- every delegation, so who trusts whom, and when that ended;
- who did not vote at all;
- the voter list, so who belongs to the assembly.

A key name is not a person's name. But the list only works if the group can tell who is on it, so inside the group a key is a name. Beyond the files, any peer in a box's index swarm that advertises the vote message receives statements straight from voters and sees the address each came from.

**What this does to people who fear pressure.**

- An employer, a relative or a leader of the group can check how someone voted. So can the delegate a voter stopped following.
- Someone who buys a vote can check that they got it.
- People who expect trouble will stay away, abstain or vote with the person they fear. The result then leans toward those who feel safe, and it does not show that.
- A delegation is a public statement of trust. Taking it back is a public statement too.

So this fits only questions that the group would be content to settle by a show of hands, with the minutes published. "Should the archive mirror the maps collection?" may be one. A vote about a person rarely is.

**For Trumpet's own volunteers this is worse than for a club.** Trumpet asks for no account, and a client ID is never tied to a person. A volunteer today is an address in a swarm. A voter is a lasting key that the keepers know, sent from that same address, in a feed about a named archive. For an archive of contested material, the volunteers who carry the most risk are the ones an open vote exposes most. An archive like that should not hold open votes, and the guide must say so.

**Asking to forget.** A box's operator can sign a delete for a dataset of ballots, and clients that obey erase it after the quarantine. As [decision 0012](0012-deletion-honesty-erase-confirmations-and-local-shunning.md) says of every delete, copies held by anyone else are out of reach. It also takes away the ability to count again. In the European Union, a vote can reveal a political opinion, which Article 9 of the GDPR treats as a special category, and Article 17 gives a right to erasure that a permanent public log cannot fully honour. A group there should take legal advice before it uses this. This note is not that advice.

## What it would take to do more

**Secret ballots** are out of scope. They would take at least:

- ballots encrypted on the voter's machine, and a count over the encrypted ballots of which only the total is decrypted, as in Helios;
- trustees who hold the decryption key between them, and who must be trusted not to open single ballots together;
- an answer for delegation, where a voter wants to see what their delegate did. Zhang and Zhou give a scheme for secret ballots with delegation and write that fitting ballot privacy to liquid democracy "is still an open problem".

**Protection against vote buying and pressure** takes more again. In Civitas, which builds on Juels, Catalano and Jakobsson, "voters can substitute fake credentials for their real credentials, then behave however the adversary demands". That needs a registration that no one can listen in on. The Civitas authors write that in practice this means registering in person. Kulyk and others extend it to delegation, with more parties to trust.

This note stops there.

### Not for elections

No one should use this, or anything built from it, for a government election, a union ballot, a vote on someone's job or any vote where a person could be punished or paid for their choice.

- **Public elections must be secret.** The International Covenant on Civil and Political Rights, Article 25(b), requires elections "held by secret ballot, guaranteeing the free expression of the will of the electors". The Venice Commission's Code of Good Practice gives the reason: secrecy's purpose is "to shield voters from pressures they might face if others learned how they had voted".
- **Returning ballots over the Internet is not safe for such elections, secret or not.** The U.S. National Academies recommend: "At the present time, the Internet (or any network connected to the Internet) should not be used for the return of marked ballots." Four U.S. agencies, CISA, EAC, FBI and NIST, rate electronic ballot return as "high-risk even with controls in place".
- **A log or a blockchain does not change that.** Park, Specter, Narula and Rivest conclude that "Internet- and blockchain-based voting would greatly increase the risk of undetectable, nation-scale election failures".
- **Deployed systems have failed review.** Springall and others recommended that Estonia "discontinue use of the I-voting system". Specter, Koppel and Weitzner found that the Voatz app let attackers "alter, stop, or expose a user's vote".
- **LiquidFeedback's authors say the same of their own system:** "Whenever a secret ballot is desired, we strongly urge to refrain from using any electronic voting solution (including LiquidFeedback) and recommend to use real ballot boxes".

A voter's computer is also outside every check in this note. Malware that signs with the voting key votes as the voter.

## Compared with existing work

| | What it is | What this design takes from it | Where this design differs |
| --- | --- | --- | --- |
| **[LiquidFeedback](https://liquidfeedback.com/en/)** | Open votes with delegation, on one server with a PostgreSQL database. MIT licence | Recorded votes only, and the reason: its authors hold that verifiable, secret and electronic cannot all be had at once. Delegation that is passed on, that any direct act suspends, and whose loops need no rule. It can be set so that delegations lapse unless confirmed. Accreditation is outside the software | Three scopes there, one here. Voters there do not sign their ballots: the server's record is the record. Here each ballot is signed, and no server is needed to count |
| **Certificate Transparency** (RFC 6962, RFC 9162) | Append-only public logs of certificates | The promise: an SCT is "the log's promise to incorporate the certificate". Several independent operators: Chrome requires SCTs "from distinct CT log operators". Honesty about the limit: a refusal cannot be proved | CT proves inclusion with Merkle trees, for logs of billions of entries. A ballot box is a hash chain that a checker reads whole, which is enough at these sizes. RFC 9162 leaves gossip against split views "not defined here"; here a follower's append-only check and the keepers' signed cutoff do that job |
| **Witness cosigning** ([C2SP tlog-witness](https://c2sp.org/tlog-witness), Sigsum) | Independent witnesses sign a log's head after checking that it only grew | A closing statement is the same act: several parties sign one log head that each has checked against their own earlier view | Witnesses sign every head. Keepers sign once for each vote |
| **Helios** and **Belenios** | Verifiable votes with secret ballots, each on one server | A list of voters' keys from a party other than the one that holds the ballots. [More below](#helios-and-belenios) | They hide ballots, and this design does not. Neither has delegation |

Anyone who has a server and trusts its operator should look at LiquidFeedback first. It exists. What it cannot do, in its authors' words, is run without "a central authority ... to host the system". That gap is the only reason to build anything here.

### Helios and Belenios

Both keep ballots secret, so neither is a base for this design. Both say things that this design has to say too.

| | Helios | Belenios |
| --- | --- | --- |
| Made for | "online software communities, local clubs, student government, and other environments where trustworthy, secret-ballot elections are required but coercion is not a serious concern" | "many types of elections (including referendums), ranging from scientific councils to sport associations" |
| On public elections | "Should we start using Helios for public-office elections?" "No, you should not." | "Belenios is not coercion-resistant ... Therefore Belenios should not be used in high stake elections." |
| Who can add a ballot | A corrupt server can, "injecting a vote when a voter doesn't cast one in the first place" | "no ballot can be added unless both the registrar and the voting server are corrupted" |
| The board that shows the ballots | The Helios server | A page on the voting server. "a dishonest voting server may provide inconsistent views to the participants" |
| Delegation | None | "No, this functionality does not exist in Belenios." |
| Licence | Apache 2.0 | AGPL 3 or later |

- **Taken from Belenios: two parties, not one.** Belenios gives each voter a signing key from a credential authority that is separate from the server, so that the server alone cannot add ballots. Here the keepers list the voting keys and the box keepers hold the ballots. A box keeper cannot add a ballot at all, because it holds no voter's key.
- **Belenios names the gap that a ballot box fills.** Its authors write that a server which "signs a chained list of the ballots" would give "some accountability", and that the details "remain to be worked out". A feed is a signed, chained list, and volunteers hold copies of it.
- **Taken from both: say who should not use it.** [Not for elections](#not-for-elections) follows their example.

## Threats

| Who or what | What limits it | What remains |
| --- | --- | --- |
| **A dishonest box keeper**, the ticket's "collector" | It cannot forge or alter a statement. The other boxes take what it leaves out. A promise it breaks is proof against it | It can refuse, stop publishing or publish after the cutoff, all without leaving proof. It learns which address sent which voter's statement |
| **All box keepers together** | Nothing inside the design | They can leave any voter out. Those voters hold their signed statements and can show them, but not that they were in time |
| **A dishonest list keeper**: a majority of keepers who sign a false list | Every version is public, and `diff` shows which keys changed, though not whose they are. A vote pins one version | They choose the voters, so they choose the result. Only a new assembly with other keepers helps |
| **Fake voters**: one person, many keys | The keepers' vetting. Each voter can check the keys of the people they have met | Nothing technical. A key that a keeper was fooled into listing votes like any other, and the list alone does not show it |
| **A stolen voter key** | Every statement it signs is public. The next voter list leaves the key out, for votes opened after that | In a running vote the thief and the voter race, and the latest ballot before the cutoff wins. A standing delegation made by the thief counts until the keepers act or `until` passes. A thief can also use up what a box will take from that key |
| **A lost voter key** | `until` ends its delegations. The next list replaces it, for votes opened after that | In votes already open, and until then, its old delegations go on counting, and the voter cannot withdraw them |
| **A delegate with too much power** | Topic scope. `until`. Recall at any time. The count shows the votes each ballot carries. The delegate's own ballot is public | No cap. Many voters may leave their vote with one person and not look again. That person can change their ballot in the last minute |
| **Pressure on voters, and vote buying** | Nothing. The design makes both easier than a show of hands, because the record is exact and permanent | People stay away or follow. [Privacy](#8-privacy) says for which questions that is tolerable |
| **A majority of keepers who close falsely** | Each cutoff is public. Anyone who followed the boxes can compare it with what they saw | Their record convinces nobody else. Nothing proves when an entry arrived |
| **Keepers who never close, or vanish** | Anyone can make a provisional count | There is no final result |
| **A keeper key stolen or lost** | One or two of five reach no threshold | No statement replaces a keeper in the first version. The group makes a new assembly file, and every delegation must be signed again |
| **Someone who replays an old statement** | A ballot names its vote, a delegation its assembly and topic, and a later sequence number wins | A withdrawal that no box published does not exist. The voter's program checks for it |
| **A voter who floods a box** | A box keeper takes statements only from keys on the list, and may take only so many from one key in a day | A listed voter can still make the boxes larger, and the keepers can leave that key off the next list. Any such limit can also hold back an honest voter's last change of mind, so the format ticket has to set it with care |
| **A box keeper who fills its box with junk** | A counter reads only files that are no larger than a statement, and torrent metadata shows a file's size before any download | Many small junk files still cost every counter time. Limits for one vote are for the format ticket. Until then only a new assembly without that box helps |
| **A box operator who signs a delete** | The 30-day quarantine. The other boxes. Anyone can rebuild a copy or fork the feed first | If every copy of a dataset goes, that part can never be counted again |
| **A watcher in the swarm** | The DHT carries nothing about a voter | A peer that advertises the vote message sees which address sent which statement. An address that also holds an archive's data is now tied to a key |
| **Malware on a voter's machine** | Nothing | It votes as the voter |
| **Ed25519 or ML-DSA-65 broken** | Whatever TOOT-159 gives a feed. A statement needs both halves | If both fall, old ballots can be forged, and a recount years later proves less |

## Where it would live

| Option | Verdict |
| --- | --- |
| Inside `trumpet` | No. The ticket forbids it, and a volunteer who agreed to store files did not agree to carry a voting program |
| **A separate Brass module**, a program of its own | **If it is built.** It needs the swarm, key and feed packages, which a second repository cannot import |
| A second repository | Rejected for the same reason as in [decision 0008](0008-brass-family-one-repository-several-static-binaries.md#alternatives-considered) |
| **Nothing in this repository but a guide** | **Until someone needs more.** See the [trial by hand](#recommendation-build-later) |

If it is built, the module follows decision 0008: its own process, its own data directory, its own keys. The guard test that keeps Trombone out of `trumpet` gets a second package name. Unlike Trombone, it needs no exception to rules 1, 2 or 5: it talks to BitTorrent peers and the DHT only, starts no process, and erases no archive data. It needs **one output exception under rule 7**, of the kind a conductor's export already has: a box keeper's program writes accepted statements to the folder its person names, through confined paths, and never replaces a file there. That has to be written into rule 7 in the change that builds it. **Rule 4 needs a sentence too**, as it got one for Trombone. Rule 4 ties every instruction to a feed address. The module's root is the Assembly ID: a count uses only what verifies back to it, and each ballot box in it is found and checked through its own feed address as today. Trumpet code never acts on a keeper key, a box keeper key or a voting key. A ballot box is a feed that `trumpet` already publishes, follows, audits and rebuilds, without knowing what is in it.

Two things in standalone `trumpet` stay exactly as they are, and this note depends on that: it never parses a vote or acts on one, and it never sends a voter's statement. To `trumpet`, a ballot is a file in a dataset like any other.

**TOOT-103 and governance.** TOOT-103 defers governance, and [decision 0009](0009-trombone-workstreams-membership-and-task-lifecycle.md) lists it as deferred, "including any rule that binds a conductor". **That should not change.** An advisory vote binds nobody, so it is a tool for asking, not governance. The day someone proposes that a count should bind an operator, a conductor or a client, it becomes governance, and this note recommends against it.

## Alternatives considered

- **Use LiquidFeedback and publish its record in a feed.** LiquidFeedback gives every participant the full record of ballots and delegations. A group can publish that export as a dataset today, and anyone can read it after the server is gone. It costs no code. What is missing is the voters' signatures: the record is true only if the server's operator was honest. For many clubs that is enough, and the guide should say so first.
- **Each voter keeps a feed of their own.** It has the right shape, since every voter is a publisher. It would mean 100,000 feeds to bootstrap and follow, and still nobody fixes the set of ballots.
- **A general delegation, or three scopes as in LiquidFeedback.** More convenient. Each extra scope is one more thing a voter must remember having signed.
- **A cap on the votes one ballot carries.** It limits one delegate and silently drops other people's votes.
- **A `stop` statement**, with which a key's holder says "ignore this key from now on". It would end a race with a thief at once, and a thief could use it only to cancel one vote. Left out of the first version to keep the count to six steps. [Question 6](#questions-for-the-maintainer).
- **Keepers who can be replaced by statements**, like trustees. That is the whole key history again. A small group can make a new assembly file.
- **The archive's own trustees as keepers, with their trustee keys.** No new keys to vet. But trustee keys can freeze and replace an operator key and should leave their offline place as rarely as possible. Signing a list and two statements for every vote is not rare. The same people may be keepers, with other keys.
- **Hide ballots until the close**, by publishing a hash first and the ballot later. It stops the last mover. It also stops a voter from seeing what their delegate did in time to override it, and a voter who does not come back loses their vote.
- **Anchor the deadline in an outside time source**, such as a public timestamp service. It would prove that a ballot existed before a moment. It is a call to a host outside BitTorrent and the DHT, which rule 2 forbids.

## Consequences

If this note is accepted as proposed:

- Nothing is built now. No format, command or package is added.
- TERMINOLOGY.md gains a section of proposed terms, so that later discussion uses the same words.
- `docs/vectors/TOOT-172/` holds the worked count. It is an example, not a tool: it does not check signatures.
- The words "collector", "receipt", "weight" and "member" stay with their present meanings. A ballot box has a **box keeper**, which answers with a **promise**; a ballot **carries votes**; voters form an **assembly**.

## Recommendation: build later

**Build later.** Not now, and not at all unless the conditions below are met.

**Why not now.** The first release and the post-quantum tickets come first, and nothing here helps them. Nobody but us has asked for a vote. The part that Trumpet makes easy, a permanent record that anyone can count, was never the hard part of voting. The hard parts stay with people: the list, the deadline and the pressure.

**Why not drop it.** The design costs `trumpet` nothing: a ballot box is an ordinary feed. LiquidFeedback's own authors name the missing piece, a vote that needs no central host, and signed ballots in volunteer-held logs supply it for low-stakes open votes. For an archive whose content is not contested, asking the volunteers in a way that outlasts the operator is in the spirit of the project.

**Conditions, all of them:**

1. The first release is out, and TOOT-160 to TOOT-167 are done.
2. A real group wants to hold a real vote, and has named its keepers. An archive of ours counts, if its volunteers ask.
3. That group has held one vote **by hand**, as below, and found the hand-work to be the problem.

**The trial by hand** needs no Go code and nothing new in any program. The keepers publish the voter list and the question in a feed with `trumpet publish`. Each voter signs a small text file with a signing tool the group already uses and sends it to the box keepers by any means. The box keepers publish the files. The keepers end the vote by signing and publishing a short text that names the last entry of each box. Anyone counts with a script like the one in `docs/vectors/TOOT-172/`. What the trial lacks is the promise and the sending over the swarm. If the group never misses them, the module is not needed.

**Tickets, in order, if the conditions are met.** They are listed here and not filed.

1. Guide: an open vote by hand on a Trumpet feed, with the warnings of this note at the top. Docs and a count script. This is the trial, and it can stand alone.
2. Design: exact formats for the assembly file, voter list, vote statement, ballot, delegation, promise and closing statement, and for the index-swarm message, in ARCHITECTURE.md with test vectors. It answers what this note leaves open: repeated fields, the size and rate limits of the message, limits on what a box keeper accepts and on what one vote may fill a box with, how keepers tell each other what they held before the close, and what happens to a vote when a box's feed is frozen or forked. It also proposes the sentences for rules 4 and 7.
3. The module's skeleton: its program, data directory and keys, and the guard test that keeps it out of `trumpet`.
4. Count: an offline command that is a pure function of its input files, tested against the vectors and against the stock-tools script.
5. Keepers' offline commands: sign a voter list, open a vote, close a vote.
6. Box keeper: take statements over the swarm, answer with promises, write the folder that `trumpet publish` reads. This change adds the output exception to rule 7.
7. Voter: make a voting key, sign and send statements, check that they are in, show the path of the voter's own vote and warn before the close.
8. An end-to-end test on a loopback swarm: three boxes, a vote, a box keeper that leaves a ballot out and a broken promise.

## Questions for the maintainer

Each has a recommended answer, which the text above already uses.

1. **Build later, under the three conditions, or drop?** Recommended: build later. Dropping would leave this note as the record of why.
2. **Is the result advice only, for good, and never parsed or acted on by `trumpet`?** Recommended: yes.
3. **Is the trial by hand wanted as a ticket of its own now, after the first release?** Recommended: only when a group asks.
4. **One set of keepers for the list, the opening and the close, with a majority for each?** Recommended: yes. The alternative is separate list keepers and closers, which is more people to vet.
5. **Delegation by topic only, passed on, with an end date and no cap?** Recommended: yes. The main alternative is delegation that is not passed on.
6. **A `stop` statement for a stolen voter key?** Recommended: not in the first version.
7. **Three ballot boxes to start with, and one allowed with a warning?** Recommended: yes.
8. **Voting keys of their own, never family keys or trustee keys?** Recommended: yes.
9. **For an archive: keepers whom the volunteers choose, and never votes by disk space?** Recommended: yes.
10. **What is the module called?** This note gives it no name.

## Sources

All were read on 2026-12-31. Where a publisher's own page refused automated reading, the copy that was read is named.

**Existing systems**

- Behrens, Kistner, Nitsche and Swierczek, [The Principles of LiquidFeedback](https://liquidfeedback.com/pub/The_Principles_of_LiquidFeedback_1st_edition_online_version.pdf), 2014: delegation scopes and transitivity (pages 22 to 30), recorded votes (pages 53 to 57), accreditation (pages 56 and 121).
- LiquidFeedback, [Open source](https://liquidfeedback.com/en/open-source.html): PostgreSQL core and MIT licence.
- The Liquid Democracy Journal, issue 6, 2018: [Roadmap to a Decentralized LiquidFeedback](https://liquid-democracy-journal.org/issue/6/The_Liquid_Democracy_Journal-Issue006-03-Roadmap_to_a_Decentralized_LiquidFeedback.html) and [Decentralized Accreditation](https://liquid-democracy-journal.org/issue/6/The_Liquid_Democracy_Journal-Issue006-05-Decentralized_Accreditation.html). Issue 3, 2015: [Circular Delegations](https://liquid-democracy-journal.org/issue/3/The_Liquid_Democracy_Journal-Issue003-02-Circular_Delegations_-_Myth_or_Disaster.html).
- [RFC 6962](https://www.rfc-editor.org/rfc/rfc6962.txt), sections 3, 5 and 7.3, and [RFC 9162](https://www.rfc-editor.org/rfc/rfc9162.txt), sections 1, 4 and 11.3.
- Chrome, [Certificate Transparency policy](https://googlechrome.github.io/CertificateTransparency/ct_policy.html) and [log policy](https://googlechrome.github.io/CertificateTransparency/log_policy.html).
- C2SP, [tlog-witness](https://c2sp.org/tlog-witness) and [tlog-cosignature](https://c2sp.org/tlog-cosignature). [Sigsum](https://www.sigsum.org/).
- [BEP 44](https://www.bittorrent.org/beps/bep_0044.html): the 1,000-byte limit and the two-hour expiry.
- Adida, [Helios: Web-based Open-Audit Voting](https://www.usenix.org/legacy/events/sec08/tech/full_papers/adida/adida.pdf), USENIX Security 2008. Helios, [frequently asked questions](https://vote.heliosvoting.org/faq).
- Cortier, Gaudry and Glondu, [Belenios: a simple private and verifiable electronic voting system](https://inria.hal.science/hal-02066930/document), 2019. Belenios, [frequently asked questions](https://www.belenios.org/faq.html) and [Known caveats of Belenios 3.1](https://www.belenios.org/caveats.pdf), 2025.

**Secret ballots and pressure**

- Juels, Catalano and Jakobsson, [Coercion-Resistant Electronic Elections](https://eprint.iacr.org/2002/165), WPES 2005. Only the abstract was read. The idea of fake credentials is quoted from the Civitas paper.
- Clarkson, Chong and Myers, [Civitas: Toward a Secure Voting System](https://www.cs.cornell.edu/andru/papers/civitas-oakland08.pdf), IEEE Symposium on Security and Privacy 2008.
- Zhang and Zhou, [Statement Voting](https://eprint.iacr.org/2017/616), Financial Cryptography 2019.
- Kulyk, Neumann, Marky, Budurushi and Volkamer, [Coercion-Resistant Proxy Voting](https://inria.hal.science/hal-01369533/document), IFIP SEC 2016.

**Delegation**

- Kling, Kunegis, Hartmann, Strohmaier and Staab, [Voting Behaviour and Power in Online Democracy: A Study of LiquidFeedback in Germany's Pirate Party](https://arxiv.org/abs/1503.07723), ICWSM 2015.
- Kahng, Mackenzie and Procaccia, [Liquid Democracy: An Algorithmic Perspective](https://jair.org/index.php/jair/article/view/12261), Journal of Artificial Intelligence Research 70, 2021.
- Gölz, Kahng, Mackenzie and Procaccia, [The Fluid Mechanics of Liquid Democracy](https://arxiv.org/abs/1808.01906), ACM Transactions on Economics and Computation 9(4), 2021.
- Douceur, [The Sybil Attack](https://www.microsoft.com/en-us/research/wp-content/uploads/2002/01/IPTPS2002.pdf), 2002.

**Elections**

- National Academies of Sciences, Engineering, and Medicine, Securing the Vote: Protecting American Democracy, 2018, recommendation 5.11, [doi:10.17226/25120](https://doi.org/10.17226/25120). Read in [a copy of the publisher's PDF](https://people.csail.mit.edu/rivest/pubs/NASEM18.pdf).
- CISA, EAC, FBI and NIST, Risk Management for Electronic Ballot Delivery, Marking, and Return, 2020, redistributed in 2024. Read in [the FBI's copy](https://www.ic3.gov/CSA/2024/240214.pdf).
- Park, Specter, Narula and Rivest, Going from bad to worse: from Internet voting to blockchain voting, Journal of Cybersecurity 7(1), 2021, [doi:10.1093/cybsec/tyaa025](https://doi.org/10.1093/cybsec/tyaa025).
- Springall and others, [Security Analysis of the Estonian Internet Voting System](https://jhalderm.com/pub/papers/ivoting-ccs14.pdf), ACM CCS 2014.
- Specter, Koppel and Weitzner, [The Ballot is Busted Before the Blockchain](https://www.usenix.org/conference/usenixsecurity20/presentation/specter), USENIX Security 2020.
- International Covenant on Civil and Political Rights, Article 25(b). Read in [the United Nations Treaty Series, volume 999](https://treaties.un.org/doc/publication/unts/volume%20999/volume-999-i-14668-english.pdf).
- Venice Commission, [Code of Good Practice in Electoral Matters](https://www.venice.coe.int/webforms/documents/default.aspx?pdffile=CDL-AD(2002)023rev2-cor-e), explanatory report, paragraph 52.
- [Regulation (EU) 2016/679](https://eur-lex.europa.eu/legal-content/EN/TXT/HTML/?uri=CELEX:32016R0679), Articles 9 and 17.
