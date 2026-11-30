---
format: https://specscore.md/feature-specification
status: Draft
---

# Feature: Console Connect

> [SpecScore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/console-connect?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/console-connect?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/console-connect?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/console-connect?op=request-change) |

**Status:** Draft
**Source Ideas:** —
**Decision:** [0005](../../decisions/0005-sneat-dev-console.md)

## Summary

`wb console` connects a machine's WB daemon to [Sneat Dev Console](https://console.sneat.dev) and keeps
Console's copy of that machine's state current:

- `wb console connect`: enrolls this machine through a browser-approved device code and installs
  its Console credential privately.
- `wb console status`: shows the connection, the detail level, and the last publish and heartbeat,
  with any typed error.
- `wb console push`: publishes once, now.
- `wb console disconnect`: revokes the credential at Console and removes it locally.
- `wb console task-key export`: hands this person's task key to their next machine.

Once connected, the daemon publishes the machine's export envelope, reduced to the machine's
detail level, when it changes. It also sends a small heartbeat on a fixed cadence. All traffic
is outbound HTTPS from the machine. This Feature specifies the open-source client and the
public wire contract (`api/console`). How Console stores, shares, and shows the data is specified in
the private Console repository.

## Problem

A developer works on a laptop and several VMs, with repositories on GitHub, Bitbucket, and
GitLab. Cockpit shows one machine deeply, and `wb remote` shares single-identity snapshots, but
there is no place to see "every machine, every repository, what needs me" at a glance. There is
also no way to show that state to a team. Getting a machine into that view must:

- take one command and one browser click;
- work behind NAT and corporate proxies;
- never send more than the person chose to send.

## Behavior

### Connection

#### REQ: device-code-enrollment

`wb console connect` MUST enroll through a device authorization grant shaped after RFC 8628:

1. It requests a grant from `<console.url>/v0/console/connect/start` and sends the machine name,
   machine id, WB version, operating system, and architecture.
2. It receives a secret `device_code`, a short `user_code` (eight characters from an
   unambiguous alphabet, shown as `XXXX-XXXX`), a `verification_uri`, an `expires_in` of at most
   600 seconds, and a polling `interval`.
3. It prints the `user_code` and the verification address to stderr. It opens the browser at
   the address that carries the code unless `--no-browser` is given or no display is available.
4. It polls `<console.url>/v0/console/connect/token` with the `device_code` at the given interval. It
   adds 5 seconds on `slow_down` and stops with a clear message on `access_denied` or
   `expired_token`.

The `device_code` MUST never be printed, logged, or put in argv. The command exits 0 only
after a credential has been received, verified, and installed (REQ:credential-installed-privately).

#### REQ: approval-shows-what-is-connecting

The approval page is served by Console and is out of scope here. The wire contract MUST still
give it what a person needs to recognise their own request:

- the machine name and id;
- the WB version, operating system, and architecture;
- the time of the request.

If the person's identity already has a machine with that name, the contract MUST also say so,
with that machine's last-seen time. Approving such a request replaces the existing machine's
credential (REQ:reconnect-rotates). The approval binds the grant to the person who approved it.
An approval never comes from anything except a signed-in person in a browser.

#### REQ: space-chosen-at-approval

The approval MUST ask where the machine is shown. The choices are:

- **Personal only** (the default);
- **Personal and a space**: one `team` or `company` space in which the approving person may
  add machines, with that space's sharing level (`summary`, `repositories`, or `full`). The
  level takes effect at no more than the machine's detail level.

The machine is always owned by the approving person and always lives in their personal space.
Choosing a space adds a share, which the person can revoke later in Console without reconnecting
the machine. A space can require that a space admin confirms new machines. Until an admin
does, the share is pending and the space shows nothing from the machine.

`wb console connect --space <space-id>` preselects a space on the approval page. It is a hint
only: the browser choice decides, and the CLI cannot add a share by itself. The grant's
outcome returns the personal space id and the shared space id, if any, with the share state
(`active` or `pending`). WB writes them to `console.space_id` and `console.shared_space_ids`, and
`wb console status` reports them.

#### REQ: credential-installed-privately

On success, WB MUST do all of the following before it reports success:

