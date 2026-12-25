# Mechanical worktree merge

Use the receipt-backed command when source worktrees are clean, validated, and
compatible enough that no behavioral judgment or conflict resolution is
expected.

```sh
wb worktree merge <source-worktree...> --route auto --cleanup --format json
wb worktree merge prepare <source-worktree...> --target main --progress --format json
wb worktree merge land <candidate-worktree-or-receipt> --route auto --progress --format json
wb worktree merge resume <candidate-worktree-or-receipt> --progress --format json
wb worktree merge revert <landing-receipt> --route auto --progress --format json
wb worktree merge acknowledge-landed-failed <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-missing-cleanup <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-target-absorbed [merge-receipt...] --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-stranded-landing <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-attested-landing <merge-receipt> --apply --actor <person> --reason <reason>
wb worktree merge acknowledge-absorbed-conflict <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-retired-prepare-candidate <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-retired-publication <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-retired-unpublished-validation-failure <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge acknowledge-unpublished-conflict <merge-receipt> --actor <operator> --reason <reason>
wb worktree merge acknowledge-unpublished-conflict <merge-receipt> --actor <operator> --reason <reason> --apply --expected-proof-id <dry-run-proof-id>
wb worktree merge acknowledge-receipt-collision <merge-receipt> --expected-receipt-sha256 <sha256> --expected-immutable-claim-sha256 <sha256> --expected-target <sha> --expected-candidate <sha> --expected-current-source <sha> --expected-historical-refresh-source <sha> --apply --actor <operator> --reason <reason>
wb worktree merge adopt-published-candidate <unlanded-receipt> <pull-request> --apply --actor <operator> --reason <reason>
wb worktree merge seal-validation-failed <merge-receipt> --apply --actor <operator> --reason <reason>
wb worktree merge supersede-validation-failed <merge-receipt> <replacement-worktree> --apply --actor <operator> --reason <reason>
wb worktree merge correct-self-supersession <merge-receipt> <replacement-worktree> --expected-supersession-sha256 <sha256> --expected-immutable-claim-sha256 <sha256> --apply --actor <operator> --reason <reason>
wb worktree merge prepare-published-forward-repair <failed-merge-receipt> <current-source-worktree...> --expected-receipt-sha256 <sha256> --expected-immutable-claim-sha256 <sha256> --expected-supersession-sha256 <sha256> --expected-current-target <sha> --expected-source-sha <sha> --apply --actor <operator> --reason <reason>
wb worktree merge prepare-conflict-replacement <conflict-receipt> <receipted-source-worktree...> --expected-receipt-sha256 <sha256> --expected-immutable-claim-sha256 <sha256> --expected-current-target <sha> --expected-source-sha <sha> --apply --actor <operator> --reason <reason> --progress
```

Bare `wb worktree merge <source-worktree...>` performs both phases. Prepare
creates a dedicated integration worktree and receipt without changing the
canonical target or source worktrees. Other agents may rebase onto the exact
candidate SHA while landing waits.

Progress is rendered on stderr when attached to a terminal. AI agents running
through a non-terminal tool should pass `--progress`; terminal JSON remains the
only stdout payload, while stage transitions, check observations, elapsed time,
and the next bounded poll stay visible on stderr. `--non-interactive` alone
keeps terminal-only progress disabled.

