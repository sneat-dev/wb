# Create or resume a worktree

## Before creation

1. Identify every repository that will be edited.
2. Run the compact cross-machine active-work preflight for each repository
   before choosing a new task name. Then check relevant open PRs and the exact
   remote branch:

   ```sh
   wb worktree active --filter <owner/repository> --format json
   gh pr list --repo <owner/repository> --state open \
     --json number,title,headRefName,url
   git ls-remote --heads origin <branch>
   ```

   Compare the requested outcome and likely files with every plausible active
   worktree or PR; a different task slug, branch name, or agent does not prove
   the work is unrelated. The compact report contains only a bounded summary,
   never a prompt body. It is not atomic prevention across task names. Resume
   only when exact session ownership is proven; otherwise coordinate with the
   owner or use an audited handoff. For a likely local match, inspect identity:

   ```sh
   wb worktree summary <existing-task>
   wb worktree info <existing-worktree-path>
   ```

   Create a separate worktree only when the scopes are genuinely independent;
   never edit another agent's checkout merely because it overlaps. Pass a
   concise non-sensitive `--summary` at creation so later preflights can judge
   the task without exposing its prompt.

   A stale or unavailable remote snapshot exits with a finding after printing
   the local rows. Do not treat missing remote rows as proof that the VM is
   idle: refresh publication on that machine, or use `--local-only` only when
   the requested work is deliberately restricted to this machine.

   If `local.status` is `incomplete`, older claims without live-session
   evidence were deliberately omitted to keep the preflight short. Inspect
   them before creation with `wb worktree list --filter <owner/repository>
   --format json`; never interpret the omitted count as idle capacity.

3. Never mutate `<projects-root>/<owner>/<repository>` to make it eligible.
   WB fetches and pins the exact remote base without switching or updating its
   current local branch, index, or working tree, including when that canonical
   checkout is already dirty or off-base.

## Create

An agent must register its live harness before the first mutating WB command:

```sh
wb session register --pid $PPID --runtime codex --model <exact-model>
```

Use the harness PID from `$PPID`, never the intermediate shell PID from `$$`.
Agent-mode creation then makes the admission requirement explicit:

```sh
wb worktree create <task> --mode agent --agent-runtime codex --model <exact-model> \
  --summary "<bounded non-sensitive purpose>" \
  --original-prompt-file <private-prompt-file>
```

For a deliberate human operation, use `--mode manual --initiator <human>`.

From any checkout whose `origin` identifies the repository:

```sh
wb worktree create <task> --branch-prefix <prefix>/ \
  --model unknown \
  --original-prompt-file <private-prompt-file>
```

Prefer piping the prompt on stdin instead of staging a file:

```sh
printf '%s' "$ORIGINAL_PROMPT" | wb worktree create <task> --branch-prefix <prefix>/ \
  --model unknown \
  --original-prompt-file -
```

For one task spanning repositories, prefer one coordinated `create` call
naming every repository, not several parallel single-repository calls for the
same new task slug: `create` holds an exclusive per-task lock, so only one
concurrent invocation for a brand-new slug wins and every other one fails
clean with "claim already held by a concurrent create" rather than corrupting
shared state. A fleet that must fan out per-repository invocations anyway
should retry a losing one after the winner finishes, not treat the refusal as
fatal.

```sh
wb worktree create <task> --branch-prefix <prefix>/ \
  <owner/repository-a> <owner/repository-b> \
  --effort <stable-effort-id> --run <agent-run-id> \
  --initiator <human-or-parent-agent> --agent <agent-id> \
  --agent-runtime codex --model <exact-child-model-or-unknown> \
  --summary "<bounded non-sensitive purpose>" \
  --cli <invoking-cli-if-known> --provider <routing-or-billing-provider-if-known> \
  --original-prompt-file <private-prompt-file>
```

A minimal literal command suitable for an adapter fixture is:

```sh
wb worktree create fair-split acme/app --agent codex-run-1 --agent-runtime codex --model unknown --original-prompt-file <private-prompt-file>
```

With a non-default projects root, put the global option on every call:

```sh
wb --projects-root <root> worktree create <task> \
  --branch-prefix <prefix>/ <owner/repository> \
  --model unknown \
  --original-prompt-file <private-prompt-file>
```

Use the exact paths WB prints. Do not reconstruct or relocate them.

After create (or when a successor agent takes over), overview the task, inspect
identity, then dump the private journal only when the agent needs exact prompt
bodies:

```sh
wb worktree summary <task>
wb worktree info <printed-worktree-path>
wb worktree log <printed-worktree-path>
wb --projects-root <root> worktree log <printed-worktree-path> --format json
```

`summary` covers every live worktree for the task. `info` is redacted
(ordinals/digests only). `log` includes private prompt bodies for agent
bootstrap. Do not commit or publish that private output.

## Land it when ready

Creation starts the lifecycle; it does not define completion. When one or more
created worktrees are clean, validated, and compatible without a judgment call,
use the paired landing command:

```sh
wb worktree merge <printed-worktree-path...> --route auto --cleanup --progress --format json
```

This may be used many times against the same target. For a two-phase handoff,
run `wb worktree merge prepare ...` so dependent agents can consume the exact
candidate SHA, then `wb worktree merge land <receipt> ...`. Resume the receipt
after interruption; do not manually reconstruct its PR, target, or cleanup
state. See [merge.md](merge.md) and the `wb-merge` skill for the full contract.

