---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Integration Branch Batches

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/integration-branch-batches?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/integration-branch-batches?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/integration-branch-batches?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/integration-branch-batches?op=request-change) |
**Status:** Draft
**Source Ideas:** integration-branch-batch-landing
**Depends On:** [PR Land Waivers](../pr-land-waivers/README.md), [Mechanical Worktree Merge](../mechanical-worktree-merge/README.md)

## Summary

Merge independently reviewed lane commits, pinned at their reviewed SHAs, into a long-lived integration branch locally with merge commits, check the result locally, push it, and promote the integration branch to its target through one fully checked pull request whose reviewer reads only the integration delta.

## Problem

Lanes that target one integration branch each pay a CI run and a fence
refresh per landing; with backlogged runners this serializes the effort.
The founder's remedy for datatug/datatug-apps `public-demo` (2026-10) —
merge the approved lane heads exactly as reviewed, with merge commits — had
to be done by hand: WB's merge machinery takes only local worktrees, rebases
on drift, and nothing showed the reviewer only the conflict resolutions.

The process this Feature serves (founder, 2026-10-23: "I want fast efficient
process with full CI checks on PR to main and local check on merge to local
integration branches"):

1. a lane pushes its branch and opens no pull request;
2. a reviewer posts `Reviewed-Head: <sha>` for the lane SHA, as a commit
   comment on that SHA;
3. the operator merges that exact SHA into the integration branch locally
   (one merge commit), runs the repository's local checks, and pushes — no
   CI runs on that push, and the integration branch carries no ruleset;
4. one integration → target pull request runs full CI, gets a fresh review
   of its exact head, and lands under the repository's merge policy (through
   the target's merge queue when it has one).

## Behavior

### Command surface

```text
wb pr batch add        <owner/repo> --target <integration> <branch@sha=review-url>...
wb pr batch delta      <owner/repo> --target <integration> [--to <branch>] [--overlap]
wb integration merge   <owner/repo> <integration> [<branch@sha=review-url>...] [--checks <list>]
wb integration promote <owner/repo> <integration> [--to <branch>]
wb pr land <promote-pr> --approved-by <delta-review-url>   # REQ promote-landing
```

Every verb runs in a checkout of the repository (`--worktree`, default the
current directory) and takes `--format text|json`. A pin is
`<branch>@<sha>=<review-url>`, where the review URL is a commit comment
(`https://github.com/<owner>/<repo>/commit/<sha>#commitcomment-<id>`); the
review is named explicitly, never discovered. `--to` defaults to the
repository's default branch. Every command WB prints quotes its pins.

### What is reused, and what is not

Reused: WB worktree creation (the operator runs `wb worktree create` for the
integration worktree); review binding (`parseReviewedHeadLine`,
`ReviewDigest`, `ParseReviewerIdentity`); the repository's local-check recipe
(`quality.RepositoryRunOptions` and `quality.VerifyWithOptions`, as `wb
worktree merge` validates a candidate); `wb pr land`'s wait, merge queue,
waivers ([PR Land Waivers](../pr-land-waivers/README.md)) and merge. NOT
reused: merge-prepare's source merge step (no `--no-ff`, aborts on
conflict), its drift `git rebase --rebase-merges`, and its squash/rebase
merge-method fallback. Batch code MUST NOT call them. Nothing here requires a
server-enforced check, ruleset or pull request on the integration branch.

### REQ: batch-source-pins

Before any Git mutation, every pin MUST be verified, and all failures
reported together (exit `2`, `Outcome: refused`) with nothing changed:

1. the pinned SHA is a full or uniquely abbreviated commit reachable from
   `origin/<branch>` (`batch-source-not-on-branch`);
2. the review URL is a commit comment on exactly that SHA whose
   `Reviewed-Head:` line equals it (`batch-source-unreviewed`);
3. the comment's declared reviewer identity has no `unknown` part and its
   session differs from the session of the lane's Work Log claim for that
   branch when the claim is readable, and from the operator's own session
   (`batch-source-self-review`).

