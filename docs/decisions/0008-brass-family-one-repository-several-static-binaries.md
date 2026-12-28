---
title: "The Brass family: one repository, several static binaries"
status: accepted
date: 2026-12-22
areas: ["stack","module boundaries","processes","identity","keys","networking"]
---

# The Brass family: one repository, several static binaries

This is the TOOT-104 design. It contains no production code and starts none. The maintainer accepted it in writing on 2026-12-22; the [answers](#answers-from-the-maintainer) are at the end.

## Context

The maintainer wants a second program, Trombone, that runs trusted batch jobs on machines whose owners offer them. A third, Baritone, may follow. `brass` would be one binary holding all of them, for people who want everything.

Rule 1 in [AGENTS.md](../../AGENTS.md), [decision 0001](0001-go-1-26-pure-go-one-static-binary.md) and the [README](../../README.md) all say "one binary". They mean two different things by it, and only one of them has to change:

- **One file per program.** A volunteer downloads one static file and runs it. This stays, for every program.
- **One program in the repository.** This changes.

One line matters more than the rest: a person who runs `trumpet follow` agreed to store files. Nothing they follow may ever make their machine run code.

TOOT-105 designs Trombone itself: workstreams, membership, removal, tasks, the sandbox and the encrypted link. This note only fixes the boundaries that design must fit inside.

## Decision

1. One repository and one Go module build several programs. Each is one static file.
2. `trumpet` stays a program of its own. It contains no Trombone code, and its behaviour does not change.
3. `brass` runs one module per process. Each module has its own data directory and its own keys.
4. A person has one family key. It signs lists of module keys, and no module ever holds it.
5. Only a Trombone worker may start other processes, and only Trombone may connect directly to a workstream's owner or worker.
6. `brass` is not built until a second module works.

## Programs and packages

| Program | Contains | Status |
| --- | --- | --- |
| `trumpet` | Trumpet | Exists |
| `trombone` | Trombone and the identity commands | Waits for TOOT-105 and an implementation plan |
| `brass` | Trumpet, Trombone and the identity commands | Waits for a working `trombone` |

```
cmd/trumpet/            a few lines: call internal/cli/trumpet
cmd/trombone/           a few lines: call internal/cli/identity or internal/trombone/cli
cmd/brass/              a few lines: choose one of the same three packages
internal/cli/trumpet/   today's cmd/trumpet command code, moved
internal/cli/identity/  family key, key list and invite commands
internal/trombone/      every Trombone package, its commands included
internal/...            shared packages, as today
```

Go cannot import a `main` package, so `cmd/brass` cannot call the command code while it sits in `cmd/trumpet`. The move is small: `run(args, stdout, stderr) int` already has the right shape and only needs an exported name.

- **Same command, same result.** `brass trumpet <args>` gives the same output, exit code and files as `trumpet <args>`, and uses the same data directory. Usage text still says `trumpet`; `brass` help says to put `brass` in front.
- **Imports go one way.** Only `cmd/trombone`, `cmd/brass` and `internal/trombone` may import `internal/trombone`. Shared packages never do.
- **Importing starts nothing.** No package in this repository opens a file, a connection or a process from `init`, because `brass` links them all.
- **Every program compiles for all eight targets** in [decision 0004](0004-github-actions-ci-eight-targets-binaries-on-github-releases.md). A module that cannot work safely on a platform says so and refuses to run there.

### Order of work

1. TOOT-105 is approved, and its implementation plan builds `trombone` as a standalone program. The change that adds the first Trombone package also adds the [guard test](#the-test-that-keeps-trumpet-clean) to `cmd/trumpet`. No other change to `cmd/trumpet` is needed.
2. `trombone` passes the first test in that plan, and the maintainer agrees in writing that it works.
3. One change moves the command code and its tests to `internal/cli/trumpet` and alters nothing else. The guard test stays in `cmd/trumpet`: if it moved, `go test ./cmd/trumpet` would find no tests and still pass. It also updates the paths that name `cmd/trumpet` in `internal/store/hygiene_test.go`, the tests, and AGENTS.md.
4. `cmd/brass` is added.

The handoff suggested moving the command code early. This note puts it third: nothing needs it before `brass`, and it would conflict with the unfinished `follow` work. None of this may delay `follow`, audit, rescue or eviction.

### The test that keeps `trumpet` clean

This goes into `cmd/trumpet/main_test.go` in the change that adds the first Trombone package. It checks every release target, because an import can sit in a file built for only one system.

```go
func TestTrumpetContainsNoTrombone(t *testing.T) {
	const module = "github.com/TheHRP/trumpet/"
	for _, target := range []string{
		"linux/amd64", "linux/arm64", "linux/arm", "darwin/amd64", "darwin/arm64",
		"windows/amd64", "windows/arm64", "freebsd/amd64",
	} {
		goos, goarch, _ := strings.Cut(target, "/")
		command := exec.Command("go", "list", "-deps", module+"cmd/trumpet")
		command.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch, "GOARM=7")
		output, err := command.Output()
		if err != nil {
			t.Fatalf("%s: go list -deps: %v", target, err)
		}
		for _, path := range strings.Fields(string(output)) {
			if path == "os/exec" || strings.HasPrefix(path+"/", module+"internal/trombone/") {
				t.Errorf("%s: trumpet contains %s", target, path)
			}
		}
	}
}
```

The `os/exec` check covers rule 1 as well: today neither `trumpet` nor any library it links imports that package on any of the eight targets. If a library starts importing it, the test fails and a person looks at why. The test does not catch a direct call to `os.StartProcess` or a system call; review has to.

`go test` may reuse an old pass here, because it does not see what `go list` read. So the same change adds an uncached run to `make test`:

```
go test -count=1 -run '^TestTrumpetContainsNoTrombone$$' ./cmd/trumpet
```

I tried the test on a copy of this repository. It passes on today's code. With `-count=1` it fails when a shared package imports `os/exec`, and when a Windows-only file imports a Trombone package. Without `-count=1`, both mistakes passed from the cache.

A ban on a package name passes for free if the name is wrong. So the change that adds `cmd/trombone` also tests that `cmd/trombone` does import `internal/trombone`.

## Modules, processes and data directories

**One invocation runs one module.** `brass trumpet follow` is a Trumpet process and `brass trombone <command>` is a Trombone process. Someone who wants both runs both. `brass` therefore needs no supervisor and does not re-execute itself to separate modules. A later command that starts several modules at once needs its own decision, and must start each one as a separate process.

**One data directory per module.** Trumpet keeps `~/trumpet-data` exactly as it is. Trombone gets its own directory, marker file and lock. ([Decision 0009](0009-trombone-workstreams-membership-and-task-lifecycle.md) narrows this: a conductor's process and a worker each get their own, and their own module key.) A module never opens another module's directory. If Trombone needs a public dataset that Trumpet already holds, it fetches its own copy over BitTorrent. `brass` itself has no data directory and no config file.

**Trombone is off until someone runs it.** Installing `brass`, running `brass` with no command, or following a feed never starts it. No feed, entry, class or policy can name a task, and no Trumpet code calls Trombone. Typing the Trombone worker command is the opt-in, so there is no separate switch to store. TOOT-105 decides what the worker must show before it accepts work.

**Jobs run in a child process.** The worker may start the same binary again as a job launcher, because sandbox limits are usually applied to a fresh process before the task's program starts. That is the only self-re-execution in the family. The child gets a clean environment, no open files beyond its own input and output, and no key.

### What a separate process does not do

A separate process keeps one module's crash or memory out of another. **It does not keep files apart.** On an ordinary system, any process a person runs can read every file that person can, including `~/trumpet-data` and private keys with mode 0600. Two rules follow:

- **No sandbox, no job.** The worker runs a job only inside a sandbox that denies it the network, other processes, and every file except its own job folder and the read-only programs it needs. Where a platform cannot do that, the worker refuses. TOOT-105 chooses the mechanism. ([Decision 0009](0009-trombone-workstreams-membership-and-task-lifecycle.md#untrusted-mode) loosens this: such a worker may run in untrusted mode if its person chooses it. It also calls a workstream's owner its **conductor**.)
- **Keep valuable keys off workers.** The sandbox contains the job, not a bug in the worker itself. Anyone who holds a family, feed, operator or trustee key should run the worker under a separate operating-system account or on another machine. The documentation must say so plainly.

## One identity, separate keys

| Key | Whose | Where it lives | What it does |
| --- | --- | --- | --- |
| **Family key** | One per person | A file the person names, best kept offline | Signs key lists and invites, nothing else |
| **Module key** | One per module per machine | That module's data directory | Proves the module to others |
| Feed, operator and trustee keys | As today | As today | Unchanged, and never part of the family identity |

**The family key never enters a module.** Only the short offline identity commands read it. They open no network connection and no data directory, like `trumpet keys`. A machine creates its own module key and prints the public half. The person signs that public half wherever the family key is kept, and carries the signed list back. A worker machine never needs the family key at all.

**Module keys are random, not derived.** Deriving them from the family key would let one backup restore them all, but the family key would have to be present on every new machine, and whoever stole it would hold every module key, past ones included. A random key can be replaced alone. A lost one costs a new signature, not data.

**A key list ties them together.** It is one signed file per person and module, and it holds:

- the person's public family key and the module's name;
- a sequence number;
- every module key that counts for that module now;
- the family key's signature.

A reader checks the signature and the module name, and refuses a list with a lower sequence number than the one it holds. A higher one replaces the old list whole, so leaving a key off removes it. Two different lists with the same number mean something is wrong: the reader keeps the one it has and tells its person. There is one list per module, so people who share one module do not learn what else someone runs.

**An invite introduces a person, once for the whole family.** It holds the inviter's public family key and the invitee's, signed by the inviter. The two people meet and compare the invitee's key before it is signed. Because the invite names that key, a copied invite is useless to anyone else. It carries no human names; each person writes their own label for a key. It grants nothing by itself: each module decides whom it admits, and accepting an invite never turns a module on. TOOT-105 decides how Trombone uses invites, cross-signing and removal.

**These files are private.** An invite shows who met whom. Key lists and invites go only to the people who need them, never into a feed or the DHT.

**Trumpet has no family identity.** A client ID is never tied to a person, `follow` asks for no key, and no feed, operator or trustee key may double as a family or module key. Private-key files and signed files for the family start with their own header lines, so `trumpet keys` refuses them and the identity commands refuse Trumpet's.

### When a key is lost or stolen

| Event | What happens |
| --- | --- |
| Module key lost | Make a new one and sign a new key list |
| Module key stolen | Sign a list without it. Until a reader gets that list, the stolen key still works, so tell the people who rely on it directly. A Trombone conductor machine's key also needs a [new workstream file](0009-trombone-workstreams-membership-and-task-lifecycle.md#who-does-what) |
| Family key lost | Module keys already listed keep working, but the lists cannot change. The person makes a new family key and is invited again. Keep an offline copy |
| Family key stolen | The thief can sign new lists and invites. The person tells people directly, and each stops accepting the old key. Nothing automatic can do this safely in the first version |

The fields above are decided here. The exact bytes are not: they are on the "Not yet specified" list in [ARCHITECTURE.md](../../ARCHITECTURE.md#not-yet-specified) and must be proposed there before code uses them.

## Rule changes

These are the exact changes. This pull request makes them, so they take effect when it is merged. They permit nothing today, because no Trombone code exists.

**Rule 1**, new text in full:

> **Every program is one static binary.** Pure Go, `CGO_ENABLED=0`, no runtime dependencies. A change that needs cgo, a helper process, a database server or a config file is rejected. One exception, for the Trombone worker only: it may start child processes to run a task, inside a sandbox, on a machine whose person started the worker. `trumpet` contains no Trombone package, and Trumpet code never starts a process, alone or inside `brass`. Do not build `brass` until a second module works.

**Rule 2**, new text in full:

> **No server and no phoning home.** The client talks to BitTorrent peers and the DHT only. No telemetry, no update check, no call to any host the archive runs. One exception, for Trombone only: a worker and the owner of a workstream it joined may connect directly to each other, and each proves its key before anything else is sent. Trumpet code never opens or accepts such a connection, alone or inside `brass`. The bans on telemetry and update checks cover every program here.

- **Decision 0001** stays accepted. Its title and decision now apply to each program, and it gains one line that says so.
- **README** goal 1 stays true of `trumpet` and gains one sentence promising it.

Three other rules were written for Trumpet alone. This note does not change them, but TOOT-105 must propose how they apply to Trombone:

- **Rule 4** says every instruction must verify back to a feed address. Trombone's instructions come from a workstream owner.
- **Rule 5** makes signed deletes wait 30 days. Scratch files cannot wait that long.
- **Rule 7** names one data directory and two exceptions. The identity commands need the same exception as `trumpet keys`, and job folders must be confined.

## Baritone

Baritone is a possible later module for community chat. If it is ever designed, it gets its own packages, data directory, process and module key, and its own decision note. It inherits neither exception above: it may not start processes or make direct connections unless that note says so. Nothing else about it is decided here.

## Alternatives considered

- **Keep one binary and put Trombone inside `trumpet`.** Every volunteer who only stores files would carry code that runs jobs. Rejected.
- **Replace `trumpet` with `brass`.** The same problem under a longer name. Rejected.
- **A second repository.** It cannot import `internal/`, so the swarm, key and dataset packages would have to become a public API or be copied. Rejected.
- **One shared private key for all modules.** The simplest identity, but a bug in the worker would give away the person's whole identity. Rejected.
- **A supervisor that starts every module.** More code, and a process that sits above all the others, to save typing a second command. Left out until someone needs it.

## Consequences

- Each release may carry up to three programs for eight targets. `make cross` already compiles every package; `make build` gains a line per program when that program exists.
- `brass` is larger than any single module, and a person who runs it has job-running code on disk even when it is off. Anyone who does not want that uses `trumpet`.
- A dataset used by both Trumpet and Trombone is stored twice.
- New machines need one extra step: carrying a public key to the family key and a signed list back.

## Answers from the maintainer

The maintainer accepted every recommendation in this note on 2026-12-22:

1. One repository builds several static binaries, and `trumpet` stays an unchanged program of its own.
2. Module keys are random and signed by the family key, not derived from it. The cost is a signing step for each new machine.
3. Typing the worker command is the opt-in. `brass` has no separate switch.
4. The new text of rules 1 and 2 is approved and takes effect on merge.