Prepare validates the candidate first — unless this call resolves the
pull-request route and the target's required-check policy is authoritative,
non-empty, and fenced by a server-enforced strict up-to-date policy, in which
case local validation is deferred to that CI instead of running twice (once
locally, once again in CI): the receipt records a `validation_deferral`
(route, exact candidate SHA, reason) and `validation.status` is `skipped`.
`land`/`resume` resolve the route once per call and reuse that same decision
for every validation site in the call and for the publish/landing guard that
follows them, so a route resolved as `pr` and deferred can never be published
on a route a later call resolves as `direct` — pass `--route direct` (or let
an unprotected target resolve `auto` to `direct`) to force it. `--validate-locally`
and `--allow-unfenced` both restore the old unconditional local-validation
behavior for one call — a stale deferral recorded by an earlier call is
re-validated locally, never silently accepted, before that call publishes or
merges. A standalone `wb worktree merge prepare` (no later `land` call of its
own to resolve the route) validates locally by default for the same reason —
dependent agents consume its exact candidate SHA directly — unless this call
itself passes `--route pr`. A deferred candidate's wait never re-judges its
required checks: CI's required checks, as GitHub branch protection evaluates
them, are the gate, exactly as for any other candidate. A required check that
GitHub itself counts as satisfied while never actually running ("skipped" or
"neutral") still lands — GitHub branch protection judged the head landable —
but the candidate/PR phase records a non-blocking `deferred-validation-check-skipped`
finding naming it, in both the text output and the receipt/JSON; it never
refuses and never waits longer because of it, and it is never evaluated again
on the later post-target phase. Pass `--validate-locally` to force a real
local run instead of deferring. When every configured candidate check passes,
the receipt says the target baseline was not needed.
When a candidate check fails, WB validates the exact target snapshot and
permits only equivalent pre-existing failures. Repositories may declare safe
process-isolated Go test packages in `.wb/quality.yaml`; merge validation
consumes that tracked policy.

If `origin/<target>` advances before an unpublished candidate lands, WB rebases
the isolated candidate onto the exact new target, records both before/after SHA
pairs, and reruns validation. A conflict aborts the rebase without touching any
source. Once a candidate is published in a PR, WB never rewrites that history
by rebasing or force-pushing it; instead `prepare` (with the same sources),
`resume`, and `land` refresh it in place: they merge the freshly fetched
target directly into the published head (any candidate advance already
recorded via a separate published-candidate descendant is merged onto in the
same way), record a `target_refreshes` entry with the before/after target and
candidate SHAs, re-validate the exact resulting candidate SHA, and
fast-forward push the same PR branch -- never a force-push. A merge conflict
while refreshing leaves the receipt in `prepare`/`conflict`, names the
conflicting paths, and never pushes; a validation failure after a clean merge
leaves the receipt `validation_failed` in the `land` phase, also without
pushing. Resuming a published receipt whose target has not moved is a no-op:
no merge, revalidation, or push runs.

`--route auto` direct-pushes only when authoritative GitHub branch and ruleset
evidence permits it; otherwise it uses a pull request. A merge-queue target
always takes the pull-request route, which enqueues the exact candidate and lets
GitHub's queue merge it (`--route direct` is refused there). PR text comes from the exact candidate commits. Both routes
wait for exact-head evidence, verify the fetched remote target receipt, and
fast-forward a clean canonical checkout already on the target.

Once a candidate is published on the PR route, the exact-head wait and the
merge itself are driven by the same engine `wb pr land` uses
(`awaitLandablePullRequest` / `mergeOrAdoptAutoMerge`), not a bespoke
wait-then-`gh pr merge` sequence. GitHub auto-merge is armed on the published
head before the wait starts, unless arming would bypass a guard (rewriting the
branch, or the target having no server-enforced strict up-to-date policy
without `--allow-unfenced`) — see `AutoMergeArmed` on the receipt. If the
target advances while checks are pending, WB asks GitHub's own
`update-branch` endpoint to merge the target into the published head — a
different mechanism from the pre-publish `target_refreshes` refresh described
above, which WB drives locally before a candidate is published. Every
successful update-branch merge advances the receipt's `TargetSHA` to that
merge's own target-side parent (and records the same before/after pair in
`target_refreshes`) *before* the local candidate worktree is fast-forwarded —
a dirty or missing worktree never blocks recording that the update already
happened server-side. Getting this wrong would make WB attribute every pull
request main absorbed in the meantime to this candidate's own landing. If WB
was not present when GitHub performed the update-branch merge (a crash, a
kill, or a lost connection), `resume` adopts it from the pull request's
current head alone once it proves that head's first parent is the recorded
candidate, its second parent is an ancestor of the current remote target, and
its tree matches an ordinary merge of the two — never merely because the head
changed. A landed pull request is accepted as this candidate's landing
whatever exact head GitHub reports having merged (a foreign push while
auto-merge was armed, or an update-branch this receipt never got to record),
provided that head is proven to descend from the recorded candidate: resume
never strands an already-landed change behind a conflict receipt merely
because its recorded head is stale. `MergedBy` on the receipt names "github
auto-merge" when GitHub performed the merge without a WB invocation waiting
on it.