A pin already contained in the integration worktree's HEAD is skipped and
reported `already merged`, so a rerun is idempotent.

### REQ: batch-lane-gates

Every pin that is not already merged, and every recorded lane merge in the
integration worktree's HEAD that is not yet on `origin/<integration>` (a merge
made by hand, or one a rerun recognises as already merged), MUST pass the
review binding of REQ batch-source-pins and two lane gates (sneat-dev/wb#1121,
squash policy D). `wb integration merge` gates the unpublished local merges
before its checks and refuses, checking and pushing nothing, when any fails.

1. **one commit:** the lane commit has exactly one parent, and that parent
   is an ancestor of `origin/<integration>` — the shape `wb lane cut`
   produces ([Lane Cut](../lane-cut/README.md)). Otherwise
   `batch-lane-not-single-commit`. A lane `lane/<task>/<n>` must also be the
   newest of its task: when origin, listed with `git ls-remote origin
   refs/heads/lane/<task>/*` (the remote, not a journal, so it holds across
   machines), has a lane of `<task>` numbered above n (numbers compare as
   integers), the lane refuses `integration-lane-superseded`, naming the
   newest lane to merge instead. `wb integration merge` checks this again
   immediately before its push, after the local checks, and refuses with
   nothing pushed when a later lane appeared meanwhile (or the read fails).
   A lane cut later from the same work branch
   carries everything the earlier one did; letting the earlier one enter
   after it would bring back what the work branch deleted in between ([Lane
   Cut](../lane-cut/README.md), REQ lane-cut-cleanup).
2. **landable verdict:** the review comment's last line starting `VERDICT:`
   is well formed and carries `blockers=0`, `majors=0` and `land=yes`. Well
   formed: `key=value` tokens separated by spaces or commas, with no space
   around `=`; keys only `blockers`, `majors`, `minors` and `land`, each at
   most once, lower case; counts are non-negative integers; `land` is
   exactly `yes` or `no`; `blockers`, `majors` and `land` are present. Any
   other line refuses `batch-source-not-landable`.

A recorded local merge is also held to two merge gates:

3. **recorded cut:** unless this run merged it from a verified pin (same
   branch and SHA), its `Wb-Lane` branch must be `lane/<task>/<n>` and the
   Work Log of `<task>`'s active claim on this machine must record a cut of
   exactly that lane at that SHA; a journal that cannot be read is an error.
   Otherwise `batch-lane-unrecorded`, so a trailer cannot name a branch no
   claim owns to escape the self-review check.
4. **merge tree:** when `git merge-tree --write-tree <first parent> <second
   parent>` (fixed merge options) is conflict-free, the merge's tree MUST
   equal its result; otherwise `batch-merge-tree-mismatch`. A conflicted
   merge carries the operator's resolution (REQ batch-conflict-stop-rerun)
   and is not compared: the promotion review reads it.

For a lane `lane/<task>/<n>`, the author whose review is self-review
(`batch-source-self-review`) is the session of the claim of `<task>`: the
work branch the lane was cut from.

Merges already on `origin/<integration>` are history and are not judged
again, so a rerun stays idempotent; nor are the gates re-applied when
promotion re-proves a recorded merge (REQ batch-merge-provenance). The
promotion review (REQ promote-landing) uses the same verdict grammar.

### REQ: batch-construction

