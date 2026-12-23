---
title: "Trombone: workstreams, membership and task lifecycle"
status: proposed
date: 2026-12-22
areas: ["trombone","workstreams","membership","tasks","sandbox","networking","encryption at rest"]
---

# Trombone: workstreams, membership and task lifecycle

This is the TOOT-105 design. It contains no production code and starts none. It needs the maintainer's written approval before it is merged; the [questions](#questions-for-the-maintainer) are at the end. It builds on [decision 0008](0008-brass-family-one-repository-several-static-binaries.md), which fixes the programs, processes and keys.

## Context

Trombone runs batch jobs for people who know each other, on machines they choose to share. The maintainer's guardrail for it is **with people, not to them**: every machine opts in, its person sees what they agree to, and they can leave at any time.

The maintainer has already decided these points:

- Workstreams are encrypted from day one.
- A worker may talk directly to the workstream's owner.
- When someone is removed, the people they vouched for stay and are flagged. If the removal was for bad conduct, anyone who had no other vouch gets an immediate independent review.
- **Glissando**, name and idea: when a machine's person needs it back, the work slides away smoothly.

The rest of this note is a proposal.

## Decision

1. A **workstream** has one **owner**, whose machine keeps the task list and a durable log. There is no consensus and no second owner.
2. People join with their family key, vouched for by someone who met them. Only the owner's person admits or removes anyone.
3. Workers connect to the owner over an encrypted link on which both sides prove their keys. Workers never connect to each other.
4. A task is a fixed specification of a known **task type**. It turns inputs into outputs and does nothing else, so running it twice is harmless.
5. Tasks are handed out on **leases** that expire. The first result to pass the task type's **check** wins.
6. Every job and every check runs in a sandbox with hard limits. No sandbox, no job.
7. The machine's person always comes first, through Glissando or an immediate stop.

## Who does what

| Role | Who | What they do |
| --- | --- | --- |
| **Owner** | The person who starts a workstream | Admits and removes members, adds tasks, keeps the log, decides what counts as a good result |
| **Member** | The owner, and each person they admitted | Runs one or more workers, and may vouch for others |
| **Worker** | A Trombone process on a member's machine | Runs jobs for one owner, within its person's limits |

The owner is always a member, from the moment the workstream is created, and needs no vouch. An owner can run a workstream with nobody else in it.

A workstream is named by the owner's family key and a random ID. A **workstream file** holds both, plus the owner machine's module key and an address to connect to. The file is not signed, and nothing in it is trusted because the file says so:

- **The workstream fingerprint** is what a person checks. It is a hash of the family key, the owner machine's module key and the workstream's ID. They compare it with the one shown to them **face to face**, by the owner or by the member who invited them. A fingerprint that arrived with the file, or in a message, does not count. `trombone` asks for this before it accepts a file. Checking the family key alone would not be enough: the owner's key list also names their workers, so a thief with one of those keys could put it in the file.
- **The module key** must also be on a key list signed by the family key, and the connection must prove that the machine holds it.
- **The address** is outside the fingerprint. It only locates the machine and may change.

**The owner's process and a worker are always separate**, even on one machine. Each has its own process, data directory, lock and module key, and both keys are on the person's Trombone key list. This narrows decision 0008, which speaks of one data directory per module and one key per machine: for Trombone it is one of each per role on a machine. Otherwise the owner's lock would shut out their own worker, and stealing a worker's key would steal the owner machine's key too. Separate directories do not stop a broken worker reading the other one, so the owner should run them under separate accounts.

A worker accepts one owner machine, the one in the file. Another of the owner's keys, such as one stolen from their own worker, cannot pose as the owner's machine. The owner machine's key therefore changes only by hand. If the workstream moves to a new machine, or that key is lost or stolen, the owner creates a new key, signs a key list without the old one, and hands out a new workstream file. Each worker's person checks its fingerprint and accepts it. Until a worker has it, a thief with the old key can still pose as the owner to that worker, so the owner tells people directly.

