---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Lane Cut

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/lane-cut?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/lane-cut?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/lane-cut?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/lane-cut?op=request-change) |
**Status:** Draft
**Source Ideas:** —
**Depends On:** [Integration Branch Batches](../integration-branch-batches/README.md), [Work Log](../work-log/README.md), [Cleanup Orchestration](../cleanup-orchestration/README.md)

## Summary

Each task has a **work branch** and **lane branches**. The work branch is the
worktree's own branch: it is pushed as often as wanted and is never reviewed,
merged or rewritten. `wb lane cut` makes `lane/<task>/<n>`, one commit against
the integration branch whose tree is the work branch merged onto it. Reviews
pin the lane SHA, `wb integration merge` merges lanes, and once the promotion
pull request reaches main through merge commits, `wb clean --scope all`
retires the work branch, its worktree and every lane of the task. `wb history line` traces a line on main back to
its lane and review.

## Problem

A published lane cannot be rewritten, so every fix round after a push needed a
hand-made squashed branch, and WB had no proof that the new branch contained
the old one. On 2026-12-17 five replaced lanes (`brief-check-squashed`,
`brief-check-sq2`, …) were stuck: `wb worktree end --apply` refused because
the branch head was not in the target, and `retire --preserve tag` refused
because the archive repository was missing. Founder design, sneat-dev/wb#1121
(2026-12-17): "We can commit and push effort/worktree branches often, but when
it's time to merge we create a PR branch and drop the worktree branch", and
"We can keep the work branch until PR merged in case we need fixes".

## Behavior

### Naming

- **Work branch:** the task's own branch, as `wb worktree create` makes it.
  No live branch is renamed.
- **Lane branch:** `lane/<task>/<n>`, numbered from 1. Every cut is numbered,
  because Git cannot hold both `lane/x` and `lane/x/2`; `lane/<task>/*`
  selects every cut of a task. `<task>` must be one branch-name path segment
  (no `/`), else the cut refuses.
- `integration/<batch>` and `refs/tags/retired/…` are unchanged.

### REQ: lane-cut

`wb lane cut --integration <branch> [--worktree <path>] [--format text|json]
[--json]` runs in a WB worktree (default the current directory). It MUST:

1. resolve the worktree's task from its Work Log claim and its branch, then
   hold the task's operation lock (the one cleanup takes) for the rest of the
   cut;
2. refuse (REQ lane-cut-refusals) a dirty tree, a head not on
   `origin/<branch>`, a conflict, or an empty delta;
3. fetch `origin/<integration>`, resolve it once to a commit that every later
   step uses, and compute the lane tree as the first line of `git merge-tree
   --write-tree <integration-commit> <work-head>`, run with the integration
   verbs' fixed merge options. The merge base comes from the newest recorded
   cut whose lane is an ancestor of the integration commit or of a freshly
   fetched `origin/main` and whose work head the work head descends from:
   that work head is passed as `--merge-base`, unless the real merge base of
   the integration commit and the work head already contains the lane (the
   work branch merged history holding it). Recorded cuts never merged are
   skipped; with no merged cut, git's own merge base applies, as for a first
   cut. Any merge-tree conflict refuses, even one that names no file;
4. list `refs/heads/lane/<task>/*` on origin with `git ls-remote` and pick
   n = 1 + the highest number found there or recorded in the Work Log (1
   when none), so a lane a cleanup already deleted is never reused;
5. write one commit with `git commit-tree <tree> -p <integration-commit>`.
   Its subject is the subject of the work branch's first commit (the oldest
   first-parent commit after the worktree's recorded base SHA, else after the
   merge base with `origin/<integration>`); its body names the work branch and
   carries `Wb-Work-Head: <full work-head SHA>`. No local ref is created;
6. push `<lane-sha>:refs/heads/lane/<task>/<n>` without force, then record
   `{lane, lane_sha, work_head, integration}` in the task's Work Log as a
   `lane_cut` event whose id is derived from the lane name; a failed push
   records nothing;
7. print the lane name and SHA; `--format json` (or `--json`) prints one JSON
   object with `lane`, `lane_sha`, `work_head`, `tree`, `merge_base`,
   `integration` and `task`.

