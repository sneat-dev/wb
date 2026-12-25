---
format: https://specscore.org/plan-specification
status: Implemented
---
# Plan: Mechanical Worktree Merge implementation plan

**Status:** Implemented
**Reconciled:** 2026-08-27
**Source Feature:** mechanical-worktree-merge
**Date:** 2026-08-27
**Owner:** alex
**Supersedes:** —

## Summary

Implement the complete mechanical worktree merge journey across the CLI,
managed-worktree lifecycle, durable receipts, Git/GitHub policy adapters,
exact-head CI observation, canonical synchronization, forward recovery, help,
capability metadata, and tests.

## Journey

The operator selects ready source worktrees. The record first appears as a
local integration candidate containing the exact target and all source heads,
and dependent agents can consume its SHA immediately. With no further operator
action, Phase 2 chooses a permitted delivery route, waits for exact-head checks,
lands the candidate, and makes the remote and eligible canonical checkout show
the same result. The operator can either retain assets for replay or request
receipt-gated cleanup. At every interruption, resume continues from durable
evidence; after a landed failure, revert prepares a new forward change.

## Approach

Build one receipt-backed state machine and expose three entry points: combined,
prepare, and land/resume. Keep Git and GitHub effects behind injectable runners
so real-Git fixtures prove repository mechanics and deterministic adapters prove
policy/PR/CI mechanics. Reuse Work Log creation, exact target fetch, CI waiting,
canonical guards, and lifecycle cleanup rather than creating parallel rules.

## Tasks

### Task 1: Specify the receipt and command contract

**Id:** task-1
**Verifies:** mechanical-worktree-merge#ac:prepare-produces-an-immutable-consumable-candidate, mechanical-worktree-merge#ac:cleanup-is-explicit-and-receipt-gated, mechanical-worktree-merge#ac:agents-discover-merge-from-creation-and-completion-intent
**Depends-On:** —
**Status:** complete

Define the persisted phase/status vocabulary, exact immutable identities,
resume arguments, route model, output schema, and CLI/help surface. Add the
runtime capability entry so agents never infer support from prose alone.
Make merge prominent in both worktree creation and merger skill trigger text,
pair it from `wb worktree create --help`, and write a safe locally ignored
`.worktree.md` reminder without overwriting a repository-owned file.

### Task 2: Prepare the isolated integration candidate

**Id:** task-2
**Verifies:** mechanical-worktree-merge#ac:prepare-produces-an-immutable-consumable-candidate, mechanical-worktree-merge#ac:dependent-agent-can-use-phase-one-without-waiting, mechanical-worktree-merge#ac:every-pre-landing-failure-preserves-work
**Depends-On:** 1
**Status:** complete

Resolve and validate all source worktrees, fetch the exact remote default or
explicit target, create/resume one WB-managed candidate lane, merge ordered
source heads without resolving conflicts, validate, and atomically persist the
candidate receipt.

### Task 3: Land through verified direct or pull-request routes

**Id:** task-3
**Verifies:** mechanical-worktree-merge#ac:auto-route-never-confuses-bypass-with-permission, mechanical-worktree-merge#ac:exact-head-pr-lands-and-synchronizes-canonical
**Depends-On:** 2
**Status:** complete

Implement authoritative route selection, candidate publication, commit-derived
PR text, bounded exact-head waiting, guarded merge/direct update, remote receipt,
and safe canonical fast-forward.

### Task 4: Compose, resume, clean, and revert

**Id:** task-4
**Verifies:** mechanical-worktree-merge#ac:combined-command-walks-the-whole-journey, mechanical-worktree-merge#ac:unpublished-candidate-rebases-over-target-drift, mechanical-worktree-merge#ac:retry-resumes-without-duplicate-effects, mechanical-worktree-merge#ac:landed-failure-has-a-forward-revert-path, mechanical-worktree-merge#ac:landed-target-ci-failure-accepts-an-audited-forward-repair, mechanical-worktree-merge#ac:cleanup-is-explicit-and-receipt-gated, mechanical-worktree-merge#ac:already-merged-source-head-retires-cleanly
**Depends-On:** 3
**Status:** complete

