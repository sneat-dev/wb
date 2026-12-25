---
format: https://specscore.org/feature-specification
status: Stable
---

# Feature: Mechanical Worktree Merge

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/mechanical-worktree-merge?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/mechanical-worktree-merge?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/mechanical-worktree-merge?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/mechanical-worktree-merge?op=request-change) |
**Status:** Stable
**Source Ideas:** mechanical-worktree-merge

## Summary

Prepare a WB-managed integration candidate and mechanically land it through a verified direct or pull-request route, with resumable receipts, safe recovery, and optional cleanup.

## Problem

WB already has the individual safety primitives for managed worktrees, exact
remote target fetching, required-check observation, pull-request receipts, and
cleanup. It does not compose them into a landing command. Agents therefore
spend context and tokens repeatedly performing the same mechanical sequence,
and interrupted attempts leave no single receipt that says which phase is safe
to resume.

The missing composition also delays dependent agents. They cannot consume a
validated local integration candidate while GitHub checks the eventual landing
route, so independent branches either wait or guess which moving branch to use.

## Behavior

### Journey

The operator names one or more ready WB source worktrees and runs one command.
WB fetches the repository's exact remote target (the remote default branch when
`--target` is omitted), creates or resumes a dedicated WB-managed integration
worktree, and mechanically merges every source in the requested order.

**Observable good result at prepare:** the source worktrees and canonical clone
are unchanged; the candidate worktree is clean; its recorded commit contains
the fetched target and every recorded source head; and other agents can rebase
onto the immutable candidate SHA while the operator does nothing else.

WB then lands the same candidate through `--route auto`, `direct`, or `pr`.
With `auto`, direct landing is selected only when authoritative repository
policy permits it without administrator bypass; uncertainty selects a pull
request. WB pushes the candidate when necessary, derives the pull-request title
and body from the candidate commits, waits in bounded foreground slices for an
exact-head receipt, and updates the remote target. If the target advanced after
prepare, WB first rebases the isolated, unpublished candidate onto the exact new
target and reruns validation. A rebase conflict aborts cleanly with sources
untouched. WB never rewrites an already-published candidate with force-push.

**Observable good result at land:** `origin/<target>` contains the exact landing
receipt; required post-target checks have terminated successfully; a clean
canonical checkout already on the target is fast-forwarded to the same SHA; and
no unrelated checkout was switched, stashed, reset, or overwritten.

The journey has two explicit epilogues. Without `--cleanup`, all managed source
and candidate assets remain and the result is `landed_cleanup_pending`. With
`--cleanup`, WB removes only assets proved absorbed by the exact remote target
and the result is `complete`. If anything fails before landing, every source is
preserved and rerunning resumes from the journaled phase. If target or
post-target CI fails after landing, WB preserves the before/after target receipt
and can prepare a forward revert candidate; it never rewrites remote history.
If the same source instead advances additively with a forward repair, prepare
proves the target still contains the failed landing, fast-forwards the retained
candidate to that target, appends the failed attempt to the receipt, and lands
the repair through a fresh route and pull request.

An operator can supply an authenticated raw commit body for one validated,
unpublished two-source prepare after both sources and its candidate retired.
WB checks that the Git object ID matches the original receipt, that its ordered
parents are the original sources, and that its tree equals both their clean
merge and the recorded landing. Each original source must be an ancestor of
its retired PR head and landing. The landings must be reachable from the
candidate's cleanup landing and the freshly fetched target. WB checks the
terminal cleanup records and absence of all three worktrees and branches.
A dry run reports the proof. Applying it records an immutable acknowledgement
for the original receipt. Its `proved_commits` list contains the verified
ancestors. The separate `retired_prepare` field records the authenticated
candidate, its tree, the exact cleanup report digests and the merged PRs.

This recovery accepts unsigned Git merge commits with exactly the two recorded
parents and ordinary author and committer headers. Both PRs must retain their
original commits. Squashed or rebased histories that lost those commits cannot
qualify. The terminal candidate cleanup must attest content absorption at its
then-current target tip. A different landing tree, an irreproducible clean merge
or a target that moves during application requires a new proof. Local cleanup
reports and acknowledgement files have the same filesystem trust boundary as
other WB receipts. Git's object checks and GitHub's branch and PR reads
independently verify the history.

### Command surface