A cut never deletes a lane (REQ lane-cleanup retires them).

**Decision (2026-12-17, this build): a merged cut is the merge base of the
next.** A lane is a single squashed commit, so after it merges the
integration branch and the work branch share no history past the base. A
review fix to a line the merged lane changed would then be an add/add or
content conflict, and a line the work branch later reverted would silently
come back. The integration branch already holds the work branch as of that
cut's work head, so that head is the true merge base.

**Decision (2026-12-18, coordinator): unmerged cuts are skipped.** A cut
whose review said `land=no` never entered the integration branch, so nothing
can conflict with its content or bring it back; the next cut skips it and
merges from the newest merged cut, or from git's own merge base when none
merged. The fix loop never stalls on a rejected lane.

**Decision (2026-12-18, fix round): push, then record, under the task
lock.** Recording first let a failed or racing push leave a record that
later cuts and cleanup trusted (two concurrent cuts wedged the task). With
the lock, two cuts never interleave; with the push first, a record always
names a published lane. A record that fails after the push is reported as an
error naming the published lane.

### REQ: lane-cut-refusals

`lane cut` MUST exit `1`, create no ref, push nothing and record nothing when:

| Finding | When |
|---|---|
| `lane-cut-dirty` | `git status --porcelain` is not empty |
| `lane-cut-unpushed` | HEAD is not an ancestor of (or equal to) the freshly fetched `origin/<branch>` |
| `lane-cut-conflict` | `merge-tree` exits with a conflict; the conflicting files are listed |
| `lane-cut-empty` | merging the work head onto `origin/<integration>` changes nothing |
| `lane-cut-busy` | another WB operation holds the task's lock |
| `lane-cut-invalid` | the checkout is not a WB worktree with a task and branch, the task is not one path segment, or `--integration` is not a branch name WB accepts |

### REQ: lane-cleanup

During `wb clean` (and every cleanup that shares its inspection), a WB
worktree whose Work Log records lane cuts, and that nothing else (ancestry, a
merged pull request, an explicit `--absorbed-by`) proved or refused, MUST be
judged landed through lane evidence only when all of these hold for its last
recorded cut:

1. the checkout's head and its `origin/<branch>` head both equal exactly the
   cut's `work_head`;
2. the lane SHA is an ancestor of origin's default branch (fetched when the
   work branch's base is another branch, such as the integration branch);
3. the lane is the second parent of a merge on that history whose diff
   against its first parent (`git diff --binary --full-index`) equals the
   lane's own diff (`git diff <lane>^ <lane>`), so no conflict resolution
   changed it.

