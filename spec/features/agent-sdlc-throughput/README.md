---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: Agent SDLC Throughput

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-sdlc-throughput?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-sdlc-throughput?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-sdlc-throughput?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/agent-sdlc-throughput?op=request-change) |
**Status:** Draft
**Source Ideas:** —

## Summary

Make the common agent change a two-command WB journey while preserving isolated
worktrees, exact remote receipts, and recoverability:

```text
wb worktree create <task> ...
# the agent edits and reviews files; exact-path formatters run immediately
wb worktree land <worktree...>
```

WB owns deterministic subprocess execution, resource admission, validation
receipts, integration queues, dependency waves, and lifecycle cleanup. The
primary operating model is one orchestrator with three to seven concurrent
author/research streams on a four-vCPU VM. Agents may remain numerous while WB
admits no more CPU-heavy work than the machine can sustain.

Prepare callers may opt into three nested validation budgets: an overall
prepare deadline, a logical-check deadline, and a process-isolated Go shard
attempt deadline. They are explicit controls: existing `--timeout` behavior
and zero-valued new flags remain unchanged. On a four-vCPU machine, start with
`--prepare-timeout=30m --check-timeout=12m --shard-attempt-timeout=5m` and tune
from durable receipt evidence rather than making those values implicit defaults.

This Feature coordinates existing lifecycle, stream, quality, merge, and Work
Log contracts. It does not weaken canonical-clone immutability or create a
second ownership, receipt, cache, or recovery system.

## Founder Direction

The following are founder statements from the September 4, 2026 discussion:

- *“wherever possible try to offload deterministic work to CLIs - wb
  specifically. Ideally batched.”*
- *“Ideally small change should look like wb worktree create; AI agent work;
  wb worktree land.”*
- *“I tend to think that for me most comfortable way to work is to have
  orchestrator and 3-7 streams working in parallel.”*
- *“I often run agents in vm with limited cpu - mine has 4 virtual cores.”*
- *“I’d say agent should never run tests directly.”*
- *“Go already caches and reuse test results where possible.”*
- *“Go fmt and prettier are pretty fast and important to run as close to edits
  as possible.”*

The proposed three-unit CPU budget, scheduler shape, command spelling, warm-slot
policy, and lesson curator are design recommendations rather than founder
rulings.

## Problem

The current process protects source and recovery well, but agents repeatedly
pay for orchestration WB can perform deterministically. They invoke formatter,
test, build, and Git commands separately; wait on local hooks and CI; repeat
broad checks after focused failures; and manually carry dependency, landing,
cleanup, and lessons state between sessions.

### Measured Baseline

A read-only September 4, 2026 scan found:

| Evidence | Result | Interpretation |
|---|---:|---|
| Local WB hook events, last 30 days | 501 push attempts, about 23.4 machine-hours | Local push validation is a material cost. |
| Push-hook latency | p50 94.2 s, p90 422.8 s, p95 602.4 s | The ordinary push path often blocks an agent for minutes. |
| Commit-check latency | p50 76 ms, p90 407 ms, p95 787 ms | Focused commit feedback is cheap and should stay close to edits. |
| Laptop Work Logs | 2,126 claims; 1,798 sealed (84.57%) | There is enough lifecycle volume to justify deterministic coordination; unsealed claims are censored. |
| Laptop sealed claim lifetime | p50 24.19 min, p90 978.27 min | Flow has a long tail, but this includes work, waits, and parking. |
| Laptop claim to PR merge | p50 15.04 min, p95 915.06 min | Review and landing tails are substantial. |
| Laptop PR merge to cleanup | p50 4.30 min, p90 13.49 days | Cleanup is usually fast but has an extreme ownership tail. |
| VM Work Logs | 383 claims; 299 sealed (78.07%) | A second host shows similar incomplete lifecycle evidence. |
| VM sealed claim lifetime | p50 18.53 min, p90 530.20 min | The VM also has a long flow tail. |
| VM PR merge to cleanup | p50 1.37 min, p90 188.89 min | VM cleanup is materially healthier than laptop cleanup. |
| Laptop dependency reports | 47 reports; 81 downstream repositories; 19 revisited | Shared consumers are repeatedly revisited across waves. |
| Not-enforced lesson listing | 196 lines, 17,268 bytes | The whole improvement backlog is unsuitable worker preflight context. |
| WB skill source | 67 files, 258,374 bytes | Skill routing and deduplication matter; this does not prove every harness loads every byte. |
| Small WB candidate local gate | 21 min 24.8 s | A focused two-file repair paid a full candidate gate, then an unrelated target baseline, before CI. |
| `wb pr land` exact-CI waits | about 5–6 min each | One command absorbed 8 manual calls and about 3,400 estimated tokens, but emitted no progress while waiting. |
| Provider receipt-backed landing | 6 min 30.2 s | Merge and target CI were visible; cleanup spent about 3 min 48 s repeating the already-completed canonical-sync phase. |
| `wb ci wait` exact-head observations | about 2–5 min | JSON mode emitted no stderr heartbeat until its terminal result. |
| WB shared skills-sync focused test | 8.6 s | Named affected tests gave useful local feedback without running the integration-heavy `cmd/wb` package broadly. |
| WB shared skills-sync ordinary pushes | 4.38 s and 3.67 s | The fast publication lane kept both author pushes below five seconds. |
| WB shared skills-sync pull-request CI | 5 min 6 s | One exact candidate run carried build, vet, lint, race, and coverage; the agent did not repeat race or broad coverage locally. |
| WB shared skills-sync main/release CI | 6 min 16 s | The exact landed SHA passed 14 checks including release assets and platform smoke tests. |
| `wb pr land --timeout 20m` | refused before network access | The command exposed a total-timeout flag but forwarded it as a CI slice whose hidden maximum was nine minutes, wasting a deterministic retry. |
| WB shared skills-sync landing | about 6 min 30 s | Progress stayed visible at ten-second intervals, but preflight cleanup cost about 31 s and terminal cleanup exceeded 48 s before the caller transport closed. Remote and local receipts nevertheless proved cleanup completed. |
| WB landing-timeout pull-request CI | 4 min 44 s | Eight exact-head checks passed; the agent ran only the named 1.2-second local regression and scoped static checks. |
| WB landing-timeout landing | 2 min 6 s | Exact checks were reconfirmed in 27 s, preflight inventory cost 30 s, and terminal cleanup cost 65 s. Cleanup inventory, rather than test execution, dominated the WB-owned portion. |
| WB landing-timeout main/release CI | 5 min 59 s | Fourteen exact-main checks passed and published WB v0.96.1. |
| Released WB v0.96.1 repository-filtered inventory | 21.41 s, about 42 KB output | Registry recovery still invoked Git across unrelated canonical clones and emitted unrelated missing-worktree diagnostics. |
| Exact-repository inventory candidate | 10.73 s, about 17.7 KB output | Applying the known repository before canonical and registry Git inspection cut the same real-fleet walk by 49.9% and reduced diagnostic volume by about 58%. |
| WB exact-repository single-call landing | about 6 min wall | WB v0.96.1 absorbed 3 min 49 s of pull-request CI plus merge and cleanup in one call, but a local-link guard stayed silent for about 30 s before the progress clock began; reported landing time was 5 min 32 s. |
| WB exact-repository main/release CI | 5 min 42 s | Fourteen exact-main checks passed and published WB v0.96.2. |
| WB local-link progress landing | 6 min 17 s | Candidate CI consumed 5 min 27 s; exact-repository preflight cleanup took 10.5 s and terminal cleanup took about 34 s. The release smoke emitted immediately, heartbeated at 10 s, and finished the local-link preflight at 10.35 s. |
| WB local-link progress main/release CI | 6 min 1 s | Fourteen exact-main checks passed and published WB v0.96.3. |
| Shared self-update provider landing | 2 min | Exact candidate CI consumed 1 min 34 s; merge and remote verification took under 4 s; terminal cleanup took about 22 s. |
| Sneat Go PR #1070 first consumer | Prior `main` (`7286108c…`): 9 min 33 s Go CI, 15 min 37 s end to end, 21 min 28 s aggregate runner. Merge commit `3649e98ac974c5049fdfbd6ecfa51584c4017c3a`: 5 min 1 s Go CI, 8 min 13 s end to end, 8 min 1 s aggregate runner. | Reuse reduced wall time about 47% and aggregate runner time about 63%. Exact job steps skipped lint, tests, coverage, Coveralls, and Java/Node/Firebase setup while the exact-main build, artifact, deploy, health, and Chatwright smoke passed. |

Sneat Go PR #1070 is the first measured consumer evidence for
`pr-land-syncs-and-main-reuses-exact-validation`: the merge-commit receipt is
`3649e98ac974c5049fdfbd6ecfa51584c4017c3a`, and the passing deployment path
retained build and production smoke proof while omitting only work already
covered by the reusable exact validation receipt.

During this investigation the shared `/Users/alex/.local/bin/wb` changed from
the released `sneat-dev/wb` revision `6217a510` to feature-build revision
`172a853c`. The replacement then warned that synchronized skills came from the
other build. This is direct evidence that concurrent feature work can mutate a
tool used by every agent and invalidate another session's verified assumptions.

The Work Log schema does not record command start/end, CPU time, memory,
process count, cache state, commit/push/PR creation, CI queue time, retry cause,
tokens, or cost. Logical claim overlap is not CPU concurrency. The evidence
therefore cannot yet establish that Git worktree materialization is the primary
startup bottleneck. Repository-local placement is too new for a useful
performance comparison.

### Current Validation and CI

WB's staged Go commit hook checks `gofmt` and vets touched packages. Its Node
hook checks changed files with configured Prettier and ESLint. That scope is
appropriate, although formatting should happen immediately after edits and the
commit hook should normally only verify it.

The WB repository's non-stream pre-push template runs `go vet ./...` plus an
eight-process coverage run. On a four-core VM this can oversubscribe the machine
and duplicates pull-request CI. Default coverage omits `-count=1` so unchanged
successful packages can use Go's test-result cache. `-count=1` is reserved for
intentional fresh reruns; nightly full race deliberately retains it. Focused
development tests also allow Go's result cache.

GitHub CI is clear and usefully parallel: format/tidy, vet/build, lint,
eight-shard coverage, and scoped race are separate, while full-module race is
nightly/manual. In run `33918379694`, release eligibility took 6 seconds,
coverage dominated at 4 minutes 35 seconds, and the required aggregate was
green in 4 minutes 54 seconds. That run does not justify restructuring CI. The
measured local duplicate gate is the larger problem.

## Behavior

### Primary Journey

1. The orchestrator creates or resumes named isolated worktrees through WB.
   Creation returns when each checkout is safe to edit. Dependency preparation
   may continue as a queued operation with a durable ID.
2. Three to seven author/research agents edit concurrently. Exact edited paths
   are formatted immediately. Agents submit tests, builds, dependency
   operations, and Git commands through WB rather than launching heavy
   subprocesses directly.