`wb pr batch add` MUST run in a clean checkout whose HEAD contains
`origin/<integration>` (otherwise `batch-worktree-invalid`, printing `wb
worktree create <task> <repo> --base <integration>`). For each pin in order,
having fetched `origin/<branch>` and proved the pinned SHA is on it, `git merge --no-ff
--no-edit` with WB's fixed merge options (`-c merge.renames=true -c
merge.conflictStyle=merge -c rerere.enabled=false`) and the message
`Merge <branch> (<short-sha>) into <integration>` carrying the trailers
`Wb-Lane: <branch>@<full-sha>`, `Wb-Review: <url>`, `Wb-Review-Digest:
<digest>`, `Wb-Reviewer: <identity>` and `Wb-Merged-By: <operator identity>`.
Every pinned SHA becomes the second parent of exactly one merge commit. WB
MUST never rebase, squash, amend or force-push, nor touch a lane branch. The
merge commits are the batch's only state: there is no batch pull request,
body block or private cache.

### REQ: batch-conflict-stop-rerun

On a conflicting merge WB MUST leave the merge in progress, print the paths
and the worktree, and exit `1` with `batch-conflict`. The operator resolves
and runs `git commit --no-edit`, which keeps the trailers, then reruns the
same command: merged pins are skipped and the rest continue. A pin is skipped
only when it is on `origin/<integration>` or a local merge whose `Wb-Lane`
trailer names that merge's own second parent contains it; otherwise (a
resolution committed without the trailers) the rerun refuses
`batch-unrecorded-merge`. A rerun while a merge is still in progress refuses
`batch-worktree-invalid`.

### REQ: integration-merge-local-check-push

`wb integration merge` MUST perform `wb pr batch add` for any pins given;
then, when HEAD does not contain `--to` (default the repository's default
branch: the target moved, or a promotion squashed), merge it with the fixed
options as `Merge <to> (<short-sha>) into <integration>` carrying
`Wb-Refresh: <to>@<sha>` and `Wb-Merged-By` (a conflict stops as in REQ
batch-conflict-stop-rerun); then refuse `batch-unrecorded-merge` when any
local first-parent merge not yet on `origin/<integration>` neither names its
own second parent in `Wb-Lane` trailers nor brings in target history; then
run the repository's local-check recipe on the resulting HEAD — `--checks`
when given, else `.wb/quality.yaml` `integration_checks`, else
`lint,test,build` plus `typecheck` wherever a project defines that script, and push
exactly the checked commit to `refs/heads/<integration>` without force only
when the checks passed, so agents never hand-roll the check or the refresh. A
failed check stops with `integration-check-failed` (exit `1`) and the report,
and pushes nothing; a run in which no check ran and passed (every check skipped
or undefined) refuses `integration-check-skipped` and pushes nothing. A rerun that has nothing new
to push runs no check. A non-fast-forward rejection refuses
`integration-moved`; the operator reruns in a fresh worktree, and merged pins
are skipped there.

### REQ: batch-merge-provenance

Before printing a delta, opening a promotion and landing it, WB MUST verify
every commit on `git rev-list --first-parent origin/<to>..<integration
head>`. A merge commit's second parent must be either (a) the `Wb-Lane` SHA
of its own trailers, whose `Wb-Review` comment, re-read by id from the
repository named on the command line, is still on that SHA with the recorded
`Wb-Review-Digest` and a `Reviewed-Head:` equal to it, and declares a
complete identity different from `Wb-Merged-By`, or (b) an ancestor of
`origin/<to>` (a target refresh). Any other merge commit is `unrecorded`:
delta prints its full diff against its first parent (`kind: unrecorded`), and
promotion and landing refuse `batch-unrecorded-merge` naming the commit.
Non-merge commits are fixes and appear in the delta.

### REQ: batch-delta

`wb pr batch delta` MUST print only the integration delta of the integration
branch against `--to`:

1. for every merge commit on that first-parent walk: the diff from `git
   merge-tree --write-tree` of its two parents, run with the fixed merge
   options, to the committed tree — emitted only when non-empty (`kind:
   resolution`);
2. the diff of every non-merge commit on the walk (`kind: fix`).

Content brought in unchanged from a pinned SHA or the target never appears.
An empty delta prints `integration delta: empty` and exits `0`; it still
needs the promotion review of REQ promote-landing, because semantic
conflicts produce no textual one (decided 2026-10-23). `--overlap` adds, for
every file two or more lanes changed, each such lane's own diff of those
files (`kind: overlap`). `--format json` lists each part with commit, kind
and paths.

### REQ: integration-promote

`wb integration promote` MUST pass REQ batch-merge-provenance, then open, or
refresh the body of, the one pull request from `<integration>` to `--to`.
The body lists every recorded lane merge (branch, SHA, review and reviewer)
on the walk in a table, then each lane commit's subject in a separate list,
HTML-escaped so no subject can change the table or a machine-read marker
such as the legacy provenance inventory; it carries the marker `<!-- wb-integration-promote -->`, and names the `wb pr
batch delta` and `wb pr land` commands to run next. A rerun with nothing new
changes nothing.

### REQ: promote-landing

`wb pr land` MUST treat a pull request as a promotion when its body carries
the marker, and then, before merging or enqueueing:

1. refuse `batch-behind-target`, naming `wb integration merge <repo>
   <integration> --to <target>`, when the head does not contain the target;
2. require `--approved-by <comment-url>` naming a comment on that pull
   request whose `Reviewed-Head:` is its current head and whose last
   `VERDICT:` line is landable (REQ batch-lane-gates) (`batch-delta-unreviewed`
   naming `wb pr batch delta`); the review's declared identity must have no
   `unknown` part and a session different from the operator's and from every
   `Wb-Merged-By` session on the walk (`batch-delta-self-review`);
3. pass REQ batch-merge-provenance;
4. land under the repository's own merge policy for its target — the merge
   queue's method when the target has one, an explicit `--merge-method`, or
   otherwise a merge commit when the repository allows one (so the
   integration branch stays an ancestor of the target), else its enabled
   method — with full CI on the target, never updating the branch
   server-side and never arming auto-merge, so what lands is the reviewed
   head (inside the queue's merge-group commit under a merge queue).

After landing, the promotion's head is never retired: it is the long-lived
integration branch. More generally, on every route to its landing tail
(fresh, merge queue, or an already-merged resume) `wb pr land` keeps any head
branch whose commits carry `Wb-Lane` or `Wb-Refresh` merges, or that any pull
request has ever targeted, and says why in the receipt (`head_retained`). A
read that cannot decide keeps the branch.

A pull request without the marker any of whose commits carries a `Wb-Lane`
trailer refuses `batch-block-invalid` (naming `wb integration promote`, which
restores the body) instead of landing under the ordinary rules.


### REQ: legacy-receipt-provenance

An explicit `wb integration adopt-legacy <repository> <integration> --receipt
<path>` validates a schema1 completed direct WB receipt against the complete
ordered remotely published first-parent merge chain. Default dry-run makes no
writes. `--apply` archives a sanitized typed provenance commit comment; it never
rewrites history or claims the old ancestor received a zero-findings review.
Unsigned receipt SHA256 is audit identity, not authorship or approval.

`--legacy-record <commit-comment-url>=sha256:<digest>` supplies exact archived
bindings to delta/promote. Generated promotion inventory is portable: delta,
promote and land re-fetch and verify exact record bytes, repository, candidate,
source/parent chain and identity. URLs are validated before reads. Foreign,
changed, missing, duplicate, unsupported or unaccounted merges fail closed.

Every adopted legacy merge remains visible in FULL in the integration delta,
alongside later fixes. The fresh independent final review must name both
`Reviewed-Head: <head>` and `Reviewed-Legacy-Provenance: <inventory-sha256>`.
Changing the inventory invalidates review. Existing lane review, identity,
current-target, CI and no-auto-merge gates remain mandatory. No provenance
record alone authorizes landing; private receipt bytes are never uploaded.

A valid or malformed typed inventory without the promotion marker is refused
before ordinary approval or landing. If both body markers disappear, complete
comment inventories on unmarked source merges still detect a durable legacy
archive and require promotion; an incomplete/unavailable inventory fails closed.
There is no hidden classification registry: if ALL typed body and remote archive
evidence is erased, WB cannot prove a past adoption and makes no such guarantee.
Ordinary PR review/CI rules still apply. Ordinary unadopted merges with a complete
empty archive inventory retain their existing flow.

Adopter harness/session and optional original merger are bounded 1–128
character ASCII atoms starting with an alphanumeric character and containing
only alphanumerics, `.`, `_`, `:`, `+` or `-`. Model names may additionally use
relative provider/model namespace segments within the same total length bound.
Absolute paths, empty/dot/dotdot model segments, controls, whitespace, oversized
and partial identities are rejected before publication and during portable
validation; identities are never silently rewritten. An arbitrary relative
model identifier cannot reveal whether its words encode private information;
WB makes no such content-deduction guarantee.


## Acceptance Criteria

### AC: bad-pins-refused-together-nothing-changed

**Requirements:** integration-branch-batches#req:batch-source-pins

**Given** three pins: one SHA not on its branch, one whose commit comment
names another SHA, and one whose comment is on another commit
**When** `wb pr batch add` runs
**Then** it exits `2` listing all three refusals and the worktree is
unchanged.

### AC: lane-author-review-is-self-review

**Requirements:** integration-branch-batches#req:batch-source-pins

**Given** a lane whose Work Log claim was made by session S and whose review
comment declares session S
**When** `wb pr batch add` runs
**Then** it refuses `batch-source-self-review`.

### AC: lane-gates-refuse-shape-and-verdict

**Requirements:** integration-branch-batches#req:batch-lane-gates

**Given** pins whose commit is a merge, whose single parent is not in
`origin/<integration>`, whose review has no `VERDICT:` line, and whose last
`VERDICT:` line says `land=no` or `majors=1`
**When** `wb integration merge` runs
**Then** it refuses `batch-lane-not-single-commit` for the first two and
`batch-source-not-landable` for the others, and merges nothing.

### AC: superseded-lane-is-refused

**Requirements:** integration-branch-batches#req:batch-lane-gates

**Given** pins of `lane/t/1`, `lane/t/9` and `lane/t/10` of one task and
`lane/u/1` of another, all on origin
**When** `wb integration merge` verifies the pins
**Then** it refuses `integration-lane-superseded` for `lane/t/1` and
`lane/t/9`, naming `lane/t/10`, and accepts `lane/t/10` and `lane/u/1`.
And when `lane/t/2` appears on origin while the checks for a merge of
`lane/t/1` run, nothing is pushed and it refuses `integration-lane-superseded`.

### AC: local-merge-gates-refuse-unrecorded-and-altered-merges

**Requirements:** integration-branch-batches#req:batch-lane-gates

**Given** local recorded merges of a lane no Work Log records, and of a
conflict-free lane merged with `-s ours`
**When** `wb integration merge` gates the unpublished local merges
**Then** it refuses `batch-lane-unrecorded` for the first (unless this run
merged it from a verified pin) and `batch-merge-tree-mismatch` for the
second, checking and pushing nothing.

### AC: promotion-body-lists-lane-subjects

**Requirements:** integration-branch-batches#req:integration-promote

**Given** recorded lane merges whose lane commits have subjects
**When** `wb integration promote` renders the body
**Then** the lane table is unchanged and a separate list names each lane
with its HTML-escaped subject, so a subject quoting the legacy inventory
marker leaves the inventory parse unchanged.

### AC: clean-merge-checked-and-pushed

**Requirements:** integration-branch-batches#req:batch-construction, integration-branch-batches#req:integration-merge-local-check-push, integration-branch-batches#req:batch-delta

**Given** two reviewed conflict-free lanes
**When** `wb integration merge` runs twice
**Then** origin's integration branch gained two first-parent merge commits
whose second parents are the pinned SHAs and whose trailers name each lane
and review, the local checks ran once, no force-push occurred, the second run
changed nothing, and `wb pr batch delta` prints `integration delta: empty`.

### AC: failed-local-check-pushes-nothing

**Requirements:** integration-branch-batches#req:integration-merge-local-check-push

**Given** a lane whose merge fails the local test check
**When** `wb integration merge` runs
**Then** it stops with `integration-check-failed` and origin is unchanged.

### AC: conflict-stops-and-rerun-continues

**Requirements:** integration-branch-batches#req:batch-conflict-stop-rerun, integration-branch-batches#req:batch-delta

**Given** three lanes where the second conflicts with the first in `a.go`
**When** `add` stops with `batch-conflict` listing `a.go`, the conflict is
resolved and committed with `git commit --no-edit`, and the command reruns
**Then** the first is skipped as already merged, the third merges, and
`delta` shows only the resolution hunk in `a.go`.

### AC: rerun-refuses-a-resolution-without-trailers

**Requirements:** integration-branch-batches#req:batch-conflict-stop-rerun

**Given** a conflicted lane merge left in progress
**When** the command reruns before the resolution is committed, and again
after it was committed with `git commit -m resolve` (dropping the trailers)
**Then** the first rerun refuses `batch-worktree-invalid` and the second
refuses `batch-unrecorded-merge`; nothing is pushed.

### AC: moved-integration-branch-is-never-overwritten

**Requirements:** integration-branch-batches#req:integration-merge-local-check-push

**Given** origin's integration branch moves while the local checks run
**When** `wb integration merge` pushes
**Then** it refuses `integration-moved` and origin keeps the other commit.

### AC: a-recipe-that-ran-nothing-pushes-nothing

**Requirements:** integration-branch-batches#req:integration-merge-local-check-push

**Given** a repository whose local-check recipe runs no check
**When** `wb integration merge` runs with a new lane
**Then** it refuses `integration-check-skipped` and origin is unchanged.

### AC: fix-commit-appears-in-delta

**Requirements:** integration-branch-batches#req:batch-delta

**Given** an integration branch with one non-merge fix commit
**When** `delta` runs
**Then** it shows exactly that commit as `kind: fix`.

### AC: hand-pushed-merge-is-unrecorded

**Requirements:** integration-branch-batches#req:batch-merge-provenance

**Given** an integration branch to which someone pushed a clean `git merge
<unreviewed-sha>`, and separately a lane merge whose review comment was
edited after the merge
**When** `wb pr batch delta`, `wb integration promote` and `wb pr land` run
**Then** delta prints each such merge in full as `kind: unrecorded`, and
promotion and landing refuse `batch-unrecorded-merge` naming the commit.

### AC: promote-opens-one-pr

**Requirements:** integration-branch-batches#req:integration-promote

**Given** an integration branch with two recorded lane merges
**When** `wb integration promote` runs twice
**Then** one pull request into `main` exists whose body lists both lanes,
and the second run changed nothing.

### AC: promote-land-binds-review-and-merge-method

**Requirements:** integration-branch-batches#req:promote-landing

**Given** a promotion pull request
**When** `wb pr land` runs (a) with no `--approved-by`, (b) with a review by
a session named in a `Wb-Merged-By` trailer, (c) after its marker was
deleted, (d) with an independent review of the current head
**Then** (a) refuses `batch-delta-unreviewed`, (b) refuses
`batch-delta-self-review`, (c) refuses `batch-block-invalid`, and (d) lands
it under the repository's merge policy, without arming auto-merge.

### AC: legacy-receipts-preserve-review-and-history

**Requirements:** integration-branch-batches#req:legacy-receipt-provenance

**Given** an exact completed old WB receipt with two original source merges and
a later fix for an ancestor defect
**When** adoption dry-run and apply, delta, promote and land execute
**Then** dry-run writes nothing, apply archives only safe provenance, both full
legacy diffs plus the later fix remain visible, and landing requires a fresh
independent review of the exact head and inventory, current target and full CI.
A changed/foreign/deleted record, incomplete chain or unreviewed inventory fails
closed without mutation or fake historical approval.

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/feature-specification*