```text
wb worktree merge <source-worktree...> [--target <branch>]
  [--route auto|direct|pr] [--cleanup] [--allow-unfenced]
  [--on-failure stop|revert]

wb worktree merge prepare <source-worktree...> [--target <branch>]
  [--rebatch-receipt <prepared-receipt>]
wb worktree merge land <candidate-worktree-or-receipt>
  [--route auto|direct|pr] [--cleanup] [--allow-unfenced]
  [--on-failure stop|revert]
wb worktree merge resume <candidate-worktree-or-receipt> [--allow-unfenced]
wb worktree merge revert <landing-receipt>
  [--route auto|direct|pr] [--allow-unfenced]
wb worktree merge acknowledge-target-absorbed <prepared-receipt>
  --candidate-commit-file <raw-original-commit> [--apply --actor <identity> --reason <reason>]
wb worktree merge seal-validation-failed <validation-failed-receipt>
  [--apply --actor <identity> --reason <reason>]
wb worktree merge supersede-validation-failed <validation-failed-receipt>
  <replacement-worktree> [--reviewed-source <branch=full-sha> ...]
  [--apply --actor <identity> --reason <reason>]
wb worktree merge adopt-published-candidate <unlanded-receipt> <pull-request>
  [--apply --actor <identity> --reason <reason>]
```

When multiple original source branches advanced after an unpublished failed
validation, repeat `--reviewed-source` for every receipted branch using its
independently reviewed full head. One reviewed source must incorporate every
original and advanced commit. The remote target must still equal the failed
receipt's target. The append-only acknowledgement records the original sources
and reviewed heads in matching order. Follow it with ordinary
`wb worktree merge prepare --validate-locally` on the repaired sources before
landing. A supersession records no passing validation.

Bare `wb worktree merge` composes prepare and land. `prepare` is the deliberate
pause that unblocks dependent agents. `land` and `resume` consume the persisted
receipt and do not reconstruct state from branch naming.

WB's AI skill surfaces treat merge as the normal repeated completion
counterpart to worktree creation. The worktree creation skill and built-in
`wb worktree create --help` point agents directly to the one-command journey;
merge, land, integrate, finish, deliver, main/target push, PR, checks, cleanup,
resume, and revert intent all route to the merge/worktree skills. Every new
managed worktree also receives a locally ignored `.worktree.md` reminder with
the one-command, two-phase, resume, and forward-revert paths; a repository-owned
file with that name is preserved unchanged.

When the target has no server-enforced strict up-to-date fence, landing refuses
with the exact `wb worktree merge resume ... --allow-unfenced` command. Once
approved, that widening is recorded in the receipt and survives every later
resume and the post-target phase. It permits unavailable branch-policy
authority in both phases, and it makes an empty observed check set with no
enumerated required checks terminal for a pull-request candidate as well as a
direct target, so a repository with no CI at all lands instead of polling until
the slice deadline. A pull-request candidate without any GitHub Actions check
passes that way only when WB has read its workflow files and none of their
triggers applies to it; otherwise the wait stays pending and names the workflows
whose checks are missing. A `push` trigger with a path filter is not counted,
because WB cannot tell whether it applies. Each phase still requires stable exact-head check
observations whenever checks exist. If another landing path merged the
published pull request and retired its integration worktree first, resume uses
GitHub's current PR, commit, tree, ancestry, and target evidence to recover the
landing before continuing the normal target-check, canonical-sync, and cleanup
journey. When only some cleanup assets are already absent, each absent asset
must have exact immutable terminal Work Log and branch-removal evidence before
WB records it and cleans the remaining live assets normally.

### Safety and state

- One exclusive local merger lane exists per repository and remote target.
- The integration worktree owns a distinct integration branch; local `main` or
  another final target is never allowed to become an unpushed candidate.
- The receipt records repository identity, target ref and fetched SHA, ordered
  source worktree/branch/head triples, candidate worktree/branch/head, route,
  pull request, remote landing SHA, canonical synchronization, checks, cleanup,
  and recovery state.
- A clean retry is idempotent. Mutable remote facts are re-read before mutation;
  immutable completed phase receipts are replayed without repeating effects.
- `--retry` replays only a definitive failure (a non-zero exit under a live context); a timed-out, cancelled, signalled or truncated command is indeterminate and is never retried, its outcome left for a resume to re-observe.
- A prepared, unlanded lane can be rebatched only by naming its immutable
  receipt and supplying every original source ref (at the same or a descendant
  head) plus at least one new distinct ref. WB rejects target drift, dirty
  candidates or sources, removals, duplicate refs, and non-descendant
  replacements. It creates a new candidate and receipt, retains the old
  candidate in the replacement DAG for receipt-gated cleanup, and writes a
  separate append-only rebatch acknowledgement; it never edits the old receipt
  or candidate.
