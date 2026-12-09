---
format: https://specscore.md/feature-specification
status: Implementing
---

# Feature: Governed Git Write Commands (`wb git commit` and `wb git push`)

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/git-write-commands?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/git-write-commands?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/git-write-commands?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/git-write-commands?op=request-change) |
**Status:** Implementing
**Source Ideas:** —
**Depends On:** [Worktree Lifecycle](../worktree-lifecycle/README.md), [Mechanical Worktree Merge](../mechanical-worktree-merge/README.md), [Quiet Verbs and Masked Exit Status Guard](../quiet-verbs-and-masked-status-guard/README.md)

## Summary

`wb git commit` and `wb git push` provide narrow, governed write-boundary Git
verbs for the iterative fix loop after a pull request or integration candidate
is already open. WB deliberately does **not** wrap read-only Git commands such
as `git status`, `git diff`, `git log`, or `git show`.

Instead of dropping down to raw `git commit` and `git push`, agents and
developers use `wb git commit` and `wb git push` to keep canonical clones safe,
apply configured org/repo commit author identities, attach WB effort/session
provenance trailers, run hooks through WB's CPU admission queue, catch CI-breaking
drift locally before pushing, keep WB merge receipts synchronized with remote
integration branches, hand off directly into `wb ci wait`, and record
privacy-safe workflow telemetry for `wb run --history` and Cockpit.

## Problem

Today, `wb worktree create`, `wb pr create`, and `wb worktree land` govern task
start, initial PR opening, and final landing, but once a PR or integration
candidate (`wb/integration/...`) is open and needs follow-up fixes, agents drop
down to raw `git commit` and `git push`. That causes four recurring failures:

1. **Merge receipt desync:** pushing a fix commit to a `wb/integration/...`
   branch moves the remote head without updating the merge receipt's
   `published_candidate_sha`, causing subsequent `wb worktree merge resume` or
   `wb pr land` calls to fail with a compare-and-swap conflict.
2. **Wasted CI runs:** known local drift (such as Go `go.sum` readonly drift or
   disallowed local `replace` directives) is discovered only after burning a CI
   run.
3. **Author identity and provenance leakage:** commits leak ambient default Git
   author identities and omit WB effort/session provenance trailers.
4. **Telemetry and admission blind spots:** pre-commit and pre-push hooks bypass
   WB's CPU admission queue, and WB has no privacy-safe chain linking
   `session -> task/effort -> commit SHA -> push event -> CI run -> PR -> merge`
   to measure rework rate, first-push CI pass rate, lead times, and local catch
   rates.

## Behavior

### REQ: narrow-write-boundary

WB MUST expose only `wb git commit` and `wb git push` under `wb git`. WB MUST
NOT wrap read-only Git inspection commands (`status`, `diff`, `log`, `show`).

### REQ: commit-canonical-and-default-branch-guard

`wb git commit` MUST refuse committing in a canonical clone or directly on the
repository's default branch (`main`, `master`, or configured default branch)
unless `--allow-canonical` is supplied together with a non-empty `--reason`.
When overridden, WB MUST record the override and reason in the privacy-safe
commit receipt.

### REQ: commit-identity-and-provenance

`wb git commit` MUST resolve configured author identity (`user.name` and
`user.email`) from WB configuration (`~/.config/wb/wb.yaml` `git:` section,
with precedence `repositories.<owner/repo>` > `organizations.<org>` > global
`git.author` > repository `.wb/git.yaml` `author`) and pass it to Git via
per-invocation environment variables without mutating `.git/config`.

When provenance trailers are enabled (default), `wb git commit` MUST attach
non-duplicate `Wb-Effort`, `Wb-Session`, and `Wb-Umbrella` trailers derived
from the worktree manifest, registered WB session, and umbrella binding.

### REQ: commit-hook-governance-and-admission

`wb git commit` MUST run pre-commit hooks through WB's CPU admission queue
(`internal/runqueue` and `internal/hostload`) and record privacy-safe timing
and pass/fail receipts.

`--no-verify` MUST be refused by default (`git.allow_no_verify: false`). Only
when policy explicitly sets `allow_no_verify: true` AND the caller supplies a
non-empty `--reason` may `--no-verify` bypass pre-commit hooks, and the bypass
and reason MUST be audited in the receipt.

### REQ: push-safety-defaults

`wb git push` MUST:

