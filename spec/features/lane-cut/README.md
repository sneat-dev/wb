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
pull request reaches main, `wb clean` retires the work branch, its worktree
and every lane of the task. `wb history line` traces a line on main back to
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

1. resolve the worktree's task from its Work Log claim and its branch;
2. refuse (REQ lane-cut-refusals) a dirty tree, a head not on
   `origin/<branch>`, a conflict, or an empty delta;
3. fetch `origin/<integration>` and compute the lane tree as the first line of
   `git merge-tree --write-tree origin/<integration> <work-head>`, run with
   the integration verbs' fixed merge options. When an earlier recorded cut's
   lane is already in `origin/<integration>` and the work head descends from
   that cut's work head, the newest such work head is passed as
   `--merge-base`;
4. list `refs/heads/lane/<task>/*` on origin with `git ls-remote` and pick
   n = 1 + the highest number found there or recorded in the Work Log (1
   when none), so a lane a cleanup already deleted is never reused;
5. write one commit with `git commit-tree <tree> -p origin/<integration>`.
   Its subject is the subject of the work branch's first commit (the oldest
   first-parent commit after the worktree's recorded base SHA, else after the
   merge base with `origin/<integration>`); its body names the work branch and
   carries `Wb-Work-Head: <full work-head SHA>`. No local ref is created;
6. record `{lane, lane_sha, work_head, integration}` in the task's Work Log
   as a `lane_cut` event whose id is derived from the lane SHA, then push
   `<lane-sha>:refs/heads/lane/<task>/<n>` without force;
7. print the lane name and SHA; `--format json` (or `--json`) prints one JSON
   object with `lane`, `lane_sha`, `work_head`, `tree`, `integration`,
   `task`, `replaced` and `kept`.

**Decision (2026-12-17, this build): a merged cut is the merge base of the
next.** A lane is a single squashed commit, so after it merges the
integration branch and the work branch share no history past the base. A
review fix to a line the merged lane changed would then be an add/add or
content conflict, and a line the work branch later reverted would silently
come back. The integration branch already holds the work branch as of that
cut's work head, so that head is the true merge base; with no merged cut the
plain merge-tree is unchanged. JSON output names it as `merge_base`.

**Decision (2026-12-17, this build): record, then push.** The founder's
comment orders it this way and it fails safe: a recorded cut that never
reached origin is harmless (numbering and replacement read origin, cleanup
skips a lane that is absent), whereas a pushed lane with no record could never
be deleted under a recorded lease.

### REQ: lane-cut-refusals

`lane cut` MUST exit `1`, create no ref, push nothing and record nothing when:

| Finding | When |
|---|---|
| `lane-cut-dirty` | `git status --porcelain` is not empty |
| `lane-cut-unpushed` | HEAD is not an ancestor of (or equal to) the freshly fetched `origin/<branch>` |
| `lane-cut-conflict` | `merge-tree` reports conflicts; the conflicting files are listed |
| `lane-cut-empty` | the lane tree equals the tree of `origin/<integration>` |
| `lane-cut-lease-mismatch` | an earlier lane the cut would replace is on origin at a SHA other than the one the Work Log recorded |
| `lane-cut-invalid` | the checkout is not a WB worktree with a task and branch, the task is not one path segment, or `--integration` is not a branch name WB accepts |

### REQ: lane-replacement

Before creating anything, a cut MUST read every earlier `lane/<task>/<m>` on
origin. An earlier lane contained in `origin/<integration>` (merged) is kept.
An unmerged earlier lane whose origin SHA equals the newest Work Log record for
that lane name is deleted after the new lane is pushed, with
`git push --force-with-lease=refs/heads/<lane>:<recorded-sha> origin
:refs/heads/<lane>`. A lane with no record in this worktree's Work Log is kept
and reported (WB never deletes what it cannot lease). A recorded lane whose
origin SHA differs refuses `lane-cut-lease-mismatch` before the new lane is
created.

### REQ: lane-cleanup

During `wb clean` (and every cleanup that shares its inspection), a WB
worktree whose Work Log records lane cuts MUST be judged landed when, for the
newest recorded cut that landed in the work branch's target (its recorded
base, normally main):

1. the lane SHA is an ancestor of the freshly fetched target, or GitHub's
   commit-to-pull-request index names a merged pull request into that target
   whose merge commit is in the target and whose content absorbs the lane
   (the promotion was squashed), and
2. `git merge-tree --write-tree <lane-sha> <work-head>` is clean and equals
   the lane's tree: the work branch adds nothing to that cut.

Such a checkout is `landed-clean`. When a cut landed but the work head adds
content, the row is kept and its reason says `commits after last cut
lane/<task>/<n>`. Lane evidence that cannot be read (origin's lane list, the
GitHub index, a merge-tree) proves nothing: the row is kept with `lane cut
evidence unreadable: <error>` and the sweep continues. Applying the cleanup deletes every recorded
`lane/<task>/*` still on origin at its recorded SHA, under that exact lease,
before the checkout (and with it the Work Log holding the records) is removed.

**Decision (2026-12-17, this build): lanes are deleted in every `--scope`.**
They exist only on origin, WB created each one, the promotion landed their
content, and after the checkout is removed no record remains to lease them,
so leaving them for `--scope all` would turn them into unprovable residue. The
work branch's own origin ref keeps the existing rule (deleted only under
`--scope all`).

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

### AC: later-cut-replaces-unmerged-lanes

**Requirements:** lane-cut#req:lane-replacement

**Given** a task with two earlier lanes, one merged into the integration
branch and one not, and separately a recorded lane that moved on origin
**When** a new cut runs
**Then** the unmerged lane is deleted, the merged one is kept, and the moved
lane refuses `lane-cut-lease-mismatch` without creating a lane.

### AC: cut-after-a-merged-lane-merges-from-its-work-head

**Requirements:** lane-cut#req:lane-cut

**Given** a task whose first lane is merged into the integration branch and a
later work-branch commit changing a line that lane added
**When** a new cut runs
**Then** it uses the merged cut's work head as the merge base, cuts without a
conflict, and the new lane changes only that line.

### AC: clean-retires-work-branch-and-lanes

**Requirements:** lane-cut#req:lane-cleanup

**Given** a task whose last cut landed on main through a merged promotion
pull request, and another whose work branch has a commit after its last cut
**When** `wb clean --repo <r> --apply` runs
**Then** the first task's worktree, local work branch and every
`lane/<task>/*` are gone (with `--scope all`, its work branch on origin too),
and the second is kept with `commits after last cut`.

### AC: history-line-names-lane-and-review

**Requirements:** lane-cut#req:history-line

**Given** a line on main that a lane merged through an integration branch and
a promotion merge
**When** `wb history line <file>:<line>` runs
**Then** it prints that lane branch, its task and its review URL.

## Out of Scope

- `wb worktree squash` (dropped by the design) and #1126 (`--discard`).
- The promotion-review fallback of `wb history line` for a squashed promotion.
- Rule text in sneat-co/backstage.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
