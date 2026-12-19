---
format: https://specscore.org/feature-specification
status: In Review
---

# Feature: Cleanup Orchestration

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/cleanup-orchestration?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/cleanup-orchestration?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/cleanup-orchestration?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/cleanup-orchestration?op=request-change) |
**Status:** In Review
**Source Ideas:** —

## Summary

`wb clean` is the one top-level fleet verb that audits, and with `--apply`
retires, finished work: WB worktrees, local and remote branches that no longer
have a worktree, and the linked worktrees WB does not manage (reported, never
removed). It owns no eligibility rules of its own: worktrees are classified by
the landing classifier and removed through the per-item transaction
[`wb worktree retire`](../worktree-lifecycle/README.md); bare branches are
classified and retired by [Branch Hygiene](../branch-hygiene/README.md)'s
evidence engine. Its contribution is **one verb, one selection, and scale**:
every selector narrows the plan and the apply identically, and repositories are
inspected and retired concurrently while one clone and one task are never
written by two retirements at once.

This feature also fixes the surrounding discovery and observability failure
that made an agent hand-roll a 200-line raw-`git` sweep rather than use WB: one
obvious verb, and an output contract in which the answer is not buried in
hundreds of lines of internal classification noise.

## Contents

| Child | Description |
|---|---|
| [unpushed-work](unpushed-work/README.md) | wb unpushed finds branches whose commits exist nowhere but this machine. |
| [cleanup-preconditions](cleanup-preconditions/README.md) | Mandatory preservation capture and stacked-pull-request pre-flight before any destructive cleanup step. |
| [fleet-audit](fleet-audit/README.md) | wb audit reports uncommitted work, stashes, worktrees and branches across every repository by evidence class. |
| [pr-recovery](pr-recovery/README.md) | wb recover finds pull requests closed by a deleted base ref and reports whether their content reached the target. |

## Problem

### The lifecycle is real; the command surface is not

Retiring finished work is one lifecycle with three ordered deletions —
worktree, local ref, remote ref — and WB exposes it as two commands that each
see part of it, plus a body of work (preservation, stacked-pull-request
retargeting) that has no command at all and is therefore done by hand or not at
all. An agent asked to "clean up" has no verb to reach for.

The observed consequence, on 2026-08-19: an agent asked to clean the fleet
wrote roughly 200 lines of raw-`git` Python instead of using WB, and was about
to delete 742 branches and 308 worktrees with no audit trail, no lease
protection, and no ability to distinguish work that landed from work that
landed and was then reverted.

### The scoped commands are correct and far too narrow

`wb worktree retire` enumerates `<wb-home>/worktrees/<task>/...`, so anything
without a WB task claim is not a skipped candidate — it is not a candidate.
[Branch Hygiene](../branch-hygiene/README.md) closes the branch half of that
gap. Nothing closes the ordering, the concurrency, or the preservation half.

### Measured evidence

Every number below was measured on 2026-08-19 against the founder's fleet, by
the method stated. The method matters: several of these counts move by hundreds
depending on which clones and which refs are enumerated, which is itself an
argument for a single WB command that answers the question the same way twice.
Where a re-measurement disagreed with the figure this feature was commissioned
on, the re-measured figure is the one recorded.

Scope: **401 canonical clones** under `<projects-root>`, enumerated by walking
for a real `.git` directory and excluding WB linked worktrees.

| Observation | Measured | Method |
|---|---|---|
| Local branches | **1,524** | `git branch --list` summed over all 401 clones |
| …of which local `main`/`master` | 334 | protected by name |
| Merged ancestors of the exact target | **519** | `git merge-base --is-ancestor <branch> origin/<default>` |
| Tree-identical to the target, excluding trivial local `main`/`master` | **43** | tree-SHA comparison |
| Patch-equivalent only (the `absorbed` class) | **288** | `git cherry <target> <branch>` emits zero `+` lines |
| Carrying unique content | **340** | `git cherry` emits at least one `+` line |
| Branches whose commits are on no remote ref at all | **279** | `git branch -r --contains <sha>` is empty |
| Linked worktrees known to Git | **401** | `git worktree list --porcelain` over the 401 clones |
| Task directories in the WB write home | **751** | directory count under `~/.wb/worktrees` |
| Stale task directories in the legacy home | **512** | directory count under `<projects-root>/.wb/worktrees` |
| Worktrees holding uncommitted work | **36** | `git status --porcelain` is non-empty |
| Registrations Git reports prunable or missing | **1** | `git worktree list --porcelain` |

Three of those rows are findings in their own right, not background:

- **279 branches exist only on this machine.** That is the data-loss surface,
  and no WB command reports it. See [Unpushed Work
  Detection](unpushed-work/README.md).
- **288 branches are patch-equivalent only.** Classifying those as safe is the
  mistake made by hand on the same day; see
  `#req:never-report-a-summed-safe-count`.
- **Git's worktree registrations and WB's inventory disagree badly.** Git's
  bookkeeping in the canonical clones still points into the legacy
  `<projects-root>/.wb/worktrees` hierarchy — 512 directories untouched since
  2026-08-12 — while WB's own write home holds 751 task directories. See
  `#req:reconcile-git-and-wb-worktree-views`.

### A serial sweep, a silent one, and a secretive one

`wb clean` was run to completion as a dry run against
the whole fleet on 2026-08-19. The measurements:

| Observation | Measured |
|---|---|
| Wall clock, fully serial | **~14 minutes** |
| Total output | **107,690 bytes** |
| Bytes emitted before the end | **zero** — sampled at 4, 8, 9 and 10 minutes, still zero |
| Result | **99 eligible** of ~269 candidates |

Every byte arrived at the end. There is no observation an operator or an agent
can make that distinguishes fourteen silent minutes from a hang, and the
standard reaction — kill and retry — leaves task locks that then need
`--resume-interrupted` to clear. This is exactly why the first attempt blew a
120-second foreground timeout with nothing to show for the work it had already
done and had to be re-run in the background.

107,690 bytes of per-candidate lines is also unreadable as a wall of text. The
skip reasons in that run cluster tightly, and the grouped shape is the useful
one:

| Count | Skip reason |
|---|---|
| 107 | current branch head is not integrated into the exact origin target (awaiting push) |
| 28 | worktree has local changes |
| 8 | canonical repository renamed `sneat-bots-current-main` → `sneat-bots` |
| 5 | merged pull request is newer than the cleanup safety window |
| 1 | task is locked by an active or interrupted operation |
| 1 | remote branch advanced after the merged pull request |

An operator needs those six lines first and the individual pull-request URLs on
demand — not 107,690 bytes in arrival order. See `#req:grouped-end-of-run-summary`.

`wb clean`, shipped the same evening in pull request #114 at
`9d54694`, fixed the *silence* and left the *secrecy* untouched. Measured on
the live fleet at repository 170 of 394 it had emitted 172 lines, all 172 of
them `[170/394] scanning owner/repo` heartbeats and **none** of them a result —
while a scoped `wb clean --filter dal-go --scope all` over one of the
repositories already passed found 41 eligible branches that the sweep was
holding in memory.

Those are two different defects, and the fact that a careful implementation
fixed one and missed the other is the reason this specification names them
separately. See `#req:progress-liveness` and `#req:incremental-findings`.

`wb worktree list --filter chessraiders` produced **58 rows on stdout and 254
lines on stderr**. 252 of those 254 lines were
`info: inventory classified WB internal secure_worktree_stage as quarantined`.
They named **251 distinct task directories, of which only 53 were chessraiders
tasks**: 200 belonged to entirely unrelated efforts in other repositories.
`--filter` scopes the result rows and does not scope the inventory pass at all
— `inspectLifecycleArtifact` in `internal/worktrees/lifecycle.go` appends every
artifact it meets with no `filterMatches` guard, and `cmd/wb/worktree.go`
prints every one. An agent cannot find the answer in that, so it writes its own
tool. Output discipline is a correctness property of this feature, not a polish
item.

The same run surfaced two worktrees — `engine-stack-regression` and
`review-task5` — reported only as `is not on a feature branch`. That string is
an inspection *error*, so those worktrees become diagnostics rather than
inventory rows: they are invisible to cleanup, and no remedy is named.

### Nothing makes deletion reversible

The safe fleet triage performed by hand on 2026-08-19 worked only because
patches and untracked-file archives — 21 MB across 15 canonical-clone patches
and 34 dirty worktrees — were captured first. Nothing in WB does that, and
safety a human has to remember is not safety.

## Interaction with Other Features