- An unlanded `prepare/conflict` receipt that lost only its local publication acknowledgement may
  adopt one already-open pull request after an explicit dry run and audited
  apply. Adoption re-reads the receipt, candidate worktree, Work Log claim,
  remote branch, and GitHub pull-request identity under the exclusive lane
  lock. It accepts only an open pull request in the receipt repository, headed
  by the receipt candidate branch at the exact receipted candidate SHA and
  targeted at the exact receipt target. It refuses merged or closed pull
  requests, wrong repositories, targets, heads, branches, dirty worktrees,
  claim drift, and remote drift; it neither force-pushes nor rewrites the
  immutable receipt. The append-only adoption acknowledgement becomes the
  publication proof consumed by ordinary `merge prepare`, so a clean
  descendant source repair can create a new candidate and update the existing
  pull request with a normal non-force push while retaining the published
  predecessor in the replacement history.
- Merge, revert, validation, policy, authentication, target-drift, CI, and
  canonical synchronization failures are typed non-terminal states with an
  exact resume command.
- Merge or revert conflicts are never resolved by this command.
- A historical validation failure may be given a no-content ancestry seal only
  in a fresh WB-managed candidate based on the freshly fetched target. The
  immutable failed-candidate claim base, receipt target, current target, and
  every exact clean receipted source must be ancestors; the final candidate
  tree must exactly equal the target tree; and source, target, claim, receipt,
  and cleanliness evidence is re-read before success. The failed receipt and
  existing Work Logs are never edited, and a separate append-only supersession
  acknowledgement is still required.
