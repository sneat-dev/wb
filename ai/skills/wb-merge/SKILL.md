---
name: wb-merge
description: >-
  Land one or many completed WB worktrees into the default or a named target branch. `wb worktree land` (alias `wb land`) is the fast path, `wb pr create` pushes and opens one worktree's pull request (committing too when asked), and `wb pr land` lands an open one. Use whenever work is ready to merge, integrate, land, finish, deliver, drain a batch, push to main, open or merge a PR, resume an interrupted merge, repair failed post-target CI or prepare a forward revert, and before committing and pushing a worktree's change by hand.
---

# WB merge

## Waiting for something to happen

**Asynchronous waiting rule.** Do not write an ad-hoc polling loop for pull
request, CI, agent, or operation state that WB already observes. Use the WB verb.
Fall back to polling the provider directly only when WB cannot express the
condition, and report that gap rather than normalising the workaround.

**Run it in the foreground unless you have queued work.** A foreground wait
renders in the harness like any other command, with a live elapsed timer, so a
human can see that the session is waiting rather than stopped — and can move it
to the background themselves when they would rather the agent kept working.
Choosing background up front takes that decision away and makes the wait
invisible unless someone goes looking for it.

Background it only when there is genuinely other work to do meanwhile, or when
the wait exceeds the harness's foreground ceiling (about ten minutes). Fleet CI
runs in roughly eight, so most single waits fit in the foreground.

```sh
wb wait pr sneat-dev/wb#581 --until checks-settled
```

Several targets take one waiter, not one process each. The wait ends when every
target is settled, so a busy target cannot end it while a quiet one is still
running:

```sh
wb wait pr sneat-dev/wb#581 sneat-co/backstage#491 --until changed
```

Targets are named the way you already hold them — `owner/repository#number` or a
pull request URL. WB resolves each base branch and exact head itself; no SHA has
to be discovered first.

Pending exits 1 and prints a `resume:` line naming only the targets still
pending. Run that line again; do not re-observe what already settled.

When a head is red, the output carries the failing file and line, or a bounded
log excerpt when GitHub annotated nothing — so a failure does not cost a second
round of downloading logs.

A delegated wait goes quiet by design, which makes a waiting session look like
a stopped one. Ask what is outstanding:

```sh
wb wait list
```

A waiter whose process died is reported as `stale` rather than hidden — that is
the case worth seeing, because nothing is watching for that event any more.

`wb wait` only reports. It never merges, and it is not merge evidence.

### Which waiting verb

`wb wait --help` lists everything WB can wait for. One place, so there is
nothing to remember:

| Situation | Verb | Older spelling |
|---|---|---|
| Wait for checks, then land the PR | `wb pr land <owner/repo#n>` | — |
| Open a PR for this worktree | `wb pr create` | — |
| Commit, push, open and land in one call | `wb pr create --add … -m … --land` | — |
| Push a follow-up fix on an open PR or `wb/integration/...` branch and wait for CI | `wb git commit -m … && wb git push --wait` | — |
| Just tell me when a PR moves | `wb wait pr <owner/repo#n>...` | — |
| Merge evidence for an exact head SHA | `wb wait checks --repo … --head …` | `wb ci wait` |
| A dispatched agent run finishing | `wb wait agent <agent-id>` | `wb agent await` |
| A durable daemon operation finishing | `wb wait operation <id>` | `wb daemon operation wait` |
| What am I waiting for right now? | `wb wait list` | — |

`wb pr land` never arms GitHub auto-merge: it waits for the required checks
itself and merges the reviewed head with the head SHA as a lease, so WB makes
no merge write unless a `wb pr land` run is alive when the checks go green (an
auto-merge someone else enabled, or a merge-queue entry, can still merge). It blocks
until the checks settle or `--timeout` (default 45m) runs out, so run it in the
background when CI may outlast the harness's ~10-minute foreground ceiling. A
PR that is behind its target is brought up to date through update-branch
rather than refused. After another PR lands ahead of yours, rerun `wb pr
land`; never merge `main` by hand to catch up.

```sh
wb wait checks --repo acme/app --target main --head 0123456789012345678901234567890123456789 --json
wb wait agent agt-0123456789abcdef
wb wait operation op-0123456789abcdef
```

The older spellings still work and run the same code — they are the same
command reached by a different name, not a copy. Prefer the verb-first form in
new work so the next reader finds the rest of the family.

Note which is which: `wb wait checks` is the authoritative exact-head receipt
used as merge evidence. `wb wait pr` reports and is **not** merge evidence.

