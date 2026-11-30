---
format: https://specscore.md/plan-specification
status: Draft
---
# Plan: Console Connect (open-source client)

**Status:** Draft
**Source Feature:** console-connect
**Date:** 2026-11-27
**Owner:** alex
**Supersedes:** —

## Summary

Implement the open-source half of [console-connect](../../features/console-connect/README.md): the
public `api/console` wire contract, the machine-side detail reduction, the `wb console` command
family, and the daemon's Console publisher and heartbeat. The Console server is private
(`sneat-co/sneat-go`, [decision 0005](../../decisions/0005-sneat-dev-console.md)). Every task
here is therefore tested against an in-process fake Console built from `api/console` types, never
against a live service.

## Journey

On a laptop with a running daemon, the developer runs `wb console connect`, approves the code in
the browser, and within a minute `wb console status` reports `published` and `heartbeat` with
fresh ages. The fake Console holds an envelope at `repositories` detail containing the
repositories and counts, but no task or branch name. Running `wb console disconnect` revokes the
credential and stops all Console traffic.

## Approach

Seven tasks, in three pull requests stacked on the spec PR:

1. **Contract and reduction** (tasks 1–3). This is pure code with no I/O beyond HTTP to a fake.
2. **Commands** (tasks 4–5).
3. **Daemon** (tasks 6–7).

Reuse existing code rather than parallel implementations:

| Need | Existing code |
|---|---|
| Envelope | `fleet.NewEnvelope` / `(*Snapshotter).Export` |
| Credential I/O | `internal/credentialfile` |
| Partial `wb.yaml` writes | the `wbconfig.SetRemoteHub` yaml-node pattern |
| Restart after enrollment | `remoterun.RestartDaemonAfterEnroll` |
| HTTP | the `fleet.newHTTPExporter` / `remotestate/hub` patterns, through `hubaddress.Proxy` |
| Machine id | `nodeidentity` |
| Opening the browser | `browser.Open` |

New Go code keeps 100% changed-statement coverage and the per-package ratchet.

Two facts about the existing code shape the tasks:

- `ownEntries` clears `Throughput` and `PublishError` from the export
  (`internal/cockpit/fleet/export.go`). The Console reduction therefore adds throughput back from
  the source `Document`, rather than assuming the export carries it.
