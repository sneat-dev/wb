---
name: wb-branches
description: >-
  Inventory and safely delete Git branches across the fleet with WB: `wb branch list` is the read-only inventory, `wb clean` deletes (dry run until --apply), `wb worktree retire <branch>` retires one. Use when asked to clean up, prune or audit merged, stale, leftover or remote branches, or what is safe to delete, in one repository or all. Never hand-roll `git branch -d`/`-D`, `git branch --merged` or `git push --delete` sweeps: they leave no audit trail, take no lease, and cannot tell landed work from work that landed and was then reverted.
---

# WB branches

`wb branch list` inventories branches; `wb clean` retires the finished ones,
together with finished worktrees, in one dry-run-by-default sweep; and
`wb worktree retire <branch>` retires one branch. This skill covers the branch
side: a branch that has no linked worktree is the large majority on a real
fleet. A worktree-scoped request belongs to `$wb-worktrees`
([clean.md](../wb-worktrees/references/clean.md)).

A completed `wb worktree retire --saved` receipt covers local removal only.
For `--contained-in`, check the containing branch and pin tag too. The source
branch may already be absent. Compare exact SHAs with the live remote. A later
checkout may reuse the same name. Keep the origin ref with its owner until a
landing, archive or explicit handoff accounts for it. See the
[session cleanup check](../wb-worktrees/references/clean.md#before-ending-a-session).

## Saved remote recovery

Run `wb branch saved --repo owner/repo --format json` before closing.
Review the original run and exact ref, SHA, target and owner. Use
`--target <integration>` for that batch. Only a proved landing can retire
without archival. A receiver must be named with a reason at local retirement.
After the receiver confirms completion, preview `--release-handoff <handoff-id>`
and review its own plan before applying. This clears only the local hold.
Check `wb branch archive-target --repo owner/repo` before planning replacement
work. If unavailable, fix private access or configuration and leave the
source intact.

For unique drafts review the JSON `manifest` array, save just the selected
identities to a private file, then preview `wb branch saved --repo owner/repo
--archive <file>`. Inspect every hold. Only repeat that exact operation with
`--plan <digest> --apply` after reviewing its eligible set. Keep the recovery
digest. Preview `--restore <recovery-digest>` with optional `--branch <name>`
and review a fresh plan before applying. Existing refs stay. After a rejected push or restore, review a new plan for the next attempt. Refresh stale
machine evidence before retrying. Never use `--saved` to resolve an archive
failure.

## Commands

```sh
wb branch list
wb branch list --scope remote
wb branch list --scope all --only unique
wb branch list --org sneat-co --name 'retired/*'
wb branch count --org sneat-co --only retired --format yaml
wb clean
wb clean --scope remote --apply
wb clean --scope all --apply --older-than 0
wb clean --filter 'owner/*' --only receipted
wb worktree retire old/topic --repo owner/repository --remote --absorbed-by 123
wb branch quarantine --repo owner/repository --branch old/topic --reason superseded-work
```

`wb branch list` is read-only in every configuration; its only remote
interaction is fetching. `wb clean` plans by default — `--apply` is
required for every deletion, in every scope.

`wb branch list` and `wb branch count` default to local refs from locally
discovered canonical clones. `--org` selects an exact owner within that local
inventory; it does not discover every GitHub repository in an organization.
Use `--scope remote` or `--scope all` to include known remote refs. Retired
refs are excluded from active totals, reported separately, and can be selected
with `--only retired` or `--name 'retired/*'`.

A retired-only selector takes a bounded namespace inventory. With `--scope
local`, it reads only local `refs/heads/retired/*` and works offline; it does
not fetch `origin/main`. With `--scope remote` or `all`, WB refreshes only
`origin`'s `retired/*` namespace before reading its tracking refs, so the
remote number is current without a full branch or base-target fetch. The
report records that the base fetch was skipped; if the scoped remote refresh
fails, diagnostics and `retired_remote_unavailable` make the remote count
explicitly unknown rather than a cached zero.

## Local quarantine

`wb branch quarantine` is a deliberate local-only retirement into `retired/*`.
It plans by default. Supply one exact repository, source ref, and durable
reason; `--apply` creates a metadata-only commit with the original tip as its
parent and the same tree, then creates the retired ref and deletes the source
in one local compare-and-swap transaction. Its commit message records the
preserved repository/ref/SHA, description, reason, UTC review time, optional
replacement PR/commit references, retention decision, stable WB receipt ID,
and this document. An omitted retention decision is recorded as not specified;
WB does not automatically expire retired refs. A JSON
`--manifest` can contain multiple exact `repository`, `ref`, `sha`, `reason`,
and optional metadata rows.

To add that explanation to an existing local retired ref, pass `--annotate`
with its exact `--repo`, `--branch retired/...`, `--sha`, and `--reason`. This
adds a tree-identical child commit and compare-and-swaps the selected local
retired ref. Annotation is never implicit.

Remote retirement is explicitly unavailable in this command. The future flow
will resolve an archive target from user-only
`~/.config/wb/worktrees.yaml`: `retirement.archive_repository` defaults to
`backstage-retired`, with `retirement.organizations.<owner>.archive_repository`
for per-organization overrides. It must prove peer and pull-request state, use
a leased remote mutation, and archive worktree metadata and log pointers in the
configured private per-org retirement repository before cleanup. The preflight
refuses public, missing, mismatched, and unavailable targets. The current local
command does not use this preflight and does not retire remote refs, worktrees,
or logs.

Use `wb branch archive-target --repo owner/repository` to inspect the selected
target and its current private/public/missing/unavailable status. For machine
output, run `wb branch archive-target --repo sneat-co/app --format json`. It is
read-only and accepts `--format text|json|yaml`.

`wb branch list` and `wb branch count` accept `--base` (default `main`),
`--scope` (`local`, `remote`, or `all`; default `local`), `--format`
(`text`, `json`, or `yaml`), root `--filter` and `--projects-root`, plus exact
`--repo`, exact-owner `--org`, `--name` glob, `--only <disposition>`, and
`--older-than` (default `0`, shows every age). List also accepts exact
`--branch` and `--include-retired`; count reports retired refs separately.
`wb clean` always proves landings with receipts and accepts `text` or `json`,
`--apply`, `--older-than` (default `24h`, `0` disables the grace window),
`--scope`, `--only`, exact `--repo` and `--branch`, root `--filter` (substring
or glob) and repeatable `--org`, and `--superseded-by <receipt.json>` for one
exact `--repo`/`--branch`. One bare branch is retired with
`wb worktree retire <branch>`, which adds `--repo`, `--remote` (origin as
well as local), `--report-dir`, `--absorbed-by <pr-or-commit>`, and the
reviewed retirement inputs `--superseded-by`, `--peer-evidence`, and
`--require-host`. Reviewed retirement in any scope that includes remote
deletion requires peer evidence from every named host, rechecks it
immediately before the leased push, refuses fork origins, and stores a
SHA-bound restored recovery bundle outside every source clone and linked
worktree.

## The evidence taxonomy

Every branch gets exactly one disposition, computed against the exact commit
SHA WB fetches from `origin/<base>` during the run — never a stale local
branch or tracking ref:

| Disposition | Meaning | Eligible for `--apply`? |
| --- | --- | --- |
| `contained` | ancestor of the fetched exact target | **yes** |
| `receipted` | a proved landing receipt — GitHub's own commit-to-pull-request index, or an operator-attested `--absorbed-by <pr-or-commit>` — shows the work is in the target; a branch squash-merged from its exact tip stays receipted after the target moves on, unless the target reverted the landing | **yes** (`wb clean` always proves receipts) |
| `absorbed` | patch-id or tree equal to the target, but not an ancestor | **never** |
| `unique` | `git cherry` proves it has content not upstream | no |
| `protected` | is `--base`, the canonical clone's current HEAD, or a protected name | no |
| `in-use` | checked out in a linked worktree, or claimed by a live WB Work Log | no |
| `unreadable` | required evidence could not be obtained | no |

## `absorbed` is not a bug — never delete on it

A branch that was squash-merged, rebase-merged, or cherry-picked so that all
of its patches are already upstream by patch-id is `absorbed`, not
`contained`, and `wb clean --apply` leaves it untouched under every
flag combination that exists. This is deliberate, not an unimplemented case:
patch-id equality proves identical content exists upstream, it does not prove
this branch's work is still present in the target *now*. A branch that landed
and was later **reverted** still reports zero unique patches — the revert is
a separate commit, and every original patch still has an upstream patch-id
twin. Deleting on that evidence would destroy the only remaining copy of work
the target no longer contains.

Do not second-guess this with raw `git cherry` output and delete by hand. Each
`absorbed` row names its own remedy:

- A WB-owned branch (it has a task): `wb worktree retire <task> --absorbed-by <pr-or-commit>` —
  the receipt-based path that proves containment through a real GitHub
  landing receipt plus a local three-way merge, not through patch-id alone.
- A branch with no worktree left — the common case, and the one that motivated
  this flag (a squash-landed branch whose worktree and local branch were
  already cleaned up): `wb worktree retire <branch> --absorbed-by <pr-or-commit>`. It
  performs the exact same attested-absorption proof as the worktree-cleanup
  flag above — the named pull request or commit must contain the branch's
  content, the fetched target must still contain it, and the named commit
  must be exactly where the work entered the target, not merely somewhere
  downstream of it. A branch that passes is reclassified `receipted`, never
  `absorbed`; one that fails is reported with the failing check named and
  nothing is deleted.
- Otherwise: `wb clean` already proves receipts. WB asks GitHub's own
  commit-to-pull-request index for a merged pull request into the exact base,
  verifies its merge commit is contained in the fetched target, and proves
  locally — with a three-way merge that mutates nothing — that the branch adds
  nothing to the landing commit or the target. A branch that passes every
  check is reclassified `receipted` and becomes eligible; one that fails any
  check keeps its disposition with the failing check named in its evidence.
  The reverted-work case fails the proof by construction, because merging the
  branch back would change the target's tree. A branch whose tip is exactly
  the merged pull request's head is receipted even when later edits changed
  the target, because nothing was committed after the reviewed head and the
  landing commit holds it in full; a revert of that landing (Git's revert
  message, or every landed path restored) keeps it blocked.
- A branch neither WB-owned nor receipt-provable stays where it is: an
  explicit human decision. No flag makes `absorbed` itself eligible.

Receipts also rescue `unique`-classified squash landings: a multi-commit
squash leaves no upstream twin for any individual patch-id, so a fully landed
branch can report unique patches while every byte of it is in the target.

## A branch that has a worktree or a live claim: `in-use`

`wb clean` never deletes a branch checked out in any linked
worktree, or named by a live WB Work Log claim, even when its content is
`contained` — deleting it there would race `wb worktree retire`/`abort` and
break the Work Log sealing contract. Its row names the correct command:
`wb worktree retire <task>` or `wb worktree abort <task>`. See
[`wb-worktrees`' cleanup reference](../wb-worktrees/references/clean.md) for
that side of the split.

## Remote deletion fails closed

`--scope remote` (and the remote half of `--scope all`) additionally requires
pull-request evidence before `--apply` deletes anything: a branch that is the
head of an open pull request is refused regardless of containment, and when
PR evidence cannot be obtained at all — GitHub unreachable, unauthenticated,
rate-limited — **no remote branch is deleted in that run**, reported as
missing evidence rather than silently skipped. Local deletion is unaffected,
because deleting a local ref cannot close a pull request. A remote branch is
deleted with `git push --force-with-lease` against its observed SHA, never a
bare `git push --delete`.

## Compare-and-delete, never `git branch -d`/`-D`

A local branch is deleted with `git update-ref -d refs/heads/<branch>
<expected-sha>` — a compare-and-delete against the exact SHA the plan
recorded — never `git branch -d`/`-D`, whose own merge test is against `HEAD`
rather than the freshly fetched target. Immediately before every deletion WB
refetches the exact target, re-resolves the branch, and re-verifies
containment; a branch that moved between plan and apply refuses only itself,
with the moved SHA reported, and never aborts the rest of the sweep. An
`--apply` attempt writes a durable machine-readable plan below
`<projects-root>/.wb/reports/branch-cleanup/<timestamp>` before its first destructive
Git operation, and updates that same report with each candidate's outcome.

## Fleet sweeps report progress

A `wb branch` sweep across many repositories emits `[n/N] repository`
progress to stderr as it works, plus a closing summary with totals per
disposition — stdout stays reserved for the report, so `--format json` stays
machine-parseable. A multi-minute silence is indistinguishable from a hang; do
not kill and retry a sweep that has not printed anything yet on stderr —
check stderr first.