3. WB admits work against one machine-wide budget, coalesces equivalent checks,
   supersedes obsolete queued checks, and publishes bounded receipts. Agents
   continue reasoning or editing while non-blocking checks run.
4. A stream reports only a fresh actionable failure. A success remains silent
   until status or landing needs its receipt.
5. The orchestrator submits compatible completed worktrees to one durable
   merger lane per repository/target. WB validates once, lands through the
   permitted route, proves the remote receipt, synchronizes an eligible
   canonical checkout, and terminalizes or explicitly recycles every source.
6. An AI merger is created only for a semantic conflict, behavioral decision,
   or review WB cannot resolve mechanically.

**Observable good result:** three to seven agents remain productive, heavy
subprocesses stay within the configured CPU/memory budget, equivalent
validation runs once, every result is bound to immutable inputs, and completed
work has one owner through remote receipt and cleanup.

### Other Operating Modes

- **One orchestrator per stream:** every orchestrator uses the same machine
  scheduler and repository merger lane, so session count does not multiply CPU
  budgets or landing owners.
- **Single agent or human-led task:** an interactive command waits by default;
  `--async` returns an operation receipt. The same create/edit/land journey
  applies.
- **Recovery:** recovery and landing work outrank new background validation.
  A successor resumes durable intents and lifecycle receipts.
- **Larger machines:** budget follows explicit capacity. Raising agent count
  never raises CPU admission automatically.

### Governed Command Execution

Agents MUST submit test, build, lint, dependency-install, and Git commands
through one WB execution gateway. Direct heavy commands in a WB-managed agent
worktree MUST be refused by the harness guard with the sanctioned WB command.

Use a compatible extension of the existing `wb run` recipe command:

```text
wb run [--async] -- go test ./internal/worktrees -run TestName
wb run -- git commit -m "..."
```

Without `--`, the existing `wb run <recipe>` behavior remains unchanged. The
boundary preserves the child argument vector and removes ambiguity between a
recipe name and an executable. Recognized commands receive resource
classification, cache policy, bounded diagnostics, and result fingerprints.
Unknown commands may be scheduled but MUST NOT be deduplicated or treated as
replayable.

Intent verbs remain preferred: `wb worktree land`, checkpoint, dependency,
cleanup, and recovery commands carry stronger semantics than raw Git. The Git
wrapper is the governed compatibility path when no intent verb exists.

Formatting, `git add`, `git commit`, checkout/branch mutation, and lifecycle
transitions are synchronous because the agent needs their effects. Tests,
builds, coverage, dependency preparation, CI observation, and exact-SHA pushes
may be asynchronous. A queued push records the exact source SHA and destination
ref and refuses if either changes.

### Toolchain Isolation

Feature work MUST NOT replace the shared installed WB executable or synchronize
global agent skills as a side effect of build, test, hook, or local validation.
WB execution uses the caller's pinned WB revision or a private content-addressed
build produced for that worktree. Only a verified release/install operation may
atomically update the shared executable and then synchronize skills from the
same exact revision. Operation receipts record the WB, Go/Node, dependency, and
policy fingerprints they used.

### Immediate Formatting

After an edit transaction, a harness/editor hook passes exact changed paths to
WB. WB runs `gofmt` on existing changed Go files and configured Prettier on
supported changed files. A short debounce may batch a multi-file edit, but
formatting never waits behind a heavy-work queue.

The commit hook verifies staged paths and keeps cheap focused static checks.
Landing rechecks candidate-changed paths. No edit or commit hook starts
repository-wide formatting, tests, coverage, or race.

### Validation Ladder

| Stage | Default work | Cache policy |
|---|---|---|
| Edit | Exact-path formatter; named diagnostic when requested | Reuse native caches. |
| Commit | Staged diff/format plus cheap touched-package static checks | Reuse native caches; no tests. |
| Development | Named test or affected package/direct dependants through WB | Allow Go test-result cache. |
| Land candidate | Changed-file format plus affected static/test scope; widen for shared/build surfaces | Reuse matching WB receipts and native caches. |
| Pull-request CI | Full tests/coverage policy and scoped race | Allow native caches unless policy explicitly requires a fresh run. |
| Nightly/manual CI | Full-module race and other expensive assurance | Fresh deliberate run. |

Module manifests, lockfiles, build tags, generators, CI, and shared public APIs
widen candidate scope deterministically. Docs-only changes run no Go checks. A
test-only change starts with its package. After a broad failure WB schedules
the named failing package/test rather than repeating the broad gate.

`wb worktree land` consumes matching receipts and runs only missing required
checks. It returns to an agent for failure or judgment, not to orchestrate
successful subprocesses.

### Four-Core Resource Scheduler

Every WB-owned operation is submitted to one local daemon, which stores an
append-only intent queue and launches short-lived workers. Synchronous CLI calls
wait for the same receipt that `--async` returns immediately. Existing typed
packages continue to own Git descriptors, task locks, claims, Work Logs, merge
receipts, and recovery; the daemon owns admission, scheduling, and delivery.
Immediate exact-path formatting may run directly because it uses no CPU queue.

The CLI uses protobuf contracts through ConnectRPC over a user-restricted local
transport: `<projects-root>/.wb/runtime/daemon.sock`, a mode-0600 Unix domain
socket on macOS/Linux, or `\\.\pipe\wb-<user-SID>`, a current-user-only named
pipe on Windows. A custom dialer changes only the transport; generated request,
receipt, enum, error, deadline, and cancellation contracts remain identical.
When a harness sandbox denies or cannot reach the protected socket, normal
worker RPCs use an explicit project-root file bridge. The bridge carries those
same Connect unary payloads in bounded, owner-only, atomically renamed
envelopes under `<projects-root>/.wb/runtime/file-bridge`. HMAC authentication,
payload digests, queue generation, and target worker identity fence every
request and response. The daemon alone dispatches them into the queue service;
the bridge never executes a command or persists environment overrides. Protocol
or authentication failures do not select the fallback.
The local channel accepts typed lifecycle operations and the local-only raw
`wb run -- <argv>` compatibility gateway. `SubmitOperation` carries an
idempotency key; `GetOperation`, `WaitOperation`, and `CancelOperation` own the
lifecycle. `WaitOperation` accepts an opaque `after_cursor` and bounded wait so
a dropped stream or daemon restart resumes without losing progress.
`GetDaemonInfo` reports daemon build, protocol version, queue schema, scheduler
generation, and `ready` or `draining` state.

If the daemon is absent, the CLI starts the registered launchd, systemd user,
or Windows per-user service and retries within a bounded startup window. An explicit recovery mode
may execute locally under the same cross-process CPU leases, but silent daemon
bypass is forbidden because it would create a second scheduler.
WB installation registers the per-user service; normal users and agents do not
start it manually. Help, version, daemon install/status/repair, and exact-path
formatting are bootstrap-safe without the daemon. If supervised startup fails,
other governed or mutating operations refuse with the exact repair command.
`--local-recovery` is an explicit, receipted emergency path rather than an
automatic fallback.

The lifecycle surface includes `wb daemon install`, `start`, `status`, `stop`,
`restart`, `repair`, and `uninstall`. `stop` reports active and queued work and
refuses while a mutating worker is between durable boundaries unless the caller
selects an explicit bounded drain mode. `restart` is the ordinary upgrade and
recovery operation: it persists new asynchronous requests while the old
generation drains, restarts through the platform supervisor, and resumes the
same queue under the new generation. These commands work through launchd,
systemd user services, and Windows per-user service/task supervision rather
than inferring ownership from a terminal or parent PID.

### Lifecycle MVP: loopback ownership and handoff

The first operational lifecycle slice is `wb daemon start|status|stop|restart|recover`.
Each command accepts canonical `--format=text|json`; `--json` is the shortcut
for JSON. `recover` dry-runs by default and clears an interrupted transition
only with `--apply`, after proving the recorded owner dead and the lifecycle
state safe to fence or already stable. The transition lock is one retained,
owner-only inode guarded by a kernel lock; an atomically replaced sidecar keeps
PID evidence crash-safe. Process death releases exclusion without deleting its
ownership evidence. `start` is idempotent when a reachable loopback daemon has the exact
installed executable provenance (path, SHA-256, WB version, and revision). If
that provenance differs, it marks the old generation draining, waits for it to
stop, then starts the installed executable with the next durable queue
generation. `restart --if-running` is used only after a verified WB install so
an update never starts a previously absent daemon.

An idle retained lock reports `no_stale_owner`, not `already_recovered`, because
no recovery action occurred. Owner-only validation and advisory locking use the
shared `strongo/cli-helpers/daemonlifecycle` implementation. Windows MUST verify
a protected current-user DACL and keep the lifecycle recovery and protected
file-bridge paths available; Unix mode bits are not accepted as Windows proof.

The lifecycle record is private local state, atomically written with a schema
version, fenced queue generation, owner provenance/token, and predecessor
handoff. `wb run --async --worker <stable-id> -- <argv>` and `wb daemon
operation submit` dispatch through the durable queue; `get`, `wait`, and
`cancel` address the returned operation ID. Worker jobs remain queued for their
named worker across generations; trusted raw jobs resume only while the
external raw-execution policy remains valid. A job that was running at
process exit becomes `recovery_required` rather than being executed twice.
Ordinary commands remain daemon-free; only an explicitly daemon-backed async
operation may request startup. The foreground `serve` path emits an alive
heartbeat to stderr at least every ten seconds while it runs.

`status` reports the persisted lifecycle state, the platform process manager's
authoritative ownership of the recorded PID, and the loopback API probe as
separate facts. A failed API probe includes its exact error and does not rewrite
a supervisor-owned `ready` generation or restart it. In particular, a sandbox
that denies loopback access can report `operation not permitted` while launchd
still owns a healthy listener; that caller-local failure must not churn the
queue generation. `start` remains idempotent for the same managed process even
when its caller cannot probe the API. `stop` and `restart` are explicit and
preserve the durable queue handoff record; genuine startup failure remains an
error with the daemon log path.

The loopback HTTP dashboard remains read-only. (Amended 2026-10-01:
[cockpit-actions](../cockpit-actions/README.md) adds a second,
owner-session-authenticated entry on the loopback listener that admits typed
actions only, never an argument vector; the owner-token RPC described next is
unchanged, and the former operations dashboard was read-only until it was retired on 2026-10-02.) Operation mutations use
ConnectRPC on a separate mode-0600 Unix socket and require the private lifecycle
owner token, which is not passed in process arguments or operation receipts.
Raw command execution remains disabled by default even for an authenticated
local caller. It requires an administrator-created mode-0600 policy under the
OS account's configuration directory, outside the agent-writable projects
root; WB has no command or startup path that creates or enables it. The daemon
itself re-reads the policy for every submission and immediately before launch,
so missing, malformed, symlinked, in-project, incorrectly permissioned, or
revoked policy fails closed. A queued command denied at restart or launch moves
to `recovery_required` without execution. Idempotency equality binds the key to
cwd, argv, allowlisted environment, and requested CPU units; a changed payload
is rejected, and key/argv sizes are bounded before persistence.
Only a small, explicitly allowlisted set of non-secret display/CI environment
values can enter a durable operation record. Windows builds retain the same
named-pipe endpoint abstraction and fail closed until the native named-pipe
listener/client adapter is enabled; there is no TCP fallback. Remote HTTPS,
MCP, and dashboard streaming are outside this slice.

