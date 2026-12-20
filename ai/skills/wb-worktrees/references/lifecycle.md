# Inspect and clean worktree tasks

For a hygiene request — deleting merged branches, removing stale or leftover
worktrees, or sweeping historic leftovers across the fleet — read
[clean.md](clean.md) first. It carries the decision table, the traps that
make a sweep find nothing, and how to read a skip reason. This file is the
per-task lifecycle contract those commands enforce.

## Rebind a stale root after worktree reuse

Use this only when Git has reused the same linked-worktree identity after the
previous checkout path was retired. Inspect the stale snapshot first and pass
its exact recorded root; WB refuses if the old path still exists, GitDir or
CommonDir differ, or the caller has no live admitted session. Rebinding records
an audit event and does not change ownership.

```sh
wb worktree rebind <current-path> --expected-root <retired-path>
```

An unknown historical owner is not proven inactive. Only with explicit user
approval for that exact checkout may you use `wb worktree rebind <current-path>
--take-unknown-ownership --handoff-approval <approval-reference> --expected-root
<retired-path> --expected-owner <observed-owner> --expected-owner-epoch <epoch>
--expected-revision <revision> --reason <reason>`. This separate route retains
all exact identity and absent-root checks, refuses live or unreadable owners,
and records user authority and the observed unknown status in the audit.

## Inspect

For one named task/effort across every live worktree:

```sh
wb worktree summary <task>
wb worktree summary <task> --github
wb worktree summary fair-split
wb worktree summary fair-split --github
wb worktree summary fair-split --format json
```

That overview lists each repository's path, branch, short head, clean/dirty/
locked state, and origin-target integration. Pass `--github` when open or
merged pull-request evidence matters. Once `wb worktree log finalize` has
sealed a worktree's claim, the same summary prints its terminal result,
message, and report path.

For one checkout, start with the redacted summary (no prompt bodies):

```sh
wb worktree info .
wb worktree info . --format json
```

Use `wb worktree log .` only when an agent needs the exact original prompt and
steering bodies. That dump is private local recovery context.

For fleet inventory, use the offline default for a fast view of every
WB-managed worktree:

```sh
wb worktree list
wb worktree list <task> --format json
wb --filter acme worktree list --format json
wb worktree list fair-split --format json
```

Add GitHub PR evidence only when it affects the decision:

```sh
wb worktree list <task> --github
```

A lead session polling for lane completion reads `terminal_result`,
`terminal_message`, `finalized_at`, and `report_path` -- populated once a lane
runs `wb worktree log finalize --report <file> --apply` -- rather than
agreeing on an arbitrary reports path:

```sh
wb worktree list --finalized --format json
wb worktree list --not-finalized --format json
```

The text table's state column shows `finalized-success`/`finalized-failure`
for a sealed worktree. See [worklog.md](worklog.md) for the full finalize
contract, including the private report body's redaction rule.

Do not replace this with recursive Git loops. WB validates that each path is a
real linked worktree belonging to its expected canonical clone, stops at Git
repository boundaries, and reports malformed candidates without hiding valid
siblings. Default-mode inventory includes legacy `<projects-root>/.wb`
worktrees during migration. JSON is a versioned control-plane envelope: inspect
`results`, `diagnostics`, and `artifacts`. An artifact-only task can still be
cleanup backlog even when `results` is empty. This replaces the legacy bare
JSON array; migrate consumers to the envelope and check `schema_version`.

This is live linked-checkout inventory only. The approved seven-day view that
joins archived Work Logs into active/recent/history is planned and is not
advertised by the current command.

Treat a `merged` result as cleanup-ready, not done. A feature is done only
after it is merged to `main` **and** every related worktree/branch has an
applied removal or audited recycle. A task has the same rule after integration
to its feature branch. A validated or pushed branch is never done.

For conflict-free ready work, prefer the complete landing journey instead of
manually opening a PR and returning here later:

```sh
wb worktree merge <source-worktree...> --route auto --cleanup --progress --format json
```

Use `merge prepare` when dependent agents need the candidate SHA before remote
checks finish, then `merge land` or `merge resume` with the durable receipt.

## Plan cleanup