Cleanup is opt-in with `--cleanup` and occurs only after the remote receipt,
post-target checks, and required canonical synchronization. On interruption,
run the receipt's exact `resume_args`. A landed failure retains before/after
target identities; `revert` creates and lands a forward inverse candidate and
never resets or force-pushes shared history.

A revert that cannot be prepared, also one started by `--on-failure revert`,
leaves the receipt unchanged: it still records the landing. If a worktree was
left behind, the error names it. Remove that worktree before you try again:

```sh
wb worktree abort revert-<receipt-id> --disposition discarded --remote --apply
```

If the revert conflicts, running it again gives the same conflict until the
target changes. Prefer a forward repair (see below) then.

A revert is refused, and nothing changes, when the recorded landing may hold
commits from someone else, for example because the target moved while the
candidate landed. Revert your own commits by hand on a new branch then.
WB cannot see one case: you merged a later target into the candidate by hand,
and someone else pushed that candidate straight to the target. Read the diff of
the prepared revert before you land it then.

When the candidate branch was pushed but no pull request was opened, run
`merge resume`: it opens the pull request, or records the one that someone
opened, merged or closed for that head. It never opens another one after a
person closed the first, and it pushes nothing when the branch was moved or
deleted since. When an open or merged pull request on the branch is for another
head, or GitHub does not answer, it changes nothing and says what it found. A
closed one for another head is ignored. If a source
advanced meanwhile, open the pull request yourself, run `merge resume` to record
it, then `merge prepare`.

After `merge resume` recorded a closed pull request, `merge prepare` with the
same sources publishes the work again. Do that only when that is the intention.
To give the work up, remove the remote branch, then run
`merge acknowledge-retired-publication`.

When a candidate worktree was deleted without WB, run `merge prepare` with the
same sources, or `merge revert` for a revert. WB starts a new candidate from the
current target and keeps the old commits on a local branch named
`<candidate-branch>-lost-<time>`. While the candidate branch is still on the
remote, WB refuses and says what to settle or remove first.

Resuming a `prepare/validation_failed` (or interrupted `prepare/preparing`)
receipt re-runs candidate validation for the exact candidate SHA before doing
anything else, using the receipt's stored validation timeouts unless
`--prepare-timeout`/`--check-timeout`/`--shard-attempt-timeout` explicitly
override them; it never treats a stale failure as an automatic pass. Resuming
a receipt that is already in the land phase — an open pull request or a
direct-push target already recorded — behaves the same way whenever its
candidate has moved past the SHA that was last proven or published: a
`validation_failed` status, a validation report recorded against a different
revision, or a validation identity that no longer names the exact candidate
SHA all trigger the same exact-candidate re-validation before any push,
skipped only when `--stop-before-merge` already re-validated the preserved
candidate earlier in the same call, or when the candidate has already been
pushed at its exact current SHA to a recorded pull request (that push's own
remote-CI proof stands).
Every publish and landing transition — pushing the candidate branch, a direct
push of the target, opening or adopting a pull request, and merging it — then
passes through one guard that refuses unless the receipt has left
`validation_failed` for that exact candidate and the recorded validation
identity still names that exact SHA, naming the candidate and its validation
status and pointing back at `wb worktree merge resume <receipt>` to
re-validate. The only carve-out is an already-published candidate whose
recorded `PublishedCandidateSHA` still names the exact current candidate SHA
and whose status has not itself reverted to `validation_failed`: that push's
pre-push gate and the remote CI checks that followed are the proof, not a
repeated local validation. It does NOT cover an advance — once the candidate
SHA moves past `PublishedCandidateSHA`, the new head is unproven and must
pass through the land-phase re-validation above before this guard will ever
let it publish.

