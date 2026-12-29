# Open-model feed: content policy and publishing plan

**Status: draft for the maintainer's written approval (TOOT-106). Nothing here is in force, and no feed exists.** Approving this document approves the text. It does not approve publishing anything; see [What must be true before anything is published](#what-must-be-true-before-anything-is-published).

The idea is an ordinary Trumpet feed that carries openly licensed AI models. It needs no change to Trumpet. This document holds two things that change at different speeds:

- **The policy** is `policy.txt`. Its hash is in the root statement, so it can never change for the life of the feed. A different policy means a new feed with a new address. The policy therefore states rules, not lists.
- **The plan** is everything else here. It can change by pull request.

One word needs care. TERMINOLOGY.md reserves "dataset" for one torrent and rules out "bundle" and "shard" for it, and "weight" already means placement weight. This document says **model folder** for everything needed to use one version of one model, and **model file** for a file of model parameters. A model folder usually spans several datasets.

## `policy.txt`

**The maintainer accepted this text on 2026-12-23 as the final, permanent text for the first feed.** It is still not approval to publish a model or a feed; see [What must be true before anything is published](#what-must-be-true-before-anything-is-published).

The feed's class is `open`. `follow` shows this text to every volunteer before it starts, so it is short and in plain words.

```text
Open-model feed content policy, version 1

This feed carries openly licensed AI models and what is needed to use them.

It carries a model only when all of these are true:
- Its license lets anyone redistribute it, for any purpose, without asking,
  signing up or accepting terms first.
- The full license text and every required notice are published with it.
- Its model files are in safetensors or GGUF format.
- It comes with its tokenizer, configuration, model card, a record of where
  every file came from, and the source code of a program that can run it.
- A hash list published with it gives the SHA-256 of every other file, as
  the file is before any splitting for storage.

It never carries:
- pickle files, or any other model format that can run code when loaded;
- models that load only with custom code shipped for that model, even if
  the code is packed as the engine;
- built programs, installers or container images;
- customer material, private data about people, other private data or
  secrets, or a model made from any of these. Names that the publisher made
  public in license notices, credits and model cards are allowed.

Published files are never changed. A correction is a new version beside the
old one.

Following this feed stores and shares files. It never runs them. A safe file
format does not make a model accurate, fair or safe to use.

If something here breaks this policy, the archive will ask every client to
delete it. No one can promise that every copy is gone.
```

The exact bytes are fixed only when a root statement is made from the file. Until then it has no hash in any feed.

## Rules behind the policy

### Licenses and notices

The test is whether every volunteer may pass the files on. A volunteer seeds to strangers, may be a business, and never sees a click-through page.

The maintainer sorts models into rings by how much a license asks of the people who pass the files on. **This feed is ring 0.**

| Ring | Licenses | Where |
| --- | --- | --- |
| 0: free for anyone to use and share | Apache-2.0, MIT, BSD-2-Clause, BSD-3-Clause, CC0-1.0, CC-BY-4.0, once the notices are complete | This feed |
| 1: sharing is allowed, with conditions | Licenses that add use restrictions, user limits or terms that bind each recipient, such as the Llama community licenses, the Gemma terms and the OpenRAIL family. Also any model whose download requires accepting terms | Refused here. A possible later feed |
| 2: unusual or commercial restrictions | Business Source License, non-commercial, research-only, no-derivatives and similar | Refused here. Probably never a feed |
| None | No license, or an unclear one | Refused everywhere |

A volunteer who follows ring 0 never receives another ring. The policy is permanent, so ring 1 would be a separate feed with its own address, keys and policy, and a class other than `open`, so that `follow` refuses it without `--accept-class`. It is not designed here. Ring 0 is the lowest-risk choice for volunteers, not a promise of no risk.

Any license not listed in ring 0 is refused until the maintainer adds it to that row by pull request. The policy's own test still applies: a license that fails it cannot be added.

- Check the license of each component. The model files, tokenizer, model card and engine can differ, and a derived model also carries its base model's terms.
- Read the license file at the pinned revision. A tag on a model page is not evidence.
- Keep license, notice and attribution files byte for byte, including the engine's and its vendored dependencies'.
- If the archive converted or quantized a file, say so prominently in `SOURCE.md`. Apache-2.0 and CC-BY-4.0 both require changes to be stated.

This is a screening rule, not legal advice.

### File formats

The check is an allowlist. A file that is not on it is not published.

| Where | Allowed |
| --- | --- |
| Model files | `.safetensors` and `.gguf`, confirmed by content and not only by name: GGUF starts with the bytes `GGUF`; safetensors starts with an 8-byte length and a JSON header |
| Tokenizer, configuration | Plain data: JSON, text, SentencePiece `.model` files |
| Chat template | A Jinja template, alone or inside another file. It is a small program, so a person must read it first |
| Documents | Plain text or Markdown |
| Inference engine | One source tarball, plus its license |

This excludes pickle in every form, including `.bin`, `.pt`, `.pth`, `.ckpt` and `.pkl`.

**No custom remote code.** This rule covers everything outside `engine/`. Refuse a model that ships Python files or other loader code, whose configuration has an `auto_map` entry, or whose instructions ask for `trust_remote_code`. It must load with the engine source in its own folder and nothing else. The engine is a program in its own right that supports this kind of model; a model's custom loader files packed into a tarball are not an engine. Do not strip an `auto_map` entry to make a model pass; that publishes a modified model that may not work.

**What these formats do not promise.** Safetensors and GGUF hold data and do not run code by design. A bug in the program that reads them can still be exploited. A chat template, including the one embedded in a GGUF file, is a small program that the engine interprets, so a person reads it before publication.

The source tarball in `engine/` is the one place program code belongs, and it may be in any language, Python included. The chat template is the one exception outside it, and only after a person has read it. Trumpet stores it like any other file and never builds or runs it.

### What a model folder holds

```
<model>/                         the collection root, one collection per model
  r1/                            one version; never changed once published
    LICENSE                      the model's license, plus NOTICE and similar files
    README.md                    the upstream model card, unchanged
    SOURCE.md                    where every file came from
    SHA256SUMS                   every other file in this version, before splitting
    engine/<name>-<commit>.tar.gz
    engine/LICENSE
    model/                       model files, configuration and tokenizer
```

- **One collection per model.** Volunteers choose with `--only` and `--skip`, which work on collections.
- **The engine is in every model folder.** Packing does not share files across datasets, so this costs its size again each time. In return, a folder is complete on its own.
- **Tokenizer and configuration are separate files** even when a GGUF file embeds them, so the original is still there if a conversion was wrong.
- **`SHA256SUMS` is ordinary `sha256sum` output.** A manifest covers one dataset. This file is what shows that a whole model folder has arrived. It lists a split file once, by its original path; the hashes of the parts are in the part datasets' manifests.
- **`SOURCE.md` is prose for people.** No program reads it. If one ever needs to, its format goes into ARCHITECTURE.md first.

The engine tarball holds source only: no built programs and no pickle files. It includes submodules and, where their licenses allow, vendored dependencies. `SOURCE.md` names the compiler and anything else needed to build it.

### Versions and hashes

- Pin every upstream by full commit hash. Never record only a branch or a tag, because both can move.
- Never reuse a path for different bytes. Inside a collection the later file wins, so a reused path would hide the old one.
- A change to a model, tokenizer, configuration or engine file is a new folder: `r2` beside `r1`. If `r1` should no longer attract copies, the operator retires its datasets.
- A new folder costs its full size again. `publish` skips a file only when both its path and hash are already listed, so an unchanged 25 GB model file under `r2/` is another 25 GB on volunteers' disks, times the number of copies.
- A mistake only in the documents therefore gets a small folder, `r1-docs1`. It holds every document corrected so far, not only the latest, a line saying they replace those in `r1`, and its own `SHA256SUMS`. The model files stay where they are. Before using `r1`, list the collection's paths and read the highest-numbered `r1-docs` folder, if there is one. A later `r2` includes the corrections.
- Take any folder that is no longer listed, whether retired, deleted or voided, out of the staging tree before the next `publish`. `publish` skips only files that are still listed, so a withdrawn version left in staging is packed and listed again.
- Hash the engine tarball that is published, and keep that file. GitHub does not promise that a tarball it generates will have the same bytes later. Prefer a tarball the engine's project uploaded to its release.
- If the archive must make the tarball, export it from the pinned commit into a clean folder, without `.git` or untracked files, and set the owner and group to neutral values. An ordinary `tar` of a checkout records the local user name and can carry an access token from `.git/config`. List the contents, owners included, before staging it.

### Source provenance

`SOURCE.md` says, for every file or group of files:

- the upstream project and URL, the full commit hash, and the date it was fetched;
- the hash or signature upstream publishes, if any, and whether it matched;
- whether the file is unchanged. If not: the source file's hash, the tool and its commit, and the exact command, run from a neutral folder with relative paths so it reveals nothing private;
- which license applies and where its text is.

It also says who published the model and which base model it derives from. Get files from the model's own publisher; a re-upload by someone else needs a hash match with the original. Leave out the ingest side's user names, home-directory paths and machine names: this file is public for good.

A matching hash shows the bytes are the ones upstream published. It does not show that upstream was honest.

### No customer material, in any public feed

Customer material never goes into a model feed or a test feed. That covers files, prompts, logs, transcripts, evaluation data, and any model trained or tuned on them.

Every dataset is public and there is no private test mode. A signed delete is best effort, so a mistake cannot be taken back. Test feeds use generated files, or a small model that already passes this policy.

## Files over 10 GB

A dataset holds at most 10,000,000,000 bytes, including its manifest. A file stays whole only if it and its own manifest line fit under that cap; otherwise `publish` splits it into parts, each in its own dataset. A file just short of 10 GB can therefore still be split. **A part is not a model file. No engine can load one.** Join the parts and check the whole file before use.

If upstream already offers the same model in several files of 9.9 GB or less, publish those. Files under about 8.9 GB are better still: a volunteer with the smallest budget, 10 GB, has at most 9 GB to fill, so a larger dataset never reaches them. Engines read such sets directly and nobody needs to join anything. Upstream names like `-00001-of-00003.gguf` are complete files in a set; Trumpet's `.part0001of0003` names are raw slices.

To join by hand, with every part in one folder:

```
cat example-12b-f16.gguf.part0001of0003 \
    example-12b-f16.gguf.part0002of0003 \
    example-12b-f16.gguf.part0003of0003 > example-12b-f16.gguf.unchecked
sha256sum example-12b-f16.gguf.unchecked
```

1. Check that every part is there. `MMMM` in the name is the total.
2. Join them in number order under a temporary name.
3. Compare the hash with the file's line in `SHA256SUMS`, or in the `wholes` file that every part dataset carries.
4. Rename the file only if they match. Otherwise delete it. `retrieve` has already checked each part's own hash, so the usual cause is a missing part or parts from two versions. Delete the parts and fetch them again from datasets of one version.

Joining needs free space for the parts and the whole file together: about 50 GB for a 25 GB file.

Joining parts from several datasets, starting from a feed address, is TOOT-63. Today `trumpet retrieve` takes only a dataset ID and writes the one part that dataset holds, under its part name. Use that for rehearsals with generated files only. For a real model, dataset IDs must come from the feed's verified index: with an ID from a web page or a message, every hash can match and the model can still be the wrong one.

## What must be true before anything is published

Writing this policy is separate from publishing under it. This document can be approved now. Publication waits for all of these.

| Needed | Why | State on 2026-12-23 |
| --- | --- | --- |
| TOOT-38, `publish` online half | Trumpet cannot seed a feed, and nobody can find one by its address, without it. `publish` works only with `--no-seed` today | Not started |
| TOOT-62, `retrieve` from a dataset | Fetching and checking files from one dataset | Merged |
| TOOT-63, `retrieve` from a feed | Finding a model folder by feed address and joining parts across datasets | Not started |
| The maintainer's approval of the exact `policy.txt` | Its hash is permanent | Accepted 2026-12-23 as final text; see the answers below |
| Keys: one operator key, one feed key and five independent trustees | The root statement names the operator and trustees | Not arranged |
| The maintainer's written go-ahead for the first model | Publication cannot be undone | Not given |

One rehearsal is possible before TOOT-38: pack generated files with `--no-seed`, seed a dataset with a stock BitTorrent client, and fetch it elsewhere with `trumpet retrieve <dataset ID> '<path regex>' <dest folder>`. That dataset is public too, so the rule on customer material applies.

### Recommended before the first publication

These are **recommended, not required**. Publication does not wait for them: the maintainer decided on 2026-12-23 that takedown support is not a prerequisite. In practice the first publication probably will wait for them, because without them the policy's promise to ask for deletion cannot be carried out.

| Recommended | Why | State on 2026-12-23 |
| --- | --- | --- |
| TOOT-39, signing and appending retire, delete and void entries | Without it the archive cannot ask anyone to delete a mistake, which the policy promises to do | Verifying, pull request open |
| TOOT-51 and TOOT-73, clients obeying a delete and an emergency erase | Without them the request has no effect on volunteers' disks | Not started |

If the first model is published before these land, the archive has no way to ask clients to delete it yet. A kill switch is not a substitute: an emergency erase also needs the trustee signatures and client support.

`follow` can store and seed datasets, but there is no release yet. Until volunteers run it, the archive's machine may hold the only copy and must keep seeding.

## Worked plan

The example is invented: `example-12b`, Apache-2.0, with one 25,000,000,000-byte GGUF file.

**1. Screen.** Read the license, format and remote-code rules above against the pinned upstream revision. Stop at the first failure, before downloading the model files.

**2. Stage.** Build `staging/example-12b/r1/` from real files.

- Remove any version that has been retired, deleted or voided.
- Copy only the files on the allowlist. `publish` packs every regular file it finds, including hidden files left by download tools.
- Do not use symbolic links. `publish` skips them with a warning, so a model file linked from a download cache would be missing.

**3. Record.** Write `SOURCE.md`, then make `SHA256SUMS` last, from inside `r1/`, covering every other file.

**4. Test offline.** On a clean machine with no network, check `SHA256SUMS`, build the engine from its tarball, and load the model with it. A second person repeats the license and format checks and reads the chat template.

**5. Pack, with no network.** The first run for a feed also takes the root statement, the policy and the first key statement, which the operator key signs offline:

```
trumpet publish staging/example-12b --collection example-12b \
    --work-dir model-feed-work --feed-key feed.key \
    --root root.txt --policy policy.txt --key-statement key-statement-1.txt \
    --copy --no-seed
```

`--copy` matters. By default the datasets share bytes with the staging folder through hard links, and editing a staged file would damage the published one.

Expect these datasets, because files are packed in path order and each part stands alone. This assumes everything before the GGUF file fits in one dataset together. Manifest paths start at the collection root, so every path below begins with `r1/`:

| Dataset | Holds |
| --- | --- |
| `example-12b-000001` | Under `r1/`: `LICENSE`, `README.md`, `SHA256SUMS`, `SOURCE.md`, `engine/`, `model/config.json` |
| `example-12b-000002` | `r1/model/example-12b-f16.gguf.part0001of0003`, 8,333,333,334 bytes |
| `example-12b-000003` | `r1/model/example-12b-f16.gguf.part0002of0003`, 8,333,333,334 bytes |
| `example-12b-000004` | `r1/model/example-12b-f16.gguf.part0003of0003`, 8,333,333,332 bytes |
| `example-12b-000005` | `r1/model/tokenizer.json`, which sorts after the split file |
| `catalog-000001` | The manifests, for searching by path |

**6. Review the result.** Any warning is a stop. Compare the manifests with `SHA256SUMS`: its paths start inside `r1/`, so add that prefix, and look up a split file in `wholes` instead. Check that the split count is what you expected. Until the feed is first seeded, a mistake costs nothing: delete the work directory and start again.

**7. Get the go-ahead.** The maintainer approves this model in writing, having seen the license, `SOURCE.md` and the dataset list.

**8. Publish. Blocked on TOOT-38.** Seed the datasets and put the feed's records in the DHT. First, on the offline machine, run `trumpet keys item --key operator.key --in key-statement-1.txt --out items/key-statement-1.dht-item` and copy that file into `model-feed-work/dht-items/`. Without it, nobody can find the feed from its address.

**9. Prove it from outside. Blocked on TOOT-63.** On another machine, with only the feed address, retrieve `r1/` and the highest-numbered `r1-docs` folder, if any, let the parts join, check `SHA256SUMS`, build the engine and load the model. Then repeat the recovery with a stock BitTorrent client, `cat` and `sha256sum`. A stock client cannot read a feed address, so give it the index's info hash from the first run. Announce the feed only after both work.

**10. Keep seeding** until the seed-and-leave report shows 5 verified holders for every dataset.

**When something is wrong after publication,** use the strongest action that applies:

| Problem | Action |
| --- | --- |
| A newer version exists | Publish `r2`; retire `r1` if new copies are no longer wanted |
| A harmless mistake only in the documents | Publish `r1-docs1`. The old documents stay in the feed, so a secret or private data in them needs the last row instead |
| A license problem, a refused format, or a wrong file | Signed delete: seeding stops at the next feed read, erasure follows 30 days later |
| Customer material, private data, or anything no holder should keep | Emergency erase, signed by the operator and three trustees, and tell the people affected |

None of these confirms that every copy is gone. A signed delete acts on this feed only: a volunteer who also follows another feed that lists the same dataset, such as a fork, keeps holding and seeding it for that feed.

## Findings for TOOT-76: verifying a Trumpet release through a feed

The same mechanism could carry signed Trumpet releases. TOOT-76 decides how a volunteer verifies a release; these are inputs to it, not a decision and not a new ticket.

1. **It cannot verify a first download.** Checking a feed takes a program that reads BEP 44 records and checks Trumpet's signatures. A volunteer's first binary cannot vouch for itself. A feed can help from the second binary on.
2. **The feed address must arrive outside GitHub.** An attacker who controls the GitHub account can replace an address in the README as easily as a binary.
3. **A feed signature is an online signature.** Only the feed key can add datasets, and it lives on the ingest machine. An add signed by the operator key has no effect. A stolen feed key could list a false release until the operator voids it or trustees freeze the key.
4. **So a feed is a second channel, not a replacement for an offline release signature.** The release should carry its own signature file, checked the same way whether it came from GitHub or a feed.
5. **The signed entry names a dataset by its BitTorrent v1 info hash, which is SHA-1.** The SHA-256 manifest is protected only through it. This is another reason to sign the release's own SHA-256 list.
6. **It would need its own feed.** The policy above refuses built programs, and a policy cannot change.
7. **It fits the rules on self-update and phoning home** as long as a person runs `retrieve` by choice and Trumpet never checks for a new version.
8. **It has the same prerequisites:** TOOT-38 to publish, and TOOT-63 to fetch by feed address.

## Maintainer's answers, 2026-12-22

1. **A license elsewhere in the feed is enough.** Each part of a split file is alone in its dataset, and packing can also separate a whole model file from its license. So a volunteer can seed model data without holding the license. Every model folder still carries the full license and notices. This is the maintainer's judgment, made without legal advice, and it is revisited if a rights holder objects. An objection is handled as a license problem, in the table above.
2. **The short license list is right for the first feed.** It keeps the risk to volunteers low. The other families belong to later rings.
3. **The engine source goes in every model folder.**
4. **The `policy.txt` is accepted as the permanent text for the first feed.**

## Maintainer's answers, 2026-12-23

5. **Publication does not need to wait for takedown support.** TOOT-39, TOOT-51 and TOOT-73 are recommended, not required, although in practice the first publication probably will wait for them. The required prerequisites above are unchanged otherwise.
6. **Accepting the policy text does not approve publication.** The `policy.txt` above is confirmed, accepted and final, but no model or feed may be published without the separate written go-ahead below.
