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
landing is confirmed on origin, judge every task whose LAST recorded lane cut
is among the commits that exact landing brought in (`<boundary>..<landing>`,
both recorded by the landing verb, never a tip observed later). Selection only
decides which tasks are judged. A task is retired only when, under the task
lock a cut takes (REQ lane-cut, step 1), held for the whole retirement:

1. its local work branch head equals the `work_head` W its last recorded cut
   names, and its origin work branch is at W or already gone;
2. every recorded cut is `lane/<task>/<positive integer>` with no lane twice,
   and its lane commit's `Wb-Work-Head` trailer is the recorded work head;
   one that is not rejects the whole receipt. Every `lane_cut` event is
   decoded strictly: an empty or space-padded lane, or a lane SHA or work
   head that is not an object ID, makes the Work Log unreadable for lane
   purposes, which keeps the task and also refuses the next cut;
3. no live session other than the landing's own holds the checkout: a
   recorded owner whose PID is running keeps the task unless that PID is the
   one the landing process's own session registered (subagents and the
   merger share the harness PID `wb session register` records, so the
   session's own checkout is consent);
4. the content proof holds (below).

**The content proof.** B is the base SHA the checkout's manifest records.
P is every path the work's own first-parent commits touched in `B..W`, read
byte for byte (`git log --first-parent --no-renames --cc --name-only -z`):
a sync merge contributes only the paths its combined diff shows (the
conflicts it resolved by hand), so a clean sync merge contributes nothing.
A sync merge that takes one side verbatim for a path contributes nothing, so
such a path is in P only when a work commit touched it. T is origin's default
branch, freshly fetched by a private fetch. The proof
holds when T holds W's exact blob (and mode) at every path in P, or the path
is absent in both. Any difference keeps the task and names the path. It also
keeps the task, with a named reason, when B is missing, when B is not an
ancestor of W (no large P is computed), or when P is empty. The proof reads
history only to find P; whether the work landed is judged by content alone,
so the lane merge's shape, a revert, a later merge or a squash need no
detection of their own.

Retirement runs through WB's cleanup transaction with a receipt naming the
task, its last cut, the default branch and origin's URL. Under the lock it
re-checks (1) to (3) and that the cut is still the last; a dirty checkout or
an open pull request on the work branch keeps the task. Then, while the claim
and the checkout still exist, it:

1. binds origin: every configured and effective fetch and push URL must name
   the same repository as the receipt's URL (the same host and owner/name, so
   an `insteadOf` rewrite between SSH and HTTPS agrees; a local path only
   exactly), and that repository must be the task's;
2. runs the content proof, then classifies every recorded lane with one read
   that yields its presence, its reason and its error together: one already
   gone is done; one at another SHA, one heading or based by an open pull
   request, or one it cannot read keeps the task, each named, and nothing is
   deleted;
3. deletes each lane still on origin under an exact lease on its recorded SHA,
   pushed to the receipt's URL (never the remote name) through the retained
   canonical handle;
4. runs the content proof against a fresh T again, re-checks open pull
   requests, and deletes the origin work branch under a lease on W at the
   same URL;
5. runs the content proof a third time and re-checks custody;
6. only then seals the Work Log, records the cleanup backlog, and removes the
   checkout and local branch as ordinary cleanup does.

A proof that fails at any stage stops there and keeps the task: what was
already deleted stays deleted, and a rerun finds it gone. A task whose Work
Log or relocation chain cannot be read is kept and reported, and the others
are still judged. A task that fails any proof is kept, its reason reported in
the landing output; landing never fails because of cleanup, and a cleanup
error is reported, not returned. A landing into any other branch, one with no
recorded server commit, or one when origin names no default branch judges no
task. `wb clean` never receives such a receipt, so it never judges lane-cut
work landed.

In WB today two verbs merge into the default branch, and both run it:

- `wb pr land` of a promotion pull request (also when it resumes one already
  merged), over `<merge>^1..<merge>`; `--keep` skips it. `wb integration
  promote` only opens the pull request.
- `wb worktree land` (and `wb land`) of any branch, over the exact server
  landing it recorded (`server_landing_sha`): from the target tip the direct
  route's push replaced (`server_landing_base`), or from the server commit's
  first parent on the pull-request route (also for a stranded pull request it
  proves landed). It runs after the verb's own cleanup of the landed tasks,
  including a call that resumes a terminal receipt that never ran it, and
  only on a call that itself asks for cleanup: the cleanup intent a receipt
  retains from an earlier call does not run it, so `--cleanup=false` skips it
  (the printed resume command carries `--cleanup`).