- The snapshotter takes one `Options.Publisher`. Task 6 adds a fan-out so that `remote:` and
  `console:` publish independently (console-connect#req:console-configuration).

## Tasks

### Task 1: `api/console` wire contract

**Id:** task-1
**Verifies:** console-connect#ac:coexists-and-stays-quiet
**Depends-On:** —
**Status:** complete
**Implemented-by:** 3578edb1
**Evidence:** https://github.com/sneat-dev/wb/pull/1015

Add the public package `api/console` with:

- `SchemaVersion`;
- the request and response types for `connect/start`, `connect/token` (including the RFC 8628
  error codes `authorization_pending`, `slow_down`, `access_denied`, `expired_token`),
  `machines/self` (GET, DELETE), `machines/self/snapshot` (PUT) and
  `machines/self/heartbeat` (POST);
- the grant outcome (`space_id`, `shared_space_ids` and share state);
- the `console_error` code set;
- the scope constants;
- `Validate` methods with strict decoding.

The package has no dependency on `internal/`. Tests cover encoding round-trips, unknown-field
rejection, and every code.

### Task 2: Detail reduction and task keys

**Id:** task-2
**Verifies:** console-connect#ac:detail-level-enforced-locally, console-connect#ac:task-keys
**Depends-On:** task-1
**Status:** complete
**Implemented-by:** 3578edb1
**Evidence:** https://github.com/sneat-dev/wb/pull/1015

Add `internal/consolepublish/reduce.go`:

`Reduce(envelope fleet.Envelope, throughput *fleet.Throughput, level api/console.Level, key TaskKey) (console.Snapshot, error)`

- **`full`** returns the envelope as built, with `detail: full`.
- **`repositories`**:
  - replaces `Worktree.Task`, `Agent.Task` and the throughput slowest-task names with
    `task_key` (the first 16 bytes of HMAC-SHA256, base64url);
  - drops `Name`, `Stream`, non-default `Branch`, `Agent.Worktrees`, `PullRequest.Branch`,
    `PullRequest.Worktree` and `FailedCheck`;
  - keeps counts, states and pull request fields;
  - sets `task_key_id`.

Add `TaskKey` load and generate functions over `~/.config/wb/credentials/console-task-key` (32
bytes, 0600, refusing a non-private file).

Extend the sentinel test in an external test package to marshal both levels of the reduced
`Export(false)` and assert:

- no seeded task, branch, stream, worktree, agent-task, failing-check or slowest-task value
  appears at `repositories`;
- `machine_routes`, paths and error text appear at neither level.

Pin the field sets of the new types.

### Task 3: Console HTTP client

**Id:** task-3
**Verifies:** console-connect#ac:publish-on-change-with-heartbeat
**Depends-On:** task-1
**Status:** complete
**Implemented-by:** 3578edb1
**Evidence:** https://github.com/sneat-dev/wb/pull/1015

Add `internal/consoleclient`, a client for the six routes with:

- connect and total timeouts;
- `hubaddress.Proxy`;
- https only, or http on loopback only (`hubaddress.Valid`/`IsLoopbackHost`);
- a bearer read from a private file;
- gzip request bodies;
- a 1 MiB compressed / 8 MiB decoded bound checked before sending (`too_large`);
- capped, strictly decoded responses.

Map statuses to typed `console_error` codes without keeping response text:

| Response | `console_error` |
|---|---|
| 401 | `revoked` |
| 413 | `too_large` |
| 422 | `rejected_payload` |
| 426 | `schema_unsupported`, with the minimum version |
| 429 | `rate_limited`, with `Retry-After` |
| network errors | `unreachable` / `timeout` |

The tests run against an `httptest` fake Console.

### Task 4: `console:` configuration

**Id:** task-4
**Verifies:** console-connect#ac:coexists-and-stays-quiet
**Depends-On:** —
**Status:** complete
**Implemented-by:** 5401554f
**Evidence:** https://github.com/sneat-dev/wb/pull/1016

Add `wbconfig/console.go`:

- `LoadConsole` / `parseConsole`, following the `parseCockpit` pattern with `KnownFields(true)`,
  defaults, and URL validation that allows https, or http on loopback only;
- the intervals `publish.min_interval` (default 60s, floor 30s) and `heartbeat.interval`
  (default 5m, floor 1m);
- `SetConsole` and `ClearConsole`: atomic yaml-node edits of only the fields they own, preserving all
  other settings, written through a 0600 temp file, sync and rename.

Add a rotation-capable private writer next to `credentialfile.WritePrivate` (temp file plus
rename), because reconnects replace an existing credential.

### Task 5: `wb console` command family

**Id:** task-5
**Verifies:** console-connect#ac:one-command-connect, console-connect#ac:reconnect-and-disconnect, console-connect#ac:space-chosen-at-approval
**Depends-On:** task-1, task-3, task-4
**Status:** complete
**Implemented-by:** 5401554f
**Evidence:** https://github.com/sneat-dev/wb/pull/1016

Add `internal/cli/cmdconsole` (Operations struct) and `internal/consolerun`.

- **`connect`**, with the flags `--console`, `--machine`, `--detail`, `--space`, `--no-browser`,
  `--no-restart`, `--task-key-stdin` and `--json`. It runs the device flow (honouring
  `interval` and `slow_down`), opens the browser only on a terminal, then:
  1. verifies with `GET machines/self`;
  2. writes the credential and task key privately;
  3. runs `SetConsole`;
  4. restarts with `RestartDaemonAfterEnroll`.

  A failed reconnect leaves the previous configuration in place. `--detail` on a connected
  machine changes the level without re-enrolling.
- **`status`**, reading the daemon's Console state when it is running and the config otherwise.
- **`disconnect`**: revoke, then clear, then restart. It reports `revoked: false` and exits 1
  when Console is unreachable.
- **`task-key export`**, which refuses a terminal stdout.

Register the family in `cmd/wb/main.go` (maintain group) and `persistentFlagSupport`. Add the
rows to `ai/capabilities.json` and `ai/skills/commands.json` (`"console": ["wb-fleet"]`), the
skill examples, and the `docs/cli-flag-matrix.md` lines. Exit codes are 0, 1 and 2.

### Task 6: Daemon publisher, heartbeat and fan-out

**Id:** task-6
**Verifies:** console-connect#ac:publish-on-change-with-heartbeat, console-connect#ac:reconnect-and-disconnect
**Depends-On:** task-2, task-3, task-4
**Status:** complete
**Implemented-by:** 2c915057
**Evidence:** https://github.com/sneat-dev/wb/pull/1017

Add `internal/consolepublish.Publisher`, implementing `fleet.RemotePublisher`:

- On `Publish`, it skips while warming up or `fleet.Unlistable`, reduces, canonically encodes
  and hashes, and sends only when the hash differs from the last accepted one and
  `min_interval` has elapsed.
- A separate heartbeat goroutine started in `daemonhost.servePrepared` beside the polling
  services sends the observation time, WB version and last hash on `heartbeat.interval`.
- Backoff doubles up to 15 minutes, `rate_limited` honours `Retry-After`, and
  `schema_unsupported` stops publishing until restart.
- On `revoked`, it stops all Console requests and never re-enrolls.

Add a `fleet` fan-out publisher so that `Options.Publisher` carries both the `remote:` and the
Console publishers, each with its own diagnostic. Add `Machine.ConsoleError` (a new metadata field,
added to the sentinel's metadata list and to the Cockpit spec's closed set) and surface it in
fleet health with the fix command. Add `wb console push`, which asks the running daemon to
publish now through a daemon route and fails with a finding when the daemon isn't running.
`push` moved here from task 5 because it needs this publisher. `wb console status` reads `wb.yaml`
and Console's `machines/self` directly, so it needs no daemon route.

### Task 7: Journey test

**Id:** task-7
**Verifies:** console-connect#ac:one-command-connect, console-connect#ac:publish-on-change-with-heartbeat, console-connect#ac:detail-level-enforced-locally, console-connect#ac:coexists-and-stays-quiet
**Depends-On:** task-5, task-6
**Status:** complete
**Implemented-by:** 2c915057
**Evidence:** https://github.com/sneat-dev/wb/pull/1017

An end-to-end test with a fake Console that auto-approves the grant:

1. connect;
2. the daemon publishes once after its first pass and not again while unchanged;
3. a change publishes again;
4. heartbeats arrive;
5. the captured envelope at `repositories` carries no task or branch name;
6. a 401 stops traffic;
7. `disconnect` clears the config.

A daemon without `console:` makes zero requests to the fake.

## Open Questions

- Task 6 adds `console_error` to the Cockpit metadata set. That is a change to the approved
  [cockpit](../../features/cockpit/README.md) Feature's closed list, and it needs the same
  review as any field added there.

---
*This document follows the https://specscore.md/plan-specification*