1. Refuse pushing directly to protected/default branches (`main`, `master`, or
   the repository's resolved default branch).
2. Never allow bare `--force`; callers rewriting history MUST pass
   `--force-with-lease`.
3. Refuse `--force-with-lease` on shared or integration branches
   (`wb/integration/...`, `stream/...`, or branches claimed by an active merge
   receipt) unless `--reason` is supplied.
4. Automatically set upstream (`-u`) on the first push of a worktree branch
   that does not yet track a remote branch.
5. Refuse pushing from a worktree holding a live local link
   (`internal/locallink`).

### REQ: push-lane-and-receipt-consistency

Before pushing, `wb git push` MUST check landing-lane ownership
(`internal/landinglane`) and active merge-lane claims
(`orchestrate.ActiveMergeLaneClaim`). If another live session owns the lane for
the target/branch, `wb git push` MUST refuse cleanly so concurrent agents cannot
clobber the remote branch.

When pushing a WB-managed integration/candidate branch (`wb/integration/...` or
a branch owned by an active `WorktreeMergeReceipt`), `wb git push` MUST verify
that the remote head matches the receipt's `published_candidate_sha` (or refuse
cleanly with actionable guidance when out-of-sync), push with exact remote
consistency, and atomically update the merge receipt's `published_candidate_sha`
and `candidate.sha` upon success so subsequent `wb worktree merge resume` and
`wb pr land` calls do not fail with a compare-and-swap conflict.

### REQ: push-preflight-ci-parity

Unless `--skip-preflight` is supplied (in which case the skip MUST be recorded
in the telemetry receipt), `wb git push` MUST run fast-fail CI-parity preflight
checks before pushing, configurable per repo/language:

- For Go repositories (`go.mod` present):
  - Detect disallowed local filesystem `replace` directives in `go.mod`.
  - Verify `go mod download all` does not dirty `go.sum` (restoring `go.sum` if
    modified and refusing with actionable guidance to run `go mod tidy`).
- Run `pre-push` hooks through WB's CPU admission queue with Git's exact
  pre-push stdin payload before pushing.

### REQ: push-ci-wait-handoff

When `--wait` is passed to `wb git push`, WB MUST chain directly into
`githubchecks.WaitForCommitChecks` (`wb ci wait --head <pushed-sha>`) with PR
corroboration whenever an open pull request exists for the pushed branch, and
record the CI outcome and duration in the telemetry store. Pending or failed CI
checks MUST exit with status `1` (`findings`) and include exact `wb ci wait`
resume arguments.

### REQ: telemetry-and-cockpit-stats

`wb git commit` and `wb git push` MUST record privacy-safe events (never
storing prompts, commit message bodies, diffs, or secrets) in both:

1. The worktree's `internal/runlog` store (visible in `wb run --history`).
2. WB's machine-wide Git workflow telemetry store
   (`<projects-root>/.wb/telemetry/git-events.jsonl`), linking
   `session -> task/effort -> commit SHA -> push event -> CI run -> PR -> merge`.

The WB daemon / Cockpit API MUST expose an owner-only endpoint
`GET /api/v1/cockpit/git-workflow-stats?days=7|30|90` reporting:

- Pushes per landed PR (rework rate)
- First-push CI pass rate (overall, by repo, by harness, by model)
- Commit-to-push, push-to-green, and push-to-land lead times (median and p95)
- Preflight and hook duration, catch rates, and local-catch vs CI failure ratio

## Acceptance Criteria

### AC: commit-refuses-canonical-and-default-without-override

**Requirements:** git-write-commands#req:commit-canonical-and-default-branch-guard

- **Given** a canonical clone or a checkout on `main`
- **When** `wb git commit -m "fix"` runs without `--allow-canonical --reason "..."`
- **Then** WB refuses with exit code `1` and does not create a commit.

### AC: commit-applies-identity-trailers-and-admission

**Requirements:** git-write-commands#req:commit-identity-and-provenance, git-write-commands#req:commit-hook-governance-and-admission

- **Given** a managed WB worktree with configured org/repo author identity and a pre-commit hook
- **When** `wb git commit -m "fix: handle edge case" --format json` runs
- **Then** the pre-commit hook runs through CPU admission, the commit uses the configured author and provenance trailers, and a privacy-safe receipt is recorded in `runlog` and `git-events.jsonl`.

### AC: push-guards-and-syncs-integration-receipt

**Requirements:** git-write-commands#req:push-safety-defaults, git-write-commands#req:push-lane-and-receipt-consistency

- **Given** a worktree on `wb/integration/main/batch-1` with a matching merge receipt whose `published_candidate_sha` matches `origin`
- **When** `wb git push --format json` runs after a local fix commit
- **Then** WB verifies lane/receipt consistency, runs preflight and pre-push hooks, pushes to `origin`, and atomically updates the merge receipt's `published_candidate_sha` to the newly pushed SHA.

### AC: push-preflight-catches-go-drift-and-chains-ci-wait

**Requirements:** git-write-commands#req:push-preflight-ci-parity, git-write-commands#req:push-ci-wait-handoff, git-write-commands#req:telemetry-and-cockpit-stats

- **Given** a Go worktree with either a local `replace` directive or dirty `go.sum`, `wb git push` fails fast before pushing and records a preflight catch.
- **Given** a clean Go worktree and `--wait`, `wb git push --wait` pushes, chains into exact-head CI waiting with PR corroboration, and records metrics queryable from `GET /api/v1/cockpit/git-workflow-stats`.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