**If the owner's family key is lost or stolen, the workstream ends.** Nobody else can sign the owner's key lists or admit the owner again. The owner makes a new family key and a new workstream, and admits people afresh. A lost key does not stop the running machine, so current work can finish and be exported first.

## Membership

### Joining

1. Two people meet. The inviter compares the invitee's family key and signs the [invite](0008-brass-family-one-repository-several-static-binaries.md#one-identity-separate-keys).
2. The invitee creates a module key on each worker machine and signs a key list with their family key.
3. The owner receives the invite and key list, sees who vouched, and admits the person or does not. A valid invite never admits anyone by itself.
4. The invitee gets the workstream file, and checks its fingerprint in person with whoever invited them. If they have not met the owner, `trombone` tells them that they are trusting someone they have not met.
5. The invitee starts the worker. Before the first connection it shows the owner's key, the task types allowed, the limits, and what the owner will be able to see.

There is one family key per person and no shared credential, so one person can be removed without disturbing anyone else.

### Vouches and cross-signing

A **vouch** is an invite, used inside one workstream, from the owner or a current member. **Cross-signing** is a second vouch from someone else who has also met the person. It needs no new file format.

- A vouch counts only while it traces back to the owner through current members. Two people cannot keep each other in by vouching in a circle.
- Until a member has two vouches that count, the owner's member list says so and the member's worker prompts them. It is a prompt, not a block.
- Someone who regrets a vouch tells the owner, who records it as withdrawn.

### Removal

Only the owner removes a member. The owner must give a reason, because it decides what happens to the people that member vouched for.

| Reason | When | The people they vouched for |
| --- | --- | --- |
| `left` | They chose to go | Stay, flagged as needing another vouch if they have fewer than two left |
| `lost-key` | Their family key is gone | The same. The person can be invited again with a new key |
| `stolen-key` | Someone else may hold their family key | Stay, but anyone with no other vouch is paused until the owner confirms with the real person that the invite was theirs |
| `conduct` | They broke the circle's trust | Stay and are flagged. Anyone with no other vouch is paused and gets an independent review at once |

A lost or stolen **module** key is not a removal. The person signs a new key list without it, as decision 0008 says.

Removal takes effect as soon as the owner's machine records it: connections close, leases end, and later results are refused. For `stolen-key` and `conduct`, the owner is also shown every result accepted from that person and can mark any of them to be done again.

**Removal cannot take anything back.** The person keeps whatever their machine was given. The program must say this whenever it confirms a removal.

### Review

A review asks one question: should this person stay, now that the only one who vouched for them is gone? It is not an accusation, and the program's wording must not make it one.

- **Paused means no new tasks.** A job already running may finish. They stay a member.
- **The reviewer** is a member who did not do the removing, is not part of the dispute, and is not the person under review. The owner did the removing, so the owner is never the reviewer.
- **If no such member exists**, which is likely in a circle of three, the owner and the paused person agree on someone outside the workstream. That person needs no key and no access.
- **It ends in one of two ways.** A member who has met them gives a new vouch and the pause ends, or the owner removes them with a reason. The reviewer's finding goes in the log either way.
- **It has no time limit.** The owner's member list shows how many days the person has been waiting.