No content-containment judgement is made, and a squashed promotion is not
supported. Such a checkout is `landed-clean`. Otherwise the row is kept and
its reason says why (the work branch is not exactly the cut's work head; the
lane has not reached the default branch through a merge commit; the merge
does not carry the lane's own diff). Lane evidence that cannot be read
proves nothing: the row is kept with `lane cut evidence unreadable: <error>`
and the sweep continues. Lane evidence never overrides or replaces an
explicit `--absorbed-by` result.

When a retiring task's cleanup deletes remote branches (`wb clean --scope
all`), it deletes every recorded `lane/<task>/*` still on origin at its
recorded SHA, landed or not, under that exact lease, before the checkout
(and with it the Work Log holding the records) is removed. No other path
deletes a lane: the branch sweep skips every `lane/*` ref in every scope.

### REQ: history-line

`wb history line <path>:<line> [--ref <branch>] [--worktree <path>]
[--format text|json]` MUST blame that line at `origin/<ref>` (default the
repository's default branch as `origin/HEAD` names it, else `main`), then find
the merge commit on the target's history whose `Wb-Lane` trailer names the
blamed commit or a commit containing it (or the blamed commit itself, when it
is such a merge: a conflict resolution), and print the lane branch, the task
(`<task>` of `lane/<task>/<n>`, else the branch), the lane SHA, the merge
commit, the review URL and the reviewer (`--format json`: one object). A line
no recorded lane merge brought in exits `1` with `history-line-no-lane`; a
location that is not `<path>:<line>`, a line the file does not have at that
ref, or a ref WB does not accept exits `1` with `history-line-invalid`.

## Acceptance Criteria

### AC: cut-makes-one-commit-lane

**Requirements:** lane-cut#req:lane-cut

**Given** a clean WB worktree whose pushed head adds a file, and an
integration branch on a bare origin that already holds `lane/<task>/1`
**When** `wb lane cut --integration <branch>` runs
**Then** origin gains `lane/<task>/2`, one commit whose only parent is
`origin/<integration>`, whose tree equals the first line of `git merge-tree
--write-tree origin/<integration> <work-head>`, whose subject is the work
branch's first commit subject and whose body names the work head; the Work
Log holds the `{lane, lane_sha, work_head}` record; and `--json` prints the
same lane SHA.

### AC: cut-refusals-create-no-ref

**Requirements:** lane-cut#req:lane-cut-refusals

**Given** in turn a dirty tree, an unpushed head, a work branch conflicting
with the integration branch, and a work branch the integration branch already
contains
**When** `wb lane cut` runs
**Then** each exits `1` with its own finding (the conflict lists its files)
and origin has no `lane/` ref.

### AC: later-cut-leaves-earlier-lanes-untouched

**Requirements:** lane-cut#req:lane-cut

**Given** a task whose recorded lane is merged into the integration branch,
a foreign lane of the task and a non-numeric one
**When** a new cut runs
**Then** every earlier lane stays on origin, the new lane is numbered after
the highest on origin or in the Work Log.

### AC: concurrent-cuts-never-wedge-the-task

**Requirements:** lane-cut#req:lane-cut

**Given** two cuts of one task started at once
**When** both run
**Then** the task lock serialises them: each either publishes and records
its own lane or exits `1` with `lane-cut-busy` leaving nothing, origin holds
only recorded lanes, and a later cut succeeds.

### AC: cut-after-an-unmerged-cut-skips-it

**Requirements:** lane-cut#req:lane-cut

**Given** a first cut reviewed `land=no` and never merged, then a fix; and
separately a first cut merged, a second never merged, then a fix
**When** the next cut runs
**Then** in the first case it succeeds against the integration branch with
git's own merge base, holding the first cut's content plus the fix; in the
second it uses the first cut's work head as its merge base.

### AC: cut-after-a-merged-lane-merges-from-its-work-head

**Requirements:** lane-cut#req:lane-cut

**Given** a task whose first lane is merged into the integration branch and a
later work-branch commit changing a line that lane added
**When** a new cut runs
**Then** it uses the merged cut's work head as the merge base, cuts without a
conflict, and the new lane changes only that line; a file the work branch
reverts after the merged cut stays reverted in the new lane.

### AC: clean-retires-work-branch-and-lanes

**Requirements:** lane-cut#req:lane-cleanup

**Given** a task whose last cut, exactly its work head, reached main through
merge commits, and another that reverted a change after its last cut landed
**When** `wb clean --repo <r> --scope all --apply` runs
**Then** the first task's worktree, work branch (local and origin) and every
`lane/<task>/*` are gone, and the second task, its work branch and its lane
are kept, its row saying the work branch is not exactly the cut's work head.

### AC: history-line-names-lane-and-review

**Requirements:** lane-cut#req:history-line

**Given** a line on main that a lane merged through an integration branch and
a promotion merge
**When** `wb history line <file>:<line>` runs
**Then** it prints that lane branch, its task and its review URL.

## Out of Scope

- `wb worktree squash` (dropped by the design) and #1126 (`--discard`).
- The promotion-review fallback of `wb history line` for a squashed promotion.
- Squashed promotions (rule D promotes with merge commits only).
- Rule text in sneat-co/backstage.

## Accepted Risks

- Rule D promotes with merge commits only, so a squashed promotion is
  unsupported: a lane that reached main only through a squash is not a
  merged cut, and a revert made on the work branch after that cut is not
  carried into the next lane.
- Cleanup deletes lanes without the open-PR head/base check the work branch
  gets (Astra M8): lanes never get pull requests in this flow.
- Self-review of a cut lane compares the reviewer only with the task's
  current claim session, not every session that authored the work branch.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