**Decision (2026-12-18, this build): a failed receipt is final.** When the
receipt is rejected the checkout is not landed, even if ordinary cleanup
evidence (a merged pull request listing the commit) would say so: a squashed
lane breaks history, so only the receipt can prove lane-cut work landed.

**Decision (2026-12-18, coordinator, round 6): one content proof replaces
the history proofs.** Five review rounds found ways history proofs (exact
lane merge, revert detection, path-restricted survival, predecessor cuts)
could be satisfied while the default branch lacked the work (Astra B11: a
revert an exact later cut concealed; B12: a path trimmed to another name).
The content proof asks the only question that matters for deletion: does T
hold every byte the work wrote? P comes from the work branch's own commits
rather than a merge base, because after a sync merge the merge base with T
moves past the work's early commits and would hide them (B11's sync
variant).

**Decision (2026-12-18, coordinator, round 6): the false-keep cost is
accepted.** The proof keeps a task whenever T changed any path the work
touched after the landing: a later edit by anyone, a formatter run, a revert,
a hand-resolved sync conflict main resolved differently. It also keeps work
that changed nothing since its base. Such a task's checkout, work branch and
lanes stay, and no later landing reselects it unless it carries a new cut.
Plain `wb clean` keeps it too (a squashed lane is not in the default
branch's history), and so does `wb worktree retire --absorbed-by
<landing>`, because the work no longer survives on the default branch: a
person decides what to do with it. Keeping costs disk and a person's
attention; a wrong deletion would lose work.

**Decision (2026-12-18, coordinator, round 5): stop a stale lane where lanes
enter integration, not where they are cut.** Astra B8: "Two individually
exact lane merges can lose a work-branch revert". `wb integration merge`
refuses a lane that a later lane of its task supersedes ([Integration Branch
Batches](../integration-branch-batches/README.md), REQ batch-lane-gates),
re-checked immediately before its push, and the sync refusal covers the other
order. The content proof keeps the task when such a loss reached the default
branch anyway.

**Decision (2026-12-18, coordinator, round 6): seal last.** Every remote
deletion happens while the claim still exists, so an interruption before the
seal leaves the task active and judgeable again. The seal follows the last
remote deletion and precedes the checkout removal, whose backlog record lets
plain `wb clean` finish an interruption after it without any lane proof. No
recovery journal is added: a kill between the seal and the backlog record
(ordinary cleanup has the same window) leaves a clean checkout whose remotes
are gone. No landing lists the sealed task again and plain `wb clean` keeps
it; `wb worktree retire <task> --absorbed-by <landing commit> --apply`
retires it.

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

### AC: promotion-land-retires-a-landed-task

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** a task whose first lane merged, whose work branch synced, and whose
second cut's lane merged into the integration branch
**When** `wb pr land` lands (or resumes) the promotion of that branch, or
separately `wb worktree land` lands a branch that merged the task's lane
**Then** the task's checkout, local branch, origin work branch and both lanes
are gone and the output says so.

### AC: promotion-land-keeps-a-task-it-cannot-prove

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** separately a task with a commit after its last cut (local only, then
pushed), a task whose origin work branch moved alone, a task a cut holds
locked, a task with a dirty checkout, a task whose work branch heads an open
pull request, a task whose earlier lane merged after its later one and lost a
deletion, a task whose lane merge was reverted on the integration branch, a
task whose lane content a later `-s ours` merge dropped, and a promotion main
reverted before `wb pr land` resumed it
**When** `wb pr land` lands the promotion
**Then** each task is kept with its reason in the output, its checkout, work
branch and lanes untouched, and the landing succeeds; a task whose last cut
the promotion did not carry is not judged, and neither is any task when the
promotion went into a branch other than origin's default. `--keep` judges no
task.

### AC: worktree-land-lane-cleanup-follows-the-call

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** a branch that merged a task's lane and then reverted it, separately
a landing whose first call asked for cleanup and stopped before landing, and a
terminal receipt whose call never ran lane cleanup
**When** `wb worktree land` lands the first, lands the second with
`--cleanup=false`, and is called again with cleanup on each
**Then** the first keeps the task naming the reverted path, the second judges
no task, and a later call asking for cleanup retires it.

### AC: lane-cut-retirement-holds-the-cut-lock

**Requirements:** lane-cut#req:lane-cut-cleanup, lane-cut#req:lane-cut

**Given** a lane-cut receipt for a task with one recorded lane already gone
**When** the cleanup transaction retires the task
**Then** a cut attempted mid-retirement is refused with the lock held, the
lanes still on origin are deleted, and a receipt naming another repository,
a cut that is no longer the last, or no default branch and origin keeps the
checkout.

### AC: lane-cleanup-proves-the-content-landed

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** separately: a lane merge main reverted; a later edit to a file the
lane added; a later `-s ours` merge; a revert that an exact later cut of a
synced work branch concealed; a lane squashed in whose file the work branch
then removed; a squashed first lane reverted after an exact second lane
merged; work content another commit also carried, that commit reverted; a
path named `report ` (with a trailing space) main dropped; a
sync merge that resolved a conflict to content main does not hold; a work
head not descended from its base; a checkout with no recorded base; and work
that changed nothing since its base
**When** the cleanup transaction runs the receipt
**Then** each keeps the task naming the path or the reason and deletes no
lane and no work branch; and a task whose clean sync merge brought in a path
main later changed is retired.

### AC: lane-cleanup-keeps-the-task-rather-than-guess

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** separately a recorded lane moved on origin and another heading an
open pull request; a push URL diverging from the receipt's origin; a
canonical clone substituted at the lane deletion; a live session owning the
checkout; a Work Log recording a foreign lane, a lane twice, a lane whose
trailer names another work head, or a malformed `lane_cut` event; and any
proof read that fails
**When** the cleanup transaction runs the receipt
**Then** each keeps the task with its reason and deletes no lane and no work
branch; and a task whose only live owner is the landing session's own
registered PID, or whose origin's HTTPS URL `insteadOf` rewrites to the
receipt's SSH URL, is retired.

### AC: lane-cleanup-re-proves-before-each-deletion

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** a default branch that drops the work after the lanes were deleted,
a live session that takes custody mid-cleanup, and a push URL changed after
authorization
**When** the cleanup transaction runs the receipt
**Then** the first keeps the origin work branch and the checkout naming the
path, the second keeps the checkout, and the third deletes every lane and the
work branch at the receipt's origin URL, none at the changed URL.

### AC: interrupted-lane-cleanup-resumes

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** a lane deletion origin refuses after an earlier lane was deleted; an
origin work branch deletion origin refuses after the lanes went; a task whose
lanes and work branch are all already gone; and a cleanup interrupted after
the seal and the checkout removal, and separately one killed between the
seal and its backlog record
**When** cleanup runs, and runs again once origin accepts
**Then** each first run keeps the task with what it deleted gone, each rerun
retires it deleting only what remains, the task with nothing left on origin
retires, plain `wb clean` finishes the post-seal interruption from the
cleanup backlog and keeps the one killed before its backlog record, which
`wb worktree retire --absorbed-by <landing>` retires.

### AC: lane-cut-tasks-are-judged-one-by-one

**Requirements:** lane-cut#req:lane-cut-cleanup

**Given** tasks whose Work Log or relocation chain cannot be read beside one
moved by a settled relocation and an ordinary one
**When** the landing lists lane-cut tasks
**Then** the unreadable ones are kept and reported, the relocated one is
judged at its current checkout, and verifying a lane reads only its own
task's Work Log.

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
- Lane cleanup sees a live session only by a recorded owner whose PID is
  running, and takes the landing session's own PID as consent. GC's activity
  window is not applied: the landing's own commits are minutes old, so it
  would keep every task. A session that never recorded a PID is not seen,
  and a subagent of the landing session working in the checkout is not told
  apart from the merger.
- The superseded-lane refusal counts every `lane/<task>/<n>` on origin, not
  only lanes cut for the same integration branch (origin's lane refs do not
  say which). A task whose lanes N and N+1 were cut for different
  integration branches cannot merge lane N into its own branch: cut again
  for that branch. This only refuses; nothing is lost.
- A lane squashed or cherry-picked into the integration branch is not an
  ancestor of it, so the next cut asks no sync. Cleanup judges such a task by
  content like any other.
- A lane merged by hand, outside `wb integration merge`, is not held to the
  superseded-lane refusal; the content proof keeps the task when that lost
  work, but the default branch already carries the loss.
- Between the last content proof and the deletion it guards, T can still
  change (Astra B13's remainder), origin's configuration can change (B9;
  deletions go to the receipt's URL, so a changed push URL is ignored, but a
  URL whose target is replaced is not detected), and a session can take
  custody after the final custody check (M19). These are the same windows
  `wb clean` accepts. A deletion only ever follows a moment when T held
  every byte of the work, and T's history keeps those bytes, so content
  cannot be lost; only the branch granularity of the work (its lanes and
  work branch) can.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