After a verified batch landing, WB uses the exact source commits preserved in
the candidate merge graph to find their pull requests. It closes an open source
pull request only when its current head still equals that exact commit and its
base repository and branch still equal the landed target. The landing receipt
records the observation, and an idempotently marked comment links the source PR
to the batch PR and landing commit. An advanced head or changed base stays open.

If a legacy landed cleanup removed every receipted worktree and local and
remote branch but failed to retain terminal Work Log evidence, first run
`acknowledge-missing-cleanup` without `--apply`. It re-fetches the exact remote
target, proves the receipted landing is still contained, and checks every exact
asset is absent. Applying with an actor and reason writes a separate immutable
acknowledgement. A subsequent `merge resume --cleanup` revalidates the receipt,
target ancestry, acknowledgement, and absent assets before completing. It never
creates replacement Work Logs or weakens cleanup for live or partial assets.

A non-complete receipt whose every recorded source, candidate, and landing
commit is already an ancestor of the freshly fetched remote target has nothing
left to land, for example a `prepared` candidate later merged through an
ordinary pull request. `merge prepare` and `land` no longer stay refused behind
it: the lane scan proves that ancestry, writes an immutable
`<receipt>.<sha12>.target-absorbed.ack.json` bound to the receipt's exact
bytes, and moves on without rewriting the receipt. Live heads of the
candidate branch, local and remote, must be on the target too, so work
committed on the candidate after prepare keeps the lane. A landed receipt
qualifies only once post-target CI passed for its exact landing commit and it
has been untouched for 15 minutes. When the receipt never recorded a
conclusion for that CI (still pending or empty, for example a required check
that is path-filtered, event-limited, or added after the landing), WB
re-observes the exact landing under land's own post-target rule, each
observation bounded to about two minutes, dry runs included. A pass releases
the receipt and a failure keeps it. A landing pending only because required
checks never registered on it, with every check that did register passed or
skipped, may rest instead on the target it was proved absorbed into: that
target must strictly descend from the landing, pass a non-empty required-check
policy, and pass every check that ran on the landing. The acknowledgement
records what WB observed as `post_target_checks`. Only `merge prepare`'s
pre-lock lane scan and `acknowledge-target-absorbed` observe; the post-lock
scan honors only an acknowledgement already recorded. Failed landing checks,
`checks_failed` receipts, and direct-route CI deferrals never take this
route. A failed fetch, a missing object, or an
unwritable acknowledgement keeps the lane blocked as before. `preparing` and
`landed_post_target_ci_failed` receipts are never released this way, and a
squash- or rebase-merged pull request never proves ancestry, so its receipt
still needs an explicit acknowledgement. `acknowledge-target-absorbed` runs the same proof ahead of the next
lander, for named receipts or the whole report store; it is a dry-run unless
`--apply` is passed with `--actor` and `--reason`, which every written
acknowledgement records.

When post-target CI fails but a forward fix is preferable to a revert, commit
the fix on the same preserved source and rerun `merge prepare`. WB accepts only
an additive source advance, proves the fetched target still contains the failed
landing, and proves the prior candidate either by graph ancestry or by exact
tree equality with its receipted squash landing. It then advances the retained
candidate without rewriting published history, records the failed attempt in
`forward_repairs`, and opens a fresh PR.
Do not edit or terminalize the failed receipt by hand.

If a `prepare/conflict` receipt lost only WB's publication fields after its
candidate was externally pushed and an open pull request was created, use
`adopt-published-candidate` before retrying prepare. First run it without
`--apply`; apply only after it proves the exact receipt repository, target,
candidate branch and SHA, active claims, clean worktrees, and remote branch.
It writes an append-only acknowledgement, never force-pushes or rewrites the
receipt. A normal prepare can then consume that proof when one source advances
cleanly by descent, preserving the published predecessor and pull request.

For the narrow historical shape where a failed `prepare/conflict` receipt has
an empty candidate SHA, its clean candidate worktree still sits exactly at the
receipt target SHA, and that recorded target branch was deleted after the same
commit reached the repository's current default branch, use
`acknowledge-retired-prepare-candidate` first without `--apply`. It requires
the exact unchanged receipt bytes, a complete source identity distinct from the
candidate (without claiming those sources landed), an unpublished candidate
branch, the absent recorded target ref, and fresh ancestry of both the candidate
and acknowledgement's default target SHA into the current default target. The
append-only sidecar permits only that exact current-layout candidate to be
adopted; ordinary cleanup repeats the fresh-default and unpublished-candidate
proof before removal. It never rewrites the failed receipt and does not free or
terminalize the historical merge lane.

