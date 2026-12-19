---
format: https://specscore.org/feature-specification
status: Implementing
---

# Feature: Remote State

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/remote-state?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/remote-state?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/remote-state?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/remote-state?op=request-change) |

**Status:** Implementing
**Source Ideas:** —

## Summary

`wb remote` shares fleet state across machines through a pluggable store:

- `wb remote publish` — scan this machine (attention repositories + every
  task worktree, active or orphaned, each with its owner state) and publish
  one snapshot keyed `<login>/<machine>`
- `wb remote status` — cross-machine worklist from the store, with `STALE`
  flags for old snapshots and error rows for undecodable entries
- `wb remote machines` — one line per machine with publish age
- `wb remote enroll` — verify and privately install a hosted-hub machine
  credential, then restart a running daemon
- `wb sync --publish` — publish after a successful sync

The `git` provider uses a team or personal state repository. The `hub`
provider uses authenticated outbound HTTPS for hosted snapshots and repository
events. Design: `docs/superpowers/specs/2026-08-23-remote-state-design.md`.

## Problem

WB sees one machine. Reconciliation across a laptop, a VM, and teammates'
machines — "is there unpushed work anywhere?", "who has a worktree on
task-7?" — needs every machine's state in one place with history.

## Behavior

### Store layout and provider

#### REQ: remote-store-layout

The store MUST hold one file per machine at
`machines/<login>/<machine>/snapshot.yaml`, cloned to the canonical fleet
location.

#### REQ: remote-provider-pluggable

The store MUST be reachable through a pluggable provider abstraction with
`git` and authenticated HTTPS `hub` implementations. No provider or the code
around it MUST import any synchestra module.

#### REQ: remote-write-scope

Publishing MUST write only the state repository clone; it MUST NOT write to
any other clone.

### Machine identity

#### REQ: remote-machine-required

`machine` MUST be configured explicitly; there MUST be no hostname fallback.

### Publish sequence and heartbeat

#### REQ: remote-publish-heartbeat

Every publish MUST create a commit: `published_at` MUST advance even when
fleet state is otherwise unchanged, because it is one of the two inputs to
the machine's effective heartbeat that `wb remote status --stale` uses (the
other being `last_seen_at`, stamped by claim activity — see the
remote-claims feature). A byte-identical snapshot (same timestamp) MUST be
the only no-op.

#### REQ: remote-publish-concurrent-rebase

Two machines publishing concurrently MUST both land: a push rejected by a
concurrent publish MUST be retried once after rebasing onto the newly
pushed state.

### Status and machines rendering

#### REQ: remote-status-rendering

`wb remote status` MUST report a cross-machine worklist from the store, MUST
flag a machine as stale exactly when its effective heartbeat (the later of
`published_at` and `last_seen_at`) is older than the `--stale` window, and
MUST render an error row for any entry that cannot be decoded rather than
dropping it. When the provider can read machine snapshots and claims together,
the command MUST refresh the provider once and derive both projections from
that same refreshed view. It MUST emit concise progress to stderr immediately
and at least every ten seconds until the read terminates, including when stdout
uses a machine-readable format; progress MUST NOT contaminate stdout.
The hosted provider MUST return its machine snapshot view with an empty claims
projection until hosted claims are implemented, rather than failing a valid
status read through the unsupported standalone claims operation.

Status MUST also identify the configured provider and non-secret store, the
exact refresh time, stale-machine count, legacy snapshots with unknown
provenance, and any snapshot whose recorded store differs from the current
configuration. JSON MUST expose these as a bounded diagnostics object; text
MUST print the same summary before the worklist.

#### REQ: remote-machines-rendering

`wb remote machines` MUST report one line per machine including both its
publish age (PUBLISHED) and its effective-heartbeat age (SEEN); STALE MUST
key off SEEN, not PUBLISHED alone.

#### REQ: remote-status-exit-code

`wb remote status` MUST exit 0 when some entries are undecodable.

#### REQ: secure-hub-enrollment

`wb remote enroll` MUST accept the opaque machine credential only from
explicitly selected stdin, verify it with the configured HTTPS hub before
persisting it, and never include it in argv, stdout, configuration, or WB
telemetry. It MUST store the credential in a mode-0600 file, atomically update
only the hub-owned fields in the `remote` configuration while preserving other
settings, and restart a running daemon by default so event polling adopts the
new credential without operator guesswork.

#### REQ: remote-publish-periodic