To wait for one workflow or job (a release, a deploy, a single job) instead of
every check on the head, add `--workflow <name>` or `--check <pattern>`
(repeatable, exact name, or a glob where `*` matches any run of
characters — including `/` — and everything else is literal) to
`wb wait checks --repo … --head …`:

```sh
wb wait checks --repo acme/app --target main --head 0123456789012345678901234567890123456789 --check "release-*" --json
wb ci wait --repo acme/app --target main --head 0123456789012345678901234567890123456789 --check "release-*" --json
```

An exact `--check` waits only for that one job (every exact pattern given
must match before the wait can pass, and so must every `--workflow` name —
and when both flags combine, each named workflow needs a job matching the
`--check` patterns too); a `--check` glob and `--workflow` each wait for
their owning Actions run to finish, since either could still match a job —
for example one gated by `needs:` — that has not registered yet. While
`--check` is active, any other still-registering run on the head with no job
yet is also held open, but only among the workflows an active `--workflow`
filter itself allows. A selected job GitHub reports `skipped` is pending
while its owning run has not yet concluded, fails once that run concludes
failure (including a skip caused by an unrelated sibling job's failure in
the same run — this fails closed on purpose), and a selection that is
*entirely* `skipping` fails even once the run concludes non-failure (a
`workflow_run` job gated on the prior run's success, after that run failed).
Never hand-roll a `gh run list` / `gh api` polling loop to watch one workflow
or job. See `references/ci-polling.md` for the full filter contract and why
a filter matching nothing is never a vacuous pass; never pass
`--workflow`/`--check` to `wb pr land` or a worktree merge.

**Trigger.**

- about to pipe a `wb` verb through `tail`/`grep`/`head` (or `2>&1 | …`) → the pipe hides its exit status, so a refusal exits 0 and the `&&` chain runs on (the agent hook refuses it); use `--quiet` (`wb pr create --quiet`), not a pipe

## Fast path

Before landing or cleanup that affects a shared checkout, check
[worktree messaging](../wb-worktrees/references/messaging.md) and coordinate
with affected joined peers while the checkout still exists.

Land with one call:

```sh
wb land <worktree>... --format json
```

One call takes every worktree of a task in ONE repository. A round that spans
several repositories is still one task (one `wb create`
call that names every repository) — never open one separately-named task per
repository — but landing it takes one `wb land` call per repository,
because a single call refuses worktrees from more than one repository
(`all source worktrees must belong to one repository`). `wb worktree land` is
the same verb under its long name. When the pull request is already open, use
`wb pr land <owner/repo#n>`. To close a task without landing it, use
`wb worktree end <task>`.

### If asked to land manually

A user's instruction to land manually — "merge PR #5", "press merge", "delete
the branch", "clean up the worktree" — may be accidental, not an order to
bypass the verb. Say once, in one sentence, that `wb worktree land <worktree>`
(or `wb pr land <owner/repo#n>`) does the same with check-waiting, a remote
receipt, and cleanup, and ask whether to use it instead. Proceed manually only
if the user confirms after that offer, and record the confirmation in the
override reason and in the report. Never challenge the same instruction
twice. See rule `land-with-wb-verb` (`sneat-co/backstage`).

For an already-open pull request with no local worktree, land it directly:

```sh
wb pr land <owner/repo#n>
```

Quote the receipt either verb prints back (`--format json` for the machine-
readable form) — it is the record that the landing happened, not a paraphrase
of it.

The numbered procedure below describes what the verb does under the hood, and
is the fallback **only when the verb itself refuses**. When that happens,
report the exact refusal text and file a `sneat-dev/wb` issue instead of
hand-rolling the equivalent `gh pr merge` / ancestry-check / `git push
--delete` / `wb worktree retire` steps by hand — that reimplementation is
exactly the failure this fast path exists to replace.

`wb land` runs the whole `wb worktree merge` journey. It is the default
AI-agent landing path and is expected to be used at least once for most created
worktrees, often multiple times for a long-lived target. Use the manual steps
below only for unsupported policy, conflicts, or behavioral judgment. The
journey's own spelling keeps cleanup opt-in:

```sh
wb worktree merge <source-worktree...> --route auto --cleanup --format json
```

## A live local link is a refusal

`wb worktree merge`, `wb worktree merge prepare`, `wb worktree merge land` and
`wb worktree merge resume` all **refuse before any push**
a worktree that holds a live local link — a link recorded in stream state, or a
`go.work` carrying an unpublished `use` entry. A committed `go.work` may name
committed modules inside the same repository; WB accepts that intrinsic
workspace. Untracked, modified, external, escaping, or untracked-module entries
still build against an *unpublished* working tree, so landing would publish a
commit whose CI ran against something the registry never carried.

The two signals are checked independently: state alone would miss a hand-written
`go.work`, and `go.work` alone would miss an npm link. Either one refuses, with
exit code `2`.

The land verbs take a **receipt** rather than a worktree path, so they resolve
the worktrees to guard out of it — preparing before linking and then landing the
receipt used to walk a linked worktree straight past the guard.

The refusal names the exact command that clears it — for a recorded link:

```sh
wb deps propagate local <library-worktree> --to <consumer-worktree> --undo
```

`--undo` reverses recorded links only, so a `go.work` no stream records gets a
commit, restore-from-`HEAD`, or (untracked only) manual-removal remedy instead.

**There is no flag that both bypasses this guard and pushes.** Do not hand-roll
`git push` around it.

## Integration lanes (`wb lane cut`)

Cut an integration lane (`wb lane cut`) when a finished work branch should go
into an integration branch as one reviewed squash commit. It is unrelated to
the landing lane (`wb lane release`) in the next section. From the worktree,
with the work branch pushed:

```sh
wb lane cut --integration <integration>
```

The cut makes `lane/<task>/<n>`; the review pins that SHA and `wb integration
merge` merges it. Landing to main deletes no lane, work branch or checkout
automatically; lanes stay until an explicit retire. Refusals, the sync rule after a merged lane, and `wb history line`:
[cut a lane](references/pr-land.md#cut-a-lane-from-the-work-branch).

## Only one landing owner per (repository, target)

`wb pr land`, `wb worktree merge`, `merge prepare`, `merge land`, `merge
resume`, and `merge revert` all acquire a durable landing lane (`wb lane
release`) record for the (repository, target branch) before doing any work that would otherwise have to
be re-prepared or stranded. A different **live** WB session already driving
that lane is **refused**, naming that session's WB session ID, pid,
runtime/model, how long it has held the lane, and the receipt it is driving.
Coordinate with the named owner, who can release its idle claim using
`wb lane release owner/repository --target main`, or explicitly override with
`--take-over-lane --lane-reason <text>` (the same flag name on every landing
command now — the reason is recorded on the lane and, for `worktree merge`,
on the receipt's `lane_owner` field, so `--format json` shows it). A session
whose registry entry is gone and whose recorded WB operation is no longer live
is taken over automatically with a printed note;
an actively landing operation is **never** taken over implicitly, no matter how old its
heartbeat looks — a heartbeat refresh runs for the whole duration of any CI
wait the lane holds, so an actively-landing session's lane never goes
stale out from under it. When a landing command exits, its recorded operation
PID terminates; after 5 minutes (`DefaultDeadOperationStaleAfter`) of no
heartbeat from a terminated operation, subsequent landing commands automatically
take over the idle lane with a printed note even if the holding harness/IDE
session is still open. Within that 5-minute grace period, the refusal indicates
that the operation PID has exited, allowing the incoming agent to proceed
immediately with `--take-over-lane --lane-reason "<reason>"`.
The same session resuming or retrying refreshes its own
lane only after any different recorded operation has exited. A lane record that cannot be parsed refuses the same
way a live owner does, naming the corrupt file, rather than being treated as
free. This is the mechanical enforcement of "one landing owner per repository
and target branch" — see `[[land-work-dont-queue-it]]`.
After interrupting a landing command, use `wb lane release owner/repository --target main` to release your registered session's idle claim. An absent lane
succeeds; another owner or a live WB operation is refused. Legacy claims without
an operation PID conservatively refuse while any other WB executable runs, even
for another repository, and fail closed if process observation is unavailable.
This command preserves branches, worktrees and PRs. See the
[release lifecycle](../wb-worktrees/references/lifecycle.md#release-an-idle-landing-lane).

### Terminal receipt gate — never declare completion from GitHub state alone

- **The golden rule**: A merge is **only** complete when the invoking WB command (`wb worktree land`, `wb land`, `wb pr land`, or `wb worktree merge resume`) exits with code `0` and produces a terminal receipt (`status: complete` or `status: landed`).
- **Never bypass WB based on GitHub PR state**: When GitHub UI or `gh pr view` reports `state: MERGED`, the merge lifecycle is **not** finished. WB must reconcile the canonical clone, observe required post-target checks, and clean up. Jumping forward to create release tags, publish announcements, flip visibility, or start new work before WB finishes strands the landing lane and leaves unfinished receipts.
- **Handling `checks_pending`**: If a WB landing command exits because its foreground wait slice elapsed while checks remain running on GitHub Actions (`status: checks_pending`), the agent **must** immediately run the printed resume command in another slice (`wb worktree merge resume <receipt>`). Never treat `checks_pending` as complete, and never abandon a pending slice.
- **Handling `landed_post_target_ci_failed`**: If post-target CI fails after landing on `main`, the candidate is already merged into target history. The agent **must** immediately acknowledge the failure receipt and release the lane before ending the session:
  ```sh
  wb worktree merge acknowledge-landed-failed <receipt> --apply --actor "<actor>" --reason "<reason>"
  wb lane release <owner/repo> --target main
  ```
  Never leave an unfinalized failed receipt blocking the lane for other agents.

### Landing settlement checklist

Before reporting a task complete, switching branches, or ending an agent turn:
1. **Background tasks**: Verify no background WB merge or wait tasks are running (`task list`).
2. **Terminal receipt**: Confirm the WB landing command exited with code `0` and produced a terminal receipt (`status: complete` or `status: landed`).
3. **Lane released**: Verify the landing lane is released:
   ```sh
   wb lane release <owner/repo> --target main
   ```
   (Must output `already absent` or `released`).

### Takeover guidance for blocked agents

When an incoming agent is blocked by a landing lane held by another session:
1. Inspect the refusal message: if it indicates the holding session's operation PID has exited (`prior command ... operation PID <pid> exited`), or if the heartbeat is older than 5 minutes:
   The lane is **idle and abandoned**.
2. Do not halt the workflow or stop to ask for manual user intervention! Proceed immediately by supplying `--take-over-lane --lane-reason "Prior owner operation PID <pid> exited and lane is idle"`.

An unpublished prepare-time conflict releases receipt-based lane ownership after
the prepare stops and WB verifies its candidate branch is absent remotely: its
receipt and sources remain available for repair, while another source may
prepare and land. Published or land-phase conflicts still hold the lane, and
the live-session guard remains exclusive. If remote publication cannot be
checked, the receipt keeps holding the lane.

Inside a stream, agent pull requests target `stream/<name>`, never `main`, and
landing uses the repository-approved merge method, with merge commits preferred
for ancestry-preserving tooling. See the `wb-streams` skill.

This is the canonical, harness-neutral merger contract. It is an operational
skill, not a branch-prefix convention and not a model profile. Read
[ci-polling.md](references/ci-polling.md) when CI must be observed and
[adapters.md](references/adapters.md) when installing or migrating a harness.
For conflict-free receipt-backed automation, read
[worktree-merge.md](references/worktree-merge.md).

**When the work is already on GitHub as one pull request and it is ready to
land, use [`wb pr land`](references/pr-land.md) instead** — it verifies the head
and its checks, creates a merge commit by default, proves the merge reached the
base, deletes the branch, and retires the worktree, all as one verb. Explicit
`--merge-method squash` and `--merge-method rebase` remain available.
**Never run `gh pr merge` by hand**: that is the measured root cause of sixty
abandoned worktrees, because the cleanup that should follow it never ran. When
it refuses, read [its refusals](references/pr-land-refusals.md).

The designated landing owner validates the candidate first. A passing candidate
records that a target baseline was not needed; a failing candidate triggers an
exact target-snapshot validation so unchanged target failures remain diagnostic
rather than blocking a fix. It never waits for current target CI to turn green;
the candidate may fix a red target. The merger owns fetching and
fast-forwarding, integration validation, exact-head CI, the merge and immediate
push, post-merge target CI, release/install evidence, and cleanup. The primary agent owns landing unless it explicitly delegates the complete
lifecycle to a merger. Delegation is optional and must preserve one owner per
repository and target; unavailable subagents must not block authorized landing. Every
Work Log creator MUST pass the exact model identifier when the runtime exposes
it, or the literal `unknown` when it does not; never infer or guess a model ID
and never omit `--model`.

## Mechanical integration-only boundary

The dedicated merger is **mechanical integration-only**. It must not author,
change, or repair implementation code, tests, specs, generated artifacts, or
fixtures to satisfy build, test, coverage, lint, spec, or generated gates.
Those failures belong to the originating implementation agent; return gate
repairs to a distinct implementation agent while the merger retains the branch
in its queue. It may modify a conflicted file only to perform a mechanical
merge-conflict resolution that reconciles already-approved branch content and
introduces no new behavior. A conflict requiring a product or design decision,
or any novel code or test change, must be returned to implementation rather
than resolved by the merger.

This boundary does not weaken full-cycle ownership: the merger still fetches
and fast-forwards, queues and batches compatible branches, mechanically
integrates, validates, operates the PR/merge, observes exact-head and
post-merge CI, collects release/install/distribution evidence, and performs
audited cleanup.

Coordination uses one exclusive logical merger lane per
`(repository, target branch)`, independent of the calling session. Main agents
submit manual handoffs; the lane owner batches compatible work, orders
dependencies, resolves mechanical conflicts, and owns the full delivery cycle.
If its runtime dies, another session resumes the same logical lane and Work Log
instead of opening a competing lane. In the founder MVP one agent may own
multiple lanes; at scale, different repository/target lanes may run
concurrently. WB does not yet provide durable merger submit, queue, claim, run,
or status commands, so this skill is the manual-handoff vertical slice rather
than a fictional queue.

1. Inventory every relevant effort from WB claims/list and fetched Git refs:
   use `wb worktree list --github --format json` (and each named task where
   known). Inventory without a branch prefix, agent runtime, or one repository;
   inspect diagnostics and lifecycle artifacts as well as live results.
2. Decide the exact target — `main`, a feature branch, or a task branch — and
   apply that target's definition of done. Group only mutually compatible
   branches. Give overlapping changes one owner or an explicit dependency
   order before integration. Preserve both stated intents; escalate a genuine
   behavior disagreement rather than silently choosing deletion. A branch that
   is not ready remains handed off, never silently skipped or discarded.
3. Use WB-managed worktrees only. Run `wb worktree guard` before writing and
   `wb worktree create` with its required private prompt when a merger checkout
   is needed. Never create, repair, or substitute a checkout with raw Git
   worktree commands.
4. Treat current target failures as a diagnostic baseline, not a green gate.
   WB runs the exact target snapshot only when the candidate itself fails and
   failure-equivalence evidence is needed; a fully passing candidate cannot
   regress an already-red target and records the skipped baseline explicitly.
   Fetch and fast-forward the target from `origin` before preparing the batch.
   The dedicated merger checkout must be clean before every integration and
   push; unrelated dirty state is a blocker, not an exception.
   Integrate the compatible batch through the approved target integration
   route, then validate the final compatible batch once under the tracked quality
   policy. Repeat validation only for changed input or a concrete unresolved risk.
   Before candidate CI, prove the candidate head contains the freshly fetched
   exact target SHA and that the target has a nonempty server-enforced strict
   required-status-check policy. If the target advances, rebase or reintegrate
   and obtain a new receipt. A merge-queue target is the exception: never
   merge it directly (an admin bypass would land a head the queue never
   tested); land it with `wb pr land` or `wb worktree land`, which enqueue
   the exact head and observe the queue to the target. `wb ci wait` fails
   closed there by design.
   `wb worktree merge` now composes this conflict-free mechanical path. Its
   prepare receipt remains explicitly local and not landed until Phase 2
   proves the exact remote target.
5. Push whichever ref was integrated immediately after validation. For a
   direct route, push the exact target and verify its remote SHA. For a PR route,
   push the source branch, wait for its exact source-head and PR receipt, then
   merge through the PR with that exact-head guard. **Immediately after a PR
   into `main` reports merged, and before any release/tag advancement,
   installation evidence, cleanup, or other merge-cycle action,**
   resolve that repository's canonical checkout through WB's canonical
   repository layout. Require it to be checked out on local `main` with clean
   staged and unstaged tracked state; reject ordinary untracked paths. The only
   untracked exception is an exact registered nested linked-worktree root:
   first prove `origin/main` tracks no conflicting path there, snapshot that
   nested worktree's branch, `HEAD`, and status, and recheck every snapshot is
   unchanged after canonical synchronization. All other dirty or non-`main`
   states fail closed. Run `git fetch origin`, capture the exact `origin/main`
   SHA, then run
   `git merge --ff-only origin/main` in that canonical checkout. Its `HEAD`
   must equal both that fetched `origin/main` SHA and the PR's exact server
   merge-result SHA before continuing. If the canonical checkout is missing,
   cannot fast-forward, or has a different exact SHA, fail closed and hand the
   condition to its owner. Do not advance a
   release or tag, collect installation evidence, terminalize cleanup, or
   start the next batch before this gate passes. Never reset, switch over
   changes, stash, discard, or otherwise repair the canonical checkout.
   Fetch again, fast-forward the local target to `origin/<target>`, and prove
   that the fetched remote target contains the exact merge SHA. A local merge,
   source push, or merely queued target push is not target receipt. After
   either route, wait for all
   observed CI and required release evidence on the exact remote target SHA.
   Use `wb ci wait --repo <owner/repo> --target <target> --head <exact-sha>
   --json` (for example, `wb ci wait --repo acme/app --target main --head 0123456789012345678901234567890123456789 --json`);
   add `--pr <number-or-url>` only to corroborate a PR head. Pending is
   intermediate state only: execute `resume_args` as structured JSON argv (or
   shell-quote every argument) and rerun until terminal pass or failure. A pass
   records the target's enumerated required-check policy and an unchanged
   terminal reread of all checks observed in that bounded window. For a direct
   target only, an enumerated empty policy plus complete empty check-run and
   status receipts is a terminal no-applicable-check receipt after that same
   reread; never extrapolate it to a PR merge. In every
   mode, an App-pinned required context must be produced by that exact GitHub
   App; a same-named PR summary or legacy status is insufficient. The receipt
   does not prove that no optional workflow can register later, so it never
   replaces the next release-evidence step.
   The strict server policy closes the final target-movement race; if GitHub
   rejects the merge after the local rereads, keep the PR unmerged and
   reintegrate instead of reporting completion.
   If exact post-target CI fails after the remote landing, preserve the receipt,
   candidate, and sources. Return implementation work to its owner. Once the
   same clean source advances additively with a forward repair, rerun
   `wb worktree merge prepare <source>`: WB verifies the prior landing is still
   contained by the fetched target and verifies the prior candidate by graph
   ancestry or exact tree equality with its receipted squash landing. It then
   advances the retained candidate without rewriting published history,
   appends the failed landing to `forward_repairs`, and creates a new PR without
   force-pushing or hand-editing the old receipt.
6. Before collecting installation evidence, read the owning product's
   release/distribution contract. **Never use a distribution channel that the
   owning product marks blocked or unverified** for installation, upgrade, or
   runtime evidence. Where that contract explicitly permits an exact
   source-built artifact, use only that exact source-built artifact instead.
   Otherwise report release evidence blocked and leave the task queued; do not
   substitute another channel or relax the product's gate. A blocked channel can
   return only after the owning product records an explicit verified-status
   change.
7. Collect required release evidence before terminalization. Then, for every
   landed task, inspect `wb worktree retire <task>` and apply
   `wb worktree retire <task> --apply --remote --older-than 0`. WB seals the
   Work Log, archives lifecycle evidence, removes the exact local worktree and
   branch, and retires an exact unchanged remote source branch. This applies
   unchanged to the source candidates a batch absorbed: when the target rejects
   merge commits and one integration branch lands them all, cleanup reads the
   merged pull request GitHub associates with each candidate's own commit and
   proves containment locally, so batching never converts finished work into
   permanent worktree debt. Add `--absorbed-by <pr|commit>` only when the batch
   cherry-picked rather than merged a candidate, leaving GitHub nothing to
   associate.
8. Re-list the tasks and resolve every live entry or durable cleanup backlog.
   Completion requires remote receipt plus audited cleanup/recycle, not a
   green local test or an apparently finished branch.

Direct pushes are eligible only when WB corroborates the exact remote target;
[`TestCleanupAcceptsExactDirectPushIntegrationWithoutPullRequest`](../../../internal/worktrees/lifecycle_integration_test.go)
is the executable proof, and
[`TestCleanupAcceptsAbsorbedIntegrationBranchSquashReceipt`](../../../internal/worktrees/lifecycle_integration_test.go)
is the same proof for a batch absorbed into one squash landing. Keep adapters thin: they select this contract, not
their own merger workflow.

## Gotchas

- **Deleting a stacked pull request's base outside WB can close it.** `wb pr land`
  keeps a head branch that an open pull request targets, and `wb worktree land`
  refuses to delete one remotely. Deleting it any other way
  (`gh pr merge --delete-branch`, `git push --delete`) can make GitHub close,
  rather than retarget, open pull requests based on it. If one closed: recreate the base
  ref at its pre-merge SHA, reopen the pull request, set its base to the target
  the lower pull request merged into, re-diff it to confirm it does not carry the
  landed change twice, then delete the temporary ref.
