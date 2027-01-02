# Advisory review setup and operations

TOOT-3 ports an advisory Ergo/Ponytail review to pull requests. It is separate
from `.github/workflows/ci.yml`; `make check` (gofmt, go vet, go test, build and
all eight cross-compiles) remains the merge gate. The reviewer reports findings
and never edits code.

## Trumpet-specific adaptations and port scope

The source is the local kubetorio checkout at commit
`dcbba7ae5bbca116604a8999b26f272fe789e2d71bb16a15979f9bc367a8ad72`.
The port keeps the pipeline's behavior and pins; the changes are limited to
repository identity, operating names, local wiring, and Trumpet-specific review
context:

- GitHub repository is `TheHRP/trumpet`; OIDC trust is restricted to this
  repository and to `.github/workflows/advisory-review.yml` on `main`.
- Repository variables are `TRUMPET_BEDROCK_REVIEW_ROLE_ARN` and optional
  `TRUMPET_BEDROCK_REVIEW_REGION`. The comment marker, GitHub user agent,
  workflow concurrency/session names, temporary-directory prefixes and the two
  unprivileged review users use `trumpet`/`TRUMPET` names.
- `make review [BASE=<branch-or-commit>]` is the local entry point, with `main`
  as the default base. It is separate from `make check`; `make check` does not
  require Node, npm or network access.
- The review contract points the reviewer at README, ARCHITECTURE.md and
  TERMINOLOGY.md for Trumpet's load, durability and vocabulary constraints.
  Its trust boundaries, output shape and read-only tool restrictions are
  unchanged.
- Review helper tests live in `.github/advisory-reviewer/test/` and run with
  `npm test` after `npm ci`. Model-backed fixtures and their runner are in
  `test/advisory-review/`.
- The Go client remains one static binary. Node.js, Pi, Ponytail and Amazon
  Bedrock are review-time tooling only: they are not linked into, downloaded by
  or contacted by the Trumpet binary, and they add no runtime dependency.

The external pins are unchanged from the source: Pi 1.10.0, Ponytail 5.4.0,
Ergo `us.amazon.ergo-1.0`, and the action commit SHAs. The pipeline's own
`npm test` suite is run locally as part of this port; live GitHub and
model-backed fixture runs are deferred until the maintainer configures the
GitHub variable and AWS OIDC role described below.

## Local review before a PR