Compose both phases in the default command, resume every durable boundary,
delegate exact absorbed-asset retirement to lifecycle cleanup, and prepare a
forward revert from landing receipts while refusing conflicts. A preserved
post-target-CI failure also accepts an additive same-source forward repair,
retains every failed landing in the receipt, and reuses the exclusive lane.

### Task 5: Prove isolation and the full journey

**Id:** task-5
**Verifies:** mechanical-worktree-merge#ac:combined-command-walks-the-whole-journey, mechanical-worktree-merge#ac:unpublished-candidate-rebases-over-target-drift, mechanical-worktree-merge#ac:retry-resumes-without-duplicate-effects, mechanical-worktree-merge#ac:every-pre-landing-failure-preserves-work, mechanical-worktree-merge#ac:every-receipt-state-has-a-way-out, mechanical-worktree-merge#ac:agents-discover-merge-from-creation-and-completion-intent, mechanical-worktree-merge#ac:squash-recovery-preserves-target-content-and-history-records
**Depends-On:** 4
**Status:** complete

Add real-Git isolation tests and a fake-host end-to-end journey covering
prepare-only, combined PR and direct routes, interruption/resume, clean and
conflicting target rebases, failed checks, canonical blockers, exact-repository
cleanup gating, and revert.
The recovery journey also rewrites a target branch away from the historical
receipt, prepares an audited no-content ancestry seal, proves exact target-tree
identity and every required ancestor, round-trips it through supersession, and
refuses a later semantic tree drift while preserving historical records.

### Task 6: Recover lost external publication evidence

**Id:** task-6
**Verifies:** mechanical-worktree-merge#ac:published-candidate-adoption-recovers-a-missing-local-acknowledgement
**Depends-On:** 2
**Status:** complete

Add a dry-run-first, append-only adoption acknowledgement for an unlanded
prepare/conflict receipt where the exact candidate branch and open pull request
were published outside WB. Re-read receipt, claims, sources, GitHub identity,
and remote ref under the lane lock. Prove a normal descendant-source refresh
retains the PR/published predecessor and advances it with an ordinary non-force
push, while malformed or drifted evidence refuses without mutation.

### Task 7: Judge canonical dirt against the landed target's ignore rules

**Id:** task-7
**Verifies:** mechanical-worktree-merge#ac:canonical-sync-tolerates-dirt-the-landing-ignores
**Depends-On:** 3
**Status:** complete

When the canonical clone's only dirt is untracked, fetch the target before
judging it, and fast-forward only when no dirty path is touched by the
fast-forward and every one is ignored by the target's materialised ignore
rules; re-check cleanliness afterwards. Unit tests cover every observation
through the runner seam; a real-git e2e test reproduces the `profile.cov`
landing.

## Deferred AC Coverage

- mechanical-worktree-merge#ac:pr-route-defers-local-validation-to-authoritative-ci — added to the Feature on 2026-09-18, after this Plan was reconciled as Implemented; delivered outside this Plan's task list by a8e4c4c, a90bea0 and f3375eb with their own tests in `internal/orchestrate`, not as a new task tracked here.

## Open Questions

None at this time.

---

## Resolution

**Reconciled Approved → Implemented outside the tracked `change-status` flow** (5 task(s) marked complete; this did not walk the legal-transition matrix).

Implemented and verified in the coordinated WB feature worktree; the initial plan statuses were not advanced task-by-task during implementation.

Evidence: internal/orchestrate/worktree_merge.go, internal/orchestrate/worktree_merge_test.go, cmd/wb/worktree_merge.go, internal/worktrees/worklog.go
*This document follows the https://specscore.org/plan-specification*

## Legacy promotion compatibility (issue #919)

Preserve previously published WB merge history while adding portable provenance
adoption and current full-delta review. The receipt and graph are evidence, never
historical approval. Implement the explicit dry-run/apply archive, shared
revalidation in delta/promote/land, full legacy diff visibility, inventory-bound
final review, CLI capability/help and adversarial local-Git/adapter tests.

**Verifies:** integration-branch-batches#ac:legacy-receipts-preserve-review-and-history

No production receipt editing, source-history rewrite or bypass is permitted.
Independent exact implementation review and normal owning changed-statement and
selected-profile coverage gates precede publication.

---
*This document follows the https://specscore.org/plan-specification*
