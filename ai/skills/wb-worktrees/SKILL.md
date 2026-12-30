---
name: wb-worktrees
description: >-
  Isolated-worktree lifecycle with WB: create, guard, inspect, resume, land, sync the canonical clone, revert a landed batch forward, and clean up with `wb clean` (`wb worktree retire <task|branch>` for one item). Use before editing or branching, and when asked to merge, land, finish, push to main, create or merge a PR, drain agent branches, resume a merge, clean up, remove stale worktrees, ask what is safe to delete, move or resume an agent session, or audit repository hygiene. A multi-repository round is ONE task, landed once per repository. Never `gh pr merge` or hand-rolled Git worktree or branch deletion.
---

# WB worktrees

## Cross-repository rounds

A round of work that touches several repositories is **one task**, not one
separately-named task per repository:

```sh
wb worktree create <task> owner/repo1 owner/repo2 ... \
  --agent <id> --agent-runtime <runtime> --model <exact-model> \
  --original-prompt-file <private-prompt-file>
```

`wb worktree create` already accepts every repository the round touches in a
single call — see [create.md](references/create.md). Naming four repositories
as four separately-named tasks throws away the one thing a shared task slug
buys: one task, landed with one `wb worktree land`/`wb land` call per
repository.

### Umbrella issues

Cross-repository tasks can be indexed by one typed umbrella reference
`<registry>:<id>` (GitHub by default: `github:owner/repo#N`, or bare
`owner/repo#N`). Attach it at creation with `--umbrella <ref>`, or later with
`wb worktree set --umbrella <ref>`. WB carries `Wb-Umbrella: <registry>:<id>`
on commits it makes, adds `Part of <link>` to `wb pr create` bodies, posts a
one-line status comment on `wb pr land`, `wb worktree land`, `retire` and
`abort`. Inspect status with `wb umbrella show` and close with
`wb umbrella close <ref> --apply` once every member has merged or been
archived on the remote (WB never closes automatically):

```sh
wb worktree set <task> --umbrella sneat-co/backstage#845
wb umbrella show sneat-co/backstage#845
wb umbrella close sneat-co/backstage#845
wb umbrella close sneat-co/backstage#845 --apply
```

**Finish work with `wb worktree land` (its root alias is `wb land`), never
`gh pr merge`.** One call takes every worktree the task created IN ONE
REPOSITORY — a call refuses worktrees from more than one repository (`all
source worktrees must belong to one repository`) — so a task spanning several
repositories needs one land call per repository, not one call for the whole
round:

```sh
wb worktree land <worktree(s) in repo1> --format json
wb worktree land <worktree(s) in repo2> --format json
```

Never hand-roll the equivalent by hand — `gh pr merge` plus a manual ancestry
check, `git push --delete`, and `wb worktree retire` is exactly the
reimplementation this verb exists to replace. If it refuses, read
[merge.md](references/merge.md) and the `wb-merge` skill's Fast path for what
to do next; report the exact refusal rather than working around it.