One command covering multiple repositories is one Run. WB writes a separate
immutable claim for each repository below
`<projects-root>/.wb/worklogs/<effort>/runs/<run>/claims/<claim-id>.json`; claim IDs are
portable collision-resistant digests of effort, canonical repository, branch,
and immutable base; Run ID and absolute worktree path are not identity inputs.
Never emulate this with a single hand-written shared JSON file.
`--original-prompt-file` is mandatory. Prefer `--original-prompt-file -` and
pipe the exact originating request on stdin: WB reads it once, in memory, and
writes the private 0600 archive itself — no caller-managed staging file ever
exists, so a concurrent agent sharing your scratchpad directory cannot
overwrite or archive the wrong prompt. Only pass a file path when the prompt
cannot be piped; in that case use a per-invocation-unique path (never the
default `original-prompt.txt` name, which is exactly what collides when two
agents share a scratchpad). Either way the exact bytes go only into the
private archive and are intentionally absent from the Git-excluded worktree
projection and Synchestra outbox.

The dispatcher that creates a session, worktree, or successor claim must
explicitly supply the model it chose: `--model <exact-id>` or `--model
unknown`. WB rejects omission before publication and never guesses from
runtime, CLI, provider, or ambient configuration. Record `--cli` and
`--provider` only when independently known;
they are optional, independent route metadata. Provider is a routing/billing
or subscription identifier, never a credential.

## Correct an audited identity without rewriting history

Corrections target the durable claim rather than a live worktree, so they also
work after terminal cleanup. Supply a stable event ID for retry safety:

```sh
wb worktree correct-identity <effort> <run> <claim-id> \
  --event-id <stable-event-id> --actor <person-or-agent> --reason <why> \
  --model unknown
```

One-line retry-safe form: `wb worktree correct-identity <effort> <run> <claim-id> --event-id <stable-event-id> --actor <person-or-agent> --reason <why> --model unknown`.

Select only fields that change. `--cli=` or `--provider=` explicitly clears an
optional value. Do not edit private claim files: WB appends an immutable event
and offline outbox receipt, then projects the explicit predecessor chain.

By default the printed path is
`<root>/.worktrees/<task>/<host>/<org>/<repository>`, including when the retired
`WB_HOME` is still set. `<host>` is the canonical clone's literal forge
hostname: its own on-disk host level when it has one, otherwise the host named by
its `origin` remote, so a clone still at the legacy `<root>/<org>/<repository>`
path is placed below its forge. A clone whose origin names no forge (a local
remote) keeps the `<org>/<repository>` suffix. The private home for Work Logs,
locks, receipts, and reports is the WB state directory `<root>/.wb`.
For a checkout inside its own canonical clone instead, set this user-only
configuration:

```yaml
version: 1
worktrees:
  store: repository-local
```

That mode prints `<canonical-repository>/.worktrees/<task>` and changes no
task's claim, branch, or Work Log identity. In central mode, `worktrees.root`
optionally overrides the store root:

```yaml
version: 1
worktrees:
  root: ~/.wb/worktrees
```

WB expands `~`, requires the resulting root to be absolute, and prints
`<root>/<task>/<host>/<org>/<repository>`. The store mode and root are
machine-local user policy; repository policy may set a branch prefix but cannot
select either, and an attempt to do so is rejected with an error naming the
user-only configuration path. Existing linked worktrees governed by the
same projects root, including a populated historic `<projects-root>/.wb`, remain
discoverable; they are never silently selected as a new create target or
relocated because the default changed.

## Branch policy

Without an exact branch or prefix, WB uses `<task>` itself. The precedence is:
exact `--branch`; CLI `--branch-prefix` (an explicit empty prefix means no
prefix); repository `.wb/worktrees.yaml` from the exact fetched target-base
commit; user `$XDG_CONFIG_HOME/wb/worktrees.yaml` or
`~/.config/wb/worktrees.yaml`; then the task. Repository policy never comes
from whichever branch the canonical checkout currently shows. A policy is:

```yaml
version: 1
worktrees:
  branch_prefix: feature/
```

Do not use harness names in branch spelling. Work Logs carry runtime and model
provenance. `--branch` and `--branch-prefix` together, including an explicitly
empty `--branch`, are rejected before fetch or worktree mutation.

## Resume

Use `--resume` only when the open work belongs to this exact task and branch:

```sh
wb worktree create <task> --resume \
  <owner/repository> --model unknown \
  --original-prompt-file <private-prompt-file>
```

WB recovers the registered branch and active Work Log claim before it consults
current naming policy. A changed repository/user prefix cannot split the task;
use exact `--branch` only to assert the recovered branch. WB preserves the
existing claim and projection. A different explicit run, agent, runtime, or
model requires an audited handoff instead of a silent reclaim. Preserve all
existing changes and inspect them before continuing.

If Work Log publication fails after Git publishes coordinated worktrees, WB
returns typed exact outcomes, writes durable cleanup receipts when possible,
rolls back every asset published by that invocation, and terminalizes written
claims append-only. If rollback cannot be proven, inspect the reported exact
path/backlog with `wb worktree list` and `wb worktree retire`; never guess or
delete it with raw Git. Prompt and identifier errors are rejected before
mutation.

## Restore retired worktrees

Use the task name and one saved remote ref per repository. Use
`owner/repo:branch`, `owner/repo@tag`, or `owner/repo#PR` for a pull request
whose head belongs to its base repository. Register the invoking session
before restoring. Supply the model and original prompt for the new Work Logs.

```sh
wb worktree restore fix-login acme/app:fix-login acme/lib@retired/2026-12-01-fix-login-0123456789ab \
  --model unknown --original-prompt-file /private/path/to/request
```

All refs must resolve before any checkout is created. If a repository is refused
after resolution, correct that repository's error and rerun the same command.
A clean checkout already at the requested commit keeps its existing Work Log
and owner. Use `--base` to set the recorded lifecycle base when it differs
from `main`.