[Worktree Lifecycle](../worktree-lifecycle/README.md) owns worktree creation,
guarding, the Work Log claim, the per-task lock, coordinated-task
all-or-nothing semantics, and the terminal removal of a task's worktree with
its branch. It remains the only path that may retire a branch belonging to a WB
task.

[Branch Hygiene](../branch-hygiene/README.md) owns `wb branch list` and
`wb clean`, the branch evidence taxonomy, and the report-only
permanence of the `absorbed` class. A separate lane is implementing it at the
time of writing; **this feature must not modify it** and takes its taxonomy and
its refusals as given.

Cleanup Orchestration is a **parent of four children and a sibling of those
two**. It adds no eligibility rule of its own and MUST NOT weaken either
sibling's refusals; see `#req:no-independent-eligibility`.

### Why one parent with children rather than five siblings

The five commands share one output contract, one unit-partitioning rule, one
concurrency model, and one preservation gate; specifying those five times
guarantees they drift. They do **not** share an evidence model — `wb unpushed`
classifies reachability, `wb audit` classifies disposition, `wb recover`
classifies fate — so folding them into one document would produce exactly the
unreviewable single command that
[branch-hygiene](../branch-hygiene/README.md) refused to create when it
declined to become a mode of `wb worktree retire`. Parent holds the contract,
child holds the evidence: each document stays reviewable and each rule is
stated once.

## Behavior

### Naming decision (founder, 2026-10-29)

"Having both clean and cleanup on same level would be confusing. Don't worry
about legacy - come up with best naming." The resulting surface, approved the
same day, has no legacy aliases:

| Verb | Role |
|---|---|
| `wb clean` | the one fleet verb: dry-run report by default, `--apply` retires; worktrees **and** branches without a worktree; `--filter`/`--org` like every fleet verb |
| `wb worktree retire <task\|branch>` | the per-item transaction: the guarded, receipted removal `wb clean` delegates to, with `--remote`, `--absorbed-by`, `--superseded-by`, `--allow-residue`; `--preserve branch\|tag` retires work that never landed |
| `wb branch list` | pure, read-only branch inventory |
| `wb worktree end`, `wb worktree abort`, `wb land` | unchanged |

`wb clean` absorbs and removes, with no hidden alias, the former
`wb worktree gc` (its classifier and apply), `wb worktree orphans` (its
unmanaged-worktree triage), `wb worktree cleanup --all-merged` (its fleet
sweep) and `wb branch cleanup` (its bare-branch retirement). The former
`wb worktree cleanup <task>` became `wb worktree retire <task>`, merged with
the earlier preservation-only `wb worktree retire`, which is now its
`--preserve` mode. The separate `cleanup` verb with `--stages` proposed below in
`#req:top-level-cleanup-verb` is superseded by this naming: its staged
orchestration remains a design for `wb clean`, not a second verb.

The 2026-10-29 datatug audit (244 worktrees, about 110 branches without a
worktree, wb 0.202.0) is the evidence for the requirements in the next
section: a glob filter that silently matched nothing, a 10-minute serial
apply, `orphans` refusing `--filter`, bare squash-merged branches no verb would
retire, a task name that differed from its branch, two verbs disagreeing about
one head, and a canonical sync blocked by a file the landing itself ignores.

### `wb clean` (implemented)

#### REQ: clean-is-the-one-fleet-verb

WB MUST expose `wb clean` as a root command. A dry run MUST change nothing; only
`--apply` retires. One pass MUST report three sections: WB checkouts (classified
by the landing classifier and retired through the `wb worktree retire`
transaction), branches with no worktree (classified by Branch Hygiene with
landing receipts always on, retired by its compare-and-delete), and linked
worktrees WB does not manage (reported as `unmanaged`, never removed). A branch a
checkout holds and a protected branch MUST NOT be repeated as branch rows. The
exit code MUST be `1` when anything was kept, `0` otherwise, and `2` on a usage
error. Under `--apply`, an eligible item that failed to retire, and a repository
whose branch sweep failed, MUST count as kept.

#### REQ: clean-selectors-narrow-plan-and-apply

`wb clean` MUST accept root `--filter` and repeatable root `--org`, and
`--repo <owner/name>`, `--branch <name>`, repeatable `--task`, `--scope
local|remote|all`, `--older-than`, `--only <class>|landed`, `--format
text|json`, `--apply`, `--parallel`, `--projects-root`, `--allow-residue` and
`--superseded-by`. Every selector MUST be applied through the same predicate in
a dry run and under `--apply`, before classification, so an item outside the
selection can neither appear in the report nor be retired. `--scope local`
covers checkouts and local branches, `remote` covers remote branches only, and
`all` covers both and retires a checkout's unchanged origin branch with it.
An explicit `--only` class selector excludes metadata-only empty task shells:
these have no landing class, so their separate logical-member inventory and
retirement MUST NOT run. Unfiltered cleanup retains its existing shell sweep.

#### REQ: unmatched-selection-is-a-finding

When the selectors match no local repository, `wb clean` MUST exit `1` with
`0 repositories matched <selectors>` naming each selector, never an empty
successful report.

#### REQ: filter-is-a-substring-or-a-glob

Every fleet `--filter` MUST select an owner/name that contains the value as a
case-insensitive substring, or, when the value carries a glob metacharacter
(`*`, `?`, `[`), that matches it as a glob against the slug, the
host-qualified slug, or the trailing segments of a checkout path. A malformed
glob MUST be a usage error for `wb clean`.

#### REQ: exact-head-squash-receipt

A branch whose tip is exactly the head of a merged pull request into the
target, whose landing commit is contained in the fetched target and carries the
branch's work in full, MUST be `receipted` and retirable even when the target
has since changed the same files, unless the target reverted the landing: a
later commit names it in Git's revert message, or every path the landing changed
is back to its pre-landing content, or a later commit carries GitHub's
`Reverts <owner/repo>#<n>` line for that pull request. A revert later edited
again is indistinguishable from an edit; the landing commit keeps its content.
The apply-time recheck MUST re-prove the
exact head, the content, and the absence of a revert against a fresh fetch.
Absorbed by patch-id or tree alone MUST NOT qualify, a branch that is the head of
an open pull request MUST NOT be retired, and nothing unpushed is ever retired.

#### REQ: one-landing-classifier

Every WB-managed checkout MUST be classified only by the landing classifier, in
every verb that reports it, so two verbs cannot disagree about one head.
Discovery through Git's worktree registry MAY name only the linked worktrees
that classifier did not see, as `unmanaged`.

#### REQ: retire-resolves-a-branch-name

`wb worktree retire <name>` MUST, when `<name>` is not a task, retire the task
whose checkout has `<name>` as its branch and say so on stderr; refuse with
every candidate task named when more than one does; and, when no checkout holds
it, retire it as a bare branch ref on `wb clean`'s branch evidence (`--repo`
narrows it, `--remote` includes origin). Retiring a bare branch with `--apply`
MUST require `--repo`, so one name never retires branches across the fleet.

#### REQ: apply-is-parallel-per-repository-and-task

`wb clean --apply` MUST retire up to `--parallel` checkouts at once and MUST
never run two retirements in one canonical clone, or for one task, at the same
time; the keys MUST be taken in one global order so two workers cannot deadlock.
Bare-branch retirement MUST run per repository, up to `--parallel` repositories
at once. Each inventory walk MUST fetch a repository's target once however many
tasks it holds; the apply-time transaction still re-fetches before removing.

### Command surface

#### REQ: top-level-cleanup-verb

*Superseded naming:* this requirement predates the 2026-10-29 naming decision
above, which named its verb `wb clean` (it was proposed as a separate
`cleanup` verb). Its staged flags below (`--stages`, `--fetch-parallel`,
`--api-parallel`, `--api-reserve`, `--timeout`, `--preserve-dir`,
`--fail-on`) remain a design for `wb clean`, not yet implemented. The paragraph
that kept the scoped commands unchanged no longer holds: they were absorbed.

WB MUST expose `wb clean` as a top-level command, not as `wb git cleanup`,
and not as a subcommand of `wb worktree` or `wb branch`. Nearly everything WB
does is Git at some level — `sync`, `status`, `deps`, `migrate` — so a `git`
group would describe the substrate rather than select a subset, and a third
`cleanup` leaf alongside `wb worktree retire` and `wb clean` would
make the discovery failure in the Problem section worse rather than better.

(Superseded: the scoped worktree and branch sweeps were absorbed into
`wb clean`, and `wb worktree retire` is the per-item transaction.)

Flags, all of which MUST be accepted exactly as named:

| Flag | Type | Default | Meaning |
|---|---|---|---|
| `--stages` | string list | `worktree,local-branch,remote-branch` | which deletion stages may run |
| `--base` | string | `main` | exact origin target that must contain the work |
| `--apply` | bool | `false` | perform deletions; without it the run is a plan |
| `--older-than` | duration | `24h` | minimum age of landing evidence; `0` disables |
| `--parallel` | int | `4` | maximum cleanup units in flight; `<1` is a usage error |
| `--fetch-parallel` | int | `8` | maximum canonical clones fetched concurrently |
| `--api-parallel` | int | `4` | maximum concurrent hosted API requests |
| `--api-reserve` | int | `1000` | hosted core-quota floor below which the run refuses to start |
| `--timeout` | duration | `5m` | deadline for one unit; `0` is a usage error |
| `--preserve-dir` | string | `<wb-home>/preserved/<run-id>` | where preservation artifacts are written |
| `--report-dir` | string | `<wb-home>/reports/cleanup/<run-id>` | where the audit report is written |
| `--format` | string | `text` | `text`, `json`, or `ndjson` on stdout |
| `--verbose` | bool | `false` | emit per-artifact informational lines on stderr |
| `--fail-on` | string | `none` | `none` or `refusals`; selects the exit-code contract |

`wb clean` MUST accept the root `--filter`, `--projects-root`, and
`--non-interactive` flags, and MUST be registered for `filter` and
`projects-root` in `persistentFlagSupport` in `cmd/wb/main.go` and in
`docs/cli-flag-matrix.md`.

`--stages` MUST be named `--stages` and MUST NOT be spelled `--scope`.
`wb clean --scope` already means `local|remote|all`; reusing that
spelling for a different value set on a safety-critical sibling is where a
mistyped sweep becomes a deletion.

`wb clean` MUST NOT define a bare `--remote` boolean. Remote deletion is
selected only by including `remote-branch` in `--stages`, so the selection is
visible in the invocation rather than implied by a second flag.

#### REQ: dry-run-default

`wb clean` MUST be a plan unless `--apply` is explicit. A plan MUST NOT
delete a ref, remove a worktree, mutate a pull request, create a report
directory, or write a preservation artifact. It MUST perform every read-only
step of the run, including the stacked-pull-request enumeration required by
`cleanup-preconditions#req:preflight-runs-in-dry-run`, so the plan states
exactly what `--apply` would do.

#### REQ: no-independent-eligibility

`wb clean` MUST NOT contain its own eligibility, containment, protection, or
age logic. Every worktree decision MUST be produced by the same engine that
backs `wb worktree retire`, and every branch decision by the same engine that
backs `wb clean`, called as libraries rather than reimplemented or
shelled out to.

Consequently `wb clean` MUST NOT be able to delete anything a scoped command
would refuse, in any flag combination. In particular it MUST NOT delete an
`absorbed` branch, MUST NOT remove a worktree with uncommitted changes, MUST
NOT delete a branch whose content is not provably contained in the freshly
fetched exact target, and MUST NOT delete a remote branch without pull-request
evidence. A divergence between `wb clean` and a scoped command on the same
fixture is a defect, not a configuration.

#### REQ: fetch-before-every-decision