Normal daemon-backed agent jobs execute only in a long-lived `wb worker
connect` process started inside the caller or harness sandbox. The worker
registers a stable caller-supplied ID, exact WB build and protocol, OS and
architecture, CPU capacity, and one or more explicit canonical roots. The
daemon journals and schedules the request, including argv, but never receives
the worker's environment or launches its process. The submitter must name the
stable target worker ID; the daemon rejects an omitted target and leases the
job only to that identity when its capacity and roots admit it. It never picks
another compatible worker. Secrets must therefore stay in the worker's
inherited environment and never appear in durable argv. The worker independently resolves
and checks the assigned working directory before execution, inherits its own
sandbox and environment, emits progress and renews the lease every five
seconds, bounds returned output, and completes the durable receipt.

A reconnect with the same stable worker ID creates a new worker generation and
moves any operation still leased to the previous generation to
`recovery_required`. An expired heartbeat or explicit disconnect does the same.
Queued jobs remain queued across daemon generations and are leased after the
same stable worker identity reconnects. The Windows client and listener retain the
current-user named-pipe endpoint abstraction and fail closed while that native
adapter and owner-only file ACL verification are unavailable; no TCP fallback
is permitted. The administrator-owned
WB v0.105.0 raw-execution policy remains available only through `wb daemon
operation submit` as a trusted recovery fallback.

The four-vCPU default has three CPU units, preserving one core for interactive
work. On a machine with fewer than 8 CPUs, WB keeps this table exactly, with
no adaptive sharing:

| Work class | Units | Limit |
|---|---:|---|
| Exact-path format/local metadata | 0 | Immediate with short timeout. |
| Focused Go test/vet or light lint | 1 | Fair-queued by session. |
| Broad Go/Node test or build | 2 | Child parallelism capped to units. |
| Angular/Nx production build | 2 | At most one at a time. |
| Coverage or race | 3 | One local run; normally CI-owned. |
| Git fetch/remote observation | network slot | Four by default. |
| Git/common-dir mutation | classified | One writer per canonical repository. |

