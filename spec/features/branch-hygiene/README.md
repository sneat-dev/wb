---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Branch Hygiene

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/branch-hygiene?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/branch-hygiene?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/branch-hygiene?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/branch-hygiene?op=request-change) |

**Status:** Implementing
**Source Ideas:** —

## Summary

`wb branch` is a top-level command family that inventories and safely retires
local and remote Git branches across the fleet — including the large majority
that have no linked worktree and no WB Work Log claim, and are therefore
invisible to `wb worktree retire` today. `wb branch list` explains every
branch and the exact evidence behind its disposition. `wb clean` plans
by default and, only under an explicit `--apply`, deletes exactly those
branches whose content is provably contained in the freshly fetched origin
target. A dedicated `--scope remote` mode sweeps stale remote branches on their
own.

## Problem

### Cleanup is correct but far too narrow

A `wb clean` dry run was executed against the whole
fleet. It exited 0 and reported **39 eligible tasks**. The same fleet holds:

- **1,081 local branches.** 465 are merged ancestors of `origin/main`; 280 more
  have every patch already upstream by patch-id (`git cherry` reports no `+`
  lines — the squash-merge, rebase-merge and cherry-pick landings); 5 have trees
  identical to `main`. **750 are provably safe to delete.** Of the remaining
  331, 17 have an open pull request, 143 had a pull request merged and then
  drifted, 36 had one closed unmerged, and 135 never had a pull request at all.
- **571 linked worktrees.** 325 sit on merged branches, 34 hold uncommitted
  changes, and 13 registrations pointed at directories that no longer existed.

WB can retire 39 of them. Every skip in that run was WB being *correct*:

- `current branch head is not integrated into the exact origin target (awaiting
  push)` — by far the most common; local work that was never pushed.
- `branch still has an open pull request: <url>` — a correct refusal.
- `worktree has local changes` — a correct safety refusal.
- `coordinated task blocked by <repository>` — multi-repository task semantics
  holding a task together.

The gap is **scope, not judgement**. `wb worktree retire` enumerates
`<wb-home>/worktrees/<task>/...`, so a merged local branch with no worktree and
no Work Log claim is not a skipped candidate — it is not a candidate at all.
That describes the large majority of those 750 branches.

### The absence is filled by unsafe hand-rolled sweeps

Because no WB surface answers "clean up leftover branches", an agent asked to
do exactly that wrote roughly 200 lines of raw `git` analysis and was about to
delete 742 branches and 308 worktrees with it. A hand-rolled sweep has no
audit report, no lease protection, no Work Log sealing, and no way to
distinguish work that landed from work that landed and was then reverted.

### Long sweeps are indistinguishable from a hang

The fleet dry run above printed **nothing** for its entire multi-minute
execution and then emitted all 45 lines at once. An agent cannot tell that from
a hung process, and the standard reaction — kill and retry — leaves task locks
behind that then need `--resume-interrupted` to clear.

## Interaction with Other Features

[Worktree Lifecycle](../worktree-lifecycle/README.md) owns `wb worktree`: the
creation, guarding, Work Log claim, per-task lock, coordinated-task
all-or-nothing semantics, and terminal removal of a task's worktree together
with its branch. It remains the only path that may retire a branch belonging to
a WB task.

Branch Hygiene is a **sibling feature, not an extension of that one**, because:

1. Its subject has no worktree. Expressing "delete a branch that has no
   worktree" as a mode of `wb worktree retire` is the same category error that
   made the capability undiscoverable in the first place.
2. Its evidence model is different. Worktree cleanup is anchored on WB tasks,
   Work Log claims, task locks and coordinated siblings. A bare branch has none
   of those, so none of that machinery applies to it. Selecting between two
   different eligibility engines with a flag on one safety-critical command is
   where safety bugs hide.
3. A remote-branches-only mode has no worktree meaning at all.
4. `wb worktree retire` already carries nine flags and three interlocking
   conditional rules. Adding scope selection and a new evidence class to it
   makes it unreviewable.
5. WB already separates command families by subject: `wb worktree`, `wb deps`,
   `wb hooks`, `wb ci`, `wb repo`, `wb fleet`.

The two features share primitives deliberately: the same fresh-fetch exact
target resolution, the same compare-and-delete and force-with-lease ref
retirement, and the same durable audit-report discipline.

## Behavior

### 2026-10-29: deletion moved into `wb clean` and `wb worktree retire`

The founder's naming decision (see
[cleanup-orchestration](../cleanup-orchestration/README.md)) removed the
`wb branch cleanup` verb. `wb branch list`, `count`, `quarantine` and
`archive-target` keep this feature's surface. Fleet deletion of branches with no
worktree is the branch section of `wb clean`, which always proves landing
receipts, so `--receipts` is no longer a flag. One branch is retired with
`wb worktree retire <branch>`, which carries `--repo`, `--remote`,
`--report-dir`, `--absorbed-by`, `--superseded-by`, `--peer-evidence` and
`--require-host`. Every evidence rule below is unchanged, and requirements that
name the old verb or flag apply to those two verbs. A branch squash-merged from
its exact tip is `receipted` after the target moves on unless the target
reverted the landing (`cleanup-orchestration#req:exact-head-squash-receipt`).

### Command surface

#### REQ: top-level-branch-family

WB MUST expose a top-level `wb branch` command family with `wb branch list`,
`wb branch count`, `wb clean`, `wb branch quarantine`, and the
read-only `wb branch archive-target`. The family
MUST NOT be nested under `wb worktree`, and `wb worktree retire` MUST NOT gain
a branch-scope or remote-only flag.