The daemon MAY publish the machine's snapshot after a successful local scan by
the same publish path as `wb remote publish`. It is opt-in: it runs only when
`remote.publish.interval` is set (minimum 5 minutes; a shorter value is raised
to it) and publishes nothing otherwise, so a machine that only publishes by hand
is unchanged by an upgrade. It publishes no more often than the interval, skips
a snapshot that says what the last published one said (a git store gains no
commit for an idle machine; an unchanged snapshot is still published once
max(6 hours, the interval) have passed), does not even scan while the daemon's
change fingerprints are unchanged, reads with Git only the repositories whose
fingerprint moved since it last read them (what it keeps is never older than that
keepalive), runs one publish at a time under a time bound, and a failed
publish is a typed diagnostic that stays until the step that failed works again,
retried at the next interval, then with a doubling
backoff of at most one hour, and never delays the local fleet snapshot.
[cockpit-views](../cockpit-views/README.md)#req:periodic-remote-publish is the
full statement.

#### REQ: remote-snapshot-optional-fields

A published snapshot MAY carry `agents` (per entry: runtime, model, task,
repository, `activity` when known, start time and the run or session identifier)
and `metrics` (the latest machine sample, as
[cockpit-views](../cockpit-views/README.md)#req:machine-metrics-route defines),
and its machine entry MAY carry `os`, `arch`, `cpu_count` and `boot_time`. Agents
(at most 200) are published only with `remote.publish.agents: true` and metrics
only with `remote.publish.metrics: true`, both off by default. Every such field is
optional and `schema_version` does not change, so an older reader that decodes
without strict field checking ignores them. The hub provider's own snapshot model
refuses unknown fields and MUST be extended to accept them before a publisher
emits them; a publisher refused with status 400 by an older hub retries once
without the optional fields and records a diagnostic, remembering the refusal
for 24 hours for the life of that provider. `wb remote publish`, run by hand,
publishes the machine's `os`, `arch`, `cpu_count` and `boot_time` as well (it did
not before; its help says so and the first publish after the upgrade prints one
line) and never agents or metrics. The part of a snapshot these
fields add carries no path, command line, environment value or free text
([cockpit-views](../cockpit-views/README.md)#req:remote-snapshot-agents-and-metrics
lists what is published in each mode).

## Acceptance Criteria

### AC: pluggable-store-with-git-provider

**Requirements:** remote-state#req:remote-store-layout, remote-state#req:remote-provider-pluggable, remote-state#req:remote-write-scope

Fleet state lives behind a pluggable provider interface with `git` as the
only implementation today: one file per machine under
`machines/<login>/<machine>/snapshot.yaml` in a repository cloned to the
canonical fleet location, and publishing never touches any other clone.

### AC: explicit-machine-identity

**Requirements:** remote-state#req:remote-machine-required

A machine's identity in the store comes only from configuration; there is no
implicit hostname-derived fallback to silently misidentify a machine.

### AC: durable-heartbeat-and-concurrent-publish

**Requirements:** remote-state#req:remote-publish-heartbeat, remote-state#req:remote-publish-concurrent-rebase

Every publish advances `published_at` (except a byte-identical repeat),
feeding the effective heartbeat that staleness detection relies on, and two
machines publishing at the same time both succeed via a rebase-and-retry on
push rejection.

### AC: periodic-publish-and-optional-fields

**Requirements:** remote-state#req:remote-publish-periodic, remote-state#req:remote-snapshot-optional-fields

A daemon with a remote store and `remote.publish.interval` set publishes after each
successful local scan no more often than every 5 minutes, retries a failed publish at
the next interval without delaying its local snapshot, and a daemon with no store or
no interval publishes nothing. A
snapshot carrying the optional `agents`, `metrics` and machine hardware fields is
decoded by the previous decoder without error, and the hub provider accepts and
stores them.

### AC: cross-machine-visibility

**Requirements:** remote-state#req:remote-status-rendering, remote-state#req:remote-machines-rendering, remote-state#req:remote-status-exit-code

`wb remote status` and `wb remote machines` give a readable cross-machine
view — worklist with staleness and error rows, and a one-line-per-machine
summary carrying both the publish age and the effective-heartbeat (SEEN)
age — and a store containing undecodable entries never blocks a zero exit
code. A batched provider status read performs one refresh for machines and
claims, and long reads remain visibly alive on stderr without changing the
machine-readable stdout document.

### AC: secure-hub-enrollment

**Requirements:** remote-state#req:secure-hub-enrollment

Piping the one-time dashboard credential into `wb remote enroll --machine
<name> --token-stdin` verifies access before writing, leaves the credential
only in its private file, preserves unrelated `wb.yaml` settings, reports paths
without echoing the token, and restarts the daemon when it is already running.

## Open Questions

None at this time.

---
*This document follows the https://specscore.org/feature-specification*