For work landed outside `wb worktree merge --cleanup`, always inspect the dry run:

```sh
wb worktree retire <task>
wb worktree retire <task-a> <task-b> --parallel 2
wb clean
wb worktree retire fair-split
wb worktree retire fair-split --resume-interrupted
```

A specifically named task, or exact named batch, defaults to immediate eligibility (`--older-than 0`)
because this is its terminalization journey. `wb clean` fleet sweeping
keeps the 24-hour grace window unless explicitly overridden.

`--resume-interrupted` is named-task-only: it validates the exact descriptor
lock metadata and a conclusively dead owner PID before normal cleanup. Dry-run
leaves the lock untouched; `--apply` holds it through cleanup and quarantines
it.

WB skips the whole task if any member is locked, dirty, has an open PR, is not
integrated into the freshly fetched exact `origin/<target>`, or has an advanced
remote branch. A matching merged PR supplies merge-age evidence; a verified
direct push to the target is also eligible. A local-only merge is
`awaiting_push`. Preserve skipped work and report the reason; do not reset,
clean, stash, or delete it manually.

If `wb worktree log finalize --apply` already sealed the same clean HEAD as
`landed`, cleanup corroborates that immutable terminal and its exact sealed
outbox receipt. It does not try to relabel either record as `removed`; a
mismatched claim, commit, disposition, successor, or outbox still refuses
closed.

A branch that earned more commits after finalize sealed an earlier head — a
rebase or merge onto main, or a follow-up push, that then landed on the
target as a merge commit — used to be permanently stuck: the exact-match
corroboration above always refuses once the sealed `final_commit` no longer
names the current head, and a second `finalize` or an `abort --absorbed-by`
both refuse too (the former because the claim is already terminal, the
latter because its proof was squash-only). Cleanup now recognizes this shape
without ever rewriting the sealed terminal: once the current head
independently re-proves it is a Git descendant of the exact commit finalize
sealed (`git merge-base --is-ancestor <sealed-final-commit> <current-head>`)
and every ordinary safety check above already passed for the current head,
cleanup appends a separate, additive `cleanup` record and outbox event next
to the immutable terminal and proceeds. Only a `landed` terminal without a
successor or exotic evidence (handoff, dirty capture, supersession) can be
advanced this way — a `not_landed`/failure terminal still refuses closed,
exactly as before. The same command that was refused is the one that now
succeeds: rerun `wb worktree retire <task> --apply --remote` as-is.