For the one audited preparing-receipt collision recovery, use
`acknowledge-receipt-collision` only with all six explicit expected digests and
revisions. It writes only the append-only acknowledgement beside the receipt;
the historical `validation_failed` state is an operator assertion because the
pre-mutation receipt bytes are unavailable. Normal prepare stays blocked after
that acknowledgement and the audited rebatch path rechecks it before use.

An explicit `prepare --rebatch-receipt` may replace an exact open, published,
unlanded candidate after the target advances by proven fast-forward ancestry.
The source set must still add a distinct branch and retain every original
source by ancestry. Candidate/ref drift, a closed or merged PR, target rewind
or divergence, and landed candidates remain refusals. The replacement starts
from the freshly fetched target and its append-only acknowledgement records
both target SHAs; the original receipt and candidate stay unchanged. An
unpublished prepared receipt still requires an unchanged target. Because the
PR route now arms GitHub auto-merge (see above), a rebatch that replaced a
published candidate closes the superseded pull request itself
(`gh api --method PATCH .../pulls/{n} -f state=closed`) before the
acknowledgement is persisted, and records it as `ClosedPullRequest` on the
acknowledgement and `SupersededPullRequest` on the replacement receipt — an
armed old PR left open could otherwise land its now-stale candidate alongside
the replacement. If closing fails, the rebatch refuses rather than proceed;
this is retirement of a superseded PR, not the disarm-on-red that stays
forbidden.

When a historical prepare `validation_failed` receipt (such as Yardius) or a
land `landed_post_target_ci_failed` receipt (such as Contactus) is stale but
its clean candidate is proved by the immutable Work Log base, every exact clean
receipted source, and the exact freshly fetched remote target to have already
landed, use `acknowledge-landed-failed`. A post-target CI acknowledgement also
requires the receipted landing and failed exact-head CI result. It writes a
separate audited acknowledgement and frees the merger lane for a fresh forward
repair without changing the historical receipt or Work Log. A candidate or
landing that is not an ancestor of the current target, a missing active claim,
or any dirty/drifted receipt/source identity refuses closed; branch names,
patch similarity, and PR state are never substitutes for the ancestry proof.

A `landed_post_target_ci_failed` receipt whose source checkout an applied WB
cleanup already retired, while the merger's own candidate checkout survives,
cannot use the live-source proof, and `resume` only re-observes the red landed
head, which never changes. `acknowledge-landed-failed` accepts that retired
source only through its exact applied cleanup record (same repository, target,
task, path and branch, worktree and branch gone), its sealed terminal Work Log
claim base, and fresh proof that the current remote target contains the cleaned
head, the source and the landing. It also requires the failure to be
superseded by green: the current target head must be a strict descendant of the
failed landing whose exact-head checks pass, and every check the receipt
recorded as failed must have executed and passed there (a skipped rerun, or a
head with no checks at all, proves nothing). The dry run already observes
GitHub for up to two minutes. Only this partially retired state needs the
green proof: with the source checkout gone there is no live custody evidence
left, while the other forms still prove the exact clean source and candidate.
A target still at the failed landing, or a pending or red superseding head,
refuses (wait with `wb ci wait
--repo <owner/repo> --target <target> --head <head>`, then retry). The
acknowledgement records the actor, reason, cleanup report digest and the
superseding head's check result. A source removed without a WB cleanup record
refuses closed: absence is never evidence.

Sealed terminal Work Log reads stay fail-closed for the task being proved. A
malformed pull-request binding that belongs to a *different* task in the same
effort is skipped with a `wb: warning: skipped malformed pull request binding
<file> of task <task> ...` line on stderr instead of blocking every task that
shares the effort. `wb pr create` now refuses to record a binding without a
real PR URL and number, so gh notice text can no longer be stored as one.