`wb branch list` flags: `--base` (string, default `main`), `--scope` (string,
one of `local`, `remote`, `all`; default `local`), `--only` (string, one
disposition name), `--older-than` (duration, default `0`), `--format` (string,
`text`, `json`, or `yaml`; default `text`), exact `--repo`, exact `--org`, and
`--include-retired`, and `--name` branch-name glob (for example
`'retired/*'`). It MUST accept the root `--filter` and
`--projects-root` flags.

`wb branch list` inventories locally discovered canonical clones only (and
their known remote refs); `--org` is an exact owner selector over that local
inventory, never a GitHub-wide organization query. Retired refs are excluded
from the active backlog by default, but their local/remote ref counts and
distinct branch-name count remain visible; `--only retired` lists them.

`wb branch count` shares the exact one-pass `wb branch list` inventory and
selectors (`--org`, `--repo`, `--scope`, `--only`, `--name`, and `--older-than`) but
renders concise active-disposition and retired-ref counts. It must not launch a
second fleet sweep. JSON and YAML preserve the same machine-readable outcome.

#### REQ: retired-namespace-inventory

`--only retired`, an exact `--branch retired/...`, or a `--name` glob rooted
at `retired/` MUST inventory the retired namespace without fetching
`origin/<base>`. A local-scope inventory reads only `refs/heads/retired/*` and
is offline. Remote scope refreshes and prunes only
`refs/heads/retired/*` into `refs/remotes/origin/retired/*` before reporting
remote refs, so it never presents a stale tracking ref as current remote
truth. A failed scoped remote refresh MUST leave the remote count unknown,
record the diagnostic, and set `retired_remote_unavailable`; text output MUST
say unavailable rather than zero.

Retired refs have the fixed `retired` disposition. When a retired exact/glob
selector is combined with any other `--only` disposition, the intersection is
empty and MUST return no rows or counts without a base or remote fetch. The
inventory still reports per-repository progress to stderr and emits diagnostics
to stderr in text mode; JSON and YAML retain diagnostics in the outcome.

`wb branch quarantine` accepts one exact local `--repo`, `--branch`, optional
`--sha`, and required `--reason`, or a JSON `--manifest` whose every row names
exact repository, ref, SHA, and reason. `--description`, repeatable
`--replacement`, and `--retention` add decision context to each retirement.
It plans by default. Under `--apply` it creates a tree-identical metadata
commit parented by the original tip, then atomically moves each proven-safe
local source to `retired/<UTC-date>-<flat-source>-<short-SHA>` and writes a
durable per-row receipt containing both SHAs and a stable receipt ID. An
omitted retention choice is recorded as not specified; WB does not
automatically expire retired refs. `--annotate` adds a metadata commit to one
explicit existing local `retired/*` ref and requires its exact `--sha`.
Remote quarantine is refused until equivalent remote peer proof and leased
mutation exist.

This local-only command does not retire worktrees, Work Logs, or remote refs.
`wb worktree retire <task> --preserve branch --apply` persists original path/ref/SHA and WB
receipts in a recovery manifest. Its archive target is a user-only WB
configuration in `~/.config/wb/worktrees.yaml` (or
`$XDG_CONFIG_HOME/wb/worktrees.yaml`): `retirement.archive_repository` selects
the per-organization basename, defaulting to `backstage-retired`, and
`retirement.organizations.<owner>.archive_repository` overrides it for one
owner. Thus `sneat-co` resolves to `sneat-co/backstage-retired` by default.
Repository-tracked `.wb/worktrees.yaml` MUST NOT select this target. Retirement
commits tracked and nonignored untracked source changes on the original branch
with hooks, publishes that exact commit at a deterministic `retired/*` source
branch by default or `refs/tags/retired/*` when `--preserve=tag` is explicit,
and pushes the plain actual Work Log files and checkout metadata into the
configured private retirement repository. It verifies both remote refs before
deleting the original branch with an exact SHA lease and removing the local
checkout and branch. Local exact Work Log retention remains mandatory.
Backstage carries only a summary and index, never raw logs. A preflight must
confirm that the exact configured target exists and is private. A public,
missing, mismatched, or unavailable target fails closed; there is no
public-target override.

`wb branch archive-target --repo owner/repository` resolves the configured
target and performs the private-target preflight in text, JSON, or YAML. It
has no apply flag and performs no branch, worktree, or Work Log mutation.

#### REQ: retired-archive-preflight

WB MUST expose an internal read-only retirement preflight that resolves the
user-only target and inspects its exact remote repository visibility before any
remote ref creation, Work Log export, or worktree deletion. Its result
MUST preserve local quarantine and report those operations as unperformed. It
MUST refuse a public, missing, mismatched, or unavailable target without
including remote transport errors or credentials in output. `wb branch
archive-target` exposes this preflight; `wb branch quarantine` remains
local-only.

#### REQ: guarded-worktree-retirement

`wb worktree retire <task> --preserve branch` MUST plan without mutation by default. Apply MUST
hold the task lock and refuse a competing live claim, an open pull request,
a changed source or remote ref, a secret-looking source commit path, or a
missing, public, mismatched, or unavailable private archive target. It MUST
read the configured remote task claims and machine snapshots before planning,
recheck them under the task lock and before original-ref deletion, and refuse
when another machine holds the task or the remote state cannot be read. It MUST
commit tracked and nonignored untracked source changes on the original branch
with hooks enabled, create the deterministic retired source branch or explicit
`refs/tags/retired/*` tag, and commit
actual plain Work Log and checkout metadata files to the configured private
retirement repository. The archive MUST exclude source checkout code files.
WB MUST verify both remote refs and the archive file digests before deleting
the original remote ref with an exact SHA lease. The deletion and creation of
`refs/tags/wb-retirement-deleted/<retired-ref-stem>` at the exact source commit
MUST be one atomic push. On retry, an absent original ref is accepted only
with the exact proof tag and a durable local deletion intent; an absent tag or
an unsupported atomic push fails closed. It MUST then remove the local
worktree and branch while retaining the retired source ref. An interrupted
apply MUST resume from its durable receipt and recheck remote identities.
After the last repository is removed, WB MUST release its remote task claim;
a failed release MUST be reported as a partial completion.