Every decision MUST be computed against the exact commit SHA obtained by
fetching `refs/heads/<base>` from `origin` during the current run, exactly as
[branch-hygiene#req:fresh-exact-target](../branch-hygiene/README.md) and
[worktree-lifecycle#req:exact-remote-target-evidence](../worktree-lifecycle/README.md)
require. A stale remote-tracking ref MUST NOT be used. A repository whose
target cannot be fetched MUST refuse its own destructive stages and MUST NOT
block any other unit.

This is the opposite default from `unpushed-work#req:no-fetch-by-default`, and
deliberately so: for a read-only risk report a stale ref over-reports risk and
is fail-safe, while for a deletion a stale ref under-reports risk and is
fail-dangerous.

### Units, ordering, and concurrency

#### REQ: cleanup-unit-partitioning

WB MUST partition the selected work into **cleanup units** before any
inspection, and MUST guarantee that no two units share a canonical clone.

A unit is a connected component of the bipartite graph whose vertices are WB
tasks and canonical clones, with an edge from a task to every canonical clone
in which it holds a linked worktree. A canonical clone touched by no task forms
a unit of its own. Selecting the connected component — rather than "one task"
or "one repository" — is what makes both of the following true at once:

1. **Coordinated-task safety survives.** Every repository of a coordinated task
   lands in the same unit, so
   [worktree-lifecycle#req:coordinated-task-safety](../worktree-lifecycle/README.md)
   still sees them together and can mark them all ineligible together.
2. **One canonical clone has exactly one writer.** Two workers running
   `git fetch`, `git update-ref`, and `git worktree remove` against the same
   clone race on Git's own ref and index locks.

The partition MUST be computed deterministically and MUST be reported in the
plan, so a stranger can tell why two apparently unrelated repositories were
processed together.

#### REQ: parallel-across-units

Units MUST be processed concurrently by a bounded worker pool of size
`--parallel` (default `4`). A unit that fails for any reason MUST NOT abort the
run, MUST NOT abort another unit, and MUST be reported with its failure as its
own outcome.

Hosted pull-request evidence MUST additionally be bounded independently of
`--parallel` and MUST back off on a rate-limit or secondary-rate-limit
response. A repository whose pull-request evidence is refused by rate limiting
MUST fail its remote stage closed, exactly as
[branch-hygiene#req:remote-apply-fails-closed-without-pull-request-evidence](../branch-hygiene/README.md)
requires, and MUST NOT proceed without evidence.

The `--format json` envelope and the end-of-run grouped summary MUST be
emitted in a deterministic order — repository, then branch — regardless of
completion order, so two runs over unchanged state produce byte-identical
`--format json` stdout.

That determinism guarantee applies to those two views only. The incremental
finding stream of `#req:incremental-findings` is deliberately in clone
completion order and is not stable between runs; re-buffering it to restore
alphabetical order would reintroduce the very defect that requirement exists to
remove.

#### REQ: concurrency-lives-in-the-shared-inspection-path

The concurrency this feature depends on MUST be implemented in the shared
inspection layer in `internal/worktrees`, not in the `wb clean` command. A
parallel orchestrator layered over a serial inspection engine interleaves two
slow serial sweeps and buys nothing.

The layer beneath is serial today, verified on 2026-08-19: the non-test sources
of `internal/worktrees` contain no `errgroup`, no `sync.WaitGroup`, and no
`go func(`. The inventory walk in `internal/worktrees/lifecycle.go` is a plain
nested loop over task directories and the repositories inside them, calling
`inspectLifecycleWorktree` and blocking on each. Each such inspection performs
real network work — a `git fetch --no-tags origin refs/heads/<base>` and, with
`--github`, a hosted pull-request query for the landing receipt. Over the
founder's worktree population that exceeded a 120-second foreground timeout.
`wb branch list` has the same shape and meets the same wall.

Implementing it there means `wb worktree retire`, `wb worktree list`, and
`wb branch list` inherit the improvement rather than each growing its own.

**Inspection parallelises. Mutation does not.** These are separate phases with
separate rules:

| Phase | Concurrency | Rule |
|---|---|---|
| Inspection — fetch, resolve, classify, query pull requests | bounded pool | parallel across canonical clones; never two workers in one clone |
| Mutation — preserve, retarget, remove worktree, delete refs | none | strictly serial and ordered, exactly as `#req:serial-within-a-unit` states |

No worker pool MUST be introduced anywhere in a mutation path. The
happens-before ordering that makes `--apply` safe — durable Work Log
archive/outbox evidence written before any local or remote deletion, per
[worktree-lifecycle#req:recheck-and-compare-delete](../worktree-lifecycle/README.md)
— is a property of that serial ordering, and concurrency would destroy it while
appearing to work.

The unit of inspection parallelism MUST be the **canonical clone**, not the
worktree. Two worktrees backed by the same clone share one object store and one
set of ref locks; fetching into it concurrently races Git's own locking and can
corrupt or lose a ref. This is the same disjointness `#req:cleanup-unit-partitioning`
guarantees for units, applied to the inspection phase.

#### REQ: two-independent-concurrency-bounds

Fetching and hosted queries throttle different resources and MUST be bounded by
**two separate semaphores that never share a counter**:

| Bound | Flag | Default | Keyed on | Constrains |
|---|---|---|---|---|
| Fetch pool | `--fetch-parallel` | `8` | canonical clone | network and disk |
| Hosted API pool | `--api-parallel` | `4` | the shared hosted token | the hosted request budget |

Both MUST be configurable flags with these defaults, so a slower link or a
tighter token can be dialled down without a rebuild. Neither MUST be derived
from `--parallel`, which bounds cleanup units.

The measurements that produced these defaults, taken on 2026-08-19: the
machine has 18 CPUs and 38.7 GB of RAM and is not the binding constraint,
because `git fetch` is network- and disk-bound rather than CPU-bound; and the
fetch unit is the canonical clone, not the worktree, where the observed
deduplication is roughly four worktrees per distinct clone. Sizing one shared
pool for the hosted budget would needlessly serialise fetches; sizing it for
fetches would hammer the API.

The fetch pool MUST be keyed on the canonical clone so the same `.git` is never
fetched concurrently, as `#req:concurrency-lives-in-the-shared-inspection-path`
requires.

#### REQ: hosted-budget-preflight

Concurrency limits the request **rate**; it does not limit the **total**. The
hosted quota is shared, and that is the non-obvious hazard: the same token
serves every concurrent agent lane, every `gh` call in
`internal/orchestrate/ciwait.go`, and this sweep. A bounded sweep can still
starve the agent fleet mid-flight, or be starved by it.

Measured on 2026-08-19: the REST core quota is 5,000 per hour, of which roughly
1,000 had already been consumed within the hour by the concurrent agent lanes
sharing the token — 3,973 remained with 44 minutes left in the window. WB's
own per-candidate cost is confirmed in code: `githubPullRequests` in
`internal/worktrees/lifecycle.go` runs `gh api --paginate
repos/{repo}/commits/{head}/pulls` for every candidate, and a second call to
`repos/{slug}/pulls/{number}` runs whenever a pull request is found. That is
one to two-plus requests per candidate before pagination, so a single
several-hundred-candidate sweep costs on the order of 6–11% of the hourly
budget.

Therefore, before starting any run that will query the host, WB MUST:

1. read the current remaining core quota and its reset time;
2. estimate the run's cost as at least two requests per selected candidate;
3. refuse to start if the estimate would take the remaining quota below a
   reserve floor (`--api-reserve`, default `1000`), and instead print the
   remaining quota, the estimate, the reserve floor, and the reset time, and
   name the degraded no-hosted-evidence mode as the alternative.

Refusing up front is required rather than proceeding: a sweep that exhausts the
budget half way through leaves an arbitrary subset of candidates classified and
the rest `unreadable`, while also breaking every other lane on the token. A
clear refusal naming the reset time is a better outcome than a half-complete
sweep.

#### REQ: secondary-rate-limits-fail-to-unreadable

Secondary rate limits, not the hourly quota, are the failure mode a bounded
sweep actually meets: GitHub answers a burst of concurrent requests with `403`
or `429` and a `Retry-After` header well before 5,000 requests are spent.

WB MUST honour `Retry-After`, MUST back off exponentially on repeated
throttling rather than retrying immediately, and MUST surface throttling in the
streamed progress so an operator can see it happening rather than infer it from
slowness.

The shared GitHub read policy also retries `502`, `503`, `504`, and recognized
temporary network failures. It MUST NOT retry authentication, authorization,
ordinary forbidden, policy, identity-drift, or semantic failures. Every retry
stays inside the caller's total timeout and reports attempt/max, cause, and
delay. Mutations use receipt-specific recovery instead of blind replay after an
ambiguous response.

A candidate whose hosted evidence was not obtained — rate-limited, timed out,
unauthenticated, or abandoned after retries — MUST surface as `unreadable`. It
MUST NEVER surface as `eligible`, and it MUST NEVER be silently omitted from
the report.

The specific defect to prevent is a throttled query degrading into "no merged
pull request found", which is indistinguishable from a real negative answer: it
would turn a transient throttling event into a wrong disposition, and in the
worst direction a deletion.

#### REQ: partial-failure-is-per-candidate

A repository or candidate that fails to fetch, resolve, or classify MUST
degrade to a diagnostic for itself alone, exactly as the serial path does
today. It MUST NOT abort the sweep, MUST NOT abort its sibling repositories,
and MUST NOT change any other candidate's disposition. Introducing concurrency
MUST NOT weaken this: a worker that panics or times out MUST be contained to
its own clone and reported.

#### REQ: serial-within-a-unit

Inside one unit every operation MUST be serial, and the three deletion stages
MUST run in exactly this order:

1. **`worktree`** — remove the linked worktree.
2. **`local-branch`** — delete the local ref with compare-and-delete against
   the exact planned SHA.
3. **`remote-branch`** — delete the remote ref with force-with-lease against
   the observed SHA.

The order is a correctness requirement, not a preference:

- A branch checked out in a linked worktree cannot be safely deleted.
  `git branch -d` refuses; `git update-ref -d` succeeds and leaves that
  worktree with a dangling `HEAD`. The worktree stage must therefore complete
  first.
- The remote stage closes any open pull request based on the branch, so it MUST
  run after the stacked-pull-request pre-flight has retargeted and *verified*
  every dependent pull request
  (`cleanup-preconditions#req:stacked-pr-preflight`).
- The local stage precedes the remote stage because it is the cheaper and
  wholly local one: a failure there aborts the unit before the irreversible
  hosted mutation. The reverse order buys nothing and risks a hosted deletion
  followed by a local failure.

A stage refused for one branch MUST refuse only that branch's later stages and
MUST NOT stop the unit's other branches. A stage excluded by `--stages` MUST
still report every branch that a later included stage must therefore skip, with
the reason naming the excluded stage — excluding `worktree`, for example, makes
every branch checked out in a worktree ineligible for `local-branch`, and that
MUST be stated rather than silently produce a smaller result.

#### REQ: bounded-per-unit-time

Every unit MUST run under a deadline, `--timeout`, default five minutes. A unit
that reaches its deadline MUST be abandoned with the outcome `timeout`, MUST
have performed no partial destructive stage — a stage is abandoned only at a
boundary between stages, never mid-operation — and MUST NOT stop the run. The
run MUST always terminate.

No WB command in this feature may be capable of the behaviour measured on
2026-08-19, where a dry run consumed over nine minutes at under 1% CPU with no
output and no completion. A deadline is what converts that from an unbounded
hang into a reported refusal an operator can act on.

Every hosted request MUST additionally carry its own shorter deadline, so a
single unresponsive API call cannot consume the whole unit budget.

#### REQ: reconcile-git-and-wb-worktree-views

Two independent records describe linked worktrees, and on 2026-08-19 they
disagreed: Git's own `.git/worktrees` bookkeeping inside the 401 canonical
clones registered 401 linked worktrees still pointing into the legacy
`<projects-root>/.wb/worktrees` hierarchy, whose 512 directories had not been
touched since 2026-08-12, while WB's authoritative write home `~/.wb/worktrees`
held 751 task directories.

Neither record alone is sufficient. Git's registration set is the authority on
what Git will refuse to operate on and on what leaves a dangling registration
when removed; WB's inventory is the authority on task identity and Work Log
claims.

Therefore:

1. `wb clean` and `wb audit` MUST enumerate the **union** of both records,
   across every hierarchy the layout resolver recognises
   ([worktree-lifecycle#req:migration-layout-compatibility](../worktree-lifecycle/README.md)).
2. Every worktree row MUST carry a `known_by` field drawn from the closed set
   `both`, `git-only` (Git holds a registration WB's inventory does not know,
   including registrations whose directory is gone), `wb-only` (a directory in
   the WB home with no Git registration).
3. `wb clean` MUST decide whether a branch is checked out from Git's
   registration set, never from WB's inventory alone. A `git-only` registration
   MUST make its branch `in-use` and therefore undeletable, and MUST carry the
   remedy that clears the registration.
4. A `git-only` or `wb-only` row MUST be reported as a finding, never silently
   reconciled, because a disagreement between the two records is exactly the
   state in which an unsupervised sweep does the wrong thing.

#### REQ: preconditions-gate-apply

Before the first destructive operation **in a unit**, `wb clean --apply` MUST
complete and verify that unit's preservation capture, and MUST complete the
stacked-pull-request pre-flight for every branch that unit will retire, exactly
as [Preservation and Pre-Flight](cleanup-preconditions/README.md) specifies. A
failed or unverifiable precondition MUST refuse that unit's destructive stages
and MUST NOT be overridable by any flag.

Before the run performs anything destructive anywhere, it MUST print the
preservation root to stderr, so an interrupted run still tells its operator
where the recoverable copy is.

### Output contract

This section is normative for `wb clean`, `wb unpushed`, `wb audit`, and
`wb recover` alike. Each child feature adds its own row schema; none restates
these rules.

#### REQ: stdout-is-the-report-only

stdout MUST carry the report and nothing else. Progress, warnings, and
informational classification MUST go to stderr. `--format json` stdout MUST
parse as a single JSON document; `--format ndjson` stdout MUST parse as one
JSON object per line; neither MUST ever contain a progress or warning line.

`--format json` MUST emit a versioned envelope carrying at least
`schema_version`, `run_id`, `command`, `started_at`, `finished_at`, `selection`
(the resolved filter, projects root, stages, and base), `units`, `results`,
`diagnostics`, `summary`, and — for an `--apply` run — `preservation_root` and
`report_path`.

`--format ndjson` MUST stream one object per line, flushed as each is produced,
with a `type` field drawn from the closed set `run_started`, `unit_started`,
`decision`, `stage_applied`, `unit_finished`, `run_summary`. The union of the
streamed records MUST carry the same information as the `json` envelope, so an
agent that needs incremental output is not forced to trade fields for it.

#### REQ: filter-scopes-work-not-output

`--filter` MUST scope the work performed, not merely the rows printed. A
repository, task, worktree, or internal artifact excluded by `--filter` MUST
NOT be inspected, MUST NOT cause a Git subprocess to start, and MUST NOT emit
any row, diagnostic, warning, or informational line on any stream.

This is currently violated: `inspectLifecycleArtifact` in
`internal/worktrees/lifecycle.go` appends every WB-internal artifact it meets
with no `filterMatches` guard, and both `wb worktree list` and
`wb worktree summary` in `cmd/wb/worktree.go` print all of them. No command in
this feature MUST reproduce that, and the shared inventory path MUST be fixed
rather than worked around, so `wb worktree list` inherits the fix.

#### REQ: bounded-default-stderr

By default a run's stderr MUST consist only of:

- one run-start line naming the selection and the unit count;
- one progress line per unit, carrying the unit identity and a running `[n/N]`
  count, flushed as the event happens rather than buffered to the end;
- on a terminal or under `--verbose`, at most two liveness lines per
  candidate (one when its finish follows its start with nothing between),
  as `#req:progress-liveness` requires; otherwise the coalesced heartbeat of
  `#req:progress-off-terminal`;
- under `--format json` only, each completed clone's findings as
  `#req:incremental-findings` requires, since stdout is a single document in
  that mode and cannot carry them;
- one warning line per genuine anomaly, each naming a remedy
  (`#req:every-warning-names-a-remedy`);
- **one aggregate line** summarising WB-internal artifact classification for
  the whole run — counts by kind and state, never one line per artifact;
- the grouped closing summary of `#req:grouped-end-of-run-summary`.

Per-artifact informational lines MUST be emitted only under `--verbose`, and
MUST always be present in the `--format json` envelope regardless of
`--verbose`, so suppressing the noise never loses the data.

Both the liveness line and the finding line are bounded by the size of the
report itself, not by the number of internal artifacts, so they are signal
rather than the noise `#req:filter-scopes-work-not-output` removes. The
254-line-for-58-rows failure was 252 lines of internal classification, not
decisions.

Silence and noise are separate defects with separate cures, and this
requirement is the noise ceiling only. The two silence defects — liveness and
incrementality — are the next section.

### Progress reporting and incrementality

The founder's ruling on 2026-08-19 was direct: **"Yes, we need cli to report
progress/status."** This is therefore a first-class part of the feature, not a
presentation detail attached to the output contract. It binds `wb clean`,
`wb audit`, `wb unpushed`, and `wb recover`, and — because
`#req:concurrency-lives-in-the-shared-inspection-path` puts the sweep engine in
`internal/worktrees` — it binds every command that shares that engine.

**There are two separate defects here, and they must be specified separately,
because a design can fix one and miss the other. That is exactly what
happened.**

| Defect | Question it answers | `wb worktree retire` | `wb clean` |
|---|---|---|---|
| **Liveness** | Is the command alive, and how far along is it? | **not solved** — zero bytes for 14 minutes | **solved** — `[N/total]` counter |
| **Incrementality** | What has it found *so far*? | **not solved** | **not solved** |

`wb branch list` and `wb clean` shipped in pull request #114, merged
at `9d54694`, and they solved liveness properly. Measured on the live fleet at
repository 170 of 394:

| Observation | Measured |
|---|---|
| Total lines emitted | **172** |
| Scanning heartbeats (`[170/394] scanning owner/repo`) | **172** |
| Result lines | **0** |

Zero result lines after 170 repositories — and not because nothing had been
found. A scoped `wb clean --filter dal-go --scope all` run over one of
the repositories already passed found **41 eligible branches**. Every finding
was accumulating in memory, held until the run ended, exactly as
`wb worktree retire` holds its 107,690 bytes.

**Incrementality is the more valuable of the two for a ten-to-twenty-minute
fleet command.** It is what lets an operator act on partial results, spot a
misclassification in the first repositories instead of the last, and abort
before wasting the remaining ten minutes. A heartbeat only ever tells the
operator to keep waiting.

Because both commands share the `internal/worktrees` engine, one fix in that
layer serves both. Neither may grow its own.

#### REQ: progress-liveness

Every sweep MUST emit a liveness event to stderr as each candidate resolves,
flushed at that moment, and MUST NOT buffer liveness output until the run
completes. When stderr is not a terminal and `--verbose` is not given, the
events are coalesced as `#req:progress-off-terminal` specifies. The measured failure this replaces is a fourteen-minute
`wb clean` run that emitted 107,690 bytes, all of them
at the end, with zero bytes at the four-, eight-, nine- and ten-minute marks.

Each event MUST name the candidate being inspected. Liveness alone does not
satisfy this feature: an event stream that says only what is being scanned, and
never what was found, is the `wb clean` behaviour measured above and
is addressed by `#req:incremental-findings`.

#### REQ: progress-carries-a-denominator

Every liveness event MUST carry a running count against a known total —
`[170/394] scanning sneat-dev/wb` — so an operator can estimate the remaining
time rather than guess at it.

The denominator MUST be established up front by enumerating the selected task
directories and canonical clones **before** any network work begins. It is
knowable without a fetch or a hosted call, so there is no excuse for an
unbounded `scanning…`.

The final summary MUST close the same counters, so the last event and the
report agree.

Until the inventory walk is split into an enumeration phase and an
inspection phase, this requirement is deferred. The walk purges terminal
artifacts while it enumerates, so a separate counting pass would repeat
that side effect. Until then, events carry the number inspected and the
number found so far, and never present the latter as a total
(`#req:progress-off-terminal`).

#### REQ: progress-off-terminal

Liveness MUST reach a caller that is not a terminal. Agents run `wb clean`
from a tool whose stderr is a pipe, and on 2026-11-27 an agent on a full VM
reported that "the dry run timed out": the run printed nothing, so it could
not be told apart from a hung one.

- On a terminal, or with `--verbose`, every candidate's start and finish are
  shown as `#req:progress-liveness` requires. When the finish directly
  follows its own start, they share one physical line; otherwise each gets
  its own line, naming its candidate. A duration is never printed on
  another candidate's line.
- `--quiet` suppresses all liveness in every mode, including with
  `--verbose`.
- Otherwise, liveness is coalesced into one
  heartbeat line on stderr every 10 seconds while the sweep runs. The
  interval comes from an injectable clock. Each heartbeat carries:
  - the number of candidates inspected;
  - the number found so far;
  - the elapsed time;
  - each in-flight candidate with the step it is in.

  For example:
  `wb clean: inspected 12, 40 found so far, 1m10s; in flight: task-x sneat-co/sneat-go (pull requests)`.
- The step is one of:
  - `git`: local integration checks;
  - `pull requests`: GitHub evidence;
  - `work log and size`: the post-walk phase;
  - `retire`: the apply phase.
- The first heartbeat states the interval: `(heartbeat every 10s)`.
- "Found so far" is not a total. Enumeration and inspection interleave per
  layout, and enumerating purges terminal artifacts, so a separate counting
  pass would repeat that side effect. The exact up-front denominator of
  `#req:progress-carries-a-denominator` needs the walk split into an
  enumeration phase and an inspection phase first. Until then, the heartbeat
  never presents the running count as the total.
- A sweep that finishes inside the first interval writes no heartbeat. One
  that wrote any heartbeat writes a final line with the closing counts.

A heartbeat does not stop a caller's absolute timeout. It lets the caller,
or a person, see that the sweep is working, so they can choose to wait or to
run it in the background.

#### REQ: incremental-findings

A run MUST NOT accumulate its findings in memory and emit them only when the
sweep ends. **Each canonical clone's findings MUST be flushed as soon as that
clone completes**, while the rest of the sweep continues.

The unit of flushing is the canonical clone, not the candidate and not the
whole run, because the clone is the unit of inspection concurrency
(`#req:concurrency-lives-in-the-shared-inspection-path`) and therefore the
smallest boundary at which a set of findings is complete and internally
consistent.

Where the findings go depends on the format, and no format may lose them:

- `--format text` — a completed clone's findings are written to **stdout** at
  the moment that clone completes.
- `--format ndjson` — one `decision` record per finding, flushed at that
  moment.
- `--format json` — stdout is necessarily a single document written at the end,
  so in this mode the same per-clone findings MUST be written to **stderr** as
  each clone completes. Choosing a machine format MUST NOT cost the operator
  incrementality.

**Findings therefore arrive in completion order, not alphabetical order.**
Under `#req:parallel-across-units` several clones are in flight at once and
finish in an order determined by their size and network latency. This is
stated, expected, and MUST NOT be worked around by re-buffering to restore
alphabetical order — re-buffering is the defect. The stable, ordered,
deterministic view is the end-of-run grouped summary
(`#req:grouped-end-of-run-summary`) and the `--format json` envelope, and
callers that need determinism MUST use those.

#### REQ: progress-adapts-to-the-stream-not-the-content

Liveness MUST go to stderr without exception, so `--format json` and
`--format ndjson` stdout stay parseable and a pipeline stays clean
(`#req:stdout-is-the-report-only`).

- When stderr is a terminal and `--non-interactive` is unset, an animated,
  in-place liveness display is permitted.
- When stderr is **not** a terminal, WB MUST NOT emit any ANSI control
  sequence, cursor movement, or carriage-return redraw. It MUST emit plain,
  newline-terminated lines instead. A CI log or a captured agent transcript
  full of escape codes is worse than no progress at all.
- Liveness MUST NOT be suppressed merely because stderr is not a terminal. An
  agent reads stderr, and silence is the failure being fixed. A non-terminal
  run MAY emit periodic plain lines rather than one line per candidate when the
  candidate rate is high, provided the interval is bounded and stated.
- An in-place animated display MUST NOT be used for findings. A finding that is
  overwritten by the next redraw has not been delivered; findings are
  append-only lines.

#### REQ: progress-surfaces-throttling-and-slow-candidates

When a hosted request backs off on `Retry-After`
(`#req:secondary-rate-limits-fail-to-unreadable`), the wait MUST appear in the
liveness stream while it is happening, naming the repository and the remaining
wait. When a candidate exceeds a threshold fraction of its deadline
(`#req:bounded-per-unit-time`), that MUST appear too.

Under the parallel design this stream is the operator's only window into rate
limiting. Without it, throttling is indistinguishable from a slow network,
which is indistinguishable from a hang.

#### REQ: grouped-end-of-run-summary

Every run MUST close with a summary that groups outcomes by disposition and,
for skips, by skip reason, with counts — the shape of the measured distribution
in the Problem section, where six grouped lines carry what 107,690 bytes of
arrival-ordered detail did not.

This summary is the **stable ordered view** of the run: it MUST be sorted
deterministically by repository and then by candidate identity, and two runs
over unchanged state MUST produce an identical summary regardless of the order
in which clones completed. It is the counterpart to the incremental stream,
which is deliberately in completion order.

The grouped summary MUST come first in the closing output; per-candidate detail
MUST remain available on demand, through `--verbose`, through `--format json`,
and in the durable report. A summary that omits a reason class entirely MUST
NOT exist: every candidate MUST be accounted for in exactly one group, and the
group counts MUST sum to the denominator.

#### REQ: progress-is-presentation-only

Liveness reporting MUST NOT change the exit code, the set of findings, the
durable audit report, or any decision. Turning liveness on or off MUST leave
`--format json` stdout byte-identical.

Incrementality changes **when** findings are emitted and in **what order** the
incremental stream carries them. It MUST NOT change which findings exist, the
grouped summary, the `--format json` envelope, the durable report, or the exit
code. A run that reaches a different conclusion when someone is watching cannot
be trusted by someone who is not.

#### REQ: every-warning-names-a-remedy

Every warning MUST name the exact command or decision that resolves it. A
warning that only states a condition reproduces the discoverability failure
this feature exists to remove.

In particular, a linked worktree that fails identity validation — today
reported only as `WB worktree <path> is not on a feature branch`, observed for
`engine-stack-regression` and `review-task5` — MUST additionally:

1. appear as a row in [`wb audit`](fleet-audit/README.md) with the
   `unclassified` disposition rather than being dropped from the inventory as
   an inspection error, so it is countable and visible;
2. carry a remedy naming `wb worktree rename`, `wb worktree abort`, or the
   explicit human decision required; and
3. block its own unit's destructive stages, because WB cannot reason about a
   checkout whose identity it could not establish.

#### REQ: never-report-a-summed-safe-count

No command in this feature MUST print, in any format, an aggregate that adds
the `contained` count to the `absorbed` count, or any single number described
as "safe to delete" that includes `absorbed`. `absorbed` MUST be rendered
distinctly from `contained` and MUST carry its report-only reason and its
remedy on every row.

This is the exact mistake made by hand on 2026-08-19, when 280 branches were
classified safe on `git cherry` patch-id evidence. Patch-id equality cannot
distinguish work that landed from work that landed and was then reverted: the
revert is a separate commit, every original patch still has an upstream
patch-id twin, and `git cherry` still emits zero `+` lines. A summed headline
number is how that mistake is made, so the summary must make it unavailable.

### Exit codes

#### REQ: documented-exit-codes

Every command in this feature MUST use WB's documented codes from
`cmd/wb/main.go`: `0` the command ran and found nothing needing attention, `1`
the command ran and reported findings or failures, `2` the invocation was
rejected before work started.

`wb clean` MUST exit `0` when the run completed and every selected unit
reached a terminal decision, including a plan in which everything was refused —
a refusal is a correct answer, not a failure. `--fail-on refusals` MUST make
any refusal exit `1`, so a merger lane can gate on it. A unit that failed to
reach a decision MUST exit `1` regardless of `--fail-on`.

### Discovery

#### REQ: dedicated-cleanup-skill

This feature is not complete until an agent asked to "clean up" finds it:

- `ai/skills/wb-cleanup/SKILL.md` and `ai/skills/wb-cleanup/agents/openai.yaml`
  MUST exist.
- `ai/skills/commands.json` MUST route `cleanup`, `audit`, `unpushed`, and
  `recover` to `wb-cleanup`.
- `ai/capabilities.json` MUST carry `wb.audit`, `wb.cleanup`, `wb.recover`, and
  `wb.unpushed` rows whose runtime flags match non-inherited public help
  exactly, with help anchors, skill evidence, and test evidence.
- The `wb-worktrees` and `wb-branches` skills MUST gain a reciprocal pointer to
  `wb-cleanup` for the whole-lifecycle case.

The skill MUST NOT be added before the commands exist: a skill advertising an
absent surface outranks the working triggers and sends an agent to a command
that fails, which is worse than the gap it closes.

The trigger text is normative and MUST be used verbatim, because it is the only
text an agent reads before deciding whether to load the skill:

```yaml
---
name: wb-cleanup
description: Use WB to clean up after finished work in one repository or across the whole fleet — retiring worktrees, local branches and remote branches in one ordered pass (wb clean), auditing what is left (wb audit), finding work that exists only on this machine (wb unpushed), and investigating pull requests orphaned by a deleted base branch (wb recover). Use when asked to clean up, tidy up, retire finished work, find unpushed or at-risk work, or check what a disk failure would destroy. Never hand-roll a raw git sweep over branches and worktrees — it has no preservation, no audit trail, no stacked-pull-request retargeting, and cannot tell work that landed from work that landed and was then reverted.
---
```

### Non-goals

#### REQ: bounded-scope

This feature MUST NOT change `wb worktree retire` or `wb clean`
eligibility; MUST NOT create, rename, or restore branches; MUST NOT merge pull
requests; MUST NOT delete a preservation artifact; MUST NOT introduce any flag
that disables preservation or that makes `absorbed` deletable; and MUST NOT act
at all without `--apply`.

## Acceptance Criteria

### AC: orchestrator-sequences-three-stages-in-order

**Requirements:** cleanup-orchestration#req:top-level-cleanup-verb, cleanup-orchestration#req:dry-run-default, cleanup-orchestration#req:serial-within-a-unit, cleanup-orchestration#req:fetch-before-every-decision

Given a fixture repository with a real bare remote holding `main`, a linked
worktree on a branch whose head is an ancestor of `origin/main`, that branch's
local ref, and its remote ref, when `wb clean` runs without `--apply`, then
nothing is removed, no report or preservation directory is created, and the
plan lists all three stages for that branch in the order worktree,
local-branch, remote-branch. When `wb clean --apply` then runs against a
recording Git wrapper, then the recorded operation order for that branch is
worktree removal, then `git update-ref -d` against the exact planned SHA, then
`git push --force-with-lease` against the observed remote SHA; the target SHA
used for every decision equals the SHA fetched during that run and not a
pre-seeded stale remote-tracking ref; and `wb clean --stages
local-branch,remote-branch --apply` on the same fixture deletes nothing and
reports the branch ineligible with a reason naming the excluded `worktree`
stage.

### AC: units-are-parallel-and-never-share-a-clone

**Requirements:** cleanup-orchestration#req:cleanup-unit-partitioning, cleanup-orchestration#req:parallel-across-units

Given a fixture fleet of eight canonical clones in which two clones are joined
by one coordinated WB task and one of those clones additionally holds bare
branches with no task, when `wb clean --parallel 4` runs, then the reported
partition places both coordinated clones in one unit together with those bare
branches; no two units name the same canonical clone; a probe recording the
unit identity active against each clone shows at most one at any instant; at
most four units are in flight at any instant; a unit made to fail leaves every
other unit's decisions unchanged and the run still processes them all; and two
consecutive runs over unchanged state produce byte-identical `--format json`
stdout despite differing completion order.

### AC: inspection-is-parallel-and-mutation-is-not

**Requirements:** cleanup-orchestration#req:concurrency-lives-in-the-shared-inspection-path, cleanup-orchestration#req:two-independent-concurrency-bounds, cleanup-orchestration#req:secondary-rate-limits-fail-to-unreadable, cleanup-orchestration#req:partial-failure-is-per-candidate

Given a fixture fleet of twelve canonical clones, several of them backing more
than one linked worktree, and a Git wrapper and hosted double that both record
the clone and timestamp of every call, when `wb clean --parallel 4` and
`wb worktree list --github` each run, then the recording shows fetches from
distinct clones overlapping in time — proving inspection is parallel and that
the parallelism is inherited from the shared layer rather than added in the
command — while no two fetches into the same clone ever overlap. When
`wb clean --apply` then runs, the recording shows every preservation write,
Work Log archive write, worktree removal, and ref deletion strictly serialized,
with each unit's Work Log archive write ordered before that unit's first
deletion, and no two mutating operations overlapping anywhere in the run.

Given the same fixture with the hosted double returning `403` with a
`Retry-After` header for two candidates until it has been retried several
times, when the run completes, then those two candidates are reported
`unreadable`, neither is reported `eligible`, neither is omitted, neither is
reported as "no merged pull request found"; the double records a wait of at
least `Retry-After` and increasing delays across retries rather than immediate
ones; a throttling event appears in the streamed stderr progress while the run
is still going; and running with `--fetch-parallel 8 --api-parallel 2` shows
concurrent fetches reaching eight while concurrent hosted requests never exceed
two, proving the two bounds are independent counters and that neither is
derived from `--parallel`. Given one clone whose fetch fails and one worker
made to panic, then each is reported as a diagnostic against its own clone
only, every other clone reaches its normal disposition, and the process exits
having reported them all.

### AC: a-sweep-refuses-rather-than-exhausting-the-shared-quota

**Requirements:** cleanup-orchestration#req:hosted-budget-preflight

Given a hosted double reporting 3,973 remaining core requests with a reset 44
minutes away, and a selection of 269 candidates, when `wb clean` runs with
the default `--api-reserve 1000`, then WB reads the rate limit before issuing
any candidate query; with an estimate of at least two requests per candidate
the run proceeds, because the projected remainder stays above the floor. When
the double instead reports 1,200 remaining, then the run refuses before issuing
any candidate query, exits `2`, and prints the remaining quota, the estimate,
the reserve floor, the reset time, and the no-hosted-evidence mode as the
alternative; a request counter confirms no candidate query was made. When
`--api-reserve 0` is given, then the same run proceeds. The refusal path MUST
be asserted to happen before the first candidate query, not part way through.

### AC: orchestrator-cannot-outreach-the-scoped-commands

**Requirements:** cleanup-orchestration#req:no-independent-eligibility, cleanup-orchestration#req:bounded-scope

Given a fixture containing one branch of each disposition in the branch-hygiene
taxonomy — `contained`, `absorbed`, `unique`, `protected`, `in-use`,
`unreadable` — plus a worktree holding uncommitted changes and a remote branch
that is the head of an open pull request, when `wb clean --apply` runs once
for every combination of its flags, then the set of refs and worktrees deleted
is identical in every combination to the set deleted by `wb worktree retire
--apply --remote` plus `wb clean --scope all --apply` over the same
fixture; the `absorbed` branch is never deleted in any combination; the dirty
worktree is never removed; and the pull-request-backed remote branch is never
deleted.

### AC: a-run-always-terminates-and-sees-both-worktree-records

**Requirements:** cleanup-orchestration#req:bounded-per-unit-time, cleanup-orchestration#req:reconcile-git-and-wb-worktree-views

Given a fixture fleet containing a unit whose hosted evidence call never
returns, when `wb clean --timeout 2s --apply` runs, then that unit is
reported with the `timeout` outcome, no ref or worktree in it was deleted, no
stage was left half-applied, every other unit still reached a terminal
decision, and the process exited. Given a second fixture in which one canonical
clone holds a Git worktree registration pointing at a directory outside the WB
write home, one registration whose directory has been deleted, and one
directory inside the WB write home with no Git registration, when `wb clean`
and `wb audit` run, then all three appear as rows with `known_by` values
`git-only`, `git-only`, and `wb-only` respectively; the branch named by each
`git-only` registration is reported `in-use` and is not deleted under `--apply`
in any flag combination; and each row carries a remedy command.

### AC: apply-is-gated-on-verified-preconditions

**Requirements:** cleanup-orchestration#req:preconditions-gate-apply

Given a unit holding a dirty worktree, an unpushed stash, and a branch that is
the base of one open pull request, when `wb clean --apply` runs, then the
preservation root is printed to stderr before any destructive operation; the
unit's preservation artifacts exist and verify before its first destructive
operation; the dependent pull request is retargeted, and the retarget re-read
and confirmed, before the remote ref is deleted; and when preservation
verification is made to fail, or the retarget is made to fail, then that unit
performs no destructive operation at all, reports the refusal, and no flag
exists that permits the run to proceed.

### AC: output-is-usable-by-an-agent

**Requirements:** cleanup-orchestration#req:stdout-is-the-report-only, cleanup-orchestration#req:filter-scopes-work-not-output, cleanup-orchestration#req:bounded-default-stderr, cleanup-orchestration#req:every-warning-names-a-remedy, cleanup-orchestration#req:never-report-a-summed-safe-count, cleanup-orchestration#req:documented-exit-codes

Given a fixture fleet of twenty canonical clones of which three match
`--filter`, and in which the non-matching clones hold WB-internal
`.wb-retired-stage-*` artifacts and a worktree that fails identity validation,
when `wb clean --filter <substring> --format json` runs with stdout and
stderr captured separately, then stdout parses as one JSON document with no
progress or warning text in it; a Git-subprocess probe shows no process started
against any non-matching clone; stderr contains no line naming a non-matching
clone; stderr contains at most one progress line per selected unit plus the
fixed run-level lines, and exactly one aggregate line for WB-internal artifact
classification rather than one line per artifact, while the JSON envelope still
carries every individual artifact; the same run with `--verbose` emits the
per-artifact lines; at least one progress event appears on stderr before the
report is written; the identity-validation failure appears as an
`unclassified` row whose warning names a remedy command; no output field in any
format sums `contained` and `absorbed`; and the exit code is `0` for a
completed plan containing refusals and `1` for the same run with
`--fail-on refusals`. Repeating the run with `--format ndjson` yields one JSON
object per stdout line whose union carries the same fields as the envelope.

### AC: a-sweep-proves-it-is-alive

**Requirements:** cleanup-orchestration#req:progress-liveness, cleanup-orchestration#req:progress-carries-a-denominator, cleanup-orchestration#req:progress-adapts-to-the-stream-not-the-content, cleanup-orchestration#req:progress-surfaces-throttling-and-slow-candidates, cleanup-orchestration#req:progress-is-presentation-only, cleanup-orchestration#req:progress-off-terminal

Given a fixture fleet of 60 candidates in which each candidate's inspection is
made to take a measurable interval, when `wb clean --format json` runs with
stdout and stderr captured separately and timestamped, then the first stderr
liveness event is observed before 10% of the run's wall clock has elapsed;
events continue to arrive throughout rather than in one burst at the end; each
event names the candidate and carries the number inspected and found so far
(the up-front total of `#req:progress-carries-a-denominator` is deferred);
and the closing counters equal the report's own counts.

Given the same run with stderr attached to a pipe, then no ANSI control
sequence, cursor movement, or carriage-return redraw appears in the captured
stderr; liveness is still present as plain newline-terminated lines; and any
periodic-line interval used instead of per-candidate lines is stated in the
output. Given the same run with stderr attached to a pseudo-terminal and
`--non-interactive` unset, an in-place display is permitted; with
`--non-interactive` set, it is not; and in neither case is any **finding**
rendered into an in-place region that a later redraw overwrites.

The paragraphs above that require per-candidate events apply with stderr on
a pseudo-terminal or under `--verbose`. Given the same fleet run with stderr
attached to a pipe, an injected clock and neither `--verbose` nor `--quiet`,
then:

- a heartbeat is written at every 10-second tick of the injected clock;
- each heartbeat names the in-flight candidates with their step and never
  calls the running count a total;
- a final line closes the counts;
- a run of 3 candidates that finishes before the first tick writes no
  heartbeat at all.

Given two concurrent candidates where A starts, B starts, then A finishes
under `--verbose`, A's duration appears on a line naming A.

Given a hosted double that answers with `403` and `Retry-After` for two
candidates, and one candidate made to exceed the threshold fraction of its
deadline, then a stderr event names the throttled repository and its remaining
wait while the wait is still in progress, and a further event names the slow
candidate.

Finally, running the same fixture twice — once with liveness rendered to a
pseudo-terminal and once to a pipe — yields byte-identical `--format json`
stdout, identical durable reports, and identical exit codes.

### AC: findings-are-visible-before-the-run-ends

**Requirements:** cleanup-orchestration#req:incremental-findings, cleanup-orchestration#req:grouped-end-of-run-summary, cleanup-orchestration#req:progress-is-presentation-only

Given a fixture fleet of 12 canonical clones in which each clone holds at least
one eligible candidate and each clone's inspection is made to take a
measurable, deliberately unequal interval, when `wb clean --format text` runs
with stdout timestamped per line, then the first clone's findings appear on
stdout at a timestamp at or before that clone's completion plus a small bound,
and strictly before the slowest clone has completed; every clone's findings
appear no later than shortly after that clone completes; and no clone's
findings are withheld until the run ends.

This MUST be asserted as an explicit negative too: a test MUST fail the
implementation that emits 12 clones' findings within one final burst, which is
the measured `wb clean` behaviour of 172 scanning lines and zero
result lines at repository 170 of 394.

Repeating with `--format ndjson` yields one flushed `decision` record per
finding at the same timing. Repeating with `--format json` yields a single
document on stdout at the end **and** the same per-clone findings on stderr as
each clone completes, so the machine format costs no incrementality.

Given clones whose completion order differs from alphabetical order, then the
incremental stream is in completion order and the test asserts it is **not**
alphabetically sorted, proving no re-buffering was introduced; while the
end-of-run grouped summary and the `--format json` envelope are sorted
deterministically by repository then candidate identity, and two runs over
unchanged state produce an identical summary and an identical envelope despite
differing completion order.

### AC: a-killed-sweep-leaves-the-operator-everything-it-had-found

**Requirements:** cleanup-orchestration#req:incremental-findings, cleanup-orchestration#req:progress-liveness

Given the 12-clone fixture above, when `wb clean` is started and killed with
`SIGINT` and again with `SIGKILL` at a point where exactly 5 clones have
completed, then the captured stdout — for `--format text` and `--format
ndjson`, and the captured stderr for `--format json` — already contains every
finding from all 5 completed clones, with no finding from a completed clone
missing; the liveness stream already showed a count reflecting the completed
clones; and the run's partial output is well-formed for its format, so an
`ndjson` capture parses line by line without a trailing truncated record.

Under today's behaviour the operator would see none of those findings, and that
is the cost this criterion exists to prevent. The test MUST therefore assert a
non-zero count of findings recovered from the killed run, not merely that the
process exited.

### AC: the-capability-is-discoverable

**Requirements:** cleanup-orchestration#req:dedicated-cleanup-skill

Given the four commands exist and pass their own acceptance criteria, when the
repository's capability validator runs, then `ai/skills/wb-cleanup/SKILL.md`
and `ai/skills/wb-cleanup/agents/openai.yaml` exist; the `SKILL.md`
frontmatter `description` equals the normative trigger text byte for byte;
`ai/skills/commands.json` routes `audit`, `cleanup`, `recover`, and `unpushed`
to `wb-cleanup`; `ai/capabilities.json` carries `wb.audit`, `wb.cleanup`,
`wb.recover`, and `wb.unpushed` rows whose declared flags equal each command's
non-inherited public help exactly, each with a resolving help anchor, a skill
example that parses, and an executable test reference; and the `wb-worktrees`
and `wb-branches` skills each contain a pointer to `wb-cleanup`. A test MUST
assert that the skill files are absent while any of the four commands is
absent.

### AC: clean-filter-selects-one-owner-of-a-multi-org-fleet

**Requirements:** cleanup-orchestration#req:filter-is-a-substring-or-a-glob, cleanup-orchestration#req:clean-selectors-narrow-plan-and-apply, cleanup-orchestration#req:unmatched-selection-is-a-finding

Given a projects root with `acme/app` holding a landed task and `other/svc`,
when `wb clean` runs with `--filter 'acme/*'`, `--filter ACME/`, `--org acme`,
or `--repo acme/app`, then exactly `acme/app` is selected and its task is
eligible; `--filter 'other/*'` selects `other/svc` and reports no `acme`
checkout; and `--filter 'nomatch/*'` exits 1 with
`0 repositories matched --filter nomatch/*`.

### AC: clean-apply-retires-what-the-plan-selected

**Requirements:** cleanup-orchestration#req:clean-is-the-one-fleet-verb, cleanup-orchestration#req:clean-selectors-narrow-plan-and-apply

Given the same fleet, when `wb clean --org acme --only landed` runs as a plan
and then with `--apply`, then the apply retires exactly the one checkout the
plan marked eligible and the report rows match.

### AC: exact-head-squash-landing-is-retired-and-a-revert-is-not

**Requirements:** cleanup-orchestration#req:exact-head-squash-receipt

Given a branch squash-merged from its exact tip after which `main` edited the
same file, when `wb clean` runs, then the branch is `receipted`, eligible, and
deleted under `--apply`; and when, between plan and apply, the landing is
reverted (by Git's message or by restoring every landed path) or the branch
gains a commit, then the apply refuses that branch and keeps it.

### AC: retire-accepts-a-branch-name

**Requirements:** cleanup-orchestration#req:retire-resolves-a-branch-name

Given task `batch5-assembly` on branch `batch5`, when
`wb worktree retire batch5` runs, then it retires task `batch5-assembly` and
stderr names it; and a name that is neither a task nor any checkout's branch is
retired as a bare branch, or refused with a message saying an origin-only
branch needs `--remote`.

### AC: apply-never-overlaps-one-clone-or-task

**Requirements:** cleanup-orchestration#req:apply-is-parallel-per-repository-and-task

Given eligible checkouts with two in one repository and one task spanning two
repositories, when they are applied with `--parallel 4`, then every eligible
checkout is retired once and no two retirements for one repository or one task
overlap.

### AC: one-classifier-for-every-managed-checkout

**Requirements:** cleanup-orchestration#req:one-landing-classifier

Given a checkout the inventory classified and a linked worktree outside WB's
stores, when `wb clean` runs, then the managed checkout appears only as a
classified worktree row and the foreign one only as an `unmanaged` row.

## Open Questions

- Should `wb clean` gain a `--since <marker>` mode that limits the sweep to
  repositories whose canonical clone changed since the last run, so a daily
  sweep costs proportional to the day's work rather than to the fleet?
- Should the connected-component unit partition be exposed as its own read-only
  verb so a merger lane can schedule units itself, or is the in-run partition
  report sufficient?

---
*This document follows the https://specscore.org/feature-specification*