A force-pushed rebase breaks that descendance check outright: replaying the
sealed commits onto a moved target gives them new SHAs and a new parent
chain, so the current head shares no Git ancestry with the sealed
`final_commit` at all, even though its content is identical. Cleanup falls
back to a narrower, purely content-based proof for exactly this case: every
non-merge commit sealed at `final_commit` must have an identical stable
`git patch-id --stable` somewhere between their common ancestor and the
current head. This survives a *clean* rebase (no conflicts during replay,
so every patch's bytes are unchanged) but not a rebase that required manual
conflict resolution, which edits the replayed diffs and breaks patch-id
equality — that shape needs `abort --disposition discarded --absorbed-by`
(below) instead, which proves ancestry against the actual landing rather
than patch content.

Work absorbed into a differently named integration branch — the batching a
target requiring linear history forces — is eligible too, because the branch
name is not the evidence. WB reads the merged pull request GitHub associates
with the branch's own immutable head commit, then proves containment locally:
merging the branch into the landing commit must add nothing to it, and merging
it into the fetched target must add nothing there. Work that landed and was
later reverted, or landed only in part, stays `awaiting_push`.

`--absorbed-by <pr-number|pr-url|commit>` names the receipt to verify when the
batch cherry-picked rather than merged the branch, so GitHub associates
nothing. A pull request may be named by its bare number, a leading `#`, or its
full GitHub URL — all three resolve the same pull request. It selects which
receipt to check and never replaces one; the named commit must also be
exactly where the work entered the target. A pointer that fails verification
refuses only its own candidate and says which check refused it.

## Apply

Apply only after reading the plan:

```sh
wb worktree retire <task> --apply --remote --older-than 0
wb worktree retire fair-split --apply --remote --older-than 0
wb worktree retire <task-a> <task-b> --apply --remote --parallel 2
wb worktree retire task-a task-b --apply --remote --parallel 2
```

For a named terminal task or batch, `--apply` refuses without `--remote` while
WB can still see the source branch on origin — definition of done includes
retiring it, and a surviving branch is invisible backlog. The observed branch,
not the flag shape, decides: a task whose origin branch is already gone (the
merge that landed it deleted it, or an earlier cleanup did) is cleaned without
`--remote`. WB removes the linked worktree and exact local branch, then retires
an existing remote source branch with force-with-lease against the previously
observed SHA. It rechecks
safety immediately before mutation and writes an audit report below the
authoritative WB home, normally `~/.wb/reports/worktree-cleanup/`. If another
actor still needs the source branch, the effort is not done; hand it off rather
than terminalizing it.

WB also persists a private recovery stage before removing each worktree. If a
process stops after the checkout disappears but before the exact local branch
is deleted, rerun the same named `cleanup ... --apply --remote` command. Its
dry run exposes the durable cleanup backlog and apply corroborates that the
worktree path/registration and remote branch are absent and that the local ref
still has the recorded SHA before finishing it. Never delete that orphan ref
manually.

Cleanup also classifies reserved `.wb-stage-*` and `.wb-retired-stage-*`
control-plane entries instead of treating them as legacy repository
worktrees. The dry run reports an exact disposition. Apply descriptor-safely
archives a recognized empty stage outside the active task; a non-empty,
symlinked, or invalid stage remains explicit blocking cleanup backlog. Never
delete or move that evidence manually. Use `wb worktree retire <task>
--recover-stages` to inventory and privately archive it with a deterministic
receipt; rerun normal cleanup only after the recovery receipt reports success.

## Recycle only explicit caches

Recycling is an optimization, never a way to hide unfinished work. First use
the normal cleanup path when the work is merged. To reuse a clean, unlocked
worktree for a new task, plan then apply a rename:

```sh
wb worktree rename <finished-task> <next-task> --preserve-cache node_modules
wb worktree rename finished-task next-task --preserve-cache node_modules
wb worktree rename finished-task next-task --branch-prefix feature/ --preserve-cache node_modules
wb worktree rename <finished-task> <next-task> --apply --remote \
  --preserve-cache node_modules --effort <new-effort> --run <new-run> \
  --agent <new-agent> --agent-runtime <runtime> --model <model> \
  --original-prompt-file <private-prompt-file>
```

`--preserve-cache` is an allow-list. Any other ignored/untracked path blocks
recycle with a precise diagnostic; archive or intentionally remove it outside
the worktree before retrying. WB seals the old local Work Log/outbox before
the move, resets the Git-excluded projection, and creates a fresh run claim
after fetching the new base. Apply requires `--remote`; WB retires any exact
unchanged old remote source branch with force-with-lease and rolls every
already-moved repository back if a later repository fails. Never copy a prior
task's projection, prompt, or source state into the new task.

If a recycle stops after it reserves the new task prompt but before it creates
the first destination checkout claim, use `wb worktree abort next-task --disposition discarded --apply`. This is the one no-`--remote` discarded
case: WB proves the reservation has no checkout, branch, remote ref, or
cleanup backlog, appends its terminal record, retains the private prompt
archive, and removes only a lock-only WB task shell. Any real worktree or
unrecognized task-shell content remains refused for its normal recovery path.

## Relocate a still-active task deliberately

Changing `worktrees.root` only affects new worktrees. To move an existing,
clean, unlocked WB-managed task between the repository-local and the shared
layout, inspect the plan and then apply the exact target. `--to shared` resolves
to the central store — `<root>/.worktrees` unless `worktrees.root` overrides it
— and embeds the canonical clone's literal host level; it is refused while the
machine-local store mode is `repository-local`, which has no shared root:

```sh
wb worktree relocate <task> --to local
wb worktree relocate <task> --to shared
wb --filter acme/app worktree relocate <task> --to shared --format json
wb worktree relocate <task> --to shared --apply
```

Relocation preserves the task, branch, and immutable Work Log claim. WB repairs
and verifies Git's registry, then records an append-only relocation receipt
whose destination is stored relative to the placement root that produced it, so
a later `worktrees.root` reconfigure does not invalidate the evidence.
It never moves adopted external worktrees; resolve those explicitly before
changing their location.

## Abort instead of abandoning

An unused or interrupted worktree has no merged PR, so `cleanup` must refuse
it. Do not delete it manually. Inspect an explicit disposition first:

```sh
wb worktree abort <task> --disposition handoff --successor <agent-or-session> \
  --model <exact-successor-model-or-unknown>
wb worktree abort <task> --disposition not_landed --successor <agent-or-session> \
  --model <exact-successor-model-or-unknown> --cli <invoking-cli-if-known> \
  --provider <routing-or-billing-provider-if-known> --apply
wb worktree abort <task> --disposition discarded --apply --remote
wb worktree abort <task> --disposition discarded --absorbed-by <merged-pr> --apply --remote
wb worktree abort <task> --disposition discarded --closed-pr <closed-pr> --reason <why-closed> --apply --remote
wb worktree abort <task> --disposition orphaned --claim <claim-id> \
  --actor <approving-person-or-agent> --reason <audit-reason>
wb worktree abort <task> --disposition orphaned --claim <claim-id> \
  --actor <approving-person-or-agent> --reason <audit-reason> --apply
wb worktree abort fair-split --disposition handoff --successor codex-run-2 --model unknown
wb worktree abort fair-split --disposition discarded --apply --remote
wb worktree abort fair-split --disposition discarded --absorbed-by <merged-pr> --apply --remote
wb worktree abort fair-split --disposition discarded --closed-pr <closed-pr> --reason <why-closed> --apply --remote
wb worktree abort fair-split --disposition discarded --all --apply --remote
wb worktree abort fair-split --disposition orphaned --claim <claim-id> --actor founder --reason <audit-reason> --apply
```

Applied `handoff` and `not_landed` require exactly one successor and its exact
model or explicit `unknown` before publication. Pass independently known CLI
and commercial route identifiers separately (for example `--cli opencode
--provider opencode-go`); never pass credentials. WB terminalizes the old
claim, creates one deterministic active successor claim without inheriting its
execution route, and keeps even a dirty worktree/branch resumable.
`discarded --apply --remote` is the explicit
authorization to seal first, retire an exact unchanged remote source branch,
then remove a clean unlocked worktree and its exact local branch. WB repeats
the clean/head/registration checks at the removal boundary; a concurrent write
makes it refuse.

For a checkout whose pull request was closed WITHOUT merging (a duplicate whose
twin landed, a superseded attempt), use `--closed-pr <pr-number|pr-url> --reason
<why-closed>` instead of ad-hoc git or the GitHub API. WB proves GitHub reports
that pull request closed and unmerged in this repository with head branch and
head commit exactly equal to the clean checkout's, repeats the proof under the
task lock, and writes a durable record to `closed-pr-discards/` under WB home
before removing anything. A checkout with a commit the pull request never
carried, or any uncommitted byte, is refused; it does not combine with
`--absorbed-by`.

For a clean source retained after a squash merge, add `--absorbed-by <merged-pr>`.
WB fetches the PR head from the configured origin and proves the source ancestry,
the landed merge in the fresh target, and matching PR/merge trees before it
removes anything. A PR title, branch name, or commit-message reference is never
proof. `--absorbed-by` is re-verified whenever it is supplied, even when the
source head is already integrated into the target by plain Git ancestry, so an
explicit pointer to an already-landed branch is no longer refused just because
the exotic "batched onto a differently named branch" discovery never had a
reason to run. A genuine merge commit is recognized as its own landing shape
alongside squash: when the PR head's tree no longer equals the merge
commit's tree — because the target advanced past the source's last sync with
it before the merge, the common case in an actively landing repository — WB
falls back to proving the exact source head's own `git merge-base
--is-ancestor` reachability into the freshly fetched target instead of
requiring tree equality. A pull request pointer accepts a bare number, a
leading `#`, or its full GitHub URL — all three resolve the same pull
request and land on identical verification.

If `wb worktree log finalize --apply` already sealed the exact worktree as
`landed` before its branch was rebased onto a moved target and only the
rebased head ever landed — the same shape `cleanup`'s patch-id fallback
above handles, but here without requiring clean-rebase patch equality, since
`--absorbed-by` proves ancestry against the real landing instead — the
ordinary discard seal below would try to rewrite the immutable `landed`
terminal as `discarded` at a different commit and refuse with "immutable
terminal conflicts with requested transition". Once `--absorbed-by`'s proof
above already verified that exact landing, `discarded` composes with the
same additive record `cleanup` writes for an advanced terminal instead: the
original finalize terminal keeps saying, truthfully, that the work landed at
its own sealed commit, and a separate append-only record proves the current
head is authorized too. A worktree with no existing terminal — the ordinary
abort case — is unaffected; its first, ordinary seal attempt succeeds.
`orphaned` is an append-only terminalization for a claim whose checkout and
refs have already vanished. It never deletes Git or filesystem state. Select
one exact immutable claim and name the approving actor and reason; inspect the
dry run first. Apply reacquires the claim lock and rechecks that the worktree
path, Git registration, local branch, remote branch, and terminal record are
all absent before recording the negative-evidence receipt. If any predicate
cannot be proved or reappears, WB refuses without writing a terminal record.
For a coordinated task with more than one repository, choose one member with
`--filter <owner/repository>` or explicitly acknowledge every member with
`--all`; an unscoped multi-repository abort refuses before sealing or removal.
If discard is interrupted after the worktree disappears, rerun the same
`abort ... --disposition discarded --apply --remote` command; WB resumes only
the exact journaled local ref. Run `wb worktree list` and a final cleanup/abort
dry run afterwards and resolve every live entry or durable backlog record. The
normal terminal state is zero cleanup backlog, not apparently-finished branches.

## Retire a worktree while preserving its source and Work Log

`wb worktree retire <task> --preserve branch` previews retirement of work that
did not land. After checking the plan, run
`wb worktree retire <task> --preserve branch --apply`. For a coordinated task, use
`--filter <owner/repository>` to select one repository at a time. WB commits
remaining source changes with normal hooks, pushes the exact source commit to
the `retired/*` branch namespace by default, or to
`refs/tags/retired/*` with `--preserve=tag`, and pushes plain Work Log and worktree
metadata to the configured private organization retirement repository. The
archive contains the actual plain Work Log files, including the claim,
terminal, and original prompt records. It
verifies both remote receipts before deleting the original ref and removing
the local checkout and branch. Rerun the same command to resume an interrupted
apply. Open pull requests, competing ownership, changed refs, and a public or
unavailable retirement repository cause refusal.

## Discard unmerged work the founder dropped

`wb worktree retire <task> --discard --confirm <task>` is a dry run that writes
nothing. Per repository it prints what discarding would delete: head SHA,
commits not in `origin/<base>`, whether `origin/<base>` already contains the
work by tree, dirty and ignored files, the origin URL, the remote branch SHA,
open pull requests and the Work Log claim. It ends with a plan digest and the apply command to run (repeating
`--keep-tag`, which the digest binds). `--apply --plan <digest>` binds the apply to that evidence. Under the task lock
it recomputes the evidence and refuses (exit 2, nothing deleted) on any
difference: a new commit, a moved remote, any dirty or ignored path or content
change (every path and its `git hash-object` identity are bound, not only the
20 printed names) or a repository that joined the task. It then prints the evidence and writes append-only
founder-decision audit records (reason and actor) under WB home
(`founder-discards/<task>/`). Per repository it checks open pull requests
again, deletes the remote branch under a lease on the planned SHA,
force-removes the checkout and deletes the local branch at the planned head.
Only after every repository does it seal each Work Log claim `discarded` (the
event logs stay). It writes a completion record and
`reports/worktree-discard/<task>/<time>.json`, and releases the remote claim
generation it observed. A failed release exits 1. Nothing is archived unless
`--keep-tag` pins each head as `refs/tags/retired/<yyyymmdd>-<task>-<sha12>`
first; the date is the apply day and is not bound by the plan.

Any of these refuses the whole task before anything is deleted: an open pull
request, an adopted or primary checkout, a protected or default branch, an
origin that is not exactly one URL naming the repository (and its forge, for
a host-qualified clone), a `url.*.insteadOf`/`pushInsteadOf` rule rewriting
that URL (checked again before each push), a symbolic branch ref, a branch
another checkout holds, a locked or busy checkout, another checkout or `.git`
inside the checkout (checked again before removal), no Work Log claim or one
of another task or another branch, a branch recreated after this run's journal
recorded its deletion, or another machine's claim. Like `--preserve`, `--apply` refuses when no remote
task store is configured. After an interruption, dry-run again and apply the
new plan; a run that stopped after its last seal plans only its completion
record. A task lock is reclaimed only when its
metadata names the task and a PID proven dead, and the dry run reports what is left. Only a completion
record makes a rerun report the task as already discarded.

Three races are documented, not guarded:

- a file written into the checkout between the last check and its removal is
  deleted with it;
- a pull request opened after the last check before the push is left open
  against a deleted branch;
- concurrent external changes to another repository of a coordinated task
  during the apply. The lease and exact-ref checks still refuse a moved branch.

## Planned coordination surfaces (not commands)

Portable merger-agent adapters, plan-overlap and migration-scope detection,
hourly/target-change refresh notification, distributed Synchestra fencing, and
Git-repository communication fallback are planned. So are the full `worktree
log` init/checkpoint/refresh/integrate/handoff/recover/finalize/sync/archive
group. The current WB CLI does not implement or advertise those mutating
coordination verbs.
`wb worktree info` is the safe redacted inspect surface (identity, digests,
Git state). `wb worktree log` is the shipped read-only agent bootstrap dump of
the local journal and original prompt. Later mutating verbs under `log` remain
planned. Its private local outbox is durable recovery evidence during
server downtime; it is not an inter-agent Git transport.

## Release an idle landing lane

After interrupting a landing command, release only your registered session's
claim with one command. This leaves its worktrees, branches and PRs intact.

```sh
wb lane release owner/repository --target main
```

An absent lane succeeds. Another owner's lane or a still-running WB operation
is refused. Stop the owning command before releasing. Legacy claims without an
operation PID conservatively refuse while any other WB executable runs, even
for an unrelated repository; retry after that command exits. An unavailable
process table also refuses legacy release. New claims check only the recorded
operation PID, separately from the long-lived harness PID.

When a landing command exits, its operation PID terminates and leaves the lane idle.
If that idle lane remains unrefreshed for more than 5 minutes (`DefaultDeadOperationStaleAfter`),
subsequent landing commands automatically take over the idle claim with a printed note,
even if the prior session's harness (IDE) process is still alive. If an incoming agent
encounters a lane whose operation PID has exited but is within the 5-minute grace period,
the refusal indicates `operation PID <pid> exited`, and the incoming agent can take over
immediately using `--take-over-lane --lane-reason "<reason>"`.

### Terminal receipt gate and settlement checklist

- **Never bypass WB from GitHub state**: A merge is complete only when the invoking WB
  verb exits code 0 and produces a terminal receipt (`status: complete` or `status: landed`).
  A GitHub PR showing `MERGED` is intermediate evidence, not merge completion.
- **Resume pending checks**: If a foreground wait slice elapses with `status: checks_pending`,
  always resume with `wb worktree merge resume <receipt>`. Never abandon a pending slice.
- **Acknowledge post-target failures**: If post-target checks fail (`landed_post_target_ci_failed`),
  acknowledge the failure receipt immediately (`wb worktree merge acknowledge-landed-failed <receipt> --apply`)
  and release the lane with `wb lane release owner/repository --target main`.
  A non-terminal receipt holds the merger lane by itself, so `wb lane release`
  can report the lane absent while merges are still refused; the acknowledgement
  is what frees it. If the receipt's source worktree was already retired by WB
  cleanup, the acknowledgement additionally requires a later target head whose
  exact-head checks pass; wait for it with `wb ci wait`, never edit the receipt.
- **Settlement verification**: Before ending a session or moving to another task, run
  `wb lane release owner/repository --target main` to verify the landing lane is clean
  (`already absent` or `released`).