The legacy prepare `validation_failed` shape that omitted `candidate.SHA` has
a narrower compatibility proof: correlate its immutable validation revision,
require that historical revision on the fresh remote target, and preserve the
same clean claimed checkout at that revision or a proven descendant. Every
missing source requires an authenticated WB terminal cleanup at its exact final
head, original-source ancestry, and a freshly verified merged PR. A separate
digest-bound identity and landed acknowledgement are both required by lane
readers. A newer preserved checkout is never declared landed or retired by
this acknowledgement. Missing, contradictory, changed or corrupt evidence
refuses closed; supersede and unpublished-failure policies remain unchanged.

When a non-terminal land receipt is stuck because its own landing-result read
failed on I/O or environment error -- most commonly because the candidate
worktree was already removed before a resume could confirm the server
landing -- resume first: it now proves the already-merged PR remotely and
continues target checks and cleanup without that worktree. For an audited
append-only recovery that must leave the historical receipt unchanged, use
`acknowledge-stranded-landing`. It never reads or
requires the candidate or any receipted source worktree. It proves, using
only GitHub's own remote state, that the receipted pull request reports
MERGED at the exact receipted candidate head or a strict descendant, that a
descendant retains the candidate by ancestry, that the server merge commit,
observed head, and receipted candidate are contained in the freshly fetched
current remote target, and that the receipted candidate still contains its
own recorded pre-merge target. It accepts only a recoverable land receipt that never
recorded a landing SHA but did publish an exact candidate in a pull request; a
receipt that already has a landing SHA is `acknowledge-landed-failed`'s
territory instead. It writes a separate audited acknowledgement and frees the
merger lane without changing the historical receipt or Work Log. A pull
request that is not proved MERGED, or a merge commit or candidate not proved
contained in the current remote target, refuses closed.