1. Verify the credential with one authenticated `GET <console.url>/v0/console/machines/self`.
2. Write the credential to `~/.config/wb/credentials/console-<machine>.token` with mode 0600,
   atomically.
3. Atomically update only the `console:` fields it owns in `wb.yaml` (`url`, `machine`, `machine_id`,
   `space_id`, `shared_space_ids`, `credential_file`, `detail`), preserving every other setting.
4. Restart a running daemon so that it starts publishing, unless `--no-restart` is given. In
   that case it prints the restart command.

The credential MUST never appear on stdout, in configuration, or in WB telemetry. stdout
carries the outcome, in text or `--json`: the machine name and id, the space id, the Console URL,
the detail level, and the credential file path.

#### REQ: credential-scopes

A Console machine credential MUST carry only the scopes this Feature uses:

- `console_snapshot:publish`
- `console_heartbeat:write`
- `console_machine:read_self`

It reads no other machine and receives no events or actions. A later Feature that needs more
scopes asks for them through a new enrollment, never by widening an issued credential.

#### REQ: reconnect-rotates

Running `wb console connect` again for an already connected machine, from this machine or after
approving a same-name machine, MUST rotate the credential. Console invalidates the previous
credential as it issues the new one, and the local file is replaced atomically. A failed
reconnect leaves the previous working configuration in place.

#### REQ: disconnect-revokes

`wb console disconnect` MUST first revoke the credential at
`DELETE <console.url>/v0/console/machines/self`, then remove the local credential file and the
`console:` fields it owns, then restart a running daemon. If Console cannot be reached, it removes the
local credential anyway. It then reports `revoked: false` and says that the machine must also
be removed in Console, and it exits 1.

#### REQ: revocation-is-respected

When Console answers a publish or heartbeat with 401, the daemon MUST stop publishing and record
`console_error: revoked`. This happens when the machine was deleted in Console or the credential
was rotated elsewhere. Leaving a space, or losing a share in one, never revokes the machine's
credential: the machine keeps publishing to its personal space. The daemon MUST NOT retry with that credential
or re-enroll on its own. `wb console status` and Cockpit's fleet health show the error with the
command that fixes it (`wb console connect`).

Only 401 means revoked. A 403 can come from a proxy or firewall on the way, so it is treated as
`unreachable` and retried with backoff.

### Publishing

#### REQ: publish-on-change

While connected, the daemon MUST publish its export envelope to
`PUT <console.url>/v0/console/machines/self/snapshot` after a successful local refresh, when the
snapshot's `hash` differs from the last one Console accepted.

The `hash` is defined once, as `SnapshotHash` in WB's public `api/console` package, and Console treats it
as an opaque deduplication token:

- A request that sends one envelope, at `repositories` or at `full` without the copy, carries
  `sha256:` and the hex SHA-256 of the reduced and canonically encoded envelope.
- A `full` request that also carries `repositories_envelope` carries `sha256:` and the hex SHA-256
  of the ASCII string `wb-console-snapshot/v1`, followed by the envelope, the `repositories_envelope`
  and the `task_key_id`. Each of the three is preceded by its length in bytes as an 8-byte
  big-endian integer, so no two different requests share a hash input, and a changed task key
  alone republishes.
