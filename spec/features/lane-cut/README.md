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

Each task has a **work branch** and **lane branches**. Every "lane" in this
feature is an integration lane (`wb lane cut`): a `lane/<task>/<n>` branch. It
is unrelated to the landing lane (`wb lane release`), WB's per-target landing
ownership record. The work branch is the
worktree's own branch: it is pushed as often as wanted and is never reviewed,
merged or rewritten. `wb lane cut` makes `lane/<task>/<n>`, one commit against
the integration branch whose tree is the work branch merged onto it. Reviews
pin the lane SHA, `wb integration merge` merges lanes, and the promotion
pull request reaches main through merge commits. Landing into main, by
`wb pr land` or `wb worktree land`, retires each task whose last lane it
carried in exactly: its checkout, work branch and lanes. `wb history line` traces a line on main back to its lane
and review.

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
   hold the task's lock for the rest of the cut, under the worktrees root
   cleanup selects for the task and, where it differs (the central and shared
   stores), the root `wb worktree retire` selects;
2. refuse (REQ lane-cut-refusals) a dirty tree, a head not on
   `origin/<branch>`, a work branch that has not synced a merged lane, a
   conflict, or an empty delta;
3. fetch `origin/<integration>`, resolve it once to a commit that every later
   step uses, and compute the lane tree as the first line of `git merge-tree
   --write-tree <integration-commit> <work-head>`, run with the integration
   verbs' fixed merge options and git's own merge base (never
   `--merge-base`). Before it, every recorded cut whose lane is an ancestor
   of the integration commit MUST be an ancestor of the work head (the work
   branch merged `origin/<integration>` after that lane merged), and no
   recorded lane may be an ancestor of origin's default branch (resolved with
   `git ls-remote --symref origin HEAD`, then fetched; an origin that names
   none has nothing merged into it) without being one of the integration
   commit; otherwise the cut refuses `lane-cut-sync-needed` naming the lane
   and the fix. Recorded cuts never merged need no sync. Any merge-tree
   conflict refuses, even one that names no file;
4. list `refs/heads/lane/<task>/*` on origin with `git ls-remote` and pick
   n = 1 + the highest number found there or recorded in the Work Log (1
   when none), so a lane already deleted is never reused;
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
   object with `lane`, `lane_sha`, `work_head`, `tree`, `integration` and
   `task`.

A cut never deletes a lane, and the branch sweep of `wb clean` skips every
`lane/*` ref in every scope.

**Decision (2026-12-18, coordinator, round 4): sync, never a synthetic merge
base.** A lane is a single squashed commit, so after it merges the
integration branch and the work branch share no history past the base, and
git's own merge base would bring back what the work branch changed after the
cut. Instead of passing a recorded work head as `--merge-base` (two rounds of
review found lost reverts in that logic), the cut refuses until the work
branch has merged `origin/<integration>`: then the lane commit is in the work
branch's history and git's three-way merge carries every later fix and
revert. A lane that reached only the default branch needs the integration
branch refreshed from it first, or the next promotion would bring back what
the work branch reverted. A cut whose review said `land=no` never entered the
integration branch, so it needs no sync and the fix loop never stalls on it.

**Decision (2026-12-18, fix round): push, then record, under the task
lock.** Recording first let a failed or racing push leave a record that
later cuts trusted (two concurrent cuts wedged the task). With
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
| `lane-cut-sync-needed` | a recorded lane is in `origin/<integration>` but not in the work head (fix: `git merge origin/<integration>` into the work branch, resolving conflicts there), or in origin's default branch but not in `origin/<integration>` (fix: refresh the integration branch first) |
| `lane-cut-invalid` | the checkout is not a WB worktree with a task and branch, the task is not one path segment, or `--integration` is not a branch name WB accepts |

### REQ: history-line

`wb history line <path>:<line> [--ref <branch>] [--worktree <path>]
[--format text|json]` MUST blame that line at `origin/<ref>` (default the
repository's default branch as `git ls-remote --symref origin HEAD` names
it; an origin that names none refuses `history-line-invalid`), then find
the merge commit on the target's history whose `Wb-Lane` trailer names the
blamed commit or a commit containing it (or the blamed commit itself, when it
is such a merge: a conflict resolution), and print the lane branch, the task
(`<task>` of `lane/<task>/<n>`, else the branch), the lane SHA, the merge
commit, the review URL and the reviewer (`--format json`: one object). A line
no recorded lane merge brought in exits `1` with `history-line-no-lane`; a
location that is not `<path>:<line>`, a line the file does not have at that
ref, or a ref WB does not accept exits `1` with `history-line-invalid`.

### REQ: lane-cut-cleanup

Founder, 2026-12-18: "yes, I want automatic cleanup in PR or branch merge to
main". A verb that merges into origin's default branch MUST, only after that
landing is confirmed on origin, judge every task that has a recorded lane cut
among the commits the landing brought in (`git rev-list <old>..<new>`), and
retire a task only when all of these hold:

1. its local work branch head and its origin work branch head both equal the
   `work_head` its last recorded cut names;
2. that last cut's lane SHA is an ancestor of the new default branch;
3. that lane entered history as the second parent of a merge whose tree is
   byte-for-byte the first line of `git merge-tree --write-tree <first
   parent> <lane>` with the integration verbs' merge options (the B5 gate's
   function); a conflicted merge-tree never matches;