When `acknowledge-stranded-landing` correctly refuses because GitHub reports
the pull request MERGED but WB cannot prove its content landed -- the head was
rebased and narrowed before merging, or a file the candidate changed was later
renamed on the target (PR #1070, 2026-12-06) -- a named person may release the
lane with `acknowledge-attested-landing`. This is a human attestation, not a
proof. WB still requires a non-terminal pull-request-route land receipt the
stranded verb would accept, GitHub reporting the pull request MERGED into
exactly the receipted target with a merge time and merge commit, and the
freshly fetched exact target containing that merge commit. `--actor` (a named
person, never an automated WB actor) and `--reason` are always required, and
nothing is written without `--apply`; the dry run prints exactly what would be
recorded. The record holds computed evidence only: the pull request number,
merge commit, merged head, candidate, receipted and fetched target SHAs, and
every path the candidate changed with whether its candidate-side blob is
`present`, `absent`, or `differs` at that path on the target. That comparison
is whole-blob and informational -- `differs` means not byte-identical, not that
the change is missing -- and it never gates the attestation. The immutable
acknowledgement is bound to the receipt's SHA-256, and every lane reader
revalidates it and honours it exactly as a stranded-landing acknowledgement.

When an old prepare `validation_failed` candidate did not land and its source
was later squash-landed, `seal-validation-failed` can prepare the narrow
ancestry-only replacement required by `supersede-validation-failed`. It starts
at the freshly fetched target and adds only the immutable failed-candidate claim
base, receipt target, current target, and exact clean receipted source heads via
a no-content merge. The final tree must equal the fetched target tree exactly;
all roots must be ancestors; every mutable boundary is rechecked. The operation
is dry-run by default and requires an audited actor and reason to apply. It does
not change the failed receipt or any existing Work Log and does not itself
supersede the receipt.

When an old unpublished prepare `validation_failed` or `conflict` candidate did
not land and diverges from its replacement, use `supersede-validation-failed`.
It admits only those prepare failure states and only when the old immutable candidate claim base,
receipt target, freshly fetched current target, and every exact clean receipted
source are ancestors of one exact clean replacement worktree with an active
claim. The old failed candidate itself is deliberately not required to be an
ancestor. WB writes a receipt-hash-bound append-only supersession artifact;
it never rewrites the failed receipt or either Work Log. Missing ancestry,
claim identity, clean worktree, or receipt integrity refuses closed.
If an unpublished conflict candidate has advanced to a clean strict descendant,
WB records that observed commit in the supersession and requires the replacement
to contain both the receipted candidate and the observed descendant.
For the legacy unpublished-conflict shape whose receipt omitted the candidate
SHA, WB derives it only from the exact clean active-claim candidate worktree,
proves it contains the receipt target and every receipted source, and proves it
is neither published nor landed. Apply stores that correlation in a separate
receipt-hash-bound identity sidecar before storing the supersession; global lane
scans require both sidecars and fail closed if either is missing or altered.

When an unpublished prepare `conflict` receipt is stuck because every one of
its receipted source worktrees is already gone -- so neither resume nor
`prepare-conflict-replacement`/`supersede-validation-failed` can recover it,
since both require an exact clean receipted source worktree to still exist --
use `acknowledge-absorbed-conflict`. It proves, source by source, that each
receipted source's exact content is already reachable from the freshly
fetched current remote target: either the receipted source SHA is a graph
ancestor of that target, or path by path relative to its merge-base with the
target: an identical blob there (an unrelated later commit landed the same
content), or, automatically for a `*.jsonl` append-only ledger path, every
line the source added relative to the merge-base present verbatim as a line
in the target's copy (`lines_absorbed`, with per-path added/matched line
counts recorded in the sidecar). A root `go.mod`/`go.sum` pair may instead
be proved by strict monotonic dependency upgrades: the require set and all
non-version module directives remain unchanged, and checksum-line churn is
limited to the upgraded versions. This pair is recorded together as
`go_dependency_upgrade`; unrelated module or checksum changes refuse closed.
If the conflict receipt has no candidate SHA and its candidate worktree is
also gone, WB uses the canonical clone to resolve immutable Git objects,
but refuses while any receipted local source/candidate branch still exists
or the candidate branch is published remotely. Repeatable `--derived-path <path>` audits an
operator exclusion for one known generated-index shape -- exactly
`README.md` nested anywhere under a repo-root `spec/` directory
(`spec/**/README.md`) -- and only when that exact path also exists on the
fetched target; every other shape, or a path absent from the target, refuses
closed. Every excused path is recorded in the sidecar alongside the actor and
reason, and both the dry-run and applied reports list them. It never reads or
requires a receipted source worktree, never rewrites the historical receipt
or any Work Log, and never deletes a preserved, unpublished candidate
worktree. It writes a separate audited acknowledgement and frees the merger
lane for a fresh candidate. A source worktree that still exists, a receipt
that already published a candidate or recorded a landing SHA, an invalid or
absent `--derived-path`, or any path whose content cannot be proved reachable
refuses closed.

When a conflict/`validation_failed`/`checks_failed` receipt that once
published a candidate is stuck because its target advanced past that
candidate after publication -- WB's own "refusing to rewrite the published
branch without force-push" refusal repeating on every resume -- and the
operator has since closed the stale pull request without merging it and
deleted its remote branch, use `acknowledge-retired-publication`. It requires
the preserved candidate worktree (for read-only git object resolution) and
proves, from a fresh `gh pr view` read and a freshly fetched current remote
target, that the exact published pull request is CLOSED with no merge
commit (a proved MERGED pull request refuses closed, pointing at
`acknowledge-stranded-landing` instead), that the candidate branch carries no
remote ref, and that neither the published candidate SHA nor the preserved
candidate SHA is reachable from the current target. It never rewrites the
historical receipt or any Work Log, and never deletes the preserved candidate
worktree. It writes a separate audited acknowledgement and frees the merger
lane: a subsequent `wb worktree merge prepare` of the exact same sources
supersedes the stuck receipt under a fresh successor operation, integration
branch, and empty pull request, rather than resuming the retired publication.