`wb clean` flags: `--base` (string, default `main`), `--scope`
(string, one of `local`, `remote`, `all`; default `local`), `--apply` (bool,
default false), `--older-than` (duration, default `24h`; `0` disables),
`--report-dir` (string, default `<wb-home>/reports/branch-cleanup/<timestamp>`),
`--format` (string, `text` or `json`; default `text`), `--superseded-by`
(trusted-reviewer receipt), exact `--repo` and `--branch` selectors, and
repeatable `--peer-evidence` and `--require-host`. A reviewed retirement whose
scope includes remote deletion MUST provide evidence from every required host;
`--scope all` does not bypass this requirement. It MUST accept the root
`--filter` and `--projects-root` flags.

`wb clean` MUST NOT define a `--remote` boolean. Remote action is
selected only by `--scope`, so `--scope remote` is unambiguous where
`wb worktree retire --remote` — an additional action taken during `--apply` —
is not. Both leaves MUST be added to `persistentFlagSupport` for
`projects-root` and `filter` in `cmd/wb/main.go`.

#### REQ: founder-discard-retirement

Founder, 2026-12-17 (sneat-dev/wb#1126): "WE probably should have force
retire". Founder, 2026-12-18: unneeded work is deleted, not archived.

`wb worktree retire <task> --discard --confirm <task>` MUST be the supported way
to delete unmerged work the founder has decided to drop. It MUST take exactly
one task, `--confirm` MUST repeat that exact task name, and it MUST have no
bulk or `--filter` form. Each of the following MUST be a usage error (exit 2)
that reads and deletes nothing:

- a missing or mismatched `--confirm`, or a second task;
- any `--filter`, including an empty one;
- `--confirm`, `--keep-tag` or `--plan` given without `--discard`, flags
  counted by presence, not value;
- `--apply` without `--plan`, or `--plan` without `--apply`;
- `--discard` combined with `--preserve`, `--saved`, `--contained-in`,
  `--absorbed-by`, `--superseded-by`, `--remote`, `--base`, `--repo`,
  `--older-than`, `--report-dir`, `--message`, `--allow-residue`,
  `--peer-evidence`, `--require-host`, `--recover-stages`,
  `--recover-terminal-lock`, `--merge-receipt`, `--resume-interrupted`,
  `--parallel`, `--workers` or `--verbose`.

**Dry run.** Without `--apply` it MUST write nothing: no task lock, no purge
of WB state, no Git index refresh (status runs with `--no-optional-locks`), and
no object or ref written to the canonical clone. Base objects are fetched into
a private temporary object directory that borrows the clone's objects and is
removed afterwards. For every repository the task holds it MUST print:

- the repository, checkout and head SHA;
- the number of head commits not in `origin/<base>`;
- squash containment: `contained` when `git merge-tree --write-tree
  origin/<base> <head>` yields `origin/<base>`'s own tree, `not contained`
  otherwise, or `unknown` when `origin/<base>` does not exist (report-only,
  never needed);
- the counts of dirty and of ignored files, with at most 20 names each;
- the origin URL, the remote branch and its SHA;
- the open pull requests with the branch as head or base;
- the Work Log claim.

It MUST end with a plan digest: the first 16 hexadecimal characters of a
SHA-256 over each repository's identity, checkout path, local branch and head,
origin URL, remote ref and SHA, the full sorted list of dirty and ignored
paths with each one's content identity, the Work Log claim and the retired tag
stem. The 20-name display cap MUST NOT cap this binding. Ignored and untracked
directories are walked file by file; a regular file is identified by `git
hash-object --no-filters` (no `-w`, so nothing is written and no clean filter
runs), a symlink by its target, and staged blobs by the index's raw diff
against HEAD. Each path is bound to its kind and identity as length-prefixed
fields, so no byte in a file name can detach it from its hash. A plan made
with `--keep-tag` therefore applies only with
`--keep-tag`, and the printed apply command repeats it. The tag's date is not
bound: it is the apply day, so a plan made before midnight UTC still applies
after it.

**Refusals.** Any of these MUST refuse the whole task (exit 1) before anything
is deleted:

- an open pull request (the user is told to close it first);
- a reservation with no checkout, a checkout adopted from outside WB, the
  canonical clone or primary worktree, or a checkout not under
  `<worktrees-root>/<task>/`;
- a branch that is the recorded base, origin's default branch (read from
  `ls-remote --symref`), a protected branch name, or the canonical clone's
  current HEAD;
- an origin whose fetch and push destinations are not the same single URL
  identifying the recorded repository, and, for a host-qualified canonical
  clone, on its forge host;
- a `url.<base>.insteadOf` or `url.<base>.pushInsteadOf` rule, in any
  configuration scope Git reads for the canonical clone, whose prefix matches
  that URL, or a configured remote whose name is that URL or contains `:` or
  `/` (Git resolves a push argument naming a remote through its pushurl).
  Apply MUST repeat this check immediately before each push, retired tags
  included;
- a symbolic task branch ref;
- another registered checkout, any `.git` file or directory (matched
  case-insensitively), or a bare repository (a `HEAD` file beside `objects/`
  and `refs/` directories) inside the checkout, since the forced removal is
  recursive. Apply MUST repeat this
  check immediately before the removal;
- a remote or local branch that exists again after this run's journal
  recorded its deletion, even at the same SHA;
- a branch another checkout holds, a `git worktree lock`, or a Git
  `index.lock`;
- a checkout with no Work Log claim, or a claim that cannot be sealed
  `discarded`, including one that names another task or checkout, or whose
  recorded creation branch is not the live branch. Only that claim proves the
  branch is the task's, so an unclaimed or legacy checkout is refused;