4. the task lock a cut takes (REQ lane-cut, step 1) is held for the whole
   retirement.

Retirement runs through WB's cleanup transaction with the proof as a
receipt, which re-checks (1) and the last cut under that lock: a dirty
checkout or an open pull request on the work branch keeps the task. It deletes the origin work branch and then every recorded lane, each
under an exact lease on its recorded SHA (a lane already gone is done; one at
another SHA, or one origin refuses, stays and is reported), then removes the
checkout and the local branch. A task that fails any proof is kept, its
reason reported in the landing output; landing never fails because of
cleanup, and a cleanup error is reported, not returned. A landing into any
other branch, or when origin names no default branch, judges no task.
`wb clean` never receives such a receipt, so it never judges lane-cut work
landed.

In WB today two verbs merge into the default branch, and both run it:

- `wb pr land` of a promotion pull request (also when it resumes one already
  merged), over `<merge>^1..<merge>`; `--keep` skips it. `wb integration
  promote` only opens the pull request.
- `wb worktree land` (and `wb land`) of any branch, over the target's
  previous head to its landing SHA, after its own cleanup of the landed
  tasks; `--cleanup=false` skips it. A landing that squashes or rebases the
  lane merge away fails proof (3) and keeps the task.

**Decision (2026-12-18, this build): a failed receipt is final.** When the
receipt is rejected the checkout is not landed, even if ordinary cleanup
evidence (a merged pull request listing the commit) would say so: a squashed
lane breaks history, so only the receipt can prove lane-cut work landed.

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

**Given** a first cut reviewed `land=no` and never merged, then a fix
**When** the next cut runs
**Then** it succeeds against the integration branch with git's own merge
base, holding the first cut's content plus the fix, and no sync is asked.

### AC: cut-after-a-merged-lane-waits-for-the-sync

**Requirements:** lane-cut#req:lane-cut, lane-cut#req:lane-cut-refusals

**Given** a task whose first lane is merged into the integration branch (or
only into origin's default branch), and a later lane merged before an earlier
one
**When** a new cut runs before the work branch merged `origin/<integration>`
**Then** it refuses `lane-cut-sync-needed` naming the unsynced lane and
publishes nothing; once the integration branch holds the lane and the work
branch merged it, a fix to a line the lane added and a revert of a file it
added both reach the next lane.

### AC: history-line-names-lane-and-review

**Requirements:** lane-cut#req:history-line

**Given** a line on main that a lane merged through an integration branch and
a promotion merge
**When** `wb history line <file>:<line>` runs
**Then** it prints that lane branch, its task and its review URL.

### AC: promotion-land-retires-an-exactly-landed-task

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** a task whose first lane merged, whose work branch synced, and whose
second cut's lane merged unchanged into the integration branch
**When** `wb pr land` lands (or resumes) the promotion of that branch, or
separately `wb worktree land` lands a branch that merged the task's lane
**Then** the task's checkout, local branch, origin work branch and both lanes
are gone and the output says so.

### AC: promotion-land-keeps-a-task-it-cannot-prove

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** separately a task with a commit after its last cut (local only, then
pushed), a task whose origin work branch moved alone, a task whose lane merge
committed a tree other than merge-tree's, a task whose last cut is not in the
promotion, a task a cut holds locked, a task with a dirty checkout, and a task
whose work branch heads an open pull request
**When** `wb pr land` lands the promotion
**Then** each task is kept with its reason in the output, its checkout, work
branch and lanes untouched, and the landing succeeds; a task none of whose
lanes the promotion carried is not judged, and neither is any task when the
promotion went into a branch other than origin's default.

### AC: lane-cut-retirement-holds-the-cut-lock

**Requirements:** lane-cut#req:lane-cut-cleanup, lane-cut#req:lane-cut

**Given** a lane-cut receipt for a task, a recorded lane moved on origin, one
already gone and one origin refuses to delete
**When** the cleanup transaction retires the task
**Then** a cut attempted mid-retirement is refused with the lock held, the
matching lane is deleted, the moved and refused ones are reported, and a
receipt naming another repository or a cut that is no longer the last keeps
the checkout.

## Out of Scope

- `wb worktree squash` (dropped by the design) and #1126 (`--discard`).
- The promotion-review fallback of `wb history line` for a squashed promotion.
- Squashed promotions (rule D promotes with merge commits only).
- Rule text in sneat-co/backstage.

## Accepted Risks

- A change the work branch made after a cut and before merging
  `origin/<integration>` to a file that cut's lane added or changed is
  judged by that sync merge with git's own merge base: a deletion of a file
  the lane added comes back without a conflict. Sync before changing what a
  merged lane carried.
- `wb worktree retire --saved` without remote deletion removes the Work Log
  but leaves the task's lanes on origin, and the branch sweep skips `lane/*`:
  retiring them is #1126's.
- Only a lane cut on the merging machine passes `wb integration merge`'s
  recorded-cut gate when it was not merged from a verified pin in the same
  run: the Work Log it reads is local.
- Self-review of a cut lane compares the reviewer only with the task's
  current claim session, not every session that authored the work branch.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