On a machine with 8 or more CPUs, a "heavy" job (a broad Go/Node test or
build, or any coverage or race run) is instead admitted adaptively. This
replaced an earlier fixed-weight design after three agent lanes serialized
behind one `go test ./...` for about 45 minutes on a nearly idle 18-core
machine (sneat-dev/wb#621), observed at a load average of 2.7 with 56%
memory free. The founder:

> "Can we make it smarter? If no queue we can start 100%. If something is
> running and queue has more than 2 items start 2 with 2/3. If all finished
> and in queue only one item start with 100%. If 3 items in queue start 3
> each 50% of cores"

and, once the total-allocation question came up:

> "Should we allow 2nd runner in parallel with 50% cpu? So 1st 100% and
> total 150%"

Lead design, formalized from the founder's words: with N = the machine's
logical CPU count (`runtime.NumCPU`), a
heavy job's allocation depends on k, the number of heavy jobs that will be
running or waiting once it is admitted (itself included):

| k | Share |
|---:|---:|
| 1 | N (100%) |
| 2 | N × 2/3 |
| ≥3 | N / 2 |

A newly admitted heavy job actually gets `min(share(k), 1.5×N -
allocated_heavy)`, where `allocated_heavy` is the sum of already-running heavy
jobs' own fixed allocations — so the total across concurrently running heavy
jobs never exceeds 150% of N. If that result is below N/4, the job waits
instead, in strict FIFO order among heavy waiters (lead design: this
replaces the backfill-with-aging admission from the earlier brief entirely —
strict FIFO among heavy waiters, and focused jobs never wait behind heavy
ones). At most 3 heavy
jobs ever run at once, kept only as a defensive bound — the share floor (N/2
at k≥3) and the 150% cap already make a 4th concurrent heavy job impossible.

A focused job (a single-package Go test/vet, or a light lint) is not heavy:
it always gets `max(1, N/8)`, is admitted immediately, and never waits behind
a heavy job or takes a heavy slot.

Allocation is fixed at admission and never revised for a job already
running, because a running process's `GOMAXPROCS` cannot be changed. A job
admitted alone at 100% keeps that share even after others arrive and are
admitted at a smaller one; a burst can therefore briefly leave the machine
oversubscribed. Lead design accepts this trade-off: these commands mostly
wait on I/O and subprocesses, not pure CPU, so the oversubscription is brief
and rarely binding in practice.

WB sets `GOMAXPROCS`, Go `-p`, and Nx's own `NX_PARALLEL` from the
allocation — no Vitest-specific worker-count variable is set today, since
Vitest does not read `NX_PARALLEL` — and the caller's own explicit `-p` or
`GOMAXPROCS` still wins over the derived value. One scheduler slot cannot
hide eight test processes. The existing dependency-stream cap of at most
two Go builds, one Angular build, and three validation lanes remains the
upper bound.

**Known limitation (sneat-dev/wb#642 follow-up):** the heavy pool above, the
small-machine budget-sum `Acquire` pool, and any other caller sharing that
same plain unit-weighted capacity (for example `internal/repositoryevents`)
are three separate accounting namespaces on disk. A heavy job and a legacy
`Acquire` caller never contend with, or see, each other's admissions, so
the machine-wide picture `wb run --queue` shows is per-pool, not global.
Unifying them into one accounting surface is tracked separately rather than
folded into this fix.

`wb run --queue` shows each running holder's fixed allocation alongside the
current k (every heavy job alive, running or waiting, right now).

Admission uses weighted fair queuing by session with aging. Recovery,
interactive human work, ready-to-land candidates, and blocking focused tests
outrank speculative background work. Priority reorders queued work but never
interrupts a destructive operation.

Queued cancellation is terminal. Cancellation or process death after mutation
begins records `recovery_required`. Late results are accepted only when intent,
scheduler generation, canonical identity, tree, target, and policy fingerprints
still match.

### Scheduler Upgrade

Every CLI/scheduler handshake carries the WB build revision, protocol version,
queue schema, process-start identity, and scheduler generation. A verified
shared WB installation triggers a controlled restart:

1. The installer atomically publishes the verified versioned binary and install
   receipt.
2. The old scheduler enters `draining`: it stops dispatching new operations to
   workers but continues accepting requests into the durable queue.
3. Read-only work may be cancelled and resubmitted; mutating workers reach the
   next durable lifecycle boundary.
4. The old scheduler checkpoints its queue generation and exits.
5. The supervisor starts the new exact revision, which replays durable intents,
   validates schemas/fingerprints, and reacquires only safe leases.
6. The new scheduler publishes `ready` and dispatches the queued operations
   under the new generation. Asynchronous callers already hold their operation
   receipts; synchronous callers continue waiting across the restart.

A compatible client may observe the old scheduler while it drains. New requests
are fingerprinted and persisted against the next scheduler generation, so an
upgrade does not create an availability gap. An incompatible client requests
this controlled restart or refuses with the exact recovery command. If drain
exceeds its timeout, WB names the blocking operation and keeps the old process
alive; it never force-kills a Git mutation. After a crash the supervisor
restarts immediately and rebuilds from durable queue and lifecycle receipts.
Private feature builds neither replace the shared binary nor restart the shared
scheduler.

### Fleet Inventory Index

Fleet-wide discovery remains available for unfiltered list, orphan, GC,
`cleanup --all-merged`, collision, and displaced-worktree recovery journeys.
Repository-scoped operations must apply their known owner/repository before
starting Git subprocesses.

The daemon maintains an incremental local inventory index. Canonical-clone
discovery is keyed by projects-root directory identity and metadata; each
clone's linked-worktree registry is keyed by `.git/worktrees` identity and
metadata; active claims are keyed by their task Work Log generation; placement
layouts are keyed by user configuration generation. Cache entries carry their
source fingerprint and observation time. Before merge, branch deletion, or
worktree removal, WB revalidates the exact selected repository, claim, Git
registry, and remote SHA. A cache reduces discovery work but never authorizes a
mutation by itself.

The initial implementation slice persists this fingerprinted index for the
read-only daemon dashboard. Mutating fleet commands deliberately remain on
fresh `ScanLocal` discovery until each write journey proves its
exact-repository revalidation immediately before the mutation.

### Cross-machine synchronization

Each registered machine runs its own local scheduler and keeps durable queue
authority local. Cross-machine coordination distributes immutable events and
remote receipts; it does not migrate a running process or lease between
machines.

When a PR lands, WB publishes the repository, target ref, and exact observed
remote SHA. Every online registered machine fetches that repository promptly.
It fast-forwards the canonical target only when the checkout is clean, has no
local commits, and no local repository writer holds a lease. Otherwise WB
records `target_update_pending` and applies the fast-forward when the lease
clears. Active feature worktrees are never silently rebased or reset; only new
worktrees consume the synchronized target automatically.

The default transport is outbound HTTPS from each daemon to an event relay or
authoritative receipt feed, which avoids exposing a laptop or VM to unsolicited
inbound traffic. A local or mutually authenticated HTTPS ConnectRPC API exposes
typed enqueue, status, wait, wake, and health operations. SSH is a supported adapter for a
user-controlled registered machine. Delivery is at least once and processing
is idempotent on `(repository, target ref, remote SHA, machine)`.

The hosted GitHub App, relay, and typed control-plane API use the dedicated
origin `https://wb-github-app.sneat.dev`. That hostname is routed to the same
existing sneat-go service on Cloud Run; it is a host boundary inside the shared
deployment, not a separately deployed application service. sneat-go contains
only the narrow route/configuration adapter and mounts the Workbench-owned
module that implements the API. Human pages remain under
`https://sneat.work/bench`.

A machine may optionally publish that API through Cloudflare Tunnel. The WB
daemon binds only to loopback or a Unix socket; `cloudflared` creates the
outbound tunnel and Cloudflare Access requires a distinct, revocable service
identity for each calling machine. The published API is typed: it accepts
allow-listed operations and bounded repository/ref/SHA inputs with idempotency
keys. It never exposes the generic local `wb run -- <argv>` surface as remote
arbitrary command execution. WB validates authorization again at the daemon and
records the caller machine on every accepted intent.

An optional WB GitHub App is the preferred remote change signal. It subscribes
only to repository selection, push, pull request, check run/suite, workflow,
and release events needed by installed WB features. The receiver validates the
webhook signature, deduplicates the stable delivery ID, durably enqueues the
event, and returns promptly. Registered daemons keep an outbound authenticated
stream to the relay and receive a compact repository/SHA wakeup only when they
have declared an interest. Burst events are coalesced; the daemon performs one
fresh exact GitHub read before acting because webhook delivery is a wakeup, not
an authority receipt. Offline daemons resume from an opaque durable cursor, and
low-frequency reconciliation polling remains the missed-event safety net.

The relay has free and paid service modes without restricting the local WB CLI.
A public repository qualifies for free relay delivery when its root `README.md`
contains a discoverable WB section linking to `https://sneat.work/bench`.
Private repositories and public repositories without that attribution consume
a paid entitlement. An account may use a small configurable number of otherwise
paid repositories for evaluation. Entitlement is resolved from the installation
and repository identity at dispatch time, cached briefly, and recorded with the
delivery decision. The receiver still authenticates, deduplicates, persists,
and promptly acknowledges an ineligible event; it records `not_entitled`
instead of dispatching daemon wakeups or repeatedly redelivering the webhook.

The loopback/HTTPS listener never exposes the local raw-command endpoint.
Connect's browser-compatible protocol lets the future dashboard use the same
generated service without a separate REST gateway.
Read models expose machines and heartbeats, repositories and target freshness,
queued/running/terminal operations, validation cost percentiles, dependency
waves, streams, and worktree lifecycle alerts. Event delivery uses opaque
cursors so a dashboard can resume without replaying the full log. Read-only
dashboard credentials cannot enqueue or cancel work; operator actions use a
separate scope and idempotency key. CLI reports, the MCP adapter, and the web
dashboard consume these contracts instead of reading daemon database files.
The dashboard surface is `https://sneat.work/bench/dashboard`, implemented in
`sneat-co/workbench-web`; it remains after the scheduler, telemetry, and event
contracts in delivery order.

`wb dashboard` opens that hosted cross-machine view in the platform browser.
`wb dashboard --local` (deprecated 2026-10-02: the local operations pages are
retired and `wb cockpit` replaces them; cockpit#req:legacy-dashboard-retired)
starts or reuses the current machine's loopback daemon and opens its Cockpit. Non-interactive and `--format=json` invocations return
the resolved URL without launching a browser, so agents and scripts can discover
the same surface without a desktop side effect.

The WB-owned provider layer keeps the host boundary narrow. Its durable
projection documents retain canonical GitHub subject IDs and explicit public
opt-in state; `ProjectionKey` hashes `(scope, subject ID)` for stable document
keys. A host supplies a `ProjectionStore` adapter for Firestore or another
durable store, a Firebase bearer-token viewer resolver, and a GitHub
installation membership resolver. The provider aggregates only authorized
projection documents and fails closed when membership cannot be proven. The
storage collection names and route-to-scope mapping are documented in
`api/githubapp/README.md`; this slice does not invent a Firestore schema inside
Sneat Go or claim that a read model exists before the host binds one.

### Consolidated worktree table journey

1. **Start — publish from each development machine.** The laptop and VM each
   publish a timestamped WB snapshot containing their current managed
   worktrees. **Observable good result:** the provider has one immutable
   machine-labelled observation per publisher; a worktree carries repository,
   task and stream, branch, lifecycle and owner state, optional pull-request
   evidence, last activity, and an explicit attention reason, while local
   checkout paths remain local-only recovery data. A machine that stops
   publishing remains visible with its last snapshot time, effective heartbeat,
   and a stale label rather than being misreported as an empty machine.
2. **Middle — open the signed-in dashboard.** The browser requests
   `GET /v0/workbench/worktrees`; WB resolves the Firebase viewer and the host
   proves access to each exact machine before its rows enter the response.
   **Observable good result:** the table has one row per authorized published
   worktree across both machines, identifies the machine in its own column,
   links a known pull request, and returns `404` without enumerating machine or
   repository names when viewer or machine authorization is absent.
3. **End — narrow the operational question.** The user filters by machine,
   repository, combined lifecycle/owner status, stream, task, or
   `needs_attention`. **Observable good result:** the provider returns only the
   matching rows in stable repository/machine/task order, preserves the newest
   authorized publish time, and each attention row explains the action needed.
   Clearing filters restores the same authorized cross-machine inventory; it
   never broadens access and never returns an absolute path, projects root,
   prompt, or local commit subject.

### Authenticated machine snapshot transport journey

1. **Start — configure one outbound publisher.** A user selects the `hub`
   remote provider, an HTTPS origin, a unique local machine name, and an
   absolute private token-file path; an embedding host may inject the same
   credential directly. There is no anonymous or HTTP fallback. **Observable
   good result:** WB validates the provider before network access, reads a
   rotatable token without printing it, and binds the outbound snapshot to the
   configured machine.
2. **Middle — publish the allowlisted observation.** WB converts its rich local
   scan into hosted schema version 1 before serialization and sends it to
   `POST /v0/workbench/machines/snapshot`. The host resolves the credential to
   one exact login and machine independently of request headers and rejects any
   payload identity mismatch. **Observable good result:** the bounded request
   contains only repository, task/stream, branch, lifecycle/owner status,
   optional pull-request link, activity time, and attention fields. Unknown or
   overlarge input is rejected before storage; absolute paths, projects roots,
   commit SHAs and subjects, prompts, credentials, repository diagnostics, and
   command output never cross or enter the durable snapshot port.
3. **End — retain one current durable row source per machine.** The server
   stamps receipt time and atomically compares the validated payload digest and
   publisher time with the existing login/machine record. **Observable good
   result:** a byte-identical retry returns the original receipt without a
   second write, a newer observation replaces the current record, and delayed
   or conflicting observations cannot regress it. The store adapter supplies
   `RemoteStateWorktreeReadModel`; authorized dashboard reads keep the latest
   observation for offline machines and calculate staleness from its
   server-received heartbeat. Transient network and 429/502/503/504 responses
   receive a small bounded retry, while authentication and validation failures
   return immediately.

Each repository has a stable page at
`https://sneat.work/bench/repo/github.com/<org>/<repo>` and each organization at
`https://sneat.work/bench/org/github.com/<org>`. Anonymous pages include only
public repositories that explicitly opt in through the root README WB section.
Signed-in pages require GitHub App installation access before revealing a
private repository's identity, count, status, or metrics. Public views expose
non-sensitive CI/release/dependency and aggregate throughput evidence; private
daemon and worktree details require a separate permission and explicit telemetry
enablement. Organization pages aggregate the same repository event and metric
contracts rather than maintaining a second data model.

Signed-in users also receive a personal throughput view across repositories they
may access. It reports landed tasks and pull requests, lead-time percentiles,
queue/validation/CI/cleanup time, retries, dependency-wave reuse, changed files
and lines, tool calls, tokens, and estimated provider cost. Token fields are
optional and identify their harness/provider source because some runtimes do not
expose authoritative usage. Derived measures include accepted changed lines per
1,000 tokens and landed tasks per million tokens, always paired with scope type,
merge acceptance, failures, and reverts. Lines per token is diagnostic evidence,
not a performance target. Public per-user visibility is opt-in; private
organization views require authorized membership and role access.

The dashboard uses graphs whenever time, distribution, concurrency, or
dependency structure is the question: stacked create-to-land timelines;
queue/CPU concurrency series; CI and cleanup latency histograms; dependency-wave
DAGs; token and cost trends; and accepted-lines-per-token scatter plots colored
by landed, reverted, or failed outcome. Every graph has the same underlying
table view and filters for user, repository, machine, model, time range, and
task type so an operator can inspect the exact receipts behind a point.

Leaderboards are separate receipt-backed views rather than one composite score:
WB usage, landed contribution, review contribution, dependency-wave savings,
CI time saved, cleanup debt resolved, and token efficiency. Each supports
7-day, 30-day, 90-day, and all-time windows. Public participation is opt-in per
user and includes only public opted-in repositories; private organization boards
require membership. Contribution rankings count landed outcomes and display
reverts and failed landings beside volume. Raw added lines and raw token spend
never determine contribution rank on their own.

Repository, organization, and user views include a latest-merges feed backed by
verified landing receipts. Each entry names the repository, exact merge commit,
pull request and related issue links, author, merged time, CI duration,
published product/repository tag or release, downstream dependency wave, and
links to inspect the underlying receipt and artifacts. Private entries follow
the same installation-membership authorization as the aggregate that contains
them.

The daemon and direct WB commands append to one sequenced operation event log.
An open dashboard follows it through resumable Server-Sent Events with
monotonic event IDs, a cursor, bounded replay, authorization filtering, and
heartbeats; local pages may subscribe to the loopback daemon, while the hosted
dashboard subscribes through `https://wb-github-app.sneat.dev`. Events cover
queue admission, worker/phase progress, CI, cleanup, synchronization, terminal
receipts, and daemon-generation changes. WebSocket transport is reserved for
future bidirectional operator controls such as cancel or reprioritize.

`wb monitor` is the terminal view over that same source and supports repository,
task, operation, session, severity, and `--since` filters.
`wb monitor --format=jsonl` emits the stable machine stream; bounded snapshots
use `--format=json`, and human output is `--format=text`. Every WB command that
offers JSON output accepts the shared Cobra `--format=<text|json|jsonl>`
contract for presentation. `--json` remains an exact shortcut for
`--format=json`; command-local output-format variants other than that shortcut
are removed from help, specifications, skills, capabilities, and tests.
Commands that write an artifact retain `--output` or a more specific artifact
path flag rather than overloading `--format`. JSONC is reserved for human-edited
configuration, never command output or receipts. A bare `--` separator is reserved for commands that
forward an arbitrary child argument vector, such as `wb run -- <command>` or
`wb exec -- <command>`; daemon, monitor, lifecycle, CI, and other typed commands
use ordinary Cobra positions and named flags without that separator. Immutable task evidence remains under
`wb worktree log`; any `wb log tail` spelling is an alias for the operation
stream and MUST NOT silently reinterpret or mutate Work Logs.

Repository synchronization follows every verified landing receipt. Replacing
the shared WB executable and restarting its daemon happens only for a verified
WB release installation; a merge to the WB repository's `main` is not itself
an executable upgrade.

### Validation Identity and Notifications

A reusable receipt is keyed by:

```text
operation + canonical repository + exact tree + scope + toolchain +
dependency/lock fingerprint + policy hash + environment class
```

Go compiler, module, and result caches remain enabled where policy permits. The
WB receipt prevents repeated command launch; it does not replace Go's cache.

Equivalent requests subscribe to one operation. A newer tree supersedes an
older queued check without cancelling a mutating worker. Success is silent and
discoverable. Failure notifies subscribers once with the smallest actionable
diagnostic. Obsolete results are recorded as stale and never reported current.

Landing validation retains failed Go shard output in a private diagnostic
directory beside its receipt, keyed by the exact candidate SHA. Compact failure
indexes must not be the only surviving evidence when many shards fail: the
operator must be able to read the original error without rerunning validation.

### Universal Progress Contract

Every WB operation that can run for ten seconds or longer MUST emit a progress
event to stderr at least once every ten seconds from start until terminal
result. Machine-readable stdout remains a single parseable document. A caller
must never need a second status command merely to distinguish healthy work from
a stuck process.

When work has measurable units, each event names the active phase, current
unit, and completed/total count. Examples include repository 4/17, check 3/8,
poll 2 with passed/pending/failed counts, or cleanup task 2/6. When a child
process cannot expose finer progress, WB emits an explicit alive heartbeat for
the active phase with elapsed time and the last completed boundary.

Process-isolated coverage reports each shard as its own bounded unit. A retry
reuses the existing plan and stable profile path, reruns only shards whose
final attempt failed, and never merges profiles until every shard has passed.
Each shard attempt has a child deadline inside the caller's overall validation
deadline. Progress names completed/total jobs, the active shard, and its
attempt; a failed attempt emits its indexed test or command failure before any
retry begins. The requested timeout remains a total validation budget, so
retries stop when the overall deadline expires.

A completed phase is historical evidence, not the current phase. A heartbeat
MUST NOT repeat `sync canonical: completed` while cleanup is running, repeat a
candidate SpecsCore result while target-baseline tests run, or leave `wb pr
land` and `wb ci wait` silent during GitHub polling. The contract applies to
worktree create/merge/land/cleanup, candidate and target-baseline validation,
pull-request landing, CI waiting, fleet scans and recipes, dependency waves,
daemon queue/admission/workers, cross-machine synchronization, and daemon
upgrade draining.

Interactive terminals may redraw one line. Non-terminal and forced-progress
surfaces emit newline-delimited events so harnesses receive them promptly.
Progress is bounded, contains no source or secrets, and never changes the
operation receipt or its exit semantics.

CI wait progress names queued and running jobs, and names the current running
step when the provider exposes it. Repeated ten-second heartbeats may abbreviate
an unchanged set, while every state change emits the full completed/total and
active-name summary. On terminal failure WB retrieves each failed job log once,
extracts a bounded redacted failing-step excerpt with useful surrounding lines,
and prints it with the exact run/job URL and retry or resume command. Raw full
logs require an explicit opt-in and never enter JSON stdout or the durable event
log by default.

GitHub read observations use one bounded retry policy. The default is one
initial attempt plus at most three retries with exponential full-jitter
backoff. HTTP `429`, `502`, `503`, and `504`, a `403` carrying authoritative
rate-limit evidence, and recognized temporary network failures are retryable.
Authentication and authorization failures, ordinary `403` responses, policy
refusals, exact-head or target drift, malformed responses, and other semantic
failures terminate immediately. `Retry-After` and rate-limit reset headers take
precedence over the jitter delay, but no wait or attempt may exceed the
caller's total timeout. Every retry emits an immediate progress event naming
the repository, failed attempt and maximum, cause, delay, and delay authority.
GitHub mutations are not automatically replayed after an ambiguous transport
failure; their existing receipt-specific recovery proves the remote effect
before any retry.

After an ordinary descendant push advances a previously published integration
candidate, the durable push gate and exact remote branch ref authorize a
separate bounded identity reread when GitHub briefly reports the gate's exact
predecessor as the pull-request head. WB accepts only the new candidate head,
emits progress before every wait with no gap above ten seconds, and still
rejects any other head immediately.

### Durable Merger Lanes

WB maintains one queue per `(canonical repository, target ref)`. It batches
compatible reviewed work, creates one integration candidate, validates it once,
then reuses the existing mechanical merge receipt for push, pull request,
checks, landing, canonical synchronization, and cleanup.

Landing is a durable DAG rather than one foreground chain. After WB verifies the
remote target receipt it immediately fast-forwards an eligible canonical target
because new work and dependency discovery depend on it. It then durably queues
remote-branch retirement, worktree cleanup, and optional recycle preparation.
The agent may return at `landed_cleanup_queued`; the task is not terminal until
the daemon records cleanup completion. `--wait=clean` retains synchronous
behavior, and no-daemon mode performs cleanup synchronously. Once an exact
package or tag release exists, consumer dependency preparation and cleanup run
as sibling jobs under the global resource budget. A consumer's local link must
be removed before the provider worktree it references is eligible for cleanup.
Independent repositories and Work Logs may clean concurrently; mutations sharing
a canonical repository, target, claim, or receipt remain serialized.

When synchronization discovers that a canonical checkout's authoritative remote
identity differs from its owner/name path, WB treats it as a durable repository
relocation. It locks old and new identities, refuses destination collisions,
preserves dirty and unpushed state plus append-only receipts, and refreshes the
checkout marker. A checkout with no linked worktrees can relocate atomically. A
checkout with live worktrees either repairs every Git administrative pointer and
verifies them transactionally or creates the new canonical clone while retaining
an old-to-new alias until the old worktrees drain. Reruns resume the receipt; they
never leave the renamed repository undiscoverable.

The orchestrator owns ordering and product decisions. WB owns the durable
queue. A temporary AI merger handles only conflicts, semantic review, or
contradictory behavior.

### Batched Dependency Propagation

One campaign owns a durable provider/consumer DAG and one integration
branch/worktree per downstream repository. Consumers validate combined
unpublished providers through local links. Upstream updates accumulate before
one downstream manifest change and push.

Default flush policy:

- five minutes with no new provider event;
- twenty minutes maximum delay;
- immediate when a consumer blocks active work, the change is critical, no
  other provider is pending, or a user asks;
- recovery-needed, failed, or stale streams move explicitly to the next wave.

Each wave creates at most one downstream change and CI run per repository.
Terminal consumers such as `sneat-co/sneat-go` update once after their
upstream set stabilizes. Reports name included/deferred providers, the flush
reason, and validation receipts.

### Recyclable Workspace Slots

Canonical clones remain read-only. Editable canonical checkouts are rejected
because they combine synchronization authority and private task ownership.

| Option | Safety | Expected performance | Policy |
|---|---|---|---|
| Always create/remove | Current strong isolation | Repeats local materialization | Baseline and concurrency fallback. |
| Editable canonical | Conflated authority | Avoids creation | Reject. |
| Explicit manual recycle | Existing guarded transaction | Preserves approved caches | Keep and instrument. |
| Automatic recycle slot | Strong if separately fenced | Potentially fastest | Configurable opt-in only after local measurement. |

A slot binds canonical identity to the authoritative layout resolver. It has a
stable path but no permanent warm branch, task claim, remote claim, or active
Work Log. Availability comes from metadata. There is at most one logical slot
per repository across repository-local and configured shared layouts,
including migration.

Acquisition atomically reserves the slot, fetches the exact target, creates a
fresh task branch and Work Log, assigns the live session, and reconciles
dependencies. Only declared repository-relative ignored caches survive. A
second agent receives a new isolated worktree. Claimed, interrupted, dirty,
unpushed, unlanded, or recovery-needed checkouts are never inferred available.
If recycle stops after its destination prompt reservation but before a checkout
claim, WB keeps that prompt archive as append-only evidence. The explicit
discarded abort terminalizes only the proven unclaimed reservation and its
lock-only task shell; it never treats the reservation as a branch, remote ref,
or reusable slot.

```text
absent -> provisioning -> released -> acquiring -> claimed
claimed -> releasing -> released
provisioning|acquiring|claimed|releasing -> recovery_needed
recovery_needed -> salvaging -> released|quarantined
```

`wb sync` may refresh only `released`; acquisition still revalidates the
remote target.

Recycle policy is disabled by default and configurable per user and per
repository because checkout size, dependency caches, filesystem, and machine
cost vary. WB first benchmarks repeated fresh create/remove, explicit recycle,
and fresh creation with declared dependency caches retained on both laptop and
VM. It reports materialization, refresh, cache warming, contamination checks,
and total create-to-ready time. Enabling recycle never follows from a global
fleet average.

#### Founder decisions, September 7, 2026

Only completed or canceled worktrees may ever be reused. Salvaging orphaned or
died worktrees is explicitly out of scope for now and may be revisited later.
Pool size is configurable per repository and per WB installation. Checking a
worktree out to the latest target may be cheaper than cleaning it up, so reset
in place is a candidate strategy alongside rename-based recycling.

#### Benchmark result, September 7, 2026 (laptop, Go repository)

Run once against `sneat-dev/wb` on an 18-CPU Mac at `wb` 0.119.0, sampling only
while the one-minute load average stayed under 10. **The result is negative: a
warm worktree pool is not justified for Go repositories on this machine.**

| Strategy | Step | Median |
|---|---|---|
| A: fresh create/remove | `wb worktree create` | 9.71s |
| A: fresh create/remove | first `go build ./...` | 1.10s |
| A: fresh create/remove | second `go build ./...` | 0.80s |
| B: `wb worktree rename --apply` | recycle apply | failed 4/4 |
| C: reset in place | workspace refresh | 1.79s |

The guiding hypothesis was that dependency materialization dominates creation
cost, so reusing a warm checkout would avoid it. That hypothesis does not hold
here. `GOCACHE` and `GOMODCACHE` are machine-global and were already warm at
roughly 53GB, so a freshly created worktree builds just as fast as a recycled
one. Build time was between 0.8s and 1.1s under every strategy. The only real
gap is WB's own transactional creation overhead, about 8s, which a warm pool
would not remove because acquisition performs the same reservation, fetch,
branch, Work Log, and dependency reconciliation work.

Two defects surfaced and are tracked as `sneat-dev/wb` issue #458. Every
`wb worktree rename --apply` failed while protecting the hook runtime path, and
its rollback left state that no WB verb could clear. Separately, the naive
reset-in-place strategy used `git clean -xdf`, which destroyed WB bookkeeping
and flipped worktree ownership to unknown, so reset in place is only viable if
it preserves that bookkeeping explicitly.

Scope limits worth stating plainly. This measured one Go repository on one
laptop. It did not measure the VM, and it did not measure an npm repository,
where `node_modules` is per-worktree rather than machine-global and the
materialization hypothesis may still hold. An npm measurement is the remaining
open question before recycling is judged on its merits.

### Lessons Without Worker Context Spam

Workers load only relevant compact Enforced rules selected by repository,
command, and change surface. They never load the full not-enforced backlog.

When a process gap is clear, the worker submits a small structured observation
to a private WB outbox: failed control, expected control, evidence reference,
repository, command category, and candidate known lesson. It contains no prompt
body, source, secrets, or arbitrary output.

A lower-cost asynchronous curator batches and deduplicates observations,
records or recurs SpecsCore lessons, proposes promotion, lints once, and opens
at most one Backstage change per batch. Safety-critical, repeated, or blocking
gaps may force synchronous curation. Effectiveness is recurrence reduction
after enforcement, not lesson volume.

SpecsCore should add compact/count/limit/fields output for preflight and a batch
occurrence input. Shared index updates remain transactional unless that contract
is deliberately redesigned.

### Work Log and Command Telemetry

WB appends bounded events for create, dependency preparation, formatting,
command execution, validation, commit, push, PR creation, CI wait, candidate,
landing, cleanup, recycle, and recovery. Events record:

- correlation/category/scope and start/end/outcome/retry cause;
- repository, before/after SHA, tree/policy/toolchain fingerprints;
- queue/lock wait, wall/CPU time, peak RSS, allocated units, child count;
- cache/receipt hit or miss and CI queue/start/end;
- actual provider tokens/cost only when exposed by the provider.

Events never record prompts, commit messages, diffs, source, secrets, raw
arguments, or arbitrary output. Raw events stay private under `WB_HOME`;
reports aggregate p50/p75/p90/p95 and throughput. Retention and remote
aggregation are user policy.

Read-only reports MUST be side-effect-free. `wb hooks metrics` and
`wb hooks measure` must read existing events without preparing or changing
hook-runtime permissions.

## Operation State

```text
requested -> validated -> queued -> admitted -> running -> succeeded|failed
queued -> cancelled|superseded
running -> recovery_required|stale_result
recovery_required -> queued|failed|cancelled
```

The intent is written before admission with bounded nonsecret fields:
operation ID, idempotency key, requester/session, repositories, expected
canonical/base/head/tree, kind, priority, resources, placement snapshot, and
input digest. Reissuing an idempotency key cannot create a second worktree,
branch, push, claim, or deletion.

## Compatibility and Migration

1. Add phase telemetry and side-effect-free reports without changing behavior.
   Measure cold creation, manual recycle, dependency preparation, and first edit
   at one, three, five, and seven active agents.
2. Introduce governed execution in observe-only mode.
3. Add the local scheduler, sync/async receipts, resource caps, coalescing, and
   stale-result suppression.
4. Add registered-machine receipt fan-out, fetch, and guarded canonical
   fast-forward; keep queue authority local to each machine.
5. Move broad non-stream pre-push validation into scheduler/landing policy.
   Keep diff/worktree guards and cheap commit checks.
6. Add `wb worktree land` over existing merge/receipt/sync/cleanup machinery.
7. Add dependency debounce and shared downstream integration branches to the
   existing stream/campaign engine.
8. Trial one explicit recycle slot per selected repository and compare it with
   always-create and manual recycle.
9. Add a thin MCP adapter only after CLI/API receipts stabilize.

Existing create, merge, quality, manual recycle, and both placement layouts
remain valid during migration. Older clients may inspect but cannot mutate
unknown newer operation states.

## Durable Delivery Plan

### Landed checkpoint — September 7, 2026

WB PR #445 landed as `a739e86b2cfc329634a72e5df6161ec44ba34701` and released
`sneat-dev/wb v0.116.0` (tag on the same SHA; main CI run 34094791336 green).
Sources `perf/remote-status-single-refresh` (`79987d5`) and
`feat/remote-hub-enroll` (`4fc51fc`) were absorbed; their worktrees and local
and remote branches are retired, the canonical clone is fast-forwarded, the
receipt `merge-sneat-dev-wb-main-1cbbf49dd60f-40222b81bf14` is `complete`, and
the installed cask plus the daemon queue (generation 41, handoff from
`0.115.2`) run the exact released build. Claim ownership was transferred by an
audited handoff from the codex session to `claude-code`/`claude-fable-5-1`.

Evidence-backed gaps found while landing, each recorded in the canonical
`sneat-co/backstage` lesson store on the same day:

- `wb worktree merge resume` on a `prepare/validation_failed` receipt did not
  re-validate; it published candidate `850a429` to the PR and moved the receipt
  to `land` with `validation.status=failed` (lesson
  `prepare-recovery-must-not-cross-the-landing-boundary`, recurred).
- The local gate's `validation_failed` was environmental: a stray
  `/private/tmp/go.work` put every temp-module Go test into workspace mode, and
  operator-exported `WB_AGENT_*` variables changed test verdicts (lessons
  `agent-created-machine-state-has-no-lifecycle-owner` and
  `l2026-08-10-1058`, recurred).
- The `sneat-co/backstage` main merger lane is held by an unpublished conflict
  receipt whose source worktrees no longer exist; no recovery verb accepts it
  (lesson `every-failure-state-must-have-a-reachable-terminal-recovery-path`,
  recurred; that lesson's first occurrence was the same lane).
- The clean-clone guard refused `specscore ... --help` in the canonical clone
  (lesson `a-clean-clone-guard-keyed-on-command-text-refuses-commands-that-write-nothing`,
  recurred).

Host wiring is unchanged: Sneat Go PR #1078 (source
`eac40f91a15a1b2ed50a2f6e5ffa0ffe26fdf9d2`) fails before build because the
GitHub App client ID and private key secrets are empty; the founder owns that
setup.

### Delivery checklist

This checklist is the persistent resume point for the SDLC effort. A checked
item means its remote receipt has been verified, not merely that code exists in
a worktree.

- [x] Make repository-local `.worktrees/` the default while retaining a
  configurable shared worktree root.
- [x] Add `wb run -- <argv>` so agents submit deterministic commands through
  one auditable wrapper.
- [x] Replace broad ordinary pre-push work with a fast publication lane and
  keep full race/coverage in CI or deliberate final gates.
- [x] Measure laptop and VM Work Logs, hook latency, lifecycle tails,
  dependency revisits, and worker-context volume.
- [x] Publish `strongo/cli-helpers v0.9.0` and replace WB's duplicated skills
  synchronization engine with the shared immutable-plugin implementation.
- [x] Make `wb pr land --timeout` a usable total wait budget over bounded
  exact-CI slices, with working defaults and no hidden nine-minute refusal.
- [x] Narrow known-repository landing and cleanup inventory before subprocess
  inspection; preserve shared-root recovery and exact cleanup receipts.
- [ ] Refuse every publish or landing transition while `validation.status` is
  not `passed` for the exact candidate SHA, and add a regression that resumes a
  `validation_failed` prepare receipt and proves remote refs and phase stay
  unchanged.
- [ ] Isolate validation from ambient state: run Go checks with `GOWORK=off`
  unless the repository tracks its own `go.work`, scrub `WB_AGENT_*` from test
  subprocess environments, and name any ambient `go.work`, `GOWORK`, or
  `WB_AGENT_*` input in a failed gate's diagnostics.
- [ ] Give every reachable merge-receipt `(phase, status)` pair an audited
  terminal recovery verb, including an unpublished conflict whose receipted
  source worktrees were removed, with a test that enumerates the pairs against
  the verbs.
- [ ] Make `wb worktree guard` and the published guard compare the live branch
  with the immutable Work Log claim exactly as `wb worktree info` does.
- [ ] Make every pre-orchestrator landing guard emit immediate progress and a
  ten-second heartbeat, including local-link inventory and `wb remote publish`
  repository collection.
- [ ] Add the fingerprinted local fleet-inventory index while retaining fresh
  exact-repository revalidation before every mutation.
- [x] Benchmark opt-in worktree recycling against fresh creation and retained
  dependency caches on the laptop for a Go repository; result was negative, see
  "Benchmark result, September 7, 2026".
- [ ] Repeat the recycling benchmark on an npm repository and on the VM, where
  per-worktree dependency trees may still favour a warm pool.
- [ ] Fix `wb worktree rename --apply` and its unrecoverable failed rollback
  (`sneat-dev/wb` issue #458) before any recycle policy can be enabled.
- [ ] Move post-landing branch retirement, cleanup, and recycle preparation to
  durable background jobs; fast-forward the canonical target immediately and
  run released dependency waves in parallel with safe cleanup siblings.
- [ ] Detect authoritative repository renames during sync and perform resumable,
  collision-safe canonical relocation, using `strongo/selfupdate` to
  `strongo/cli-helpers` as the acceptance fixture.
- [ ] Complete shared skills synchronization across the remaining inventoried
  CLIs, preserving explicit publication holds and repository-owned decisions.
- [ ] Enforce the universal ten-second progress contract across every
  long-running command and daemon operation.
- [ ] Persist command telemetry for queue, subprocess, cache, CPU, memory,
  retries, CI, landing, cleanup, and saved agent calls/tokens.
- [x] Add the first authenticated local async queue slice: durable protobuf
  receipts, submit/get/wait/cancel, bounded output, CPU admission, POSIX Unix
  socket transport, default-deny administrator policy, restart/revocation
  recovery fencing, and a fail-closed Windows named-pipe endpoint abstraction.
- [ ] Add the per-user daemon with durable async intents, three CPU units on a
  four-vCPU host, fair queuing, deduplication, supersession, and controlled
  version draining/restart.
- [ ] Prove daemon queue handoff end to end: enqueue asynchronously, survive
  caller exit, accept work for the next generation while draining, restart,
  resume each intent once, and terminalize its cleanup receipt.
- [ ] Make `wb worktree land` consume focused receipts and escalate only
  actionable failures or semantic decisions.
- [ ] Add debounced provider-to-consumer dependency waves with one downstream
  integration branch and CI run per repository per wave.
- [ ] Fan verified landing receipts to registered machines and guardedly
  fast-forward clean idle canonical targets.
- [ ] Add the optional WB GitHub App event relay with signed, deduplicated
  webhooks, interest-scoped daemon wakeups, durable cursors, and reconciliation
  polling; support attributed-public free delivery, a small evaluation
  allowance, and paid private or unattributed repositories.
- [x] Add the WB-owned deterministic projection engine behind the relay: an
  authoritative refresh produces validated repository and organization
  snapshots, idempotent durable writes are keyed by delivery ID, public latest
  merges are filtered by verified repository opt-in and aggregated coherently,
  and the delivery ledger commits only after projection writes succeed.
- [x] Add the host-neutral authoritative GitHub REST projection reader with
  injected transport and installation-token seams, immutable root-README
  eligibility evidence, repository/latest-merge snapshots, and a request-scoped
  handoff that avoids duplicate refresh reads; defer organization projections
  until installation-scoped complete aggregation is available.
- [x] Revalidate an exact interrupted `preparing` merge candidate before any
  publication, and clear historical failure text whenever cleanup reaches a
  terminal successful receipt.
- [x] Reuse an exact successful PR-CI validation receipt during landing instead
  of running the same broad local coverage gate again.
- [x] Make `wb pr land` fast-forward an eligible clean canonical checkout to
  the exact remote landing before branch retirement and cleanup report success.
- [x] Adopt an existing exact-head pull request into the merge receipt instead
  of opening a duplicate PR and triggering a duplicate CI run.
- [ ] Bind the provider ports to a durable Firestore adapter with documented
  collection keys, idempotent projection writes, atomic leased delivery claims,
  retryable release, and coalesced wakeups; keep the Firestore SDK in the host.
- [ ] Bind the hosted provider to a durable Workbench read model, Firebase
  viewer resolution, delivery ledger, authoritative GitHub refresh, and event
  journal; keep the Sneat Go host limited to narrow composition adapters.
- [ ] Batch lesson observations through a compact asynchronous SpecsCore
  curator without loading the unenforced backlog into worker context.
- [ ] Link SpecsCore Features and acceptance criteria to CodeGrapher symbols,
  tests, coverage, and dependent repositories, with WB validating changed
  public-contract impact during the landing journey.
- [ ] Add the read-only dashboard at `https://sneat.work/bench/dashboard` in
  `sneat-co/workbench-web` over the typed daemon API, then the thin MCP adapter
  after CLI/API receipts stabilize.
- [ ] Add public-opt-in and private-authorized repository and organization pages
  under `/bench/repo/github.com/<org>/<repo>` and
  `/bench/org/github.com/<org>` using the same typed event contracts.
- [ ] Add an access-scoped personal throughput view with optional attributed
  token/cost telemetry and quality-paired lines-per-token metrics.
- [ ] Add receipt-backed charts for lead time, concurrency, latency,
  dependency waves, token/cost efficiency, and outcomes, with equivalent tables
  and consistent repository/user/machine/model/time/task filters.
- [ ] Add provider-backed 7-day, 30-day, 90-day, and all-time query semantics,
  plus resumable SSE updates; until then scoped pages must label data as
  aggregate and never imply a time range the provider did not supply.
- [ ] Add opt-in public and membership-scoped organization leaderboards for
  usage, landed/review contribution, saved CI/dependency/cleanup work, and token
  efficiency, with explicit time windows and quality context.
- [ ] Publish the measured article “How I run a fleet of 150 repos in 10
  streams at once to build 20+ products in parallel” with before/after charts.

## Acceptance Criteria

### AC: seven-agents-respect-four-core-budget

Given seven sessions submit mixed focused tests, broad tests, an Angular build,
coverage, and fetches on four vCPUs, when WB schedules them, then no more than
three CPU units run, child workers stay within allocations, network work uses a
separate cap, fair queuing gives every session progress, and one core remains
outside WB's budget.

### AC: equivalent-tests-run-once

Given three sessions request the same test for the same exact tree, toolchain,
dependencies, scope, policy, and environment, then one subprocess runs and all
three consume its receipt. A later request reuses the success.

### AC: unchanged-go-coverage-reuses-test-cache

Given WB runs default Go coverage against an unchanged package, then its
generated `go test` command omits `-count=1` so Go may reuse a successful package
result. An intentional fresh rerun names `-count=1` explicitly, and nightly full
race remains a deliberate fresh run.

### AC: landed-target-reaches-registered-machines

Given laptop and VM schedulers are registered and a PR lands on `origin/main`,
then both machines fetch the exact landed SHA. A clean idle canonical checkout
fast-forwards promptly; a busy or dirty canonical checkout records a pending
update and advances only after its local writer lease clears. Existing feature
worktrees are unchanged, and duplicate delivery creates no duplicate mutation.

### AC: authorized-machines-form-one-private-worktree-table

Given a signed-in member has authorized laptop and VM snapshots plus an
unauthorized machine exists, when the dashboard lists worktrees and applies
machine, repository, status, stream, task, and needs-attention filters, then
only authorized rows are returned in stable repository/machine/task order with
their branch, lifecycle, owner status, optional pull request, published and last
activity times, machine heartbeat and staleness, and attention reason. Anonymous
viewers, missing machine-access bindings, and access failures fail closed
without reading or naming private
snapshots. No response contains a local absolute path, projects root, prompt,
or local commit subject.

### AC: authenticated-hosted-snapshot-is-private-and-idempotent

Given an enrolled publisher credential is bound by the host to login `alice`
and machine `laptop`, when WB publishes hosted snapshot schema version 1, then
the durable record is keyed to that exact identity and stamped with server
receipt time. Repeating the identical payload performs no second write; a newer
published observation replaces it; an older or same-time conflicting payload
does not. A missing publisher resolver, identity mismatch, unsupported schema,
unknown field, overlarge body, HTTP endpoint, or absent credential fails closed.
Neither persisted records nor list responses contain absolute paths, projects
roots, commit SHAs or subjects, prompts, credentials, repository diagnostics,
or command output.

### AC: changed-tree-invalidates-result

Given a queued or completed test and a changed worktree, then the old result is
stale for that request, no stale failure is announced as current, and WB creates
or finds a receipt for the new tree.

### AC: direct-agent-test-names-wrapper

Given a registered agent runs a direct test/build/coverage/race command in a
managed worktree, then the harness guard refuses before launch and prints the
equivalent governed command. Human use outside agent mode remains compatible.

### AC: feature-validation-cannot-replace-shared-wb

Given one session validates an unmerged WB feature while other sessions use the
released CLI, then validation builds and runs a private content-addressed
binary; the shared executable and synchronized skills remain byte-identical.
A release install updates both from one exact verified revision.

### AC: verified-install-drains-and-restarts-scheduler

Given an old scheduler has queued work and a mutating worker in flight, when a
verified WB release is installed, then new worker dispatch stops while durable
request intake continues, the mutating worker reaches a durable boundary, the
queue generation is checkpointed, one new scheduler starts from the installed
revision, and every queued intent is either resumed once or given an exact
incompatible-schema disposition. No second independent scheduler dispatches
work during the transition.

### AC: daemon-status-separates-state-process-and-probe

Given launchd owns the PID recorded by a `ready` daemon generation and the
listener continues to emit heartbeats, when a sandboxed caller is denied access
to the loopback health endpoint, then text and JSON status preserve
`state=ready`, report `process_manager_running=true`, report
`reachable=false` with the exact API probe error, and do not restart the daemon
or advance its queue generation. An explicit stop followed by restart preserves
the queue handoff and advances the generation once.

### AC: local-async-queue-survives-lifecycle-handoff

Given an authenticated local caller submits a trusted raw operation through
`wb daemon operation submit`, when the caller exits and the daemon restarts
while its protected external administrator policy remains valid, then a queued
operation resumes under the new lifecycle queue generation
and a previously running operation reports `recovery_required` without
automatic re-execution. If that policy is missing, malformed, symlinked,
in-project, incorrectly permissioned, or revoked, new submissions are denied
and queued work becomes `recovery_required` before launch. WB never creates or
enables the policy. Every state transition is published to the
mode-0600 durable store before execution crosses that boundary; a persistence
failure prevents launch or returns an explicit recovery disposition. The
loopback dashboard cannot reach the mutation handlers, arbitrary environment
keys are rejected, idempotency keys reject changed cwd/argv/environment/CPU
payloads, request sizes are bounded, and the lifecycle authentication token
appears in neither process arguments nor operation receipts.

### AC: sandbox-worker-owns-normal-daemon-execution

Given `wb run --async --worker <stable-id>` submits a normal job and no
administrator raw-execution
policy exists, when a compatible `wb worker connect` process registers from
inside the harness sandbox with an explicit canonical root and CPU capacity,
then the daemon persists argv and the explicit target identity but no
environment, leases it only to that stable worker ID and current generation,
never leases it to another worker sharing the same root, the worker
independently refuses a cwd outside its permitted roots,
and an admitted job emits progress at least every ten seconds and ends with a
bounded durable receipt. If the daemon restarts, queued work is leased after
reconnect; if the worker disconnects, misses its lease heartbeat, or reconnects
under a new generation while work is running, that work becomes
`recovery_required` and is never executed twice.

### AC: sandbox-file-bridge-preserves-daemon-authority

Given the daemon is healthy but a caller sandbox receives permission-denied or
unreachable from the protected local socket, when `wb run --async --worker
<stable-id>` or `wb worker connect` calls the daemon, then WB reports the
fallback within nine seconds and exchanges the unchanged Connect RPC payload
through owner-only atomic envelopes under the projects root. Every envelope is
bounded and authenticated, includes an exact payload digest, scheduler
generation, and target worker fence, and contains no environment override or
owner token. The daemon remains the only scheduler and journal authority. A
second worker sharing the root cannot claim the job; tampered, stale-generation,
wrong-worker, raw-execution, and environment-bearing envelopes are refused. A
queued request survives bridge or daemon restart and is leased once after the
same stable worker reconnects, while an issued lease interrupted by restart
becomes `recovery_required` and is never executed again. Cancellation crosses
the bridge and prevents further heartbeat or lease progress. The owner-only
bridge integrity key survives daemon owner-token and scheduler-generation
rotation. A Submit with a lost response reuses its envelope-bound idempotency
key on an exact retry; `--idempotency-key` distinguishes intentional identical
submissions. Ambiguous Register, Lease, Heartbeat, Complete, and Disconnect
outcomes require reconnect and are never replayed. Completed and orphaned
envelopes expire after one day, unresolved recovery envelopes after seven
days, and quarantine remains age- and count-bounded.

### AC: json-output-selection-is-consistent

Given any WB command that offers `--json`, its help also lists `--format`;
when the command runs with `--format=json`, it emits the same unstyled,
machine-readable output as `--json`; and its default `--format=text` output
remains concise and readable with terminal styling where appropriate. A bare
`--` still ends WB flag parsing for `wb run` and `wb exec`, so forwarded child
arguments named `--format` or `--json` remain untouched.

### AC: formatting-follows-the-edit

Given an edit changes Go and Prettier-supported files, then only those paths are
formatted before the next review; commit verifies staged paths; and neither
hook starts tests, coverage, race, or repository-wide formatting.

### AC: land-is-the-second-command

Given compatible clean worktrees and matching focused receipts, when the
orchestrator runs `wb worktree land`, WB prepares one candidate, runs only
missing validation, lands through a permitted route, proves remote target and
post-target checks, synchronizes an eligible canonical checkout, and
terminalizes or recycles every source without another deterministic agent call.

### AC: interrupted-prepare-cannot-skip-validation

Given preparation stops after persisting an integrated candidate SHA but before
persisting its completed validation receipt, when landing resumes, then WB
proves the exact candidate still contains the receipted target and every source,
runs the candidate validation again, and persists `prepared` before opening or
advancing any remote ref. A terminal successful cleanup receipt has an empty
current failure field while retaining historical failure evidence elsewhere.

### AC: pr-land-syncs-and-main-reuses-exact-validation

Given an exact-head pull request passed its full validation and `wb pr land`
merges it, when the remote landing is verified, then WB fast-forwards an
eligible clean canonical target before deleting the source branch. When main CI
starts after that deletion, its receipt selector finds the successful pull
request run by exact head SHA and repository identity without depending on the
deleted branch ref. The pull-request receipt publisher still runs when accepted
optional checks were skipped, so main verifies the immutable artifact and skips
the duplicate full validation jobs.

### AC: merge-resume-adopts-existing-exact-pull-request

Given the prepared candidate ref already has an open pull request whose head
SHA, head ref, base branch, and repository exactly match the receipt, when WB
publishes or resumes the pull-request route, then WB discovers that pull
request from GitHub's immutable commit association, verifies its exact remote
identity, records it in the merge receipt, and does not create another pull
request or duplicate its CI run.

### AC: merger-agent-is-exceptional

Given a conflict-free reviewed batch, no AI merger session is created. Given a
semantic conflict, WB preserves exact candidate/source state and requests
judgment.

### AC: downstream-updates-once-per-wave

Given several provider changes reach one consumer during the debounce window,
one consumer change, validation, push, and CI run include all ready providers.
The report names deferred providers. A blocked critical consumer may force an
explicitly reasoned immediate flush.

### AC: interrupted-work-is-never-reused

Given a worker/session dies during mutation, the intent and checkout become
recovery-required. Owner death or clean Git status never releases them, and
resume/salvage uses existing exact lifecycle evidence.

### AC: one-slot-across-layout-migration

Given a released slot and a placement-root change, two concurrent acquisitions
identify one logical slot through canonical identity and `WB_HOME`; one
acquires it and the other receives a new isolated worktree.

### AC: recycle-is-local-opt-in

Given recycling is disabled, WB always creates a fresh isolated checkout.
Given one user or repository enables it after a local benchmark, WB reports the
measured create-to-ready saving, retains only declared ignored caches, refreshes
the exact target, and creates a fresh claim and Work Log. Another machine keeps
its own policy and measurements.

### AC: inventory-cache-never-authorizes-mutation

Given an indexed fleet inventory answers repository discovery without a full
scan, when WB is about to merge, delete a branch, or remove a worktree, it
freshly verifies the selected repository's Git registry, active claim, and
remote SHA. Stale cache state can cause a refresh, never a mutation.

### AC: github-event-wakes-only-interested-daemons

Given one GitHub App delivery affects a repository used on laptop and VM, the
relay validates and deduplicates it, acknowledges promptly, and wakes only
registered interested daemons. Each daemon coalesces bursts and performs one
fresh exact read before acting. Replayed delivery IDs create no duplicate work,
and an offline daemon resumes from its cursor or reconciliation poll.

### AC: github-app-token-is-scoped-to-the-delivery-installation

Given the host supplies a positive GitHub App ID, PEM RSA private key, HTTP
transport, and clock, when an authoritative refresh needs GitHub access for a
verified webhook delivery, the provider parses the exact positive
`installation.id` from that delivery payload, signs a short-lived RS256 GitHub
App JWT, and posts to that installation's access-token endpoint. It returns only
a non-empty token whose reported expiry is later than the same clock reading.
A missing or malformed installation identity, invalid key, failed transport,
non-`201` response, malformed or oversized body, blank token, or expired token
fails closed without exposing key, JWT, token, or response-body material in the
error.

### AC: github-relay-entitlement-is-explicit

Given an installed public repository has a root `README.md` WB section linking
to `https://sneat.work/bench`, its eligible webhook wakes interested daemons in
free mode. A private or unattributed repository uses an available evaluation
allowance or paid entitlement. Without either, the signed delivery is persisted
and acknowledged once with `not_entitled`, no daemon is woken, and the decision
can be audited by installation and repository identity.

### AC: public-readme-opt-in-is-auditable-and-narrow

Given an authoritative GitHub App refresh reads a repository root `README.md`,
when an exact `## WB` or `## Workbench` section contains a Markdown or autolink
to `https://sneat.work/bench`, including a dashboard or repository subpath,
then WB records public eligibility with the canonical `github.com/<org>/<repo>`
identity, canonical GitHub root-README URL pinned to an exact 40-hex commit SHA,
and verification time. Links outside that section, in fenced code, or with a
query or fragment do not opt in. A projection can set
`public_opt_in` only when it carries valid eligibility evidence for that same
repository; missing, mismatched, or non-canonical evidence fails validation.

### AC: github-delivery-projects-authoritative-snapshot-once

Given a signed GitHub App delivery, when the provider has not seen its delivery
ID, then it performs the authoritative refresh, validates repository and
organization projection documents plus latest-merge records, applies the
snapshot through delivery-keyed idempotent durable writer operations, and only
then commits one coalesced wakeup. A redelivery or concurrent duplicate does no
second refresh or write. A refresh, validation, or write failure leaves the
delivery uncommitted so GitHub retry can recover it. When the storage engine
retries a transaction callback, the claim and commit result reflect only the
final attempt; an aborted attempt cannot leave a stale successful outcome.
Hosts supply the reader and writer adapters; WB does not import Firebase,
Firestore, or GitHub clients.

### AC: github-firestore-adapter-contract

Given a host Firestore client implements the narrow backend seam, then
projection reads and writes use the documented Workbench collection and stable
hashed subject keys. Each verified public repository atomically replaces its
own contribution to the bounded, newest-first public latest-merge snapshot while
retaining other opted-in repositories; a missing or removed opt-in deletes that
repository's earlier contribution and can never publish its private merge
details. Delivery claims are atomic with a bounded recoverable lease. A live
claim blocks duplicates, an expired or released claim can retry, and commit
records the delivery plus one coalesced wakeup transactionally. The provider
package stays portable and has no cloud SDK dependency.

### AC: telemetry-supports-causal-analysis

A create-to-land report separately measures queue, fetch/materialization,
dependency, validation, push/CI, landing, and cleanup. CPU/RSS/cache/retry data
is present where available, and private content is absent.

### AC: long-operation-progress-never-goes-silent

Given a fake child, GitHub observation, queue wait, or cleanup step blocks
without producing output, WB emits newline-delimited stderr progress with no
gap greater than ten seconds until terminal completion. Measurable work reports
completed/total and the current unit; opaque work reports an alive heartbeat.
When candidate validation transitions to target-baseline validation, or
canonical synchronization transitions to cleanup, every subsequent heartbeat
names the new active phase and never presents the completed predecessor as
current. JSON stdout remains independently parseable.

### AC: ci-wait

Given an exact-head check run fails, `wb ci wait` reports the completed/total
check count and a capped list of pending job names while it observes GitHub.
On failure it prints each failed Actions check's exact run and job URLs plus a
bounded, redacted tail of that job's failed-step log. `--format=json` emits the
same structured receipt, and `--json` remains its shortcut; neither output
mode contains the raw full job log.

### AC: transient-github-read-recovers-in-process

Given GitHub returns `502`, `503`, or `504` for an exact CI observation and a
later attempt succeeds inside the command timeout, WB returns the successful
observation without requiring another agent call. Each retry appears in stderr
with attempt/max, cause, and delay. Given the same request returns `401`, an
ordinary `403`, or exact-head drift, WB makes one attempt and returns the
terminal failure unchanged.

### AC: tooling-friendly-merge-policy-is-auditable-before-apply

Given a fleet whose repositories have mixed merge settings and whose effective
default-branch rules include repository, organization, and enterprise rulesets,
when the operator runs `wb fleet merge-policy`, WB reads every selected
repository and reports the desired merge-commit-only settings, repository-owned
required-linear-history and pull-request-method drift, and every higher-level
required-linear-history, merge-queue, or pull-request-method conflict without
mutation. `--format=json` and `--json` emit the same versioned report;
noninteractive text remains unstyled and readable.

When `--apply` is explicit, WB persists the complete selected scope before its
first mutation, rechecks observed repository settings before changing them,
uses bounded parallel reads and repository-setting mutations with progress gaps
no longer than nine seconds, and changes only merge settings. Shared ruleset
mutation remains serialized. Classic branch protection is read separately from
rulesets. Apply removes repository-owned required linear history through the
dedicated classic-protection endpoint, removes only the corresponding repository
ruleset rule, and preserves all other protection fields and rules. A merge-queue
requirement or a higher-level linear-history rule blocks apply.
The default parallelism is WB's current CPU budget (logical CPU count minus one,
with a minimum of one); explicit `--parallel` remains authoritative.
Repository rulesets preserve all unrelated conditions, bypass actors,
enforcement, review requirements, status checks, and other rules while their
pull-request rule is set to merge-only.
Organization and enterprise rulesets take precedence and remain audit-only in
this slice; any conflicting higher-level rule blocks repository fallback.

Enterprise rulesets have highest precedence, followed by organization rulesets,
repository rulesets, classic branch protection, then repository merge settings.
WB may change an organization or enterprise ruleset only after a future
supported implementation can deterministically evaluate its documented
repository conditions against complete owner inventory and preview that whole
scope. Until then it reports the blocker and leaves every level unchanged. Any
repository-setting, ruleset, or classic-protection drift fails closed and a
resumed run re-observes all authorities instead of trusting its old snapshot.
The durable report is checkpointed after every mutation so partial progress
remains visible across interruption.

A selector-free audit may inventory the authenticated user and all member
organizations because it is read-only. Apply MUST require explicit command-local
scope through repeatable `--org/-o`, exact `--repo owner/repository`, or `--user`.
An explicit organization list restricts owners and MUST NOT add organizations
from membership discovery or persistent defaults.

### AC: lessons-are-curated-off-worker-path

Several observations of one gap create no global worker-context load and become
one deduplicated curation batch. Future workers receive only relevant compact
Enforced rules.

## Open Questions

1. Should noninteractive agent commands return operation receipts by default,
   while interactive human commands wait, or must `--async` always be explicit?
2. Is the default priority recovery, interactive human, ready-to-land,
   blocking focused test, dependency preparation, background validation?
3. Which cache paths, size/age caps, and eviction policy may recyclable slots
   retain? Is automatic acquisition opt-in until measured?
4. Does WB generate operation IDs from caller idempotency keys, or may trusted
   adapters supply final IDs?
5. How long are raw operation events retained, and may aggregate
   timing/resource/token metrics leave the machine?
6. After observe-only rollout, are direct heavy agent commands refused always
   or only while the scheduler service is available?
7. Which conditions force synchronous lesson curation beyond safety-critical,
   repeated, or currently blocking gaps?

## Dependencies

- worktree-lifecycle
- mechanical-worktree-merge
- dependency-streams
- work-log
- fleet-quality

---
*This document follows the https://specscore.org/feature-specification*

## Human progress and agent completion delivery

Long-running operations expose human liveness at least every ten seconds while
agent consumers wait for completion, actionable failure, or a required decision.
Human heartbeat delivery must not require model turns. Durable operation IDs
allow reconnecting to the same work after a harness interruption.

The daemon operation waiter supports `--progress-file` for separate human
progress and `--progress=false` for a quiet observer. It consumes intermediate
updates internally and emits one terminal receipt including failure context.
The harness schedules the waiter asynchronously and delivers completion; CLI
stream separation alone does not grant a synchronous harness asynchronous tools.
Existing recovery-required receipts remain actionable terminal notifications.
Future interactive decision events must explicitly define their continuation
contract; they must not be inferred from arbitrary command output.

---
*This document follows the https://specscore.org/feature-specification*