**If asked to land manually** ("merge PR #5", "press merge", "delete the
branch", "clean up the worktree"), treat it as possibly accidental rather than
an order to bypass the verb: say once, in one sentence, that
`wb worktree land <worktree>` (or `wb pr land <owner/repo#n>`) does the same
with check-waiting, a remote receipt, and cleanup, and ask whether to use it
instead. Proceed manually only if the user confirms after that offer, and
record the confirmation. Never challenge the same instruction twice. See rule
`land-with-wb-verb` (`sneat-co/backstage`).

**Trigger.**

- about to pipe a `wb` verb through `tail`/`grep`/`head` (or `2>&1 | …`) → the pipe hides its exit status, so a refusal exits 0 and the `&&` chain runs on (the agent hook refuses it); use `--quiet` (`wb pr create --quiet`), not a pipe

Keep canonical clones clean and available for synchronization when possible;
prefer `main`, but never mutate a dirty or off-base canonical checkout to make
it eligible. WB creation leaves its current branch, index, and working tree
untouched while it fetches and pins the requested remote base.
Before creating a task, run the compact cross-machine active-work preflight for
every repository it would edit. Inspect plausible overlaps regardless of task
or branch name. A result is coordination evidence, not an atomic reservation:
resume only when exact session ownership is proven; otherwise coordinate or use
an audited handoff, and never edit another agent's checkout.
Make feature changes only in a WB-created worktree. The default checkout is in
the central store, with the task first so a multi-repository task stays
together:

```txt
<root>/.worktrees/<task>/<host>/<org>/<repository>
```

`<host>` is the canonical clone's literal forge hostname — its own on-disk host
level when it has one, otherwise the host named by its `origin` remote, so a
clone still at the legacy `<root>/<org>/<repository>` path is placed below its
forge. A clone whose origin names no forge keeps the `<org>/<repository>`
suffix.

The WB state directory `<root>/.wb` is the private authority for Work
Logs, task locks, receipts, and reports; `WB_HOME` is retired and selects
nothing. A user may select the repository-local mode in
`~/.config/wb/worktrees.yaml` for the checkout
`<canonical-repository>/.worktrees/<task>`, or set `worktrees.root` to an
absolute path (with `~` expansion, for example `~/.wb/worktrees`) to override
the central store root. The store mode and root are machine-local user policy:
repository policy cannot select either, and an attempt to do so is rejected.
Existing linked worktrees remain
discoverable during migration.

The projects root is the sandbox workspace root the common harnesses grant, so
`<root>/.wb` and `<root>/.worktrees` are writable whenever the harness grants
the root. WB declares that set — state, the central store when it has one, each
canonical clone's `.git`, and the platform temporary area — and preflights it
before its first mutation. When one is unwritable, creation fails with the path,
its role and three remedies (widen the workspace to the root, allow that path as
a writable root, or select repository-local mode) instead of a bare
`operation not permitted`.

## Validation

For an intentionally shared linked checkout, one registered session takes
explicit ownership after inspecting the current owner; other registered
sessions join without taking custody. The owner can transfer to a live joined
session. This opt-in coordination does not reserve files or stop concurrent Git
operations; participants still agree on edit boundaries and let the owner
coordinate checkout-wide operations.

```sh
wb worktree info .
wb worktree take-ownership . --expected-owner none
wb worktree join .
wb worktree transfer-ownership . --to-session <wb-session-id>
wb worktree leave .
wb msg send --board local --about-worktree . --to-session <wb-session-id> --idempotency-key <key> --message-file <file>
wb msg inbox --board local --worktree .
wb msg ack <message-id> --board local --worktree .
```

On a newly created MessageBoard worktree, broadcast from a joined session
with `wb msg send --board local --to-worktree . "Update"`. Use explicit
checkout selectors for older inboxes. An unscoped inbox covers the invoking
session's joined MessageBoard worktrees. Default local boards have no age
limit. Mark mail both read (`wb msg read`) and acknowledged (`wb msg ack`)
when appropriate. Cleanup requires both states for every recipient and at
least 90 days since the final acknowledgement. Use fresh keys for new sends.
An expired local post's key protects against retransmission for another
90 days after cleanup.

During implementation, format changed files and run focused named tests plus
focused vet or lint for the affected packages. Before a push, run at most one
warranted full static or test gate. Leave broad race, coverage, and fleet checks
to CI unless a deliberate final local run is necessary because CI cannot cover
the risk. When a broad gate finds a failure, rerun that named failure to
diagnose it; do not repeat the whole gate.

## Route

- Read [create.md](references/create.md) to start or resume a task.
- Read [merge.md](references/merge.md) whenever one or more worktrees are ready
  to integrate, land, push to a target, deliver through a PR, finish, clean up,
  resume after interruption, or revert after a landed failure. This is the
  normal repeated counterpart to creation, not an exceptional release tool.
- Use `$wb-git` (`wb git commit` and `wb git push --wait`) during the iterative
  fix loop after a PR or `wb/integration/...` candidate is already open — never
  drop down to raw `git commit`/`git push` (keep raw `git` only for read-only
  `status`/`diff`/`log`/`show`).
- Read [guard.md](references/guard.md) to validate or recover a checkout.
- Read [clean.md](references/clean.md) for ANY hygiene request: "clean up
  worktrees", "delete merged branches", "what is safe to delete?", "the disk is
  full", stale or leftover worktrees and branches, or a historic sweep over the
  whole fleet. `wb clean` is the one verb: it classifies every checkout and
  every branch without a checkout by landing evidence (a squash merge leaves no
  ancestry, so `git` calls every landed branch unmerged) and retires the
  provably finished ones under `--apply`. `wb worktree retire <task|branch>`
  retires one item. Start there before touching raw Git.
- Read [lifecycle.md](references/lifecycle.md) to inspect live tasks,
  finalize merged work, recycle caches safely, abort interrupted task claims,
  or release your idle landing lane (`wb lane release`) with `wb lane release owner/repository --target main` after its command exits. This releases the lane without
  retiring the task or changing its branches/worktrees/PRs.
- Read [worklog.md](references/worklog.md) for local work-log mutating verbs
  (checkpoint, steer, refresh, handoff, recover, finalize, sync).
- Read [ownership.md](references/ownership.md) to register a session
  (`wb session register`), attach an agent to a worktree, inspect owner
  metadata and PID liveness, or triage active/orphaned worktrees. Park, pickup,
  move, or offload use `$park`, `$pickup`, `$move`, and `$offload`.
- Consult [capabilities.json](../../capabilities.json) before assuming a WB
  surface exists; execute only commands whose runtime evidence is present.
- Use `$wb-change` when the task spans implementation, hooks, tests, and PRs.

## Integration lanes (`wb lane cut`)

When a finished work branch should go into an integration branch as one
reviewed squash commit, cut an integration lane (`wb lane cut`) from its
worktree once the branch is pushed. This is not the landing lane (`wb lane
release`).

```sh
wb lane cut --integration <integration>
```

Keep pushing the work branch; it is never rewritten. Landing to main deletes
no lane, work branch or checkout automatically; lanes stay until an explicit
retire. Read
[cut a lane](../wb-merge/references/pr-land.md#cut-a-lane-from-the-work-branch)
before the next cut after a lane merged.

## Clean up branches and worktrees

WB retires a worktree and its branch — local and remote — in one audited
transaction, so branch hygiene is a WB command, never a raw-Git loop. These are
the exact commands; [clean.md](references/clean.md) has the decision table,
the full flag surface, and how to read a skip reason.

```sh
wb clean
wb clean --filter 'owner/*' --only landed
wb clean --scope all --apply
wb worktree backfill
wb worktree backfill --apply
wb worktree adopt --all-external
wb worktree adopt --all-external --apply
wb worktree list
wb worktree list --only active
wb worktree list --only orphaned
wb worktree retire <task>
wb worktree retire <task> --apply --remote --older-than 0
wb worktree abort <task> --disposition discarded --apply --remote
```

`wb clean` is the widest triage WB has, and a dry run until `--apply`: every
WB checkout, every branch without a checkout, and every unmanaged linked
worktree, each with a class and its evidence. Narrow it with `--filter`
(substring or glob such as `'owner/*'`), `--org`, `--repo`, `--branch`,
`--task`, `--scope local|remote|all` and `--only <class>|landed`; a selection
matching nothing exits 1 with "0 repositories matched". Start a historic sweep
there, not with `wb worktree retire`.

Four traps decide whether a sweep retires anything at all:

1. **Only WB-managed checkouts are retired.** A worktree created by
   `git worktree add`, or one predating WB, is an `unmanaged` row and is never
   removed. Run `wb worktree adopt` (after `wb worktree backfill`) to bring it
   under the landing classifier.
2. **Eligibility needs a merge receipt**, not merged-looking content: the head
   is an ancestor of the freshly fetched exact `origin/<base>`, or GitHub's
   commit-to-PR index names a merged PR whose landing WB then proves locally.
   A branch squash-merged from its exact tip stays retirable after the target
   moves on, unless the target reverted the landing. Patch-id equality alone
   (`absorbed`) is never a receipt, and `git cherry` emptiness is not evidence
   WB accepts: it cannot tell landed from landed-then-reverted.
3. **The recorded base is the target.** Each worktree is judged against its
   recorded base. If that branch is gone, or has itself landed in the
   repository default, WB falls back to the freshly fetched default branch. An
   explicit `--base <branch>` selects exactly that origin branch.
4. **Dry run is the default.** `--apply` is required to act. For a named task,
   `wb worktree retire --apply` requires `--remote` only while its origin
   branch still exists; `wb clean --scope all` retires unchanged origin
   branches with their checkouts.

`wb worktree retire` flags: `--base`, `--apply`, `--remote`, `--older-than`,
`--parallel`, `--report-dir`, `--absorbed-by`, `--superseded-by`,
`--allow-residue`, `--resume-interrupted`, `--recover-stages`,
`--recover-terminal-lock`, `--merge-receipt`, `--repo`,
`--preserve`, `--format`, and `--verbose` (`-v`). Root flags also include
`--filter`, `--projects-root`, `--quiet`, and `--non-interactive`. Apply writes
durable audit evidence below `<projects-root>/.wb/reports/worktree-cleanup/`.

Never delete a branch or worktree WB refused. A skip is preserved evidence —
`awaiting push`, an open PR, local changes, or a blocked coordinated sibling —
and the fix is to land, close, or decide, not to force the sweep through.

## Fast path

```sh
wb worktree active --filter <owner/repository> --format json
wb worktree guard .
wb worktree create <task> --branch <prefix>/<task> <owner>/<repository> \
  --effort <effort> --run <run> --agent <agent> --agent-runtime <runtime> --model <exact-child-model-or-unknown> \
  --summary "<bounded non-sensitive purpose>" \
  --cli <invoking-cli-if-known> --provider <routing-or-billing-provider-if-known> \
  --original-prompt-file <private-prompt-file>
wb worktree summary <task>
wb worktree info <printed-worktree-path>
wb worktree log <printed-worktree-path>
wb worktree guard <printed-worktree-path>
wb worktree list <task>
wb worktree merge <source-worktree...> --route auto --cleanup --progress --format json
```

Before an agent-mode mutation, register the live harness first. The
registration command must be issued by the agent before `worktree create`:

```sh
wb session register --pid $PPID --runtime codex --model <exact-model>
wb worktree create <task> --mode agent --model <exact-model> \
  --original-prompt-file <private-prompt-file>
```

`$PPID` from the harness tool-call shell identifies the live agent; `$$` is an
intermediate shell and is rejected. If the shell tail-execs its final command,
WB may see a Codex app-server as its direct parent; WB accepts that parent only
when kernel process evidence confirms the `codex` executable and `app-server`
role. To keep the shell alive for older builds, use:

```sh
wb session register --pid "$PPID" --runtime codex --model <exact-model>; status=$?; exit "$status"
```

Registering WB's own PID remains rejected. For intentional human CLI work, use
`--mode manual --initiator <human>` so the exception is explicit and audited.

With no prefix, WB uses the task slug itself as the branch name. Use
`--branch-prefix <team-or-workflow>/` for one invocation, or configure a user
or repository policy; use `--branch` only for an exact pre-agreed branch.
Branch names are not agent provenance — use the Work Log for runtime and model
identity. Use one task slug and one creation command for a coordinated
multi-repository change.

WB fetches and pins `origin/main` before branching without switching,
fast-forwarding, staging, or otherwise changing the canonical checkout,
including when it is dirty or off-base. If a repository only supplies read-only
integration-test input, its clean, freshly synchronized canonical checkout may
be used. Create a worktree as soon as that repository needs a modification.

Every create requires the exact originating request via `--original-prompt-file`
and has a private Hybrid Work Log. Prefer piping it on stdin —
`--original-prompt-file -` — so WB itself reads and archives it with no
caller-managed staging file for a concurrent agent to overwrite; fall back to
a readable non-empty 0600 private file outside source Git only when stdin
cannot be used, and always give that file a per-invocation-unique name, never
a shared default. Its per-repository claim is under
`<projects-root>/.wb/worklogs/<effort>/runs/<run>/claims/`, while the tiny local
`.wb-worklog/recovery.json` projection has no prompt/history and its
`/.wb-worklog/` directory is locally Git-excluded. Never put prompt text in a
repository or command argument. The local outbox preserves
recovery evidence while Synchestra is unavailable, so local create, seal, and
cleanup do not wait for a server. It is not the planned Git-repository
communication fallback and does not deliver messages to agents.

To inspect a checkout without leaking private prompts:

```sh
wb worktree info .
wb worktree info . --format json
```

That summary includes claim identity, prompt ordinals/digests, and live Git
state, plus append-only owner metadata and live PID status. Prompt bodies stay
omitted. See [ownership.md](references/ownership.md) before treating a dead PID
as authority to discard work.

To overview every live worktree for one task/effort:

```sh
wb worktree summary <task>
wb worktree summary <task> --github
```

To resume or bootstrap an agent on an existing worktree, dump the private
journal (exact original prompt, later steering instructions, claim identity,
and live Git evidence):

```sh
wb worktree log .
wb worktree log . --format json
wb worktree log show .
wb worktree log checkpoint . --message progress
```

Do not commit that output or paste it into public reports. See
[worklog.md](references/worklog.md) for the mutating verb group.

The dispatcher/session/worktree/successor-claim creator must pass the exact
child `--model` it selected, or the literal `unknown`; omission is rejected
before WB publishes a worktree or claim. Never infer it from a harness, CLI,
environment, or provider. Also pass `--cli` and `--provider` independently when known. `cli`
names the invoking client (for example `codex` or `opencode`); `provider` is
only the routing/billing/subscription identifier and must never be a token or
credential. A direct API call may omit `cli`.

One agent is the concurrent writer for each worktree/branch. Helpers are
read-only and return patches/findings. Inspect upstream state explicitly and
never auto-stash, reset, rebase, merge, or rewrite dirty work. Do not invent a
command absent from the capability manifest and built-in help.

Never substitute `git switch -c`, `git checkout -b`, or `git worktree add`.
Never reset, clean, stash, bypass hooks, or overwrite work to satisfy a guard.
If a WB command fails, inspect state before retrying; a hook may reject an
operation after Git has already changed state.

## Know which checkout you are in

Every WB-managed checkout carries a generated `.worktree.md` at its root, in
canonical clones and worktrees alike. Read it before the first write: it states
`kind: canonical | worktree` and `writable: false | true`, plus the repository,
branch, and task. A **missing** marker means unknown, not safe — establish the
location before writing.

```sh
wb worktree marker .
wb worktree marker --fleet
```

The marker is generated, untracked, and git-ignored. It is never committed, and
its ignore rule lives in the common Git directory, so one rule covers a
canonical clone and every worktree cut from it and `git status` stays clean.

## Rescue work stranded in a canonical clone

Uncommitted work in a canonical clone is invisible to WB and one routine
checkout away from being destroyed. Never reset, clean, or check out over it.

```sh
wb worktree rescue --fleet
wb worktree rescue <path> --apply --push
```

Reporting is the default. `--apply` captures the content — modified, staged and
untracked alike — onto a branch through a temporary index, leaving the clone's
HEAD, branch, index, and working tree untouched. The clone stays dirty until an
explicit `--restore`, which refuses unless every reported path is verifiably in
the rescue commit and the branch is on the remote. `--push` traverses managed
hooks only through an attested rescue route that proves the exact single
rescue ref, canonical parent, and complete captured tree; never replace it
with `--no-verify` or a hand-written push.

## Ending a task — `wb worktree end`

[Check the remote branches](references/clean.md#before-ending-a-session)
for every lane you pushed, including replaced drafts. A terminal local log
after `wb worktree retire --saved` leaves remote cleanup with the owner.
Run `wb branch saved --repo owner/repo --format json`. For a seed, stack
or PR, use `--saved --handoff-to <owner> --handoff-reason <reason>` only
with an agreed receiver. Retire a proven landing against the exact target.
For a replaced draft, preflight `wb branch archive-target --repo owner/repo`
and review [private archive and restore](../wb-branches/SKILL.md#saved-remote-recovery).
Keep blocked tips visible. A failed archive still needs follow-up.

`wb worktree end <task>` is the closing half of `wb worktree create`, and the
last line of every lane contract. It is how an agent finishes.

```sh
wb worktree end improve-login            # dry-run plan
wb worktree end improve-login --apply    # close it
```

In order, and the order is the contract:

1. **refuse** while any worktree holds a live local link — a checkout that
   builds against an unpublished library working tree must never be retired
   silently. For a recorded link the refusal names the exact
   `wb deps propagate local <library> --to <consumer> --undo` that clears it;
   for a `go.work` no stream records, it names a commit, restore or manual
   removal instead. A `go.work` committed and unchanged from `HEAD` is
   repository content and is not refused.
2. **capture** uncommitted work and print where it went, **before** anything is
   removed. A dirty worktree is *not* a refusal: refusing one would leave
   exactly the choice this verb exists to remove — hand-roll the removal, or
   leave residue. The work is captured as a git stash commit in the repository
   the worktree was cut from, so it survives the removal, and the exact SHA is
   printed. Recover it with `git stash apply <sha>`.
3. **seal** a closing note into the Work Log (`--note` supplies the text).
4. **retire** each worktree through the existing `wb worktree retire`
   transaction — so cleanup's own guards still apply. An unmerged branch is
   refused by cleanup with its reason, not deleted by some other route here.
5. **release** the fleet-wide claim, but only once every worktree is gone. A
   claim released while a checkout survives would advertise the task as free.

Flags: `--apply`, `--repo` (narrow a coordinated task), `--note`, `--no-capture`
(only when the work is already preserved elsewhere), `--format`.

If a capture fails, **nothing is removed** — retiring a checkout whose work
could not be preserved is the one outcome that loses data irrecoverably.

## Gotchas

- **A harness's own isolation worktree is the wrong checkout.** Claude Code's
  Agent tool with `isolation: "worktree"` cuts the worktree from the repository
  of the shell's current directory, not the repository the brief names, and the
  checkout carries no Work Log claim. For a WB-managed repository, create the
  worktree yourself (see [Fast path](#fast-path) and
  [create.md](references/create.md)), then dispatch the subagent without harness
  isolation and name the printed path and branch in its brief.