The software records a review; it cannot force an owner to hold a fair one. Members can always leave, and anyone can start a workstream of their own. Rules that bind an owner are governance, which is [deferred](#deferred).

## The owner's log

The log is one append-only file in the owner's Trombone data directory, written by one process that holds the directory's lock. Everything else the owner knows is rebuilt by replaying it, as [decision 0002](0002-state-is-the-data-directory-with-no-database.md) requires. There is no database.

It records members, vouches, removals and reviews; the newest key list for each member; the ID, type and size of each task added; leases granted and ended; and results received, checked and accepted.

- **Record first, act second.** A record is flushed to disk before anyone is told.
- **Files before records.** A task's specification, its private inputs and every result are each written under a temporary name, flushed, renamed and made durable in their folder before the log names them. At start, the owner's process checks that every file an unfinished task needs is there and intact. A task with a missing or damaged file stops and is shown to the owner, not offered.
- **A half-written last record is cut off** at the next start. Damage anywhere else stops the owner's machine from starting, because guessing could bring back a removed member.
- **The log holds no file contents, file names, task parameters or human names.** It has keys, task IDs, result hashes, sizes, times and reason codes. Dataset paths and parameters can reveal names, so each full specification is a separate encrypted file, named by its task ID. A person's own labels for keys are kept in a separate file beside it.

## The link

The worker connects to the owner. The owner's machine listens, and workers never do.

- **Encryption.** TLS 1.3 from Go's standard library. Each side presents a certificate made from its Ed25519 module key. Only the key matters: names, dates and certificate authorities are ignored, and session resumption is off, so every connection proves both keys afresh.
- **Order.** The worker checks that the owner's module key is the one in the workstream file, then sends its key list. The owner replies only if the list is signed by a member's family key, is not older than the one on record, and contains the key just proved. The owner then sends its own key list and the worker checks it the same way. Nothing else is sent before both checks pass.
- **A newer key list applies at once.** When either side accepts one, it closes every open connection whose key is no longer listed. The owner also checks membership and the key list before each lease and each result.
- **Strangers get nothing.** The owner's machine limits unproven connections and closes them quickly.
- **No relay and no lookup.** The address is a local network address or a port the owner opened. Trombone never puts it in the DHT. An overlay network such as Yggdrasil works if people set one up, but Trombone does not require one.

This is the exception that rule 2 already allows, and no more. It covers workers and the owner of a workstream they joined. It adds no telemetry, no update check and no other host, and `trumpet` never uses it. For public inputs, Trombone also uses BitTorrent and the DHT, as any client here may.

**What each side learns.** The owner sees a worker's IP address, when it is available, and the cores, memory, GPU and task types its person offered. The worker sees the owner's IP address and the contents of its tasks. Members are not told about each other.

## Encryption at rest

**Encryption does not hide data from the worker.** A worker must read its inputs to do the work, so its person can read them too, and can keep a copy. Before the first private task is added, and whenever a member is admitted, `trombone` tells the owner this in plain words.

What encryption does protect is data on the wire, and data on a disk that is lost, stolen, sold or backed up.

| Data | On the owner's machine | On a worker |
| --- | --- | --- |
| Task specifications | Encrypted, kept as long as the log | In memory only |
| Private inputs | Encrypted copy, kept until the owner's person erases it | In memory only |
| Results | Encrypted, kept until the owner's person exports or erases them | In memory only, until the owner has them |
| Scratch files | None | In memory only, gone when the job ends |
| Public inputs from a Trumpet dataset | Not stored | On disk, not encrypted, because they are public |
| Log and labels | **Not encrypted** | A short local history, not encrypted |

**On a worker, private bytes never reach the disk.** Ordinary programs need ordinary files to read, so encrypting the job folder would mean decrypting it again for the job. An in-memory job folder avoids that, and a crash leaves nothing behind. Swap is turned off for the job, because an in-memory folder could otherwise be written out to disk. The cost is that a task's inputs, scratch files and outputs must all fit in the memory the worker's person allows. A later task type that cannot fit needs its own proposal for encrypted scratch on disk.

**On the owner's machine, each file is encrypted with [age](https://github.com/C2SP/C2SP/blob/main/age.md)**, an existing format with its own command-line tool. The owner can get data back without Trombone. The Go library is pure Go and BSD-3-Clause; the change that adds it repeats the license check.

The **storage key** that opens these files is an age identity file. The person names it each time the owner's machine starts, and `trombone` refuses one inside the data directory, so copying the directory does not copy the key. If both are on the same stolen disk, the encryption does nothing. The documentation must say so and suggest a removable drive or full-disk encryption. Losing the key loses the stored inputs and results.

The log stays readable, so someone holding the owner's disk can learn which keys took part, what kinds of task ran, and when. **Swap and hibernation can defeat all of this**, by writing the memory of the owner's process or the worker to disk, storage key included. Only the job's own swap can be turned off. So both processes look for swap on disk when they start and, if they find it, handle nothing private until their person confirms that the disk is encrypted. They cannot see every hibernation setting, so the documentation must recommend full-disk encryption to everyone.

## Tasks

### What a task is

A task specification holds:

- the task type and its version;
- the type's parameters;
- each input, under a name the type defines: a private file by SHA-256 and size, or a file in a Trumpet dataset by dataset ID and path;
- the memory, time and output size it needs.

The **task ID** is the SHA-256 of the specification's exact bytes, so it covers the input hashes and dataset IDs. Adding the same task twice gives the same ID and does nothing the second time; a finished one returns its accepted result. To get a different result on purpose, change a parameter such as a random seed.

**The owner's person can reopen a task**, whether it is stuck or done. This is a log record that names the task ID, sets its attempts back to zero and returns it to waiting. If it had an accepted result, that result no longer counts, and the owner is shown any other task that used it as an input. This is how a result is done again after a removal.

**Tasks are pure.** Inputs go in and outputs come out. A task has no network, no secrets, no clock it may rely on, and no effect outside its job folder: no email, no payment, no agent with tools. Purity is what makes a repeat harmless, and the whole lifecycle depends on it.

**There is no dependency graph.** A task can be added only when all of its inputs exist. A video job is two rounds: render the clips, then add one task that joins the accepted clips.

### Task types, not commands

A task type is code compiled into `trombone`. It fixes:

- which program runs, and how each argument is built from checked parameters;
- which inputs it accepts and which outputs it may produce, each with a size limit;
- the most memory, processor time and wall time it may use;
- how its result is checked.

**An owner can never send a command, script, program, container image or plugin.** Parameters are typed values with ranges. They are passed as separate arguments, never through a shell. There is no "run this" task type and there will not be one. A new type needs a new release and a review.

A worker runs only the types its person named when starting it. The default is none.

Some types need a program that Trombone does not contain, such as a video encoder. The worker's person installs it and names its path. It never comes from the owner or over the link. Without it, `trombone` still runs and simply does not offer that type.

Two cautions for the first types:

- A video tool can follow references inside its input to other files and to the network. The type must turn those features off, and the sandbox must hold if it does not.
- A Blender project can contain scripts. Rendering one is running someone's program, so it is not suitable as a first type.

Public inputs carry a risk of their own: fetching a dataset shows the worker's IP address to that swarm. So the worker's person approves each dataset ID before its first fetch. An owner cannot make a machine download something its person has not agreed to. The approval shows the dataset's size. The person also sets a disk budget for public inputs, which is zero until they do. A fetch that would exceed it does not start, and the worker erases the least recently used public inputs first to make room.

### Lifecycle

```
waiting ──lease──▶ leased ──result──▶ checking ──passes──▶ done
   ▲                  │                   │
   └── expired, ──────┴────── fails ──────┘
       handed back or failed       5 attempts, or 3 crashed checks ──▶ stuck, shown to the owner
```

- **Leases, not locks.** A lease lets one worker work on one task until a deadline. The worker renews it while the job runs. If it stops renewing, the task is offered to someone else.
- **Durations, not clock times.** The owner sends how long a lease lasts. Each side measures it with its own clock, so the two clocks need not agree.
- **Two workers may do the same task.** This happens when a slow worker comes back after its lease ended. Its result is still welcome if the task is not done yet and the person is still a member, paused or not.
- **A result must name its lease.** The owner accepts a result only from the worker that was granted that lease for that task, once per lease. The lease may have expired. Anything else is refused unchecked and counts against no task, so a member cannot use up attempts on work they were never given.
- **The first result that passes the check wins.** It is recorded once. Later ones are thrown away.
- **Failures are counted.** An expired lease, a crashed job, a broken limit and a `fail` verdict each count as one attempt, but one lease never counts twice: a late result that fails adds nothing to a lease already counted as expired. The next attempt goes to a different worker where possible. After five, the task stops and waits for the owner's person, so one bad task cannot work its way through every machine. A job ended by Glissando or by the machine's person never counts.
- **A broken checker is not a failed result.** If a check crashes or its lease expires, the check is run again and neither the task nor its worker is blamed. After three tries the result is set aside and the task becomes stuck, because the result itself may be what crashes the checker. The owner's person decides whether to reopen the task or block the worker.
- **A machine that keeps failing** is offered nothing more after three `fail` verdicts in a row, and the owner's person is told. They can clear the block once the cause is fixed, and the log records it. The program never removes anyone; people do.

### Checking a result

Comparing hashes does not work here. Video encoders and GPUs can give different bytes on different machines and still be right. So each task type brings its own check. For a video clip, that means it decodes completely, with the right length, size and frame rate, and sampled frames resemble the source.

**A check can show that a result is well formed and plausible. It cannot prove it is right.** A worker that wants to cheat subtly can. The defences are knowing the people, looking at the output, and optionally running a sample of tasks on a second member's machine for comparison by the type's own rule. Inference needs that comparison most, because its output is the hardest to check.

**Checking is dangerous work.** It opens a file made by another machine with a large, complicated decoder. Rule 1 lets only a worker start programs, so a check that needs a program runs as a job, in the same sandbox, on a worker listed on **the owner's own key list**. It returns a small fixed-format verdict and nothing else. The owner's process checks sizes and hashes itself and never decodes a result. An owner therefore needs at least one machine of their own that can run a worker; it may be the same machine as the owner's process.

## The sandbox

Before a worker offers itself, it starts a test job that tries to break each rule below. If any attempt succeeds, the worker refuses to start and says which one. There is no flag to skip this.

| A job must not be able to | |
| --- | --- |
| Reach any network, including the local machine | No connections, no DNS |
| Read or write any file outside its job folder | Except its program and the system libraries that program loads, read-only |
| See, signal or inspect any other process | Including the worker |
| Gain privileges or start another sandbox | |
| Use more memory, processes, output space or time than allowed | It is ended, not slowed |
| Outlive the worker | If the worker dies, the job dies |
| Find a key | It gets a clean environment and no open files but its own input and output |

The limit on each resource is the smallest of what the task asked for, what its type allows, and what the machine's person allows. A task that needs more than a worker offers is never leased to it.

The worker starts a fresh copy of its own binary as the job launcher, as decision 0008 describes. The launcher receives inputs through its input pipe, enters the sandbox, writes the inputs to the in-memory job folder, starts the program and sends outputs back through its output pipe.

### Platforms

| Platform | First version | Why |
| --- | --- | --- |
| Linux | Worker and owner | Namespaces, system-call filters and cgroups can enforce every rule without root on many systems |
| macOS | Owner only | The command-line sandbox is deprecated, and I found no supported hard memory limit or in-memory job folder |
| Windows | Owner only | Job objects and app containers look sufficient, but nobody has tried them here |
| FreeBSD | Owner only | Its jails need root |

All eight targets still compile. Where a platform cannot keep the rules, the worker command says so and exits.

Linux has limits too. Some distributions block unprivileged user namespaces until an administrator allows the program; [Ubuntu 24.04 does by default](https://discourse.ubuntu.com/t/understanding-apparmor-user-namespace-restriction/58007). The cgroup controllers must also be delegated to the user. The worker must explain what is missing, and must never ask to run as root. The implementation plan starts with a spike that proves every rule from a static, pure Go binary. If it cannot, stop and report.

**The sandbox can fail.** A kernel bug could let a job out. As decision 0008 says, anyone holding valuable keys should run the worker under a separate account or, better, on another machine.

## Glissando: the machine's person comes first

Glissando protects **the person whose machine it is**. That is not the workstream's owner, who has no say in it and cannot delay it.

1. **Ease.** The person starts using the machine. The worker takes no new tasks and lowers the job's share of the processor. It never lowers the memory limit of a running job, because that would kill the job rather than slow it. If the person needs the memory back, the worker goes straight to handing off.
2. **Hold.** The machine is still busy. The job is paused and its lease keeps being renewed.
3. **Hand off.** The hold has gone on too long. The worker gives the lease back so another worker can start at once, and ends the job.
4. **Slide back up.** The machine has been idle for a while. Limits return and the worker takes tasks again.

The first version has no checkpoints. A job that is handed off starts again elsewhere, so tasks should be small, around ten minutes each. A later task type may define a checkpoint. It would come from another member's machine, so it must be checked like any other result.

**The person can override it at any moment**, from the terminal or with a command:

- `stop` ends the job at once and takes nothing more until the person starts the worker again. It never waits for the network, the owner or a clean finish. The owner is told if the link is up; otherwise the lease expires.
- `pause` goes straight to hold, then hands off as usual.
- `resume` goes back to work, whatever the automatic signals say.

A manual choice always beats an automatic one. Automatic signals are processor use by other programs, memory pressure and running on battery. Where the system reports how long the machine has been idle, that may be used too. Trombone never reads keystrokes, window titles or what the person is doing.

### What platforms and GPUs can really do

| | Ease | Hold | Limit to be honest about |
| --- | --- | --- | --- |
| Linux, processor | Lower the cgroup's share | Freeze the cgroup | A held job keeps its memory. Under memory pressure, skip hold and hand off |
| Linux, disk | Usually nothing | Pausing the job stops its disk use | The disk controller is often not delegated to users. Job folders are in memory, so little is lost |
| macOS and Windows | To be proved with their sandbox | To be proved with their sandbox | No worker there in the first version |
| GPU | No dependable way to slow a job | Pausing a job does not free its GPU memory | Easing means finishing or unloading. A job that holds GPU memory skips hold and hands off |

GPU use is off unless the person turns it on, and the first version has no GPU task type. Opening a GPU to a job also exposes its driver to that job, so the first GPU type must bring its own sandbox review.

## When something fails

| What fails | What happens |
| --- | --- |
| Worker crashes or loses power | Its lease expires and the task is offered again. The in-memory job folder is gone |
| Link drops | The job carries on. The worker reconnects and returns the result, even after the lease ended if the task is still open |
| Worker's machine sleeps | The same as a dropped link |
| Owner's process or machine restarts | The owner's person starts it again and confirms the member list. It replays the log. Leases that were live get one full lease length to reconnect, counted from then. Results that were received but not checked are checked again |
| Owner is down for a long time | Workers finish what they hold, keep the result in memory and retry about once a minute, so they are back well inside the restart allowance above. No new work is handed out. Nothing takes over |
| Owner's disk is lost | The workstream is gone unless the owner has a copy of the data directory and the storage key |
| Owner restores an old copy | Some tasks run twice, which is harmless. **A removed member, or a module key taken off a key list, may be back.** So the owner's machine accepts no connection after a start until the owner's person has seen the member list, the key lists and the date of the last record, and confirmed them |
| Owner's disk fills | It stops granting leases and accepting results until there is space |

The program cannot tell an old copy from the newest one, which is why it asks at every start. The cost is that an owner's machine never comes back unattended after a power cut. It already needs its person to supply the storage key.

The owner's person must never run two copies of one data directory. The lock catches this on one machine but not across two.

### Why this needs no consensus

Consensus lets several machines agree on one history when any of them may fail. Here only one machine writes the history, so there is nothing to agree on. That works because:

- a lease is a way to save effort, not a promise that only one worker is running;
- tasks are pure, so a repeat costs time and nothing else;
- one process decides which result won, and writes it down before telling anyone.

The price is that work pauses while the owner's machine is down. For a circle of friends that is a fair trade for having far less that can go wrong.

## Threats

| Threat | What stops it | What remains |
| --- | --- | --- |
| **Malicious owner**, or a stolen owner machine | No commands, only allowed task types, the sandbox, the person's limits, approval of each dataset, an immediate stop | They can waste donated time within the limits, process content the person would object to, and see IP addresses and availability |
| **Malicious worker** | In-person trust, one key each, checks, removal, sampled comparison | It can copy every input it is given. It can return a wrong result that looks right. It can take leases and do nothing until it is noticed |
| **Malicious task input**, such as a file that attacks a decoder | The sandbox on the worker, no network, no keys in reach, hard limits | A kernel bug, or a GPU driver bug once GPU types exist |
| **Malicious result** aimed at the owner | Checks run only in the sandbox on the owner's own worker. The owner's process never decodes results | The owner's person may open an exported file in an ordinary program. Export says the file came from another machine |
| **Someone on the network** | TLS 1.3 with both keys proved. An address is never trusted | They can see that two addresses talk, when and how much. They can block or flood the owner's port |
| **Stolen worker disk** | No private bytes on it, if swap and hibernation are off or the disk is encrypted | Its module key, until the person signs a new key list, and a short history |
| **Stolen owner disk** | Encrypted inputs and results, storage key kept elsewhere, under the same condition | The log, the labels and the owner's module key |
| **A member who invites bad people** | The owner admits each person. Every vouch is on record. Removal flags everyone they vouched for | Trust between people can be misplaced |

Text in an input is data. Nothing in an input, a result or a parameter is ever treated as an instruction to `trombone`.

## Starting values

These are guesses to begin with. The implementation plan may change them after measuring.

| Setting | Value |
| --- | --- |
| Lease length | 5 minutes, renewed every minute |
| Failed attempts before a task is stuck | 5 |
| `fail` verdicts in a row before a machine is offered nothing | 3 |
| Tries at a check before its result is set aside | 3 |
| Vouches a member is prompted to have | 2 |
| Jobs at once per worker | 1 |
| Default limits | Half the processor cores, a quarter of the memory, no GPU, no disk for public inputs |
| Hold before handing off | 10 minutes |
| Idle time before sliding back up | 5 minutes |
| Time from `stop` to the job being gone | Under 1 second |

## Rule changes

Decision 0008 left three rules for this note. This pull request adds the sentences below to them in [AGENTS.md](../../AGENTS.md), so they take effect when it is merged. The existing words of each rule stay as they are, and nothing changes for `trumpet`.

**Rule 4, trust keys only**, gains:

> For Trombone, a worker acts only on instructions from the owner machine its person accepted, whose key must be on the key list signed by that owner's family key, and only for task types its person allowed. Trumpet code never acts on a Trombone key.

**Rule 5, destructive actions are slow**, gains:

> This protects archive data. Trombone's own inputs, results and job folders are not archive data: a job folder is erased when its job ends, and an owner's person may erase the rest at once.

**Rule 7, stay inside the data directory**, gains:

> Each Trombone process follows the same rule with its own data directory, and a job can write only to its in-memory job folder. Two exceptions, for output: the identity commands write only to the file the user names, like `trumpet keys`, and an owner's export writes only to the folder the user names, through confined paths, never replacing an existing file. A worker may also create, write and remove the operating system's own control files and directories for a job's sandbox, such as its cgroup, but only the ones it made; that is never a place to keep data.

Rules 1 and 2 already have their Trombone exceptions and need no change.

## Words

The approved terms go into [TERMINOLOGY.md](../../TERMINOLOGY.md) in this change. **Glissando** is adopted.

These five were suggested and are **not adopted**. Do not use them in code, commands or documents unless the maintainer adopts them in writing.

| Proposed | Would mean | Note |
| --- | --- | --- |
| Section | A circle of people who trust each other | Our documents already use "section" for part of a document |
| Conductor | The workstream's owner | No clash. This note says "owner" |
| Sheet music | The task list | No clash, but "score", its everyday synonym, already means placement score |
| Mute | Remove one person | Sounds temporary, and removal is not. This note says "removal" |
| Ensemble | Circles joined together | Federation is deferred, so nothing needs the word yet |

Words that already mean something in Trumpet:

| Word | Its meaning there | Say this for Trombone |
| --- | --- | --- |
| operator | Holder of the archive's operator key | owner |
| owner | Not a Trumpet term, but easily read as the machine's owner | "owner" for the workstream only; "the machine's person" for the other |
| claim | A peer's piece claim | lease |
| audit | One client testing another's stored copy | check |
| hold, holder | Having a full dataset | "hold" only as a Glissando step |
| freeze | A trustee notice about a key | "hold" for pausing a job |
| remove | Not to be used for a signed delete | "removal" only for a person |
| chunk, part, segment | Discouraged, a slice of a split file, a file of the index | clip, for a stretch of video |
| weight | Placement weight | model files |

## Deferred

None of these is designed here, and nothing above should be read as preparing for them:

- **Federation** between circles.
- **Governance**, including any rule that binds an owner.
- **Tokens, coins and paid work.**
- **Splitting one model** across machines.
- **Live chat** with a model.

Also left out until something needs them: more than one owner, exactly-once execution, checkpoints, task dependencies, relays, encrypted scratch on disk, and agent tasks that use tools.

## First acceptance scenario

This belongs to a later implementation plan. It is written down here so that plan has a target. Approving this note does not start it.

Three of the maintainer's own machines, one workstream, one task type, and a video that would be fine to make public:

1. Render the video as clips on the three workers, then join them.
2. Unplug one worker in the middle of a job. The video still finishes correctly.
3. Restart the owner's machine in the middle of the work. The video still finishes correctly.
4. Start using one worker's machine. It gets out of the way, and the video still finishes correctly.

Batch inference and the first invited friend come after that. **Customer material must never go into a Trumpet dataset.**

The plan must first propose the exact formats listed under "Not yet specified" in [ARCHITECTURE.md](../../ARCHITECTURE.md#not-yet-specified). None of this may delay `follow`, audit, rescue or eviction.

## Alternatives considered

- **A workstream as a Trumpet feed.** Feeds are public, are checked every 30 minutes, have one writer and keep deleted data for 30 days. Tasks need the opposite of each. Rejected.
- **Several owners with consensus.** Far more code, to keep three machines running through an outage that a restart fixes. Rejected.
- **Accept whichever result two workers agree on.** Correct results can differ byte for byte, and it doubles the work. Kept only as an optional sample, compared by the type's own rule.
- **Use an existing cluster manager, such as k3s or Incus.** The shape is similar: one control machine and many workers. The trust is the other way round. They run whatever image or command the operator sends, and the machine belongs to the cluster. Here the machine belongs to its person, who picks the task types and can stop at any moment. Rejected.
- **Containers inside Trombone.** They need a separate runtime on every machine, and an image is a program chosen by the owner. Rejected.
- **Let the owner's process run checks itself.** It would need a wider exception to rule 1 and would put hostile files next to the task list and member list. Rejected.
- **Encrypted scratch on the worker's disk.** The job needs readable files, so the key would sit beside them. Left until a task type cannot fit in memory.
- **Admit anyone who has a valid invite.** Saves the owner a step, and lets one careless member open the workstream to strangers. Rejected.

## Consequences

- Workers start on Linux only. People with other systems can own a workstream, but its checks need a Linux worker of their own.
- Large private jobs do not fit in the first version, because everything must fit in memory.
- One machine is a single point of delay for its workstream, though not of data loss if the owner keeps a copy.
- Each new kind of work needs a release. That is slower than sending a script, and it is what makes running a worker safe to agree to.
- Trombone will add one dependency, the age library, and will need programs such as a video encoder that people install themselves.

## Questions for the maintainer

I recommend yes to each. Approval must be written on the pull request before it is merged.

1. **Linux workers first.** Is that enough for your three test machines? If one is a Mac or runs Windows, its sandbox must be proved before the first test.
2. **Private bytes stay in memory on workers.** Do you accept that private tasks must fit in memory for now?
3. **Storage on the owner's machine.** Are age files, a storage key kept outside the data directory, and an unencrypted log acceptable?
4. **Checks run on the owner's own worker**, so every owner needs one. Is that acceptable?
5. **Outside programs.** May a task type depend on a program each person installs, such as a video encoder? Rule 1 bans runtime dependencies. I read that as covering `trombone` itself, which still runs without one.
6. **Removal and review.** Are the four reasons right, and should someone outside the workstream review when no neutral member exists?
7. **Rule text.** Do you approve the additions to rules 4, 5 and 7?
8. **Separate directories and keys** for the owner's process and a worker on one machine. This narrows decision 0008. Do you agree?
9. **A person at every start.** The owner's machine waits for its person to confirm the member list, so it does not restart unattended. Acceptable?
10. **Words.** Should the five proposed words stay unadopted?