Publishes happen no more often than `console.publish.min_interval` (default 60 seconds, floor 30
seconds). The envelope is produced by the same function the hub export route uses
([cockpit-views](../cockpit-views/README.md)#req:hub-export-route), so Console and a peer
machine see the same projection.

A daemon whose first pass has not ended (`warming_up`), or that cannot list its repositories,
MUST NOT publish. Console keeps the last good snapshot rather than receiving a partial or empty
one.

#### REQ: heartbeat

While connected, the daemon MUST send `POST <console.url>/v0/console/machines/self/heartbeat`
every `console.heartbeat.interval` (default 5 minutes, floor 1 minute, at most 24 hours: Console judges
freshness from the interval a machine reports, so a longer one is refused as configuration). The body carries the
observation time, the WB version, and the hash of the last accepted snapshot, and optionally
the configured heartbeat interval (`interval_seconds`) and the `console_error` code of the current
publish failure (`last_error`), nothing else. `wb console push` sends the configured interval too.

- An absent `last_error` means that there is no current error. It never means "unchanged".
- The publish failure clears after a success. It also clears once the fleet is back to the
  snapshot Console last accepted, or has nothing to publish.
- A failed heartbeat is shown locally and never reported in a later heartbeat. That heartbeat
  would arrive only once heartbeats work again.
Console derives online, stale, and offline from heartbeats, independently of whether the fleet
changed. Heartbeats start when the daemon starts, not after its first full pass, so a machine
whose passes do not complete is still seen as running.

#### REQ: publishing-never-blocks-local-work

A failed or slow publish or heartbeat MUST never delay the daemon's local refresh, Cockpit, or
any command. Each failure is recorded as a typed `console_error`:

- `unreachable`
- `timeout`
- `revoked`
- `rejected_payload`
- `schema_unsupported`
- `too_large`
- `rate_limited`

Console's response text is never recorded. Failures back off exponentially from the configured
interval to at most 15 minutes. `rate_limited` honours `Retry-After`, and `schema_unsupported`
stops publishing until WB is updated.

#### REQ: bounded-payload

A published envelope MUST be sent gzip-encoded, with at most 1 MiB compressed and 8 MiB
decoded. When the reduced envelope exceeds that, the export's existing caps decide what is
left out, the count appears in `dropped`, and the publish proceeds. When a `full` request is over
the limit only because it carries `repositories_envelope`, the daemon and `wb console push` send the
`full` envelope alone, without the copy and without `task_key_id`; `wb console push` reports it as a
warning. Only an envelope that cannot be brought under
the limit is refused locally as `too_large`.

#### REQ: outbound-only-transport

Every request MUST be outbound HTTPS from the machine to `console.url`. `http://` is accepted only
for a loopback host, which is used for tests and local development. The client honours the
standard proxy environment (`HTTPS_PROXY`, `NO_PROXY`). Console never connects to the machine.

### Detail level

#### REQ: detail-level-applied-on-the-machine

The daemon MUST reduce the envelope to the machine's detail level before encoding, hashing, or
sending it. The level comes from `console.detail`, chosen with `wb console connect --detail` and
changed with `wb console connect --detail <level>` on a connected machine.

- **`repositories`** (default) keeps:
  - machine facts: name, id, WB version, operating system, architecture, CPU count, boot time,
    and refresh interval;
  - repository forge host, `owner/name`, default branch name, `remote_url_web`, and newest
    local-branch activity time;
  - per repository, the counts of worktrees by lifecycle and owner state, ahead and behind
    totals, durability levels, risk reason codes, and code-index freshness;
  - pull request number, URL, state, merge state, and check counts and verdict;
  - agent counts by state and activity;
  - the `throughput` counts and durations.

  It replaces each task name with a `task_key` (REQ:task-keys-correlate-without-names), and it
  removes:
  - task, stream, branch, and worktree names (except the default branch name);
  - agent task names and worktree ids;
  - the name of the first failing check;
  - the names of the slowest tasks.

  A worktree's entry id is an unkeyed hash that covers its task and branch, so Console could
  confirm a guessed name by hashing it. At this level, each such id is therefore replaced by an
  id keyed under the task key, with its kind prefix kept.
- **`full`** sends the export envelope as the hub export route builds it, which is at most
  Cockpit's anonymous metadata set
  ([cockpit](../cockpit/README.md)#req:anonymous-local-reads-metadata-only). At `full` the
  machine also sends its own `repositories` reduction (`repositories_envelope`) alongside it,
  so Console can serve a share below `full` without reducing anything itself. When the task key
  is unusable, for example its file is readable by other users or corrupt, a `full` machine logs a
  warning and publishes the `full` envelope without the copy. At `repositories`, a usable task
  key stays required.

At both levels, the daemon adds the machine's `throughput` block back. The export itself
leaves it out, and it is in the metadata set.

At both levels, the snapshot also leaves out what changes on every pass although the fleet did
not, so that its hash changes only when the fleet does and an idle machine publishes nothing
(REQ:publish-on-change):

- the export time (`exported_at`) and the document's `snapshot_at`;
- each entry's `observed_at`;
- each pull request's `checked_at`;
- the machine's resource samples (`metrics`).

Console takes the time of a snapshot from the request's `observed_at`, and a machine's liveness
from its heartbeats.

No level MUST ever send anything outside that set. That includes file content, file names,
filesystem paths, diffs, commit subjects or messages, task summaries, prompts, log bodies,
environment values, command lines, error text, and the owner-only `machine_routes`. The level
in force is sent in the envelope (`detail`), and Console MUST reject an envelope whose content
exceeds its declared level. Console also rejects an envelope with a duplicate object key. At `repositories` it also
rejects a key that differs only in case from a field name the check reads. A case-insensitive
decoder would otherwise read what the check did not.

#### REQ: task-keys-correlate-without-names

At `repositories` detail, each task name MUST be sent as a `task_key`: the first 16 bytes of
HMAC-SHA256 over the task name, base64url-encoded, under the person's **task key**. This lets
Console show "the same task on the Mac and on vm1" without learning what the task is called.

The task key is the whole guarantee, so Console MUST never hold it. A key Console knew would let it
recover common task names by guessing.

- The first `wb console connect` on a machine with no task key generates 32 random bytes and
  stores them in `~/.config/wb/credentials/console-task-key` with mode 0600.
- Another machine of the same person adopts that key with
  `wb console connect --task-key-stdin`, for example
  `ssh mac wb console task-key export | wb console connect --task-key-stdin`. The key travels only
  over a channel the person controls, never through Console.
- `wb console task-key export` writes the key to stdout only when stdout is not a terminal, and
  refuses otherwise.
- A machine with a different key still publishes. Its task keys simply do not match the other
  machines', and Console cannot tell why. The envelope carries the first 8 bytes of SHA-256 of the
  key (`task_key_id`) so that Console can say that two machines use different keys and show the
  fix.
- Task keys are per person. Two people's keys differ, so a space never correlates tasks across
  people at `repositories` detail.
- At `full` detail the full envelope carries task names directly, while the accompanying
  `repositories` reduction uses the same task key and `task_key_id`. It is intended that Console,
  which receives the `full` envelope anyway, can then see each name next to its keyed form
  under that person's key.

### Configuration and coexistence

#### REQ: console-configuration

Console is configured in its own `console:` section of `wb.yaml`:

- `url` (default `https://console.sneat.dev`)
- `machine`
- `machine_id`
- `space_id`
- `shared_space_ids`
- `credential_file`
- `detail`
- `publish.min_interval`
- `heartbeat.interval`
- `enabled` (default `true` once connected)

`console.machine` records the connected machine name and is used as the daemon's fleet machine name
when no `remote:` section is configured (`wb console connect` refuses an explicit `--machine` that
differs from `remote.machine`).

A daemon with no `console:` section, or with `enabled: false`, makes no Console request at all.
`console:` is independent of `remote:`, so a machine may publish to a `git` or `hub` remote store
and to Console at the same time ([remote-state](../remote-state/README.md)).

#### REQ: wire-contract-versioned

The request and response types, the envelope reduction, and the `schema_version` of every
Console payload MUST live in the public package `api/console`. The daemon sends its
`schema_version`. Console answers a version it no longer accepts with 426 and the minimum
version, which WB records as `schema_unsupported` and reports with the update command. A
published version keeps decoding at Console for at least 90 days after its successor ships.

#### REQ: push-publishes-now

`wb console push` MUST read this machine's export from its running daemon, together with the
daemon's throughput block, which it reads with the fleet route's small `scope=throughput`
answer. A daemon too old to know that scope answers the whole document, read within the
export's bound; past that bound the push goes without throughput. It reduces the export exactly as the daemon's publisher does
(REQ:detail-level-applied-on-the-machine), publishes it, and sends one heartbeat. It exits 1
in each of these cases:

- the machine is not connected;
- the daemon is not running, in which case it names `wb daemon start`;
- the daemon has nothing to export yet;
- Console refuses the snapshot.

A failed heartbeat after an accepted publish is reported in the result but is not a failure.
The daemon publishes on its own after every change, so `push` only saves the wait.

#### REQ: commands-are-documented

Each of `wb console connect`, `status`, `push`, `disconnect`, and `task-key export` MUST have a row in
`ai/capabilities.json` and a line in `docs/cli-flag-matrix.md`. Exit codes follow WB's
contract:

- `0`: success.
- `1`: a finding, such as not connected, revoked, a failed publish, or a disconnect that could
  not reach Console.
- `2`: usage.

`wb console status --json` is a stable machine-readable document.

## Acceptance Criteria

### AC: one-command-connect

**Requirements:** console-connect#req:device-code-enrollment, console-connect#req:approval-shows-what-is-connecting, console-connect#req:credential-installed-privately, console-connect#req:credential-scopes

On a machine with a running daemon, `wb console connect` prints a user code and the Console address,
and opens the browser where a display is available. After the person approves in the browser,
the command:

- verifies the credential;
- writes it to a 0600 file;
- updates only the `console:` fields of `wb.yaml`;
- restarts the daemon;
- exits 0.

The device code and the credential appear nowhere on stdout or stderr, in argv, in
configuration, or in logs. A denied or expired grant exits 1 with a message naming which, and
it changes no file.

### AC: space-chosen-at-approval

**Requirements:** console-connect#req:space-chosen-at-approval

Approving with "Personal only" leaves the machine visible only in the person's personal space.
Approving with a team space adds a share at the chosen level, or a pending share where that
space requires an admin, and `wb console status` reports both space ids and the share state.
`--space` preselects the choice but cannot by itself create a share.

### AC: task-keys

**Requirements:** console-connect#req:task-keys-correlate-without-names

At `repositories` detail, two machines sharing a task key publish equal `task_key` values for
equal task names and no task name. A machine with another key publishes non-matching keys and
a different `task_key_id`. The key file is mode 0600 and the key appears in no request to Console.
`wb console task-key export` refuses a terminal stdout.

### AC: reconnect-and-disconnect

**Requirements:** console-connect#req:reconnect-rotates, console-connect#req:disconnect-revokes, console-connect#req:revocation-is-respected

Reconnecting a connected machine leaves the old credential refused by Console and the new one in
use, and a reconnect that fails leaves the old configuration working. `wb console disconnect`
revokes at Console and removes the local credential. Against an unreachable Console, it removes the
local credential, reports `revoked: false`, and exits 1. A daemon whose credential Console revoked
stops publishing, shows `console_error: revoked` in `wb console status` and Cockpit's fleet health,
and makes no further authenticated request with that credential.

### AC: publish-on-change-with-heartbeat

**Requirements:** console-connect#req:publish-on-change, console-connect#req:heartbeat, console-connect#req:publishing-never-blocks-local-work, console-connect#req:bounded-payload, console-connect#req:outbound-only-transport

A connected daemon:

- publishes after its first full pass and again only when the reduced envelope's hash changes;
- never publishes more often than the minimum interval;
- never publishes while warming up;
- sends a heartbeat on its interval whether or not anything changed.

With Console unreachable, the local refresh and Cockpit keep their cadence, the error is a typed
code with backoff capped at 15 minutes, and publishing resumes on its own when Console answers
again. All requests go to `console.url` over HTTPS through the configured proxy.

### AC: detail-level-enforced-locally

**Requirements:** console-connect#req:detail-level-applied-on-the-machine

For a fleet whose worktrees have task and branch names, an envelope captured at the transport
boundary at `repositories` detail contains the repositories, counts, risk codes, and pull
request states, and no task, stream, branch (other than default), worktree, agent-task, or
failing-check name. At `full` detail, it contains exactly the hub export route's envelope. At
no level does it contain any path, file name, commit message, error text, or `machine_routes`
field. A sentinel test extends `internal/cockpit/fleet/sentinel_test.go` to the Console reduction.

### AC: coexists-and-stays-quiet

**Requirements:** console-connect#req:console-configuration, console-connect#req:wire-contract-versioned, console-connect#req:commands-are-documented

A daemon without a `console:` section makes zero Console requests. A daemon with both `remote:` and
`console:` publishes to both independently. An unsupported schema answer stops publishing with
`schema_unsupported` and the update command. Every `wb console` leaf passes
`cmd/wb/skills_test.go`.

## Open Questions

- Should `wb console task-key export | ...` move over the peer transport
  ([peer-connectivity](../peer-connectivity/README.md)) so that connecting a second machine
  adopts the key without a manual pipe?

---
*This document follows the https://specscore.md/feature-specification*
