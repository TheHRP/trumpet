# Advisory reviewer verification

## TOOT-3 local verification

Date: 2026-12-22
Ticket: TOOT-3
Source checkout: kubetorio
`dcbba7ae5bbca116604a8999b26f272fe789e2d71bb16a15979f9bc367a8ad72`

This port was verified locally in Trumpet with the same files and pinned tools
that CI will use:

- `cd .github/advisory-reviewer && npm ci --ignore-scripts --no-audit --no-fund`
  completed using Node.js 26.8.2.
- `npm test` passed all **70** offline tests. They cover the prompt/runtime
  pins, Pi JSON parsing and failure classification, model-error and auth-evidence
  handling, review validation, output-limit and credential guards, @mention
  neutralization, deterministic diff chunking, local snapshot/symlink safety,
  signal cleanup, aggregation, Ergo cost calculation, and comment
  create/update/de-duplication through a mocked GitHub API.
- `make check` passed from the repository root with the pipeline files and the
  installed `node_modules` present. It ran gofmt, `go vet`, `go test`, the
  Trumpet build and all eight cross-compiles.
- `make -n review BASE=HEAD~1` showed the intended local command using
  `review-config.mjs`'s pinned runtime when installed.

No live Trumpet pull-request review, GitHub OIDC exchange, AWS sandbox run or
model-backed fixture run is part of TOOT-3. Those checks need the maintainer's
GitHub Actions variable and AWS role, and are deliberately deferred. The
workflow is not required for the PR that introduces it: `pull_request_target`
reads it from the base branch after it lands on `main`.

## Verification still needed after GitHub/AWS setup

When the maintainer has supplied `TRUMPET_BEDROCK_REVIEW_ROLE_ARN` (and an AWS
OIDC role with the trust/permissions in `ADVISORY_REVIEW.md`), run the
model-backed fixtures with local Pi/Bedrock authentication:

```sh
cd .github/advisory-reviewer && npm ci --ignore-scripts
node ../../test/advisory-review/run-fixture.mjs seeded-defect
node ../../test/advisory-review/run-fixture.mjs clean
```

The seeded-defect assertion needs a `Must fix` finding for `PageCount` at
`paginate/paginate.go:Lx-Ly`. The clean assertion needs `Looks good. Ship.`
with no severity heading. Then open or update a real pull request and confirm
that the workflow posts or updates one advisory comment, while `CI` remains the
merge gate.

Set `PI_CLI=/path/to/pinned/pi/dist/cli.js` to use a specific runtime, or let the
fixture runner use `.github/advisory-reviewer/node_modules` after `npm ci`.
`KEEP_FIXTURE_TEMP=1` preserves the temporary head, diff, JSON and review.
Model output is not deterministic; the assertions, not exact wording or token
counts, are the acceptance check.

## Evidence carried over from the source pipeline

The 2026-12-20 kubetorio runs used the same Ergo model, Pi flags, tool
allowlist, vendored Ponytail rubric, output contract, parser, sanitizer and
cost calculation. They recorded:

- Seeded-defect fixture: 25.7 seconds, 33,102 total tokens, about $0.0235. The
  reviewer found the exact-multiple page-count defect and its missing boundary
  test.
- Clean fixture: 13.3 seconds, 17,039 total tokens, about $0.0116. The reviewer
  returned an explicit no-findings result.
- An Ubuntu 24.04 sandbox integration run of `run-review.mjs`: 18.1 seconds,
  25,271 total tokens, about $0.0176. It verified the separate-UID broker path
  and caught/fixed the AWS credential-expiration format mismatch now carried
  in `credential-broker.mjs`.

Those source results are provenance, not a claim that a Trumpet PR has already
been reviewed. Re-run the checks above after any prompt, model, output
validation or credential-handling change.