The port also includes `make review`, a local entry point to the same pipeline.
It is for reviewing real work before a pull request exists. It runs the model
step in the River Pilot app; CI and `REVIEW_BACKEND=pi` use Pi with Ergo. It needs no GitHub
configuration and does not use GitHub OIDC, repository AWS keys, a credential
broker, a PR comment, or sudo. It prints the review to stdout and never stages
files or posts anything. Nothing limits the River Pilot reviewer's tools, and it
sends the code to River: read [the risk](#the-river-pilot-reviewer) first. With
Pi, the reviewer can only read and search.

**Check every finding against the code before you act on it.** Both reviewers
report some things that are not true. Answer a false finding with the reason why
it is false, and change nothing for it.

```sh
make review                      # diff against local main
make review BASE=origin/main     # choose another base
make review BASE=HEAD~3          # any branch, tag or commit works
REVIEW_BACKEND=pi make review    # Pi with Ergo, which is paid
```

`BASE` defaults to `main`. The review diff is assembled in layers: commits
from `git merge-base BASE HEAD` to `HEAD`, then staged changes, then unstaged
working-tree changes. That keeps committed and staged work visible even if a
later working-tree edit hides it. Untracked files are excluded unless you opt in:

```sh
git add -N path/to/new-file       # intent-to-add; use `git add -N .` for all
make review
```

`make review` does not run `git add` for you. Ordinary `git add <paths>` works
too; the point is to make new files visible in `git diff`.

Prerequisites:

- Node.js >=22.19.0 and Git on `PATH`.
- The River Pilot app, installed, running and signed in.

If the app is missing, closed or signed out, `make review` says so and stops. It
never uses Ergo by itself, because Ergo costs money.

With `REVIEW_BACKEND=pi` you need these instead of the app:

- A Pi runtime. The local runner uses `PI_CLI=/path/to/pi/dist/cli.js` when
  set, otherwise `.github/advisory-reviewer/node_modules` when present
  (install the pinned runtime with
  `cd .github/advisory-reviewer && npm ci --ignore-scripts`), otherwise `pi` on
  `PATH`. The pinned runtime is preferred because CI uses Pi 1.10.0.
- Existing Pi/Bedrock authentication. Sign in with `/login amazon-bedrock` in
  Pi, or provide an ambient AWS credential source (`AWS_PROFILE`,
  `AWS_REGION`, IAM keys, ECS/IRSA, or `AWS_BEARER_TOKEN_BEDROCK`). The runner
  copies `auth.json` and `models.json` from `~/.pi/agent` (or
  `PI_CODING_AGENT_DIR`) into a private temporary directory and never prints
  them. The auth copy is a regular private file in a directory separate from
  the prompt-visible diff/base directory, and known credential values from it
  are added to the output scrubber. It preserves the developer's provider
  configuration and applies the same Ergo model identity and pricing as CI.
  Local runs allow 65,536 output tokens and a 32 MiB JSON stream so large
  diffs can finish; the CI workflow keeps its 8,192-token and 8 MiB limits.

  Ergo 1.0 supports a 1,000,000-token context window. Pi's catalog lists
  1,048,576; the shared model override pins the confirmed 1,000,000 ceiling
  and preserves a smaller developer override rather than exceeding it. The
  local 65,536 value is an output-token cap, not a context-window setting.

The local runner cannot create CI's separate-UID sandbox without sudo. The
reviewer runs with the developer's permissions, so review only checkouts and
files you trust. The runner limits Pi to read/search tools, gives the reviewer a
temporary snapshot of
tracked working-tree files instead of the live checkout, keeps relative
symlinks inside that snapshot, and rejects output that contains known
credential material. SIGINT and SIGTERM kill every running reviewer and remove
both temporary directories.

With Pi, the reviewer runs with the same vendored Ponytail prompt, review contract,
`us.amazon.ergo-1.0` model, thinking setting and `read,grep,find,ls` allowlist
as CI. It receives a temporary base checkout, a temporary snapshot of tracked
working-tree files, and a bounded diff; the live checkout is not the reviewer's
working directory, and untracked files are not visible to it. The runner uses
the same output parser, sanitizer and cost calculation as the PR path. It
prints diagnostics and cost to stderr, and the review itself to stdout.

Large diffs are split at file boundaries into deterministic chunks. A file too
large for one chunk is split with its header repeated on every piece. Each
chunk gets its own model call, and findings are merged by path and line and
renumbered into a single review. The limits differ:

| Limit | `make review` | with `REVIEW_BACKEND=pi` | CI |
| --- | ---: | ---: | ---: |
| Chunk size | 16 KiB | 48 KiB | 256 KiB |
| Chunks reviewed | 144 | 48 | 4 |
| Chunks running at once | 1 | 8 | 1 |
| Time per chunk | 6 minutes, then 15 for the second model; 15 when there is only one | 30 minutes | 10 minutes for all chunks |
| Findings in the merged review | 200 | 200 | 12 |
| Merged review | 60,000 characters | 60,000 characters | 20,000 characters |

The local chunks cover any diff that fits in CI's 1 MiB. Anything past the
chunk limit is named in the review's `Not checked` line and on stderr, with the
affected files. When the findings do not fit in the merged review, the least
severe are left out and `Not checked` says how many.

A local chunk that fails costs only itself: the others are kept, and `Not
checked` names the failed chunk, its files and the kind of failure. The reason
is on stderr. After a failed login or a reviewer that cannot start, no waiting chunk
is started. River Pilot gets one more try at the chunk first. There is no review
only when every chunk fails, or when a chunk's output contains credential material, which stops the run. Findings are
printed by severity and then in diff order; when a chunk finishes makes no
difference.

Each chunk's reviewer can read the whole tree but is asked to review only its
own part of the diff, so smaller chunks make it easier to miss a problem that
shows only when two parts of the change are read together.

With Pi, a local review also stops a chunk when Pi sends no event for five
minutes, and
either local timeout reports how far Pi got.

A successful review exits 0 whether or not it has findings: it is advisory.
Failures are classified and reported separately: timeout/deadline,
authentication/authorization (only when River Pilot or Pi reports it), model or
service errors, malformed output, and context/output-limit (oversized review)
failures. Non-auth failures never claim a credentials problem. Missing Node,
Git, River Pilot or Pi, a bad base, an empty diff and invalid reviewer output also exit
nonzero and say that no review was produced. Those messages are
setup/infrastructure failures, not code findings.

For debugging, `KEEP_REVIEW_TEMP=1 make review` keeps the temporary review
files, and with Pi the separate auth copy, and prints their paths. They contain
sensitive data; delete them when done.

### The River Pilot reviewer

The maintainer made it the default on 2027-01-01, mainly because of Ergo's cost.
It runs the model step in the River Pilot app. The Ponytail prompt, the review
contract, the merging and the output checks are the ones Pi uses.

`river/deepseek-ai/DeepSeek-V4.1-Flash-1214` reviews each chunk first. If it does
not finish within 6 minutes, or its reply breaks the report format, its thread
is stopped and `river/moonshotai/Kimi-K3.1-Pro` reviews that chunk once more, with
15 minutes. A model that you choose yourself has 15 minutes too.
Kimi is fast, but more of its findings were false. The last line of the report
says which model reviewed each chunk. A chunk that fails with both leaves the
review partial. Chunks are reviewed one at a time, because River's free tier does
not cope well with many requests at once. A large review therefore takes long: a
hard chunk takes 8 to 12 minutes, and #115 has 14 chunks. Keep the computer on
power and awake. If the app misses an answer, for example because the computer
slept, the same model reviews that chunk once more; if the app then fails again,
the chunks that are left are not reviewed.

```sh
RIVER_PILOT_MODEL=river/moonshotai/Kimi-K3.1-Pro make review   # this model only, with no second one
```

The 6 minutes come from #115. Of 21 DeepSeek reviews of 16 KiB chunks that
finished, 16 took less than that, and the slowest took 14.4 minutes. Nine others
were still running after 30. The comparison with Ergo is on #116.

The runner uses the app's own command line and never reads its sign-in.
`RIVER_PILOT_CLI` names the program when it is not in `/Applications`.

**The risk: this reviewer is not limited to reading.** River Pilot 0.1.0 has no
setting that limits a thread's tools, and its commands run with your
permissions, without a sandbox. The prompt tells the reviewer to read and search
only, but nothing enforces that. Text in the reviewed code could talk it into
running a command. So review only code you trust, and know what the runner does
and does not do about it:

- Each run works in a new temporary folder outside every checkout, with no
  `.git` and no remote. The folder is removed at the end.
- After the run, the runner compares that folder and your checkout with how they
  were before. If anything changed, it lists the files, prints no review and
  exits nonzero. Your checkout is compared by its tracked and untracked files,
  `HEAD` and the index, so an edit that you make during the review counts too.
- It does **not** notice a change to an ignored file, to the rest of `.git`, or
  anywhere else on the machine, and it does not notice what was read or sent. It
  undoes nothing.
- It never answers a question or approves anything. A thread that asks is
  stopped, and its chunk has failed.

**What River receives.** The app lists both models above as free with trace
sharing required. River therefore gets the diff and whatever else the reviewer
reads, and may keep it. Each run says so in one line before it starts. Do not
use this reviewer for code that is not public.

Each attempt at a chunk is one thread, named `Trumpet review ...`. The runner
moves a thread to Retired when it ends, where you can still read it. A timeout
or Ctrl-C stops the thread first. If the app stops answering, the runner
names the threads that you must stop yourself; a second Ctrl-C does not wait for
the app at all. A message to a retired review thread starts it again, but its copy
of the code is gone. The report ends with the backend,
the models and a note that no cost is available, because River Pilot reports none.

## What runs

`.github/workflows/advisory-review.yml` has two jobs:

1. `review` reads the PR diff and checks it out as data, then runs Pi in print
   mode with Amazon Bedrock `us.amazon.ergo-1.0`, thinking off, and only the
   `read`, `grep`, `find` and `ls` tools. It has no repository or pull-request
   write permission; its only `write` scope is `id-token: write` for OIDC.
2. `publish` downloads the bounded result and creates or updates one comment.
   It is the only job with `pull-requests: write`. It never checks out PR code.

The comment contains a hidden `trumpet-advisory-review:v1` marker. Later
pushes update that comment; duplicate marker comments created by the workflow
are removed. Chunked reviews are aggregated into this one comment, so a large
PR does not produce a comment per chunk. Reviewer failures, timeouts,
malformed output and missing configuration produce an infrastructure notice
that explicitly says it is not a code finding. The job is `continue-on-error`;
do not add it to required status checks. Consider a blocking policy only after
measuring precision on real PRs.

The workflow uses `pull_request_target` so fork PRs cannot replace the workflow
or helper scripts. The workflow, helpers and base checkout come from the PR
base SHA. The PR head is only review input:

- `npm ci` runs in the trusted base checkout, never in the PR checkout.
- No PR title, body or branch name is interpolated into a prompt or shell
  command.
- No `make`, test suite or package script from the PR is executed.
- The model runs as an unprivileged user with read/search tools only. It cannot
  write to the workspace, and `bash`, `edit` and `write` are not enabled.
- Pi's environment is rebuilt with only the model endpoint, region and a
  loopback credential-broker URI. AWS keys, the GitHub token and the OIDC
  request token are not passed to Pi.
- Short-lived AWS credentials live in a broker process under a different UID.
  The model user cannot read the broker's environment. The runner temp
  directory is mode 0700 before Pi starts.
- Output is size-limited, parsed from Pi's JSON event stream, checked for the
  required review shape and file/line references, screened for credential
  material, and stripped of active @mentions before the publisher sees it.

Use GitHub-hosted ephemeral runners. A self-hosted runner would need an
equivalent UID, temp-directory and network sandbox before this should be
enabled.

### Pinning

| Component | Pin |
| --- | --- |
| Pi | `@earendil-works/pi-coding-agent` **1.10.0**, exact version in `package.json` and `package-lock.json` |
| Ponytail | **5.4.0**, commit `4b36f09c2754e7663f93afe1ee8b79b684e59356`; vendored `skills/ponytail-review/SKILL.md` with SHA-256 `d8cd6b9566e0c92907a6fd9a503860a4e332548f4a2c078aba63ab213d5a89da` |
| Ergo | `us.amazon.ergo-1.0` (US cross-region inference profile) |
| Actions | checkout 4.4.0, setup-node 4.4.0, configure-aws-credentials 4.3.1, upload-artifact 4.6.2, download-artifact 4.3.0; full commit SHAs |

`PONYTAIL-PROVENANCE.md` describes the prompt update procedure. The vendored
prompt is MIT licensed; its license is in `ponytail-LICENSE.txt`. Pi 1.10.0
declares MIT in its package manifest. The lockfile's 121 packages all declare
permissive licenses (MIT, Apache-2.0, BlueOak-1.0.0, BSD-3-Clause, ISC or 0BSD)
and keep their own notices when npm installs them. None of this review tooling
is vendored into or linked with the Trumpet binary.

## AWS, GitHub permissions, secrets and setup

### Permissions and secrets

The workflow has no top-level token permissions. Its jobs need exactly these
scopes:

| Job | Permissions | Why |
| --- | --- | --- |
| `review` | `contents: read`, `pull-requests: read`, `id-token: write` | Read the trusted base and PR diff; request the OIDC token for AWS. |
| `publish` | `actions: read`, `contents: read`, `pull-requests: write` | Read the run artifact and create/update the one advisory comment. |

`GITHUB_TOKEN` is supplied automatically by Actions; no personal access token
is needed. The only required repository variable is
`TRUMPET_BEDROCK_REVIEW_ROLE_ARN`. `TRUMPET_BEDROCK_REVIEW_REGION` is optional.
**No AWS access key, secret access key or session token belongs in repository
secrets.** AWS credentials come from the short-lived GitHub OIDC role below.

A maintainer with repository admin access must add the Actions variables. An
AWS administrator must enable Ergo, create the OIDC provider if needed, and
create the least-privilege role. The job is advisory and uses
`continue-on-error`; do not make it a required status check.

### 1. Enable Bedrock and verify Ergo

Enable Amazon Ergo 1.0 model access in the account and verify the US inference
profile in `us-east-1`. The profile routes to us-east-1, us-east-2, us-west-1
and us-west-2. A low-cost smoke test with administrative credentials is:

```sh
aws bedrock-runtime converse \
  --region us-east-1 \
  --model-id us.amazon.ergo-1.0 \
  --messages '[{"role":"user","content":[{"text":"Reply with one word: ok"}]}]' \
  --inference-config '{"maxTokens":128}' \
  --query 'stopReason' --output text
```

This command is only a setup check. CI does not need AWS CLI credentials or a
pre-installed AWS CLI.

### 2. Add the GitHub OIDC identity provider

In IAM, add the OpenID Connect provider
`https://token.actions.githubusercontent.com` with audience
`sts.amazonaws.com`, if it does not already exist. Follow the AWS console/CLI
flow for GitHub Actions; do not create long-lived IAM user keys for this
reviewer.

### 3. Create the least-privilege role

Replace `ACCOUNT_ID` below. This trust policy accepts only this repository's
pull-request tokens, and only when the job is the workflow pinned on `main`.
The exact `job_workflow_ref` is what prevents a modified PR workflow from
using the role.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Effect": "Allow",
      "Principal": {
        "Federated": "arn:aws:iam::ACCOUNT_ID:oidc-provider/token.actions.githubusercontent.com"
      },
      "Action": "sts:AssumeRoleWithWebIdentity",
      "Condition": {
        "StringEquals": {
          "token.actions.githubusercontent.com:aud": "sts.amazonaws.com",
          "token.actions.githubusercontent.com:sub": "repo:TheHRP/trumpet:pull_request",
          "token.actions.githubusercontent.com:event_name": "pull_request_target"
        },
        "StringLike": {
          "token.actions.githubusercontent.com:job_workflow_ref": "TheHRP/trumpet/.github/workflows/advisory-review.yml@refs/heads/main"
        }
      }
    }
  ]
}
```

If the workflow path, repository or default branch changes, update this
condition. Keep the role's maximum session duration at one hour.

Attach this permissions policy. The first resource is the source inference
profile; the four foundation-model resources are the US profile's destinations.
There are no S3, EC2, IAM, logging or other Bedrock permissions.

```json
{
  "Version": "2012-10-17",
  "Statement": [
    {
      "Sid": "InvokeOnlyErgoUS",
      "Effect": "Allow",
      "Action": [
        "bedrock:InvokeModel",
        "bedrock:InvokeModelWithResponseStream"
      ],
      "Resource": [
        "arn:aws:bedrock:us-east-1:ACCOUNT_ID:inference-profile/us.amazon.ergo-1.0",
        "arn:aws:bedrock:us-east-1::foundation-model/amazon.ergo-1.0",
        "arn:aws:bedrock:us-east-2::foundation-model/amazon.ergo-1.0",
        "arn:aws:bedrock:us-west-1::foundation-model/amazon.ergo-1.0",
        "arn:aws:bedrock:us-west-2::foundation-model/amazon.ergo-1.0"
      ]
    }
  ]
}
```

### 4. Configure repository variables

Under Settings > Secrets and variables > Actions > Variables, add:

- `TRUMPET_BEDROCK_REVIEW_ROLE_ARN` (required): the role ARN, for example
  `arn:aws:iam::ACCOUNT_ID:role/trumpet-advisory-review`.
- `TRUMPET_BEDROCK_REVIEW_REGION` (optional): defaults to `us-east-1`. If
  changed, update the inference-profile resource and regional destinations in
  the role policy.

No AWS access key or secret belongs in repository secrets. If the role
variable is empty, the workflow skips the model call and posts a clear setup
notice instead of failing CI.

The workflow starts reviewing PRs after it has landed on the base branch.
`pull_request_target` reads the workflow from the base branch, so the PR that
first introduces it cannot review itself.

## Cost and latency

Ergo US on-demand rates used by the Pi 1.10.0 catalog in us-east-1 are:

| Usage | USD |
| --- | ---: |
| Input | $1.10 / 1M tokens |
| Output | $3.30 / 1M tokens |
| Cache read | $0.033 / 1M tokens |
| Cache write | $1.375 / 1M tokens |

Check [Amazon Bedrock pricing](https://aws.amazon.com/bedrock/pricing/) for
current rates. The workflow limits output to 8,192 tokens, the diff to 256 KiB
per chunk and at most four chunks (1 MiB total), Pi's stdout to 8 MiB per
chunk, the review comment to 20,000 characters, and all chunks together to 10
minutes. Later chunks beyond the hard limit are named but not reviewed. It
does not set a hard AWS spend cap; use an AWS Budgets alert for the account or
role if needed.

A local Ergo review of a large diff costs more, because every chunk is a separate
review. Pull request 73 (325 KB, 8 chunks at once) took 20 min 44 s and about
$11.28 on 2026-12-29. Single chunks took between 3 and 21 minutes and cost
$0.59 to $2.98. The printed cost leaves out chunks that failed.

Measured on the source pipeline on 2026-12-20 with Pi 1.10.0 and Ergo (details
in [advisory-review-verification.md](advisory-review-verification.md)); these
are source fixtures, not a live Trumpet pull-request run:

- Seeded-defect fixture: 25.7 s, 33,102 total tokens, about $0.0235.
- Clean fixture: 13.3 s, 17,039 total tokens, about $0.0116.

Expect a small PR to take roughly 15-30 seconds of model time, plus GitHub
queue, checkout and npm install time. Larger PRs and more caller/test reading
cost more. Uncached input adds $0.11 per 100k tokens at the rate above. The
timeout is a hard stop, but a long run can still consume more than the fixture
estimates.

## Verification and local tests

The helper tests need only Node:

```sh
cd .github/advisory-reviewer
npm ci --ignore-scripts
npm test
```

The fixture verifier calls Pi with Bedrock and therefore needs local Pi/Bedrock
authentication. It uses the same pinned prompt, model, tools and parser as CI.
Run it after changing the prompt, model, output validation or fixtures:

```sh
node test/advisory-review/run-fixture.mjs seeded-defect
node test/advisory-review/run-fixture.mjs clean
```

Set `PI_CLI=/path/to/pi/dist/cli.js` to use the pinned runtime, or let the
script use `.github/advisory-reviewer/node_modules` after `npm ci`; otherwise
it uses `pi` on `PATH`. It copies authentication from `PI_CODING_AGENT_DIR` or
`~/.pi/agent`. `KEEP_FIXTURE_TEMP=1` keeps the temporary head, diff, JSON and
review for inspection. The script asserts that:

- the seeded diff gets a `Must fix` finding for `PageCount` with a
  `paginate/paginate.go:Lx-Ly` reference;
- the clean diff gets `Looks good. Ship.` and no severity heading.

The fixtures are in `test/advisory-review/fixtures/`.

## Troubleshooting

When `make review` runs in River Pilot, the message itself names the fix: open
the app, sign in under Settings > Providers, or check the model's service and
your usage limits there. The entries about AWS, Bedrock and Pi are for CI and
`REVIEW_BACKEND=pi`.

- **Setup comment on every PR:** the role variable is empty. Add
  `TRUMPET_BEDROCK_REVIEW_ROLE_ARN`; no AWS keys are needed.
- **AWS credentials notice:** check the role trust conditions, the OIDC
  provider, the role ARN, and that the workflow path/ref still matches
  `job_workflow_ref`. Also verify model access in us-east-1.
- **Authentication notice:** Pi reported auth evidence (for example an
  `AccessDeniedException`, HTTP 401/403, or expired token). Check the role and
  model access. Timeout, malformed-output, context-limit and model/service
  notices do not claim an auth failure.
- **Timeout notice:** the review did not finish within its deadline. The diff
  is split into chunks first; reduce the change size, or edit
  the limits in `review-config.mjs` for local runs: `RIVER_PILOT_FIRST_TIMEOUT_MS`
  for the first model when a second one can follow, `RIVER_PILOT_TIMEOUT_MS` for
  the second model or the only one, and `LOCAL_REVIEW_TIMEOUT_MS` with Pi. CI
  keeps one 10-minute budget for all chunks.
- **Model error:** check Bedrock service health/quota and that
  `us.amazon.ergo-1.0` is still available. The existing CI jobs are unaffected.
- **Malformed/output-limit notice:** inspect the run's artifacts and logs. Raw
  model output is not posted as a finding. Re-run the fixture verifier before
  changing validation. `KEEP_REVIEW_TEMP=1 make review` keeps local Pi output;
  River Pilot keeps its replies in its retired threads.
- **Context-limit / oversized review:** split the PR. `make review` already
  chunks up to the hard limit and names anything left out; it never reports an
  oversized review as a credentials failure.
- **Credential guard notice:** treat it as a security event. Check that the
  broker/UID isolation and output validation were not changed before posting
  another review.
- **Comment not updated:** the publisher looks for its marker on comments by
  `github-actions[bot]` only. It does not overwrite user comments.