- with `--apply`, a remote claim or checkout of the task held by another
  machine, or no configured remote task store to prove otherwise, the same
  check `--preserve` uses. The dry run does not read the remote store.

**Apply.** `--apply --plan <digest>` MUST take the task lock and recompute the
evidence. If it digests differently from `--plan`, it MUST exit 2 and delete
nothing, telling the user to dry-run again. A repository that joined the task
changes the digest. It MUST then print the evidence and write one append-only
founder-decision audit record per repository under
`<wb-home>/founder-discards/<task>/audit/<owner>/<repo>/`, naming the reason
"discarded by founder decision", the plan, the evidence, and the actor
(session, agent, model, runtime and machine). Per repository, in order, it
MUST:

1. check open pull requests again immediately before the push;
2. delete the remote branch with a force-with-lease on the planned SHA, so a
   remote that moved refuses;
3. force-remove the checkout including its dirty and ignored files;
4. delete the local branch only if it still points at the planned head, with
   `git update-ref --no-deref`, so a symbolic ref is never followed.

Dirty bytes MUST NOT be captured and no archive repository is used. Only after
every repository MUST it seal each Work Log claim with the `discarded`
disposition, keeping its event logs. It then writes a completion record and a
report under `<wb-home>/reports/worktree-discard/<task>/`, and releases the
task's remote claim only if it is still the generation observed before the
apply. A failed release MUST be reported on stderr with exit 1.

**Interruption.** A journal records each step. After an interruption the user
MUST dry-run again and apply the new plan. The dry run shows a repository whose
checkout is already gone with its remaining local branch. A retry MUST keep
the steps the interrupted run completed. A task lock MUST be reclaimed only
when its metadata names the task and a PID proven dead; a malformed lock or a
live or ambiguous owner refuses and leaves the lock as found. A journaled repository whose
directory came back unregistered, or whose local branch moved, MUST refuse.
A run that stopped after its last seal, before the completion record, MUST
dry-run as only missing its completion record, and the apply of that plan
writes the record and releases the claim. Only the completion record makes a
rerun report the task as already discarded (exit 0).

**Tags.** No tag is pushed by default. `--keep-tag` MUST push
`refs/tags/retired/<yyyymmdd>-<task>-<sha12>` at each head before anything is
deleted. A resumed discard MUST reuse a tag an earlier run already pushed for
the same head instead of pushing a second one. The agent guard MUST read every
Cobra boolean spelling of `--apply`, with the last occurrence winning.

**Documented races, not guarded.** Three races are left open:

- a file written into a checkout between the final check and its removal is
  deleted with it;
- a pull request opened after the last check before the push is left open
  against a deleted branch;
- external changes to the repositories of a coordinated task while the apply
  runs. The lease and exact-ref deletion still refuse a branch that moved.

A coordinated task MUST be discarded in every repository it holds, with
evidence per repository. The root `wb worktree retire` without `--discard` and
`wb clean` are unchanged: neither ever deletes unmerged work.

#### REQ: read-only-list

`wb branch list` MUST be read-only in every configuration. It MUST NOT create,
move, delete, or rewrite any ref, index, working tree, worktree registration,
report, or journal. Its only permitted remote interaction is fetching.

#### REQ: fresh-exact-target

Every disposition MUST be computed against the exact commit SHA obtained by
fetching `refs/heads/<base>` from `origin` during the current run. A stale
local branch, a stale remote-tracking ref, or a previously cached SHA MUST NOT
be used as the target. A repository whose target cannot be fetched or resolved
MUST yield the `unreadable` disposition for its branches and MUST NOT block
other repositories in the sweep.

### Evidence classes

#### REQ: evidence-class-taxonomy

Every reported branch MUST carry exactly one disposition drawn from this closed
set, together with the evidence string that produced it:

- `contained` — the branch SHA is an ancestor of the freshly fetched exact
  target SHA, proved by `git merge-base --is-ancestor <branch-sha>
  <target-sha>`. This is the only disposition eligible for deletion.
- `absorbed` — the branch is not an ancestor of the target, but either
  `git cherry <target-sha> <branch-sha>` emits zero `+` lines, or
  `<branch-sha>^{tree}` equals `<target-sha>^{tree}`. Report-only; see
  `#req:absorbed-is-report-only`.
- `receipted` — not an ancestor of the target, but a landing receipt proves the
  work is present in it. The receipt comes either from GitHub's own
  commit-to-pull-request index (`--receipts`; see
  `#req:receipted-requires-a-proved-landing`) or from an operator-attested
  `--absorbed-by <pr-or-commit>` pointer (see
  `#req:attested-absorption-requires-exact-entry-point`). Eligible for
  deletion only under the flag that produced the receipt.
- `unique` — `git cherry <target-sha> <branch-sha>` emits at least one `+`
  line. The evidence MUST include the count of unique patches.
- `protected` — the branch is `<base>` itself, is the canonical clone's current
  `HEAD`, or matches a configured protected name or pattern.
- `in-use` — the branch is checked out in any linked worktree, or is named by a
  WB Work Log claim. See `#req:delegate-wb-owned-branches`.
- `unreadable` — required evidence could not be obtained.

`protected`, `in-use`, and `unreadable` MUST be evaluated before `contained`,
so a protected or claimed branch is never reported as deletable.

#### REQ: absorbed-is-report-only

The `absorbed` class MUST NEVER be eligible for `--apply`, in any scope, under
any flag, in any configuration. No flag that makes it eligible may be added.
`wb clean --apply` MUST leave every `absorbed` branch untouched and
MUST report it with its evidence and the reason it was not deleted.

This is a deliberate design decision, not an unimplemented case. Patch-id
equality proves that patches with identical content exist upstream. It does not
prove that this branch's work is present in the target now:

- Work that landed and was then **reverted** still emits zero `+` lines,
  because the revert is a separate commit and every original patch still has an
  upstream patch-id twin. Deleting on this evidence destroys the only copy of
  work the target no longer contains.
- It cannot distinguish work that landed from an identical patch independently
  authored upstream.
- It is silently defeated by any amendment made while landing.

WB already solves the squash-merge and cherry-pick case correctly and
strictly, in
[worktree-lifecycle#req:absorbed-integration-containment-evidence][absorbed]:
a real landing receipt from GitHub's commit-to-pull-request index, plus a local
three-way merge proof that the candidate adds nothing to either the landing
commit or the fetched target. That path — not patch-id — is how a
squash-merged branch becomes deletable. `absorbed` exists to make those 280
branches **visible and actionable**, by naming the receipt-based command that
can retire them, never to retire them itself.

[absorbed]: ../worktree-lifecycle/README.md

#### REQ: receipted-requires-a-proved-landing

`absorbed` stays report-only forever, and this requirement does not weaken it.
`receipted` is a distinct, stronger class: a branch enters it only by the
receipt-and-proof path that `#req:absorbed-is-report-only` already names as the
correct way for a squash-merged branch to become deletable
([worktree-lifecycle#req:absorbed-integration-containment-evidence][absorbed]).
Patch-id or tree equality MUST NEVER promote a branch out of `absorbed`.

To classify a branch `receipted`, WB MUST obtain a landing receipt from
GitHub's own commit-to-pull-request index for the branch's immutable head
commit, naming a merged pull request into the exact base whose merge commit is
contained in the freshly fetched exact origin target. A branch name MUST NOT be
treated as evidence, and the pull request's head MUST NOT be required to equal
the branch head.

Every receipt MUST additionally be proved locally, exactly as the worktree path
proves it: a three-way merge of the branch into the landing commit MUST succeed
and produce that commit's own tree, and the same merge into the fetched target
MUST produce the target's tree. The proof MUST NOT mutate any ref, index, or
working tree. Work that landed and was later reverted, or landed only in part,
therefore fails the proof and MUST remain `absorbed`.

This is what makes the class safe where patch-id is not: a revert leaves the
patch-id twins intact but changes the target's tree, so the merge proof catches
precisely the case `#req:absorbed-is-report-only` warns about.

#### REQ: receipted-is-opt-in-and-fails-closed

Receipt classification costs a GitHub query per candidate, so WB MUST NOT
perform it unless `--receipts` is passed. Without the flag a branch that would
qualify MUST be reported with the disposition its patch evidence produces —
`absorbed` or `unique` — never silently eligible. `unique` branches MUST be
receipt-checked too: a multi-commit squash landing leaves no upstream twin for
any individual patch-id, so a fully landed branch can present as `unique`.

Any failure to obtain or verify a receipt — no merged pull request into the
exact base, an unreachable or unauthenticated GitHub, a merge commit absent
from the target, a conflicted or residual three-way merge — MUST leave the
branch in its patch-evidence disposition with the failing check named in its
evidence. A branch MUST NEVER become eligible because a check could not be
run.

`protected`, `in-use`, and `unreadable` MUST still be evaluated first, so
`#req:delegate-wb-owned-branches` continues to hold: a WB-owned branch is never
deleted here regardless of any receipt.

Immediately before deleting a `receipted` branch, WB MUST re-verify the receipt
rather than ancestry, which a `receipted` branch fails by construction: after
the refetch and the compare-and-delete SHA check, the recorded landing commit
MUST still be contained in the freshly fetched target and the three-way proof
MUST still hold against it. The plan MUST record the landing commit so this
recheck cannot silently degrade to a weaker test. Work reverted between plan
and apply therefore refuses its own deletion, exactly as a moved branch does.

#### REQ: attested-absorption-requires-exact-entry-point

`wb worktree retire <branch> --absorbed-by <pr-or-commit>` gives a branch with no
worktree the same audited path
[worktree-lifecycle#req:absorbed-integration-containment-evidence][absorbed]
already gives a WB-owned one, for exactly the case that path cannot reach: the
worktree and local branch are already gone, only a remote (or bare local)
branch survives, and GitHub's commit-to-pull-request index has nothing to
associate with it — a manual squash or cherry-pick landing, not a GitHub
merge.

The flag MUST be verified with the identical proof machinery
`wb worktree retire --absorbed-by` uses, not a second implementation of it: a
pull-request number MUST resolve to a merged pull request into the exact base
whose merge commit is a real commit; any other pointer MUST resolve to an
exact commit already present in the freshly fetched canonical repository. The
resolved landing commit MUST be contained in the freshly fetched exact origin
target. The branch's content MUST be proved contained in that landing commit,
and separately in the target, each via a three-way merge that mutates no ref,
index, or working tree and adds nothing to either. The landing commit MUST
additionally be exactly where the work entered the target: its first parent
MUST NOT already contain the branch's content, or the flag would degrade into
a bare content assertion an operator could satisfy by naming the target tip.

A branch that passes every check MUST be classified `receipted`, carrying the
resolved landing commit, and MUST NEVER be classified `absorbed` — this does
not weaken `#req:absorbed-is-report-only`, exactly as `--receipts` does not: a
branch that proves out this way never was `absorbed` classified in the first
place. A branch that fails any check keeps whatever disposition its patch
evidence (and, when requested, `--receipts`) produces, with the failing
`--absorbed-by` check named alongside it; a failing pointer MUST refuse only
that candidate and MUST NOT abort a fleet-wide sweep, exactly as an
unresolvable `--absorbed-by` pointer never aborts `wb worktree retire`.
`--absorbed-by` is independent of `--receipts`: it costs a GitHub query only
when it names a pull request number, and it runs whenever it is passed,
regardless of whether `--receipts` is also set.

#### REQ: absorbed-names-its-remedy

Every `absorbed` row MUST name the concrete next step in its reason text: for a
branch that belongs to a WB task, `wb worktree retire <task> --absorbed-by
<pr-or-commit>`; for one with no worktree left, `wb clean
--absorbed-by <pr-or-commit>`; otherwise an explicit human decision. A row
that merely says "not eligible" is insufficient, because it reproduces the
discoverability failure this feature exists to remove.

#### REQ: delegate-wb-owned-branches

A branch that is checked out in any linked worktree, or that is named by a WB
Work Log claim, MUST be reported as `in-use` and MUST NEVER be deleted by
`wb clean`, even when its content is `contained`. Its reason MUST name
`wb worktree retire <task>` or `wb worktree abort <task>` as the correct
command. This preserves the Work Log sealing contract and prevents two commands
from racing on the same ref.

### Deletion

#### REQ: dry-run-default

`wb clean` MUST be a dry-run plan unless `--apply` is explicit. A dry
run MUST NOT create a report directory, delete a ref, or make any other
mutation. `--apply` MUST be required for every deletion in every scope.

#### REQ: compare-and-delete

A local branch MUST be deleted with a compare-and-delete operation against the
exact SHA the plan recorded — `git update-ref -d refs/heads/<branch>
<expected-sha>` — never with `git branch -d` or `git branch -D`, whose own
merge test is against `HEAD` rather than the fetched target. A remote branch
MUST be deleted with `git push --force-with-lease=refs/heads/<branch>:<observed-sha>
origin :refs/heads/<branch>`. A ref that moved between plan and apply MUST
refuse only its own branch, with the moved SHA reported, and MUST NOT abort the
sweep.

#### REQ: recheck-before-mutation

Immediately before deleting each branch, WB MUST refetch the exact target,
re-resolve the branch SHA, and re-verify containment, protection, and in-use
state. Evidence gathered at plan time MUST NOT be reused as authorization.

#### REQ: never-touch-a-working-tree

`wb clean` MUST NOT remove, move, modify, or clean any working tree,
worktree registration, index, or stash, in any configuration. A branch checked
out anywhere is `in-use` and is therefore never a deletion candidate, so no
worktree — and in particular no worktree holding uncommitted changes — can be
affected by this command.

#### REQ: durable-audit

An `--apply` attempt MUST write a machine-readable plan below `--report-dir`
before its first destructive Git operation, and MUST update that same report
with applied or failed state. Each entry MUST retain repository, branch, branch
SHA, target branch, fetched target SHA, evidence class, evidence string,
decision, and outcome. The report MUST remain readable after the branches it
describes are gone.

#### REQ: reviewed-branch-retirement

`--superseded-by` MUST create a distinct `superseded` disposition only after a
trusted reviewer receipt binds the exact source and target identities. Empty,
unknown, absorbed, protected, in-use, and unreadable dispositions MUST remain
ineligible. Before remote deletion WB MUST recheck ownership, protection,
source and target SHA, and open pull-request state. It MUST re-read fresh peer
inventories immediately before its leased push, refuse a fork origin when it
cannot prove upstream pull-request ownership, and reject a report or recovery
path inside the source clone or any linked worktree, including symlinked paths.
The source bundle and copied receipt MUST be SHA-bound, fsynced, independently
restored into a new repository, and recorded with that restore verification in
the durable manifest before either local or remote deletion.

### Remote-branches-only mode

#### REQ: remote-scope-enumeration

`--scope remote` MUST enumerate remote branches from `refs/remotes/origin/*`
after a fetch with `--prune` in the current run, and MUST NOT report or act on
any local branch. `--scope all` MUST report both, and under `--apply` MUST
delete a local branch and its matching remote branch as two independently
evidenced decisions, never as one.

A remote branch is `contained` when its remote SHA is an ancestor of the
freshly fetched exact target SHA. `--older-than` for a remote branch MUST be
measured from that branch's committer date.

#### REQ: remote-apply-fails-closed-without-pull-request-evidence

Deleting a remote branch closes any open pull request from it, so remote
deletion MUST additionally require pull-request evidence. WB MUST refuse to
delete a remote branch that is the head of an open pull request, regardless of
containment. When pull-request evidence cannot be obtained — GitHub
unreachable, unauthenticated, or rate-limited — `--scope remote --apply` and
`--scope all --apply` MUST refuse to delete any remote branch and MUST report
the missing evidence, rather than proceeding without it. Local deletion is
unaffected, because deleting a local ref cannot alter a pull request.

### Output

#### REQ: incremental-progress-on-stderr

Any `wb branch` sweep MUST emit incremental progress to **stderr** as it works,
flushed per event rather than buffered until the end. Each event MUST name the
repository being inspected and carry a running `[n/N]` count. A final summary
line MUST report totals per disposition and elapsed time. stdout MUST remain
reserved for the report, so `--format json` stdout stays machine-parseable.
If inspection of one repository lasts ten seconds or longer, WB MUST emit an
alive heartbeat for that same `[n/N]` repository at least every ten seconds
until inspection advances or terminates.

Progress MUST be plain line-buffered text unless stdout is a terminal and
`--non-interactive` is unset, in which case a live terminal UI is permitted.
Progress MUST NOT be suppressed merely because stderr is not a terminal: an
agent reads stderr and needs it to distinguish work from a hang.

#### REQ: text-output-is-decision-shaped

`wb branch list` and a `wb clean` dry run MUST group rows by
repository, and each row MUST carry branch, short SHA, disposition, age, and
evidence. The text summary MUST report the count per disposition, so
"how many are safe to delete" is answerable without reading every row.

### Discovery

#### REQ: dedicated-branch-skill

This feature is not complete until the capability is discoverable by an agent
that was asked about branches:

- `ai/skills/wb-branches/SKILL.md` and `ai/skills/wb-branches/agents/openai.yaml`
  MUST exist.
- `ai/skills/commands.json` MUST route the `branch` command to `wb-branches`.
- `ai/capabilities.json` MUST carry `wb.branch.list` and `wb.branch.cleanup`
  rows whose runtime flags match non-inherited public help exactly, with help
  anchors, skill evidence, and test evidence.
- The `wb-branches` frontmatter `description` MUST name branches, deleting
  merged branches, pruning remote branches, and fleet-wide or historic sweeps,
  and MUST state that raw `git branch -d`, `git branch --merged`, and
  `git push --delete` sweeps are not an acceptable substitute.

The skill MUST NOT be added before the commands exist. A skill that advertises
an absent surface outranks the `wb-worktrees` trigger and sends an agent to a
command that fails, which is worse than the gap it closes.

The trigger text is normative and MUST be used verbatim, because it is the only
text an agent reads before deciding whether to load the skill:

```yaml
---
name: wb-branches
description: Use WB to inventory and safely delete Git branches across the fleet — merged branches, stale branches, leftover branches that have no worktree, and stale remote branches. Use when asked to clean up branches, delete merged branches, prune remote branches, tidy leftover or historic branches, or audit branch hygiene, in one repository or across every repository. Never hand-roll `git branch -d`, `git branch --merged`, `git branch -D`, or `git push --delete` sweeps — they have no audit trail, no lease protection, and cannot tell work that landed from work that landed and was then reverted.
---
```

The body MUST name `wb branch list` and `wb clean` with their full flag
surface, MUST state that dry run is the default and `--apply` is required, MUST
state that `absorbed` is never deleted and why, MUST state that a branch owned
by a WB task is handed to `wb worktree retire`, and MUST cross-link
`ai/skills/wb-worktrees/references/clean.md`. The `wb-worktrees` skill MUST
gain a reciprocal pointer to `wb-branches` for branches with no worktree.

### Non-goals

#### REQ: bounded-scope

This feature MUST NOT add branch creation, renaming, or restoration; MUST NOT
mutate pull requests or any other GitHub state; MUST NOT change
`wb worktree retire` eligibility; and MUST NOT delete anything without
`--apply`.

## Acceptance Criteria

### AC: read-only-inventory-with-evidence

**Requirements:** branch-hygiene#req:top-level-branch-family, branch-hygiene#req:read-only-list, branch-hygiene#req:fresh-exact-target, branch-hygiene#req:evidence-class-taxonomy, branch-hygiene#req:text-output-is-decision-shaped

Given a fixture fleet of real bare remotes and clones containing a branch
merged into `main`, a branch squash-merged into `main`, a branch with unique
unlanded commits, a branch checked out in a linked worktree, and the `main`
branch itself, when `wb branch list --format json` runs, then each branch is
reported exactly once with the expected disposition of `contained`, `absorbed`,
`unique`, `in-use`, and `protected` respectively; every row carries its
evidence string; the fetched target SHA is recorded; and a byte-for-byte
comparison of the fixture's refs, worktrees, and working trees before and after
the run shows no change.

### AC: only-contained-branches-are-deleted

**Requirements:** branch-hygiene#req:dry-run-default, branch-hygiene#req:compare-and-delete, branch-hygiene#req:recheck-before-mutation, branch-hygiene#req:never-touch-a-working-tree, branch-hygiene#req:durable-audit, branch-hygiene#req:delegate-wb-owned-branches

Given that same fixture, when `wb clean` runs without `--apply`, then
no ref is deleted and no report directory is created. When
`wb clean --apply` then runs, then exactly the `contained` branch is
deleted; the `absorbed`, `unique`, `in-use`, and `protected` branches survive;
no worktree is removed or modified and a worktree holding uncommitted changes
is untouched; and the audit report records repository, branch, branch SHA,
target SHA, evidence class, decision, and outcome for every candidate. When a
branch's SHA is advanced between plan and apply, then that branch alone is
refused with its moved SHA reported and the remaining deletions still succeed.

### AC: patch-identical-content-is-never-deleted

**Requirements:** branch-hygiene#req:absorbed-is-report-only, branch-hygiene#req:absorbed-names-its-remedy

Given a branch whose commits were cherry-picked into `main` and then reverted
in `main`, so that `git cherry` reports zero `+` lines while the target no
longer contains the work, when `wb clean --apply` runs with every
flag combination the command accepts — including an `--absorbed-by` pointer
naming a real but unrelated commit elsewhere in the same history — then the
branch is classified `absorbed`, is never deleted, and its reason names the
receipt-based `wb worktree retire --absorbed-by` remedy, the
`wb worktree retire <branch> --absorbed-by` remedy, or an explicit human decision. A
test MUST assert that no flag combination, including an unrelated
`--absorbed-by` pointer, deletes an `absorbed` branch.

### AC: attested-absorption-retires-a-branch-with-no-worktree

**Requirements:** branch-hygiene#req:attested-absorption-requires-exact-entry-point, branch-hygiene#req:absorbed-names-its-remedy, branch-hygiene#req:recheck-before-mutation, branch-hygiene#req:durable-audit

Given a remote branch whose commits were squash-landed onto `main` as one
commit that GitHub associates with no pull request, and whose worktree and
local branch are already gone, when `wb clean --scope remote
--absorbed-by <landing-commit>` runs without `--apply`, then the branch is
classified `receipted`, carries the resolved landing commit, and is reported
eligible; dry run and apply MUST evaluate the same evidence. When `--apply`
then runs, the remote branch is deleted with force-with-lease and the receipt
is recorded in the audit report.

Given the same branch but a landing pointer that omits one of its commits
(an unknown residual), when `--absorbed-by` names that pointer, then the
branch is refused with the missing residual named, its disposition is
unchanged, and nothing is deleted. Given a landing pointer that no longer
survives in the freshly fetched exact target (the target was rewound past
it), when `--apply` runs, then the branch is refused with the target drift
named and nothing is deleted. Given a pointer that names a commit strictly
downstream of the real landing point, when `--apply` runs, then the branch is
refused because the named commit is not where the work entered the target,
and nothing is deleted.

### AC: remote-only-mode-fails-closed

**Requirements:** branch-hygiene#req:remote-scope-enumeration, branch-hygiene#req:remote-apply-fails-closed-without-pull-request-evidence, branch-hygiene#req:compare-and-delete

Given a bare remote holding a branch contained in `main`, a branch contained in
`main` that is the head of an open pull request, and a branch with unique
commits, when `wb clean --scope remote` runs, then no local branch
appears in the report. When `--apply` is added with pull-request evidence
available, then only the contained branch without an open pull request is
deleted, using force-with-lease against its observed SHA. When pull-request
evidence is unavailable, then no remote branch is deleted, the missing evidence
is reported, and local deletion under `--scope all` still proceeds. Hosted
pull-request metadata MAY be supplied by a deterministic test double.

### AC: founder-discard-deletes-unmerged-work-on-evidence

**Requirements:** branch-hygiene#req:founder-discard-retirement

Given real bare remotes and a task whose branch carries commits that never
landed, pushed to its origin branch, plus one unpushed commit and dirty
tracked, untracked and ignored files:

- **Dry run.** `wb worktree retire <task> --discard --confirm <task>` prints the
  head SHA, the unmerged commit count, the dirty and ignored file names, the
  origin URL, the remote branch SHA, no open pull requests, `not contained`
  and a plan digest. Every file under the canonical clone's `.git`, the
  checkout and WB home is byte-identical before and after.
- **Apply.** With `--plan <digest> --apply`, the checkout with its dirty files,
  the local branch and the remote branch are gone. The remote was deleted
  under a lease on its own planned SHA although the local head was ahead of
  it. The Work Log terminal is sealed `discarded` with no dirty capture, and
  the audit record (with the actor), the completion record and the report
  exist. A rerun reports the task as already discarded.
- **Plan binding.** `--apply` with no plan or a wrong one exits 2 and deletes
  nothing. A push to the remote branch, or a new local commit, after the dry
  run makes the apply exit 2 and delete nothing. A remote that moves after
  preflight refuses under the lease. The old plan is then refused, and a new
  dry run shows the new SHA and its plan finishes. A repository that joins
  the task after the dry run refuses the apply.
- **Refusals.** A mismatched `--confirm` and each incompatible flag exit 2 and
  delete nothing. An open pull request refuses with exit 1 and deletes
  nothing, as does one opened between preflight and the push. Each of these
  refuses the whole task: an adopted external checkout, a branch another
  checkout holds, a locked or busy checkout, an origin with a separate push
  URL or naming another repository, a protected or default branch, and a
  two-repository task with an open pull request in one repository.
- **Tags.** With `--keep-tag`,
  `refs/tags/retired/<yyyymmdd>-<task>-<sha12>` exists at the head after the
  apply. A plan made without `--keep-tag` does not apply with it. A plan made
  before midnight UTC applies after it, with the apply day's date.
- **Bound evidence.** A dirty file swapped for one the dry run never showed,
  a rewritten dirty file, a file added to an ignored directory, or a changed
  symlink target makes the old plan exit 2 and delete nothing. A
  `pushInsteadOf` rule rewriting the validated origin, or a remote named after
  that URL with its own pushurl, refuses the dry run, and one added after it
  refuses at the push, leaving the mirror's branch. A file name holding a unit
  separator or a newline stays bound to its content. A
  symbolic task branch ref refuses, and the deletion never follows one. A
  checkout switched to `release`, claimed or not, refuses. A registered
  checkout or a repository inside the checkout refuses, including a bare
  repository and a `.GIT` directory, as does one planted after preflight, at
  the removal. A remote recreated at the same SHA after its
  journaled deletion refuses the old plan and a new one; once deleted by hand,
  the retry keeps the steps already done. A reused task name is discarded
  normally after a completed discard.
- **Scope.** A two-repository task is discarded in both repositories. A
  sibling task whose name shares the prefix survives.
- **Interruption.** A process killed between the remote deletion and the
  checkout removal leaves the checkout. A new dry run and apply finish the
  job. An apply interrupted after a checkout was removed is finished the same
  way, as is one that stopped after its last seal. A malformed lock or one
  held by a live PID is refused and left byte-identical. A lane that commits again
  after a lease refusal is discarded at its new head by a new plan. Residue
  left behind, an unregistered directory or a moved local branch, refuses.

### AC: sweeps-report-progress-before-they-finish

**Requirements:** branch-hygiene#req:incremental-progress-on-stderr

Given a fixture fleet of several repositories, when `wb branch list --format
json` runs with stdout and stderr captured separately, then stderr receives at
least one progress event naming a repository with an `[n/N]` count before the
final report is written, plus a closing summary with per-disposition totals and
elapsed time. Given one repository inspection blocks across several progress
intervals, stderr receives repeated alive heartbeats for its same `[n/N]`
identity with no gap above ten seconds; and stdout parses as JSON with no
progress text mixed into it.

## Open Questions

- Should protected branch names and patterns be configurable per repository, or
  only fleet-wide? The initial implementation may hard-code `main`, `master`,
  and the canonical `HEAD`, and treat configurability as a follow-up.
- Should `wb branch list` join archived Work Logs so a branch retired long ago
  is explicable, or is live claim evidence sufficient?

---
*This document follows the https://specscore.org/feature-specification*