When a prepare/`validation_failed` receipt never published or landed, but its
immutable receipt still blocks a different source set from using the same
repository target lane, use `acknowledge-retired-unpublished-validation-failure`. WB
requires the candidate branch to be absent from the remote, proves the
candidate is not reachable from the freshly fetched target, and requires every
receipted source to remain clean, exact, and actively claimed. The append-only
acknowledgement retires only the failed merge attempt; it does not delete or
rewrite the candidate, source worktrees, branches, receipt, or Work Logs.
A pull request still OPEN or proved MERGED, a candidate branch that still
carries a remote ref, or a candidate already reachable from the current
target refuses closed.

For a historical `land/conflict` receipt with a nonempty candidate SHA, no
recorded publication or landing, and all source and candidate checkouts still
intact, use `acknowledge-unpublished-conflict`. Preview with `--actor` and
`--reason`, inspect the proof ID, then repeat with `--apply --expected-proof-id`.
Every checkout must be clean at its exact receipted HEAD, in the correct
canonical repository, with its immutable active claim and no live owner. WB
checks the remote candidate ref is absent and fetches the exact target, which
must contain the historical target and exclude the candidate. Any changed
receipt, claim bytes, or target invalidates the reviewed proof. An immutable
sidecar releases only that historical receipt's lane claim; it proves neither
landing nor cleanup eligibility. Prepare an independent landing afterward.
The original receipt and every branch, checkout and Work Log are preserved.
Rebatched candidates are included through the authenticated predecessor receipt
and rebatch acknowledgement chain. Every prior candidate needs its exact clean
checkout and immutable claim. Unpublished predecessors require absent remote
refs and PR history. Published predecessors require the recorded supersession,
one fresh CLOSED/unmerged PR snapshot with exact repository, target, branch and
head identity, and the exact surviving remote ref. Their publication is recorded
as closed superseded custody, rather than described as unpublished. All chain
receipt and acknowledgement hashes participate in the reviewed proof ID.
A source claim may use a predecessor candidate as its base only when both its
base branch and immutable base SHA exactly match that authenticated lineage.
Its source HEAD must still contain that base, and every predecessor checkout,
claim and publication proof remains required. Current and prior candidate
claims keep their target-base requirements; other non-target source bases refuse.

If a historical supersession acknowledgement incorrectly named the failed
candidate as its own replacement, do not edit it. Use
`correct-self-supersession` only with the exact existing acknowledgement and
immutable-claim SHA256 values plus a distinct replacement. It creates one
hash-pinned correction artifact; missing, malformed, tampered, or conflicting
corrections leave the self-supersession ineffective and refuse closed.

When that exact self-supersession is the only reason a distinct replacement
cannot yet be prepared, `prepare-published-forward-repair` is the sole cycle
breaker. Pin the immutable failed receipt and claim, the corrupt acknowledgement,
the exact current target, and every current source. WB reads receipted and
source-refresh tuples from the immutable receipt as historical DAG roots; they
need not remain live worktrees. Each supplied source is instead checked as an
exact clean WB-managed current worktree with an active claim and pinned HEAD.
It creates a new clean candidate only after proving every historical source,
claim base, target, and current source is an ancestor; it writes no merge
receipt and never changes the historical receipt, claim, acknowledgement, or
collision evidence. Pass its candidate only to `correct-self-supersession`;
normal `prepare` remains blocked.

When an unlanded conflict receipt still owns the lane that a replacement needs,
use `prepare-conflict-replacement`. Pin the immutable receipt and claim, the
fresh target, and every receipted source in receipt order. It admits only an
unpublished clean conflict candidate; an observed strict descendant is retained
as a required root. The command creates no receipt or acknowledgement, so pass
the resulting candidate to `supersede-validation-failed` to append the only
lane-releasing transition. Use `--progress` for heartbeat updates during long
Git operations while JSON output remains stable.

For an exact historical failed post-target CI PR receipt with every recorded checkout, worktree registration, and local/origin branch absent, preview `wb worktree merge acknowledge-landed-failed <merge-receipt> --legacy-removed-pr`. This opt-in variant authenticates the exact merged PR head, recorded landing and base, source ancestry and fresh target containment under the lane lock. It binds the original receipt bytes in a separate audit acknowledgement and preserves failed CI; it neither certifies terminal cleanup nor creates Work Log evidence. Apply only with `--apply --actor <operator> --reason <reason>` after the preview succeeds.