- Canonical synchronization judges untracked dirt against the landed target,
  not the stale checkout: it fetches the target first and fast-forwards when
  the canonical clone's only dirt is untracked paths that the fast-forward
  neither adds, modifies, removes nor shadows, and that the target's own ignore
  rules ignore (its committed `.gitignore` files, nested ones included, plus
  the repository's `info/exclude` and global excludes). It evaluates those
  rules in a private scratch directory without touching the canonical index or
  working tree, and re-checks cleanliness after the fast-forward so the
  receipt is truthful. Any tracked modification, staged change, or untracked
  path the target does not ignore still ends `blocked_dirty`.
- `--cleanup` is ignored until remote receipt and required canonical
  synchronization have succeeded. Cleanup retains the landing receipt needed
  to prepare a later revert.
- A corrected historical self-supersession remains effective after its
  replacement worktree is terminally cleaned. WB accepts the missing checkout
  only when an exact, structurally valid WB cleanup receipt records the same
  repository, target, task, path, branch, and integrated head, and the freshly
  fetched target still contains that head and every immutable correction root.
  A missing checkout without that receipt remains a refusal.

## Acceptance Criteria

### AC: prepare-produces-an-immutable-consumable-candidate

Given two clean WB source worktrees in one repository, when `merge prepare`
runs, then a dedicated integration worktree contains the exact fetched target
and both ordered source heads, the receipt names all four immutable identities,
and neither source nor canonical checkout changes.

### AC: combined-command-walks-the-whole-journey

Given a conflict-free source and a test GitHub adapter, when bare `merge` runs,
then it prepares, validates unless the pull-request route defers to
authoritative CI, lands, verifies the exact remote target, performs the
requested canonical synchronization and cleanup, and terminates without a
manual Git or GitHub step.

### AC: pr-route-defers-local-validation-to-authoritative-ci

Given a call that resolves the pull-request route and a target whose
required-check policy was read authoritatively, is non-empty, and is fenced by
a server-enforced strict up-to-date policy, local candidate validation does
not run: the receipt records a `validation_deferral` naming the route, the
exact candidate SHA, and the reason, and `validation.status` is `skipped`.
Every validation site in the call, and the publish/landing guard that follows
them, honor this single per-call route decision — a route this call resolves
as `pr` cannot authorize a publish under a route a later call resolves as
`direct`. An unfenced policy, an unreadable policy (including a conservative
`auto` fallback to the pull-request route), or zero required checks each keep
validation local. `--validate-locally` and `--allow-unfenced` each force local
validation for THIS call regardless of route or any deferral recorded by an
earlier call: a stale deferral is re-validated locally, never silently
accepted, before that call publishes or merges. A standalone
`wb worktree merge prepare` (no later `land` call of its own to resolve the
route) validates locally by default for the same reason — dependent agents
consume its exact candidate SHA directly — unless this call itself passes
`--route pr`. A deferred candidate's wait never re-judges its required
checks: CI's required checks, as GitHub branch protection evaluates them,
are the gate, exactly as for any other candidate, including when a required
check is a single aggregate or path-scoped gate check. A required check that
GitHub itself counts as satisfied while never actually running (`skipped` or
`neutral`) still lands — GitHub branch protection judged the head landable —
but the candidate/PR phase records a non-blocking
`deferred-validation-check-skipped` finding naming it, on both the text
output and the receipt/JSON; it never refuses and never waits longer because
of it, and it is never evaluated again on the later post-target phase. Pass
`--validate-locally` to force a real local run instead of deferring.

### AC: dependent-agent-can-use-phase-one-without-waiting

Given a prepared candidate whose landing checks remain pending, another
worktree can rebase onto the receipt's candidate SHA and continue without
mutating the candidate lane or waiting for Phase 2.

### AC: auto-route-never-confuses-bypass-with-permission

Given required-pull-request policy, merge-queue policy, incomplete policy
evidence, or administrator-only bypass, `--route auto` does not direct-push.
It chooses a supported PR route or refuses when no supported safe route exists.

### AC: exact-head-pr-lands-and-synchronizes-canonical

Given a PR route with stable required checks, WB merges only the recorded head,
proves the remote target contains the server landing SHA, then fast-forwards a
clean canonical checkout already on that target to that exact SHA before
cleanup.

### AC: canonical-sync-tolerates-dirt-the-landing-ignores

Given a canonical clone on the target whose only dirt is an untracked
`profile.cov`, and a landing that adds `**/profile.cov` to `.gitignore`, when
canonical synchronization runs, then it fetches the target, fast-forwards to
it, leaves `profile.cov` untouched, and records `fast_forwarded` with a clean
checkout. Given the same landing and an additional untracked path the target
does not ignore, or any tracked or staged change, it records `blocked_dirty`
and leaves the canonical HEAD unchanged.

### AC: unpublished-candidate-rebases-over-target-drift

Given an advanced remote target and an unpublished prepared candidate, landing
rebases the isolated candidate onto the exact new target, records the before and
after target and candidate SHAs, reruns validation, and continues only when the
rebase is clean. A conflict aborts the rebase and preserves the candidate and
every source worktree. A published PR candidate is never force-pushed.

### AC: retry-resumes-without-duplicate-effects

Given interruption after candidate creation, source push, PR creation, CI pass,
remote merge, or canonical synchronization, rerunning the receipt's resume
command continues from the first incomplete boundary without duplicating a
worktree, push, pull request, merge, or cleanup.

When `merge resume --stop-before-merge` sees the exact clean candidate HEAD,
target and baseline revisions, source heads, quality policy, and toolchain
identity recorded by prepare, it reuses that terminal validation evidence
without rerunning the checks. Missing or inconsistent identity, cleanliness,
candidate, target, or source evidence invalidates reuse and requires fresh
validation before publication.

### AC: every-pre-landing-failure-preserves-work

Given a dirty source, merge conflict, validation failure, unknown policy,
authentication failure, failed check, conflicting target rebase, or target
drift after PR publication, WB leaves every source commit and managed worktree
recoverable, records the exact failed phase, and prints an exact resume or
remediation command.

If an operator asks to rebatch without adding a distinct source, the refusal
MUST name `wb worktree merge resume <receipt>` as the same-source retry that
preserves the existing candidate, receipt, and pull-request lineage.

### AC: landed-failure-has-a-forward-revert-path

Given an exact landing receipt whose post-target checks fail, `merge revert`
creates a new candidate that reverses the before/after target tree without
resetting or force-pushing. A conflict refuses with all evidence preserved.

A revert that conflicts, or whose candidate fails validation, leaves the landing
receipt unchanged and names the command that removes its worktree, so the revert
can run again and the landing keeps every other recovery. The same holds for the
automatic revert of `--on-failure revert`, whose failure is reported together
with the failed checks. An unpublished revert that stopped later resumes from
its exact candidate, or `merge revert` prepares a new one from the landing the
receipt recorded.

A revert reverses the recorded range from the previous target to the landing.
`merge revert` and `--on-failure revert` refuse, and change nothing, when that
range may hold commits that are not from this landing. This happens when the
target moved while the candidate landed, or when someone else landed a candidate
that had taken in a later target. A later target that WB or the operator merged
into the candidate before WB landed it is not in the range: every landing
attempt records the target that it starts from.

One such range is not detected. When the operator merged a later target into the
candidate by hand and someone else then pushed that candidate straight to the
target, no receipt field records the later target, and the prepared revert also
removes the commits it brought in. The operator must read its diff.

### AC: every-receipt-state-has-a-way-out

Given any phase and status that WB persists in a merge receipt, WB's tests name
for each loss below either a supported command that accepts the receipt or a
known gap. The losses are: nothing lost, candidate worktree gone, source
worktree gone, source advanced, pushed branch moved or deleted, pull request
closed unmerged, target advanced, target advanced with a conflicting edit, and
work already in the target. A new status with neither fails the tests. In
particular:

- when the candidate branch was pushed but its pull request could not be
  opened, `merge resume` finds or opens the pull request without rewriting the
  branch. If the branch moved or was deleted since, resume pushes nothing. If
  someone merged a pull request that holds that head, resume records the
  landing. If someone closed one for that head, resume records it and opens no
  other. `merge prepare` with the same sources is then the deliberate way to
  publish the work again;
- resume and prepare refuse when GitHub does not answer. They also refuse, and
  name the pull request, when an open or merged one on the branch is for another
  head and none that is open or merged is for the recorded head. A closed,
  unmerged one for another head decides nothing;
- when that source has since advanced, the operator opens the pull request,
  `merge resume` records it, and `merge prepare` integrates the new commits;
- when the candidate directory was deleted without WB, `merge prepare` or
  `merge revert` starts a new candidate from the current target and keeps the
  old commits on a branch named `<candidate-branch>-lost-<time>`. If the
  candidate branch is still on the remote, the command refuses. It names the
  open pull request or the unrecorded remote commit that stands in the way, and
  otherwise the command that removes exactly the recorded commit;
- when someone else merged the pull request and the candidate worktree is gone,
  resume records the merge commit and the target before it. When GitHub does
  not prove both, as for a rebase of several commits, it records no landing and
  names `acknowledge-stranded-landing`;
- a recorded landing SHA is final: `merge resume` continues after the landing
  even if a later step recorded a conflict, and `merge revert` can reverse it
  when its range holds nothing else.

Two losses have no way out yet, and the tests list them as known gaps:

- **Source worktree gone.** A `land` conflict, unpublished or pushed without a
  pull request, whose source worktree is gone and whose work is not in the
  target keeps its lane. `acknowledge-unpublished-conflict` requires every
  source checkout.
- **Conflicting edit under a prepared revert.** Run `merge revert`, let the
  target change the same lines, then run `merge resume`: it records a conflict.
  Removing the candidate and running `merge revert` again conflicts with the
  same edit. The lane stays held until the target changes so that the revert
  applies.

### AC: landed-target-ci-failure-accepts-an-audited-forward-repair

Given a post-target CI failure and the same clean source advanced by descendant
repair commits, rerunning `merge prepare` retains the exclusive lane, proves
the fetched target contains the prior landing, and proves the prior candidate
by graph ancestry or exact tree equality with its receipted squash landing. It
advances the candidate without rewriting published history, records every
failed landing, and prepares a fresh repair PR. A changed source identity,
non-descendant advance, moved candidate, tree mismatch, or missing target
containment refuses without state mutation.

### AC: published-candidate-adoption-recovers-a-missing-local-acknowledgement

Given an unlanded `prepare/conflict` receipt with multiple exact clean sources and a
candidate branch that was published outside WB, when an operator supplies its
open pull-request identity to `merge adopt-published-candidate`, then the dry
run makes no mutation and the audited apply appends only adoption evidence
after proving the exact repository, target, candidate branch, candidate SHA,
remote ref, candidate worktree, and Work Log claim. Normal `merge prepare`
then accepts a same-source clean descendant repair, retains the published
predecessor and pull-request identity, and advances that pull request through
an ordinary non-force update. A merged, closed, wrong-repository,
wrong-target, wrong-branch, wrong-head, dirty, claim-drifted, or
remote-drifted identity refuses without changing the receipt, remote branch,
or source worktrees.

### AC: cleanup-is-explicit-and-receipt-gated

Given a remotely receipted landing, omission of `--cleanup` retains all assets
and reports cleanup pending; inclusion removes only the exact absorbed source
and candidate assets after canonical synchronization and leaves the durable
landing/revert receipt readable.

Given a corrected historical self-supersession whose replacement was safely
landed and cleaned, a later merge accepts the append-only correction when the
matching terminal cleanup receipt and fresh target ancestry validate. Deleting
the replacement checkout without a matching cleanup receipt does not make the
correction effective.

Given an interrupted unpublished `preparing` receipt whose exact candidate was
later discarded through `wb worktree abort`, the unpublished-prepare
acknowledgement accepts only WB's private, complete lifecycle-backlog proof for
that exact task, repository, target, path, branch, and SHA. It also rechecks that
the checkout, local branch, remote branch, and target ancestry do not show a
surviving or landed candidate. A missing, incomplete, mismatched, or forged
cleanup record leaves the lane blocked while preserving every source worktree.
A source may advance only as a clean descendant of its receipted SHA; the
acknowledgement records that observed descendant head rather than representing
it as the historical source.

### AC: squash-recovery-preserves-target-content-and-history-records

Given an unlanded prepare `validation_failed` receipt whose historical source
was squash-landed and whose immutable graph no longer reaches the live target,
when `merge seal-validation-failed --apply` runs with an audited actor and
reason, then WB creates a clean managed replacement based on the exact current
target, adds only the approved immutable ancestry, proves its tree is exactly
the target tree, rechecks every mutable boundary, and leaves the failed receipt
and all existing Work Logs byte-for-byte unchanged. Missing ancestry, target
drift, source drift, claim drift, dirtiness, or any tree change refuses closed.

### AC: already-merged-source-head-retires-cleanly

Given a worktree whose candidate head and all source heads are already contained
in the fetched remote target branch (e.g. the change was merged on GitHub outside
the verb), `wb worktree land` (or `wb worktree merge land`) recognises that the
change is already contained in the target. It avoids pushing an empty integration
branch or creating a pull request with no commits, sets `LandingSHA` to the fetched
remote target, verifies post-target checks and canonical synchronization, and
proceeds directly to receipt-gated cleanup and retirement of the candidate and
source worktrees.

### AC: agents-discover-merge-from-creation-and-completion-intent

Given an AI agent that is creating a WB worktree or trying to merge, integrate,
land, finish, deliver, push a target, operate a PR, clean completed work, resume,
or revert, the installed WB skill metadata and creation reference route it to
`wb worktree merge`, `wb worktree create --help` names the paired command, and
a newly created worktree's ignored `.worktree.md` repeats the completion path.

### Historical unpublished land conflicts

`worktree merge acknowledge-unpublished-conflict` previews an exact
`land/conflict` receipt with a nonempty candidate SHA, no recorded pull request,
published SHA or landing SHA, and intact clean sources and candidate. It
authenticates canonical roots, exact receipted heads and immutable active
claims, refuses live owners, checks remote candidate absence, and freshly
fetches a target that contains the historical target but excludes the candidate.
Application requires the reviewed preview proof ID, actor and reason; it
rechecks the evidence and writes an immutable sidecar. Historical receipt and
all assets remain unchanged. The acknowledgement releases only that receipt's
lane and branch claims, refuses historical replay, and lets an independent
prepare use a fresh operation and candidate. It grants no cleanup authority.
The proof includes every rebatched predecessor candidate and hashes the exact
predecessor receipt and rebatch sidecar chain. Each prior checkout and claim
must remain intact and exact. A published predecessor needs recorded closed
supersession, a fresh CLOSED/unmerged exact PR identity snapshot and its exact
remote ref; an unpublished predecessor needs remote-ref and PR-history absence.
Receipt identity is pinned before acquiring the lane lock and rechecked beneath
that same lock, so substituting another valid receipt or lane refuses closed.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*

### Interrupted prepare deadlines

`merge resume` may bound interrupted prepare validation with `--prepare-timeout`
and override `--check-timeout` or `--shard-attempt-timeout`. Positive overrides
are persisted before retrying validation; unspecified limits retain their stored
values. The prepare deadline ends when recovery validation completes and does
not consume the subsequent CI wait budget. Exact-candidate validation remains
required; timeout is a failure, never a successful receipt.

---
*This document follows the https://specscore.org/feature-specification*
