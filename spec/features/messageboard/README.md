---
format: https://specscore.org/feature-specification
status: Draft
---

# Feature: MessageBoard and pending decisions

> [SpecsCore.**Studio**](https://specscore.studio): | [Explore](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/messageboard?op=explore) | [Edit](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/messageboard?op=edit) | [Ask question](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/messageboard?op=ask) | [Request change](https://specscore.studio/app/github.com/sneat-dev/wb/spec/features/messageboard?op=request-change) |
**Status:** Draft
**Source Ideas:** messageboard

## Summary

People and agents use `wb msg` and Sneat Dev Cockpit to exchange messages, reach everyone working on a checkout and resolve blocking questions in one shared thread.

The [cross-machine proposal](#req-hub-messaging) routes explicitly shared
WB messages through WB Hub. Local mail stays on its original machine.

## Problem

The [local worktree inbox](../shared-worktree-coordination/README.md) serves joined sessions. A developer deciding between two approaches may never join that checkout. A replacement agent can miss the answer. A broadcast to current participants and a private question about the same worktree need different audiences.

## Behavior

### Journey

An agent on a VM needs a decision. A developer on another machine reads the question in Cockpit, asks for clarification and then selects an option. A successor session on the VM receives the decision through the same logical agent. The original task retains its history. The agent can separately inform just the sessions sharing the checkout.

```sh
# Requesting agent on the VM
wb msg prepare ask --board team --to @alex --about-worktree .
wb msg ask --board team --to @alex --about-worktree . --blocking \
  --option "Keep both" --option "Remove the alias" --recommend "Remove the alias" \
  --idempotency-key K0 "Which command should remain?"

# Assigned developer, alternatively using Cockpit
wb msg pending --board team --format json
wb msg prepare reply Q7 --board team
wb msg reply Q7 --board team --idempotency-key K2 "Does any script still call the alias?"
wb msg answer Q7 --board team "Remove the alias"

# Authorized successor of the requesting agent
wb msg wait --board team --id Q7 --until answered --timeout 10m --format json
# After joining the local checkout as a participant
wb msg send --board local --to-worktree . "The command name is settled. See the updated spec."
```

Q7 represents the ID returned by ask. K0 and K2 are the prepared ask and reply keys described under [delivery and recovery](#delivery-and-recovery). The developer can perform the same reply and answer in Cockpit. Informing peers starts a separate conversation and discloses no private thread content automatically.

### REQ: identity

Every invocation selects one board. `--board local` always uses this machine’s private store. `--board NAME` explicitly selects a configured shared service and space (here `team`). Omission means local, even when signed in. Cockpit shows and binds the selected board on each action. Scope IDs, links, retry keys and cursors to that board. Refuse ambiguous, mismatched, unknown or unavailable routes without fallback, forwarding or copying data.

For a shared board the selected space's MessageBoard service behind sneat-go is the single authority. WB Hub supplies reusable DALgo adapters and delivery patterns. WB and Cockpit are clients. Local mode uses the local WB service in-process and a private persistent DALgo engine.

Authenticate the human or owner-bound logical agent and attribute its acting session and machine. A registered ancestor establishes local session identity. Local addressing supports registered sessions and joined worktree groups only. Reject local `ask`, logical handles, shared channels and decision operations as unsupported. A shared service verifies credentials, owner, space membership and explicit delegation to that agent or session. A supplied label, process ID, branch name or machine enrollment alone cannot identify a sender. Resolve handles uniquely within the selected board. Reject impersonation, ambiguous handles and unauthorized targets without exposing membership.

A logical agent keeps its inbox across restarts. A new session must prove its binding. A direct session recipient is exact, with no silent redirection to its owner or successor. A handoff can delegate access to the logical agent under the [verified handoff contract](../agent-session-move/README.md). It never transfers private session mail. Revocation takes effect on reads, active waits and writes. Local peer mail needs no cloud sign-in, daemon or network. It uses verified registered sessions restricted to the OS owner. An ordinary local shell with no registered session cannot act as a peer. Local mode rejects human decisions and shared identities. Use a shared board for the human decision journey.

A human acts through an authenticated Cockpit session. For human CLI actions require an independent interactive Cockpit confirmation bound to the exact board, actor, action, question, proposed content and a single-use challenge. Human reads require an independently approved read session. A registered agent ancestor must always use its own delegated identity and cannot enter human mode. Neither an unregistered shell, inherited login, cached machine token nor agent delegation suffices to impersonate the owner. Never expose a human approval credential to the agent. Interrupted approvals leave state unchanged.

### REQ: enrollment

On a shared board a signed-in owner uses Cockpit to register a distinct agent under their identity, choose allowed scopes and confirm a short-lived, single-use pairing challenge issued by `wb msg bind --board NAME --agent HANDLE` for a registered session. Verify the initiating session and machine on redemption. Show active bindings and allow the owner to revoke them. A verified successor needs fresh delegation or an explicit transfer within the approved scope. Deny duplicate handles, replayed challenges and cross-space bindings.

For task, repository and effort audiences, authorized sessions request `wb msg join --board NAME --task ID` (or `--repo` or `--effort`). Require existing scope access and a scope manager's confirmation in Cockpit before inclusion. Leave with the matching `wb msg leave`. Managers can remove a crashed participant and revoke bindings. For a local worktree use the existing WB join, leave and ownership operations. A registered checkout owner uses `wb msg enroll --board NAME --worktree .` to request enrollment. The session’s signed-in human owner with scope management rights must confirm the checkout identity and roster in Cockpit. If that human lacks those rights, an authorized human scope manager must confirm instead. Only explicitly paired, consenting participants can appear in the shared roster. Refuse shared broadcasts if any joined participant cannot be included. Refuse them if the authoritative checkout membership cannot be verified.

### REQ: audience

`send` takes exactly one audience. `--to @handle` addresses a human or logical agent. `--to-session ID` addresses an exact WB session. `--to-worktree PATH_OR_ID` selects all other eligible joined sessions including the owner on that exact checkout. A second checkout of the same branch is distinct. Check sender participation for worktree broadcasts and local peer sends. Preserve joined-peer checks when using `--to-session ID --about-worktree .` locally. Local exact-session mail requires a shared checkout, inferred only when unique.

`--to-task`, `--to-repo` and `--to-effort` select explicitly registered, authorized participants across their worktrees in the same board. Resolve a qualified, stable scope ID. Never derive membership from file activity, task names, a public snapshot or a guessed path. Exclude the sending session, de-duplicate by session ID, and include still-joined offline sessions. Require permission to broadcast to the whole selected group. Stale means the board cannot verify the current membership revision at acceptance. A session going offline does not change membership. Include it until explicit leave, authorized removal or revocation. A local checkout owner uses `wb msg remove --board local --worktree . --session ID` to remove a verified dead peer from the joined coordination roster and messaging audience atomically under the coordination lock without deleting ownership history. A live, newly registered replacement session can use `wb worktree join` for fresh participation without inheriting old deliveries. Reject self-removal, live or uncertain targets and non-owner callers. For a dead owner first use the existing audited takeover. Refuse an empty, stale, incomplete or ambiguous roster with no deliveries. Local mode refuses scopes it cannot resolve completely.

Freeze the audience once at acceptance. A retry of the same request returns that result even after membership changes, subject to caller authorization. Each recipient has independent delivery and acknowledgement. New members receive no historical broadcast by default. Recheck access on every operation. On departure or access loss, revoke that participant’s remaining group deliveries, including unread ones, and exclude them from waits. They cannot read that thread again by rejoining. Preserve other participants’ history and receipt evidence. Freeze further replies on that broadcast thread for everyone after any original member leaves or loses access. Start a new broadcast for the current audience. A new join alone does not freeze replies or add recipients.

`--about-worktree`, `--about-repo`, `--about-task` and `--about-effort` describe context without adding recipients. One local constraint applies. For `--board local --to-session` the explicit checkout also selects the joined-peer authorization scope. Refuse if either party is outside that checkout, even if they share another. Resolve the current checkout, repository and task when unambiguous and permitted. Show only authorized context, use opaque references across machines and omit implicit private details. Reject forbidden explicit context. A context link never subscribes anyone or grants access. A private addressee outside the checkout may receive the question without gaining access to the checkout.

### REQ: conversation

Direct messages and group broadcasts start private threads. A named channel is an explicitly joined conversation with its own membership. A board administrator provisions channels and grants access. Use `channel list`, `channel join NAME` and `channel leave NAME` within those grants. `post --channel NAME` starts a thread visible to authorized members. Channel history requires current membership and is limited to the period since the latest join. Mentions notify only existing readers. Replies inherit the thread's visibility and never widen a private audience. Show the authorized audience in thread details before replying to a group. Render message bodies as untrusted text, including terminal escapes and markup.

For production review, the [mailbox proposal](production-storage-proposal.md#which-inbox-opens) adds `--mailbox session` to shared commands for the current exact session, including its checkout groups. The default agent inbox covers the logical agent. Each call, wait and cursor uses one authorized actor. This proposed selector awaits owner approval.

| Command under `wb msg` | Contract |
| --- | --- |
| `prepare send`, `prepare ask`, `prepare post`, `prepare reply ID` | On a shared board, resolve and return an authorized target, revision, expiring retry key and deadline before dispatch. No message is sent. |
| `outcome --idempotency-key KEY` | Return the authorized committed receipt, unknown or expired. No mutation or new delivery. |
| `send`, `post`, `ask`, `reply ID`, `answer ID` | Accept one text argument or `--message-file FILE` with `-` for stdin. Reject empty, invalid UTF-8 or over 64 KiB. Return an ID and receipt. |
| `inbox [--unread] [--worktree W]`, `ack ID [--worktree W]` | Return pending deliveries and applicable owner notices. Use `read ID` to mark a notification read. Listing alone changes nothing. `--worktree` limits results or validates the exact checkout for ack. A mismatch fails without consumption. Ack records consumption by the addressed actor. Neither resolves a question. |
| `pending`, `thread ID`, `history`, `search TEXT` | List decisions assigned to me, show a conversation, browse authorized history or search it. Filter history by `--worktree`, `--repo`, `--task` or `--effort`. Search results, counts and snippets obey the same access checks. |
| `wait [--cursor CURSOR] [--worktree W] [--unread] [--id ID] [--until answered] --timeout DURATION` | Return on new eligible activity or the requested decision. For a targeted decision check existing state before blocking. For a general wait without a cursor, atomically start at the current end of the activity stream and block for subsequent events. Earlier pending mail remains in `inbox`. On expiry return a distinct timeout result. Cancellation never consumes anything. |

All commands support `--format json`. Lists return bounded pages with opaque, actor- and filter-bound cursors, stable ordering and a continuation when more is available.

Return an activity cursor in JSON for every successful inbox or wait result (even empty) and on timeout. It is distinct from a page continuation. An activity cursor binds the board, actor and exact subscription (including worktree, unread and decision filters). `wait` inherits that subscription when the filters are omitted and rejects conflicting filters. A filtered cursor never advances any other subscription. To start watching all activity after watching one checkout, drain the unfiltered inbox and use its cursor. Capture it consistently with the inbox snapshot, retain it across pages and advance only past covered events. Drain the snapshot, then pass that cursor to `wb msg wait --cursor CURSOR --timeout 1m --format json` so arrivals between commands return immediately. Repeat with the returned cursor after each wake or timeout. Wait resumes from a supplied activity cursor, uses a bounded blocking read, rechecks after reconnect and reports an expired cursor with a resync action. Never equate advancing a cursor with acknowledging earlier items. Empty text inboxes stay quiet. JSON distinguishes empty, timeout, conflict, unavailable and denied. An answer wait returns `answered` with exit 0 only for an answer. Cancellation returns `cancelled` and timeout returns `timeout`, both exit 1. Follow WB exit codes (0 success, 1 unsuccessful outcome, 2 usage).

### REQ: hub-messaging

#### Journey and decision

A build agent on a VM sends a private handoff to a reviewer on a sleeping
laptop. The VM can shut down once the board accepts it. On reconnect the
reviewer sees **one** unread handoff, even if the VM retried after losing the
response. The reviewer can reply from another authorized machine. The same
thread and read state appear in Cockpit to a participant acting under the
same identity. Neither a checkout nor a machine owns an inbox.

Proposed commands after [pairing](#req-enrollment), with `team` explicitly
configured for one space through WB Hub:

```sh
# VM, acting as the build agent
wb msg prepare send --board team --to @reviewer
wb msg send --board team --to @reviewer --idempotency-key K1 "Build 428 is ready for review"
# Laptop, acting as the reviewer
wb msg inbox --board team --unread
wb msg prepare reply M1 --board team
wb msg reply --board team M1 --idempotency-key K2 "I will review it"
wb msg read --board team M1
wb msg ack --board team M1
```

Here `K1` and `K2` stand for the returned preparation keys and `M1` for
the returned message ID. Listing or replying never
implicitly reads or acknowledges it. These are target contracts. At
[the design baseline](https://github.com/sneat-dev/wb/tree/fc3db89e1509a4d0a838f800fa0a3111729240c4),
the isolated [shared CLI pilot](../../../internal/cli/cmdmsg/shared.go) supports
decisions on loopback and the [peer probe](../../../hub/http.go) verifies
enrollment but refuses WebSocket upgrades. The production shared-board
contract below leaves that disposable pilot unchanged. A pilot cannot
advertise production capabilities or accept production credentials.

**Choose Hub as the authenticated gateway for WB clients.** Each machine
connects outbound. A named board pins the expected Hub, space and immutable
board identity. The Hub forwards bounded MessageBoard operations and streams
change hints. The space’s MessageBoard service behind sneat-go authorizes
each operation and owns the only durable conversation through DALgo.
Cockpit uses that same authority. Hub replicas keep only transient connection
state for mail. Restarting or replacing a gateway cannot lose committed mail.

| Alternative | Long-term consequence |
| --- | --- |
| Give each Hub its own authoritative mailbox | Independent operation is attractive, but changing Hubs then needs mail migration and Cockpit needs a second model for retention, revocation and receipts. |
| Use Hub only for notifications | Saves a hop for bodies but requires every machine to reach and authenticate to another endpoint. A Hub cannot provide a single controlled ingress for a fleet. |
| Copy messages into local boards and sync | Offline reads improve, at the cost of reconciling divergent membership, deletions, receipts and private copies after revocation. |

The gateway adds a network hop and an availability dependency. Require a
trusted operator for any Hub terminating message traffic. Such an operator
can see plaintext in transit. Do not promise end-to-end secrecy. A deployment
that cannot trust that operator must refuse enrollment on that route.
Use short-lived, narrowly scoped grants on behalf of the verified caller.
Keep durable delegation and owner secrets outside Hub. The Hub needs no
access to the board database. A standalone Hub without a
configured MessageBoard authority cannot accept mail.

#### Identity and routing

- Keep `--board local` the default and fully offline. No upload of local
  mail, checkout paths, credentials, roster or history. Never retry a failed
  route on a different board or fall back to local delivery. Confirm a change
  of authority explicitly and invalidate the old bindings, cursors and hints.
- Separate permission to connect a machine from permission to act. Require an
  admitted, unblocked machine and a current board delegation restricted to
  the actor, acting session, machine, board, space and allowed operations.
  Use authenticated TLS on both hops. The service verifies the delegation
  independently and derives the actor from it. Never forward a peer bearer
  or owner credential. Route only allowlisted operations to the configured
  authority. Reject caller-supplied upstream URLs, redirects and scope changes.
- The service authenticates each gateway replica as a member of the
  configured logical Hub. Bind the board delegation, grant and signed
  request to that Hub identity. For every admission, including renewal,
  require current machine status from that Hub’s authoritative admission
  service via an authenticated channel. Never trust a client-supplied
  status. Reject direct submissions with a Hub grant, a different Hub
  identity or a disconnected admission authority. Cockpit uses its own
  authenticated route without accepting Hub grants.
- A replacement replica of the same Hub can serve a retry. Changing
  logical Hubs requires explicit owner re-enrollment and revocation of
  old routes. Preserve the operation key only for the same immutable
  authority, board and actor under fresh authorization. Never transfer
  it to a different authority. Changing Hub cannot undo a machine block
  without an explicit authorized admission decision.
- After pairing, the service issues short-lived sender-constrained grants.
  The authorized runtime holds the session key in isolation. Use a reviewed
  [HTTP Message Signatures](https://www.rfc-editor.org/rfc/rfc9421.html)
  profile covering the intended authority, method, exact target including
  query, binding, grant, operation, retry key when present and a verified
  [Content-Digest](https://www.rfc-editor.org/rfc/rfc9530.html) of the body.
  Hub preserves signed components. The service verifies freshness and
  consumes the request nonce once across **all** replicas before executing.
  Reject stale or repeated proofs and altered input. Retries need a new
  proof for the same operation key. Require independent profile review
  and interoperability tests before enabling the route.
- The daemon owns the connection, never a chat key. Each active runtime
  signs its own binding setup and renewal requests via a private
  authenticated local channel restricted to that runtime. It constructs
  these requests itself and never signs arbitrary daemon input. Bind proofs
  to the negotiated stream and subscription generation. The daemon forwards
  them through Hub. Only the runtime can request counts or bodies. For
  multiple chats, independently authenticate and isolate each subscription.
  Signer absence while idle leaves valid control acknowledgements intact
  until expiry or a required renewal. If either grant expires or renewal
  cannot be signed when required, detach only that binding. No access
  under a sibling’s grant.
- At subscription setup the runtime authorizes a separate short-lived
  control grant for the daemon, bound to its key, Hub, machine, binding
  and both stream and subscription generations. It permits only
  transport acknowledgements of
  issued positions. Apply the same proof checks with the daemon key.
  It cannot read counts, act on messages, renew or extend access. Revoke
  it with the subscription and expire it no later than the runtime grant.
  Idle chats need no wake or signing for flow control.
- On expiry without an available runtime signer, drop the subscription
  and stop retries until the next eligible hook. That hook initiates
  reauthorization and a fresh snapshot within its budget. If the operation
  cannot complete, stay silent and apply the same bounded backoff as for a
  failed summary. Retain completed, still-valid steps in isolated runtime
  memory for that binding so a later eligible hook can continue. Recheck
  access on continuation. Drop expired challenges and invalidate progress
  on binding or grant changes. Never extend the hook deadline. If even one
  step consistently exceeds it, report degraded reminders and direct the
  user to explicit inbox access. A transport reset requiring a missing signer follows the
  same rule. Never renew a revoked binding automatically.
- On wake after expiry, obtain a fresh service challenge through Hub and
  prove possession of the paired key with current runtime evidence. Reissue
  only after checking the original delegation and peer admission, even if
  the old grant has expired. Use the same checks to renew before expiry.
  Reconnect with a fresh snapshot. A lost key or revoked delegation needs
  new owner approval. Do not silently pair a replacement. Never assume
  a key survives runtime restart. If the original isolated signer cannot
  prove continuity, the owner must approve a fresh pairing for the same
  logical actor before outcome lookup or retry. A new exact session
  cannot claim another session’s operation.
- A logical agent identity survives restarts through verified delegation.
  `--to-session` addresses only that exact authorized session. Resolve a
  handle once and freeze the recipient identity even if the handle is reused.
  Preserve [audience rules](#req-audience) for enrolled worktrees. Never
  expand a branch name across clones. Use explicitly joined task or effort
  audiences for collaboration across checkouts.
- Apply the same caller check to sending, reading, receipts, waits, replies
  and hooks. With a shared Codex process require a verified chat binding
  ([#1200](https://github.com/sneat-dev/wb/issues/1200)). A PID, environment
  value, first event or hook payload alone cannot grant an old inbox.
  Require both an owner-confirmed link to the exact chat at pairing and
  authenticated runtime evidence tying each invocation to that link and
  live process. The session key must be isolated from sibling chats. Until
  a runtime can supply both guarantees, disable shared operations and
  reminders there. A second chat cannot consume the first chat’s reminder.
- Block or revoke at either layer to cut off that route. Recheck access
  before disclosing results, committing mutations or resuming streams.
  Serialize board revocation with commit at the service. A peer block
  closes that machine’s streams, stops new admissions and suppresses
  undelivered responses. It cannot recall data already sent or cancel a
  request already admitted upstream. Revoke the board grant to fence such
  a request before commit. Discard hints on access loss. Other authorized
  devices retain their own grants.
- Across replicas, serialize new admissions with the authoritative block
  decision. Fail closed if its freshness cannot be established. Invalidate
  existing connections within five seconds of block using expiring admission
  leases or earlier invalidation, including on partition. Recheck before
  releasing responses or hints. The grace period is for closing connections
  only. Never serve a result on stale authority.

#### Delivery and recovery

1. Submit directly through the selected Hub to the authority over a
   versioned HTTPS API. Negotiate board identity, limits, supported
   operations and notification capabilities before sending content.
   Distinguish unsupported, denied, unavailable and capacity errors.
   Offline senders keep control of their input. No silent local outbox.
2. For shared `send`, `ask`, `post` and `reply` require a service-issued
   preparation key.
   `wb msg prepare send` takes the same audience and context flags as send.
   For `prepare ask` or `prepare post` pass the matching recipient or channel
   and context. `wb msg prepare reply ID` selects an existing thread. Preparation resolves
   and returns the immutable target, operation, authorized audience revision,
   key and server expiry to the caller before any message body is submitted.
   Scope the key to the board and actor. It conveys no authority by itself.
   The binding must detect reassignment even if a handle moves away and
   back. Use an opaque audience revision without disclosing group members.
   Cockpit can perform preparation inside one user action. Human approval
   still covers the resolved recipient and final content.
   The initiating workflow must retain the key and exact input privately
   before dispatch if it needs crash-safe retries. If either is lost, inspect
   authorized history and reconcile manually. Never regenerate and resend.
3. At the service, authenticate and check [replay](#req-persistence) before
   re-resolving names. Within the retry window return the original result
   for identical committed input, including through another Hub. Reject
   changed input. For a first commit, atomically validate the prepared
   identity and revision against current eligibility. Reject a reassigned
   handle or changed roster as stale, even after a precommit crash. Require
   a deliberate new preparation. Commit content, frozen audience, retry
   outcome and recoverable delivery obligation together. Direct messages,
   private questions and direct replies become inbox-visible in that same transaction.
   Only group fan-out may lag acceptance.
4. Return `accepted` with the stable ID only after durable commit.
   `delivered` means the authorized recipient can list the entry on the
   board, even with every device offline. Show pending and failed recipients
   separately. Device receipt, opening the inbox, marking read and explicitly
   acknowledging processing are independent. Delivery never depends on a
   socket, hook or GitHub event acknowledgement.
5. A known pre-dispatch failure is `unavailable`. If dispatch may have
   occurred and the response is lost, return `unknown` with the original
   key and retry guidance. Reconcile against the authority with that key
   using `wb msg outcome --board team --idempotency-key K1`, a read-only
   lookup restricted to the same actor, board and operation.
   An absent outcome can race an in-flight commit. Retry only identical
   input with the same key within the supported window.
   For prepared operations only, the authority validates issuer and
   expiry even after outcome cleanup.
   Use service-issued time epochs, retiring an epoch only after every key
   in it expires. Serialize expiry with commit using service time. Preserve
   replay outcomes through expiry. Reject an expired, unverifiable or
   retired preparation key as a mutation forever, even after restore. Report expiry
   without implying failure of an earlier send. Reconcile manually.
6. The authority must recover pending delivery after a crash without the
   sender. Bound fan-out, retry work and concurrency per space and recipient.
   Preserve allocation for completion, reads and acknowledgements under
   backpressure. Reject a new send before acceptance if that guarantee
   cannot be met. Avoid a global ordering bottleneck. Use ordered,
   recipient-scoped resume positions independent of device clocks.
   Allocate each recipient’s delivery sequence atomically with inbox
   visibility, including late group fan-out. A subsequently visible entry
   must sort after every delivery already observable to that recipient.

#### Notifications and operations

Use a separate versioned outbound subscription through Hub, sharing the
[peer admission and reconnect policy](../peer-connectivity/README.md)
without changing the repository event protocol, journal or cursors.
Negotiate one HTTPS event stream per daemon and Hub at the advertised
MessageBoard endpoint, with separately authorized binding subscriptions.
It is independent of the single repository WebSocket and its 64-session
limit. Give streams and bindings their own advertised finite caps per
machine and space. Reserve capacity for repository sync and reject excess
subscriptions explicitly. No unsolicited mail frames on legacy sockets. If only subscriptions are
unsupported, show that reminders are unavailable and keep explicit board
commands usable. No recurring inbox scans.

- Each opted-in daemon subscribes only for active verified bindings. On
  initial connect, reconnect or reset, obtain a bounded indication of
  pending mail and a resume position from the authority without a gap
  between snapshot and subscription.
  A concurrent change is either in the snapshot or replayed after its
  position. Retain only pending and suppression metadata in memory.
  Stop on lost authorization. On expiry, sequence gap or slow consumer,
  discard the binding’s pending signal and transport positions, then take
  a fresh snapshot once authorized. Preserve the highest notified delivery
  in daemon memory for the same verified chat, actor and board across
  expiry, renewal and resubscription. Clear it on revocation, unbinding
  or identity change. A restart that loses it may repeat a reminder.
- Push only a coalescible change signal on that subscription. No bodies,
  subjects, sender names or counts. Bound per-connection queues. Require
  durable change replay or an explicit reset on producer interruption.
  Track a monotone position per subscription. Acknowledge a signal for
  flow control only after retaining the highest pending position in memory.
  Send cumulative acknowledgements upstream by authenticated HTTPS
  POST to the negotiated control endpoint. Correlate by machine, binding,
  stream generation, subscription generation and observed position.
  Any gateway replica routes
  to the owning stream or returns reset-required. Ignore stale generations,
  duplicates and regressions. Reject positions beyond those issued.
  If acknowledgement is absent after one
  negotiated heartbeat interval, retransmit the highest position once.
  After another interval without progress reset only that subscription
  even if pings succeed. Carry the live subscription generations in
  authenticated heartbeats, bounded by the negotiated cap. A missing
  generation or absent generation confirmation for two intervals forces
  client-side reset even if a reset frame is lost. A reset invalidates
  the old control grant. Loss of transient state requires a fresh snapshot.
  Reconnect with jitter and backoff. Heartbeats establish liveness only.
  A dropped hint must never remove mail or advance a read receipt.
- For an opted-in board, the next eligible hook asks the local daemon for
  that binding’s pending signal. Check the authoritative unread count and
  current access on a signal or initial snapshot, within the hook deadline.
  On timeout, transport failure, throttle or service error, keep the signal
  pending. Gate retries per binding with jittered exponential backoff
  from one second to one minute, honoring any longer server delay.
  Until eligible, hooks make no network call. Retry only on a later hook.
  Reset backoff and clear the associated degraded status on a successful
  authorized summary. On denial, expiry
  or protocol failure stop the binding until reauthorized or upgraded.
  Report degraded reminders and a safe reason in daemon status.
  On an authorized zero count or an already announced batch, clear only
  the observed pending position,
  with no output or change to the highest notified delivery. Newer signals
  must survive that clear.
  Suppress repeats per board, actor, verified chat and latest eligible
  delivery. Serialize concurrent hooks for that binding. Retain the
  highest notified sequence through partial reads. For a positive reminder
  mark only the observed position after successful output so a concurrent
  arrival remains pending. Never suppress another device’s notification.
- Return only a count and a safe command such as
  `wb msg inbox --board team --unread`. Validate the configured board alias
  before rendering it. Keep local notifications independent. No tool input,
  message text, automatic wake, mark-read, acknowledgement or background
  polling. Missing daemon or stale connection leaves explicit reads available
  whenever the Hub and authority are reachable.
- Instrument aggregate admission failures, commit latency, outstanding
  deliveries, oldest pending age, reconnects, throttling and resets. Redact
  bodies, credentials, user and thread identifiers, private paths and retry
  keys across logs, traces and diagnostics. Bound labels and expose no
  cross-space activity to clients.

#### Rollout boundaries

Before enablement publish the version compatibility matrix and measured
capacity envelope. Test peak sends, concurrent streams, failover and a
reconnect burst at the declared limits. Record tail latency to commit and
to first eligible hook, reads and writes per send and reconnect, and queue
memory per binding. Require bounded growth with unread history, zero
mailbox queries on idle streams and no loss of accepted mail. A restore
must preserve accepted outcomes, bindings and revocations together or
stay closed until reconciled. Restore consumed nonce protection as well.
If its continuity cannot be proven, fence all pre-restore grants, challenges
and proofs and wait for their maximum validity to elapse before reopening.
Gate by board and operation. Enable direct agent
mail first, then group sends only with complete authoritative enrollment.
Disable new sends independently of draining commitments and authorized
reads. Preserve receipt lookup and retries for already accepted keys.
Never migrate or reinterpret local or pilot records. The production DALgo
layout, retention and deletion policy, backup recovery, quotas and retry
horizon require separate owner approval before implementation. This
proposal grants no storage changes.

### REQ: agent-inbox-hooks

This section governs local mail. Shared reminders require a separate
opt-in and follow [the Hub contract](#req-hub-messaging).

Install optional Codex and Claude Code reminders for SessionStart,
UserPromptSubmit and PostToolUse. Use the verified caller's current local
joins. Codex requires a matching native thread ID even when several threads
share a process. A new batch adds the unread count and a fixed inbox command to model
context. Never forward a body or change delivery state. Stay silent on
errors, unregistered sessions, empty inboxes and already announced deliveries.
Hooks run on events only and never wake idle agents.

On 2026-12-30 the owner approved the disposable change indicator with
“Approve the bounded private cache”. Under the OS user cache directory,
`wb/inbox-hooks/recent.json` holds up to 256 entries containing a hash of
the WB home and session ID, a board modification timestamp and the highest
announced delivery sequence. A sibling `lock` serializes updates. An event
reads one small cache file and writes at most once after a change. Eviction
can repeat a reminder. No message content, DALgo layout or retention changes.

### REQ: decisions

`ask` names exactly one human or logical agent as decision maker. Only the requester and assignee may see the question, thread, notifications, waits or outcome. Apply this across search, counts, session views, linked corrections and history. Joining the checkout or viewing its session confers no question access. Accept a free-text question or at least two distinct choices with an optional recommendation matching one choice. `--blocking` marks the request as stopping work. It does not suspend a process. Display requester, scope, question, choices, recommendation, creation time and status. A recommendation never selects itself.

Only the assigned actor may `answer` a pending question with a valid choice or free text as applicable. Only the requester may `cancel ID` while pending. Serialize competing transitions. Commit exactly one terminal result (answered or cancelled) with actor, time and thread entry. Identical retries return the same result. A conflicting submission returns the current authorized state. A clarification, read, delivery, wake or ack leaves it pending. Terminal results wake interested waiters, including cancellation for an answer wait. A correction starts a linked question. No answer implicitly executes commands, approves a PR, changes ownership or bypasses another approval gate.

### REQ: cockpit

Use one authoritative conversation for WB and [Sneat Dev Cockpit](https://github.com/sneat-dev/cockpit/tree/d5cbc6a2796167ccc277aa4b29a61ecfc9e70893/web/apps/cockpit-app/src/app/home) (`cockpit-home-page.component.html`). The shared API exposes authorized prepare, outcome, list, thread, pending, wait, reply, answer, cancel, read and ack operations with the same IDs, visibility, conflict and retry contracts as the CLI.

| Cockpit surface | Behavior |
| --- | --- |
| Needs attention | Show assigned open questions and a distinct blocking count. A blocker links to the same item. Count each question once. |
| Blockers | Show unresolved blocking questions. Open the thread, clarify or explicitly submit a decision. Apply the authoritative state even on conflict. Keep pending only when confirmed. On a lost response show an uncertain result, reconcile first and reuse the original key on retry. |
| Session → Questions and decisions | Show authorized threads for the initiating session with task and handoff links where permitted. |
| History | Show answers and cancellations linked to the original question, including who decided and when. |
| Notifications | Signal mentions, replies, assignments and outcomes. Collapse retries. Reading or dismissing a notification leaves the decision state unchanged. |

After an answer on either surface, refresh all views and notify the requester. On reconnect reconcile from authority. Distinguish stale, unavailable, denied and genuinely empty results. Keep [local Needs you](../cockpit-views/README.md#reqhome-needs-you) task grouping and existing machine alerts intact. A blocked agent signal alone creates no question. Expose conversation details only in authenticated views, never in anonymous fleet data, snapshots, push previews, diagnostics or command suggestions.

### REQ: persistence

Persist MessageBoard state through DALgo. Reuse [WB Hub's DALgo integration](../../../api/githubapp/dalgostore/dalgostore.go) where its guarantees fit. Require bounded ordered resume and atomic conflict detection beyond the current equality-only query interface. Use portable DALgo capabilities and test each enabled persistent driver. Reject a configuration missing required guarantees before accepting writes. Memory is for tests and explicitly ephemeral demos. Local durable operation requires a persistent local driver. No provider-specific client writes. Shared Sneat mutations go through authenticated sneat-go HTTPS endpoints with server-side authorization in the selected Sneat space. Local data stays local unless explicitly shared.

Treat repeated ack, read, join and leave as idempotent. Shared sends, questions, channel posts and replies require the explicit prepared key in [delivery and recovery](#delivery-and-recovery). For other mutations accept a caller-supplied `--idempotency-key`. Otherwise issue a stable key before submission and make it recoverable for an uncertain retry. Bind the key to board, authenticated actor, operation and immutable submitted input including audience selector, context, content and options. Detect replay before re-expanding a group. Reject changed input. Ensure concurrent duplicates have one effect. A durable receipt requires committed content and frozen audience. If delivery is asynchronous, distinguish pending, delivered and failed for each recipient, resume after a crash and never report partial delivery as complete. Processing acknowledgement and optional wake have distinct outcomes. No automatic wake or terminal input.

Use bounded payloads, pages and fan-out work. Never load all history to fetch a page or rewrite a single growing conversation on each send. Verify concurrent send, pagination and decision races against a large board.

#### Production storage proposal

On 2026-12-30 Alex responded to the [cross-machine architecture](https://github.com/sneat-dev/wb/blob/dde21f59b542b85863139619c6c30e2b114b9326/spec/features/messageboard/README.md#req-hub-messaging) with the following approval and next task.

> Approved. Let's design the production DALgo storage layout for cross-machine messaging and review it with Astra and Opus before presenting to me for approval.

This approves the architecture. The [production DALgo storage proposal](production-storage-proposal.md) is awaiting a separate owner decision. The feature remains Draft.

#### Storage approval for the isolated pilot

On 2026-12-29 Alex answered the question “Do you approve the proposed DALgo storage layout for an isolated WB MessageBoard pilot?” with the following exact response.

> Approved

This covers the [pilot layout and limits](storage-proposal.md) in the [reviewed proposal](https://github.com/sneat-dev/wb/blob/d80a86cd35407833f93584d8792605c1e5d1d9ef/spec/features/messageboard/storage-proposal.md). The design allows up to 32 participants including the sender. Each isolated board has a 30-day window, up to 100,000 message slots and 2 GiB of reserved logical capacity. A slice can fill sooner. The pilot preserves capacity to finish existing decisions and acknowledge mail.

The feature remains Draft. This decision covers design only. Implementation, provisioning, changes to existing coordination records, migration, deletion and production use remain outside this approval. Inventory existing data on every affected installation before any proposed rewrite. Changes to the layout or pilot limits require renewed owner approval.

#### Coordination snapshot approval for new isolated pilot checkouts

On 2026-12-29 Alex answered the following exact question.

> The approved storage proposal separately gates changes to WB’s private coordination snapshot. May I add checkout and join IDs, roster revision, owner epoch and fence fields for newly created isolated pilot checkouts only? Existing inboxes and checkouts would stay untouched.

> Approve for new isolated pilot checkouts only

This authorizes a distinct pilot coordination snapshot for newly created isolated checkouts. Existing everyday coordination snapshots and mail keep their existing storage authority. The pilot member fence retains the registered PID and kernel-observed process generation so removing an exited peer does not rely on an unpruned registry entry. At roster capacity, an audited takeover can replace the proven-dead owner’s slot without removing the ownership history.

#### Default local access for newly created checkouts

On 2026-12-30 Alex answered the proposal to “enable MessageBoard for all newly created worktrees in your normal workspace, leaving existing worktrees and inboxes untouched” with the following exact response.

> Ok, enable

The initial rollout applied the isolated pilot posting window to default local boards. The permanent local policy below supersedes that window. Keep up to 32 participants per checkout, 100,000 live message slots and 2 GiB reserved logical capacity. Existing worktrees retain their legacy local inbox, including those that have yet to publish an ownership snapshot. Scope legacy operations to the checkout explicitly. Unscoped MessageBoard operations inspect only the registered session's MessageBoard worktrees. A shared board continues to require explicit selection and authorization. A resumed checkout preserves
its original authority. If interrupted creation leaves a checkout without a
durable creation marker, recovery preserves legacy authority instead of
inferring eligibility and migrating the checkout.

On 2026-12-30 Alex approved the optional creation-only `messageboard: true` field
in the existing `.wb/local/manifest.yaml` and an owner-only 32-byte
`.wb/messageboard/cursor.key` per workspace. The exact response was:

> Approved both. Go, implement, release, install and verify.

The key is generated once and authenticates opaque local activity and page
cursors. Neither it nor local messages go to Cockpit.

### REQ: permanent-local-retention

On 2026-12-30 Alex approved unlimited board lifetime, 90-day retention for
acknowledged messages and preservation of unread mail and unresolved decisions.

Apply this policy to default local MessageBoards in new and existing normal
workspaces. A message becomes eligible for automatic cleanup when **every**
recipient has separately read and acknowledged it and at least 90 days have
elapsed since the final recipient acknowledgement. A remaining reply pins its
thread root. An eligible reply can expire while its thread stays active.
Preserve unread and unacknowledged mail, and preserve unresolved decisions.
Decision operations remain on explicitly configured shared fixtures. Isolated
pilots keep the 30-day posting window and perform no automatic cleanup. Legacy
checkout inboxes keep their storage authority and retention behavior.

Start a due hourly pass during normal message operations, including reads, with
no background process. Process one bounded batch per operation and continue
from durable progress on the next operation. Expiry returns message, entry, prepaid consumption and
post capacity to the original author's allowance slice. For at least 90 days
after removal, keep the charged compact post key and reject matching stale
retransmission. Changed input still conflicts in that window. After cleanup
of the compact key, a submission with that key is a new request. Preserve
actor sequence high-water marks and usable activity cursors across cleanup.
Use the existing SQLite schema. See [local maintenance](storage-proposal.md#default-local-retention)
for downgrade constraints and storage details.

### REQ: cutover

Replace the entire `wb worktree message` command family. Keep worktree ownership, join, leave, rebind, audit and owner notices. The [existing contract](../shared-worktree-coordination/README.md) governs until cutover. At cutover update it and remove the old command registration and implementation with no callable compatibility alias. Retain the distinct [successor input](../agent-session-move/README.md#req-successor-messaging) path `wb session send`.

| Old invocation | Replacement |
| --- | --- |
| `wb worktree message send . --to-session S --idempotency-key K --message-file -` | `wb msg send --board local --about-worktree . --to-session S --idempotency-key K --message-file -` |
| `wb worktree message inbox .` | `wb msg inbox --board local --worktree .` |
| `wb worktree message ack . M` | `wb msg ack M --board local --worktree .` |
| Optional broadcast in the old feature description (after joining) | `wb msg send --board local --to-worktree . "Update"` |

The current CLI exposes only direct peer send. For a legacy key, look up its original private checkout and sender namespace first. Map the replacement local peer send to the original checkout identity, authenticated session, exact frozen recipient IDs, peer kind and unmodified message bytes. Return the original ID, digest and replay receipt only for an exact match. Reject other uses of that key within the namespace, including extra context, changed targets or content. Do not recalculate recipients on retries.

Preserve private local access, checkout identity checks, limits, original IDs, exact retry receipts, outstanding deliveries, ack cursors, out-of-order consumption and latest owner notices across restart and upgrade. User-message saturation cannot prevent ownership recovery. Require a verified recovery path before cutover. Establish a consistent cutoff under exclusive access. Fence every old writer across restart before copying any state or refuse the upgrade. A racing send or ack must either commit before the cutoff and survive exactly once, or fail explicitly without accepting the change. Verify parity before switching authority and keep old writers fenced thereafter. Refuse unsafe upgrades without modifying existing state. Do not silently upload, erase, reinterpret or mark legacy messages consumed.

Inventory the command factory, executable tests, capability catalog, flag matrix, generated command pages, quality fixtures, installed skills, agent prompts, dependent scripts and published examples. Update all maintained consumers and publish the mapping. Check literal and argument-array invocations and the live command tree. Only historical references, migration guidance and negative tests may mention the retired spelling.

Reconcile the proposed `wb message` work in [#981](https://github.com/sneat-dev/wb/pull/981), [#982](https://github.com/sneat-dev/wb/pull/982) and [#984](https://github.com/sneat-dev/wb/pull/984) against the actual target before shipping. Keep one public messaging surface. Any adopted relay must verify receipt identity and digest, distinguish transport handoff from consumption and never blindly retry an uncertain native wake. Sender labels are insufficient identity. The feature does not depend on these branches landing.

## Acceptance Criteria

### AC: hub-mail (verifies REQ:hub-messaging, REQ:identity, REQ:persistence)

Exercise a real Hub, two machines, a persistent authority and a second
isolated space. Verify through CLI JSON, authorized board reads, transport
counters and redacted diagnostics.

| Scenario | Required evidence |
| --- | --- |
| VM sends while laptop sleeps | Stop VM and replace Hub after commit. On reconnect the laptop lists one unread handoff. A reply is visible on the same thread to the authorized sender. Use a human recipient in a second run to verify Cockpit parity. Reading and acknowledging independently update both clients. |
| Reassignment before commit | For both a send and a private question, prepare, crash before commit and reassign the handle or change the roster. Retry through another replica. Reject as stale with zero deliveries, including when a handle moves away and back. |
| Lost response and concurrent retries | Kill the sender and service after commit. For deferred delivery pause group recovery. For atomic delivery interrupt the group response after commit. A direct message is already visible. Recover the key and input, reassign the handle and retry concurrently on two gateways. One ID and original audience survive. Changed input conflicts. Group delivery resumes once or is already complete for all participants. Expired keys cannot send after outcome cleanup or restore. |
| Expiry race | Serialize in both orders. Expiry first leaves no message. Commit first preserves the one message even after the key expires. Restore without replay state and verify that no old proof can be used. |
| Late fan-out | Pause an earlier group send before inbox visibility (before commit for atomic delivery). Announce a direct message. Resume the group send. The next hook announces the newly visible entry once. |
| Slow reauthorization | Delay independent steps so the whole exchange exceeds a hook budget. Later eligible hooks resume valid steps. A single over-budget step degrades status without delaying the agent or losing mail. |
| Outcome lookup | Query before commit, after commit with a lost response and past expiry. Return unknown, the original receipt and expired respectively. No extra delivery or mutation. Deny a different actor. |
| Gateway identity | Reject a direct call with a Hub grant and a request via an unrelated Hub. Replacing a replica preserves the receipt. Moving to a different Hub requires approved re-enrollment and the same authority for a retry. |
| Wrong machine, space or chat | A peer token alone, a forged actor, a reused PID and a second chat running first cannot send, read, count or suppress the intended reminder. Block a peer and revoke a binding during waits and retries. Verify no further authorized disclosure through that route. |
| Authorization races | Replay a captured grant and request proof, expire a subscription and partition a replica. Deny replay and stale disclosures. Close blocked streams within five seconds. Race board revocation against commit in both orders. Only a commit that won survives. |
| Mixed bindings | Sleep beyond grant expiry. Resume one binding with its paired signer, deny a revoked one, and leave a healthy sibling connected. Try replay on another replica and alter the body. Neither is accepted. |
| Idle signer | Stop runtime signing while the daemon stays awake. Only the daemon can acknowledge hint transport with its control grant. Reject use for mail or renewal. Past expiry expect no reset loop. The next eligible hook reauthorizes, snapshots and announces the one pending message once. |
| Reauthorization | Announce once, expire and renew the same binding with unchanged unread mail. No repeat. After loss of the runtime key deny retry until the owner pairs the same logical agent again. A new exact session cannot inherit it. |
| Hint control | Acknowledge through a different replica. Reject forged advances. Reset if the owner vanished. Ignore an acknowledgement for a prior subscription on the same connection. Clear a zero result while a newer delivery arrives. Only the newer signal survives. With no change the next hook makes no request. |
| Last hint | Drop the only hint, retransmission and reset while heartbeats flow. Detect generation mismatch within two further intervals and resubscribe with an available signer. Without one, recover at the next eligible hook. Inject timeouts, throttles and service errors. Status degrades, repeated hooks during backoff make zero remote calls, and an authorized summary resets the delay and clears the affected warning. |
| Dropped connection | Race arrival with initial snapshot, drop and duplicate hints, overflow a queue and expire a cursor. Recover all eligible mail, including an arrival during a hook. Repeated idle events do no network work. |
| Rollout and overload | Old clients keep local mail and repository sync. Unsupported shared sends fail without fallback. A hot space at capacity cannot starve another space or prevent pending delivery completion. Disable sends and verify recovery, replay and reads. |

### AC: agent-inbox-hooks (verifies REQ:agent-inbox-hooks)

Install twice per harness and confirm unrelated settings survive. Send
mail to one joined peer. Check for one count-only reminder, silence on a
repeat, another reminder after a new delivery and no changes to read or
acknowledgement state. Confirm other sessions and former joins see nothing.

### AC: delegation (verifies REQ:identity, REQ:enrollment, REQ:decisions)

Pair two agents. Reject redemption twice, pairing from another space, and an agent trying to answer as its owner through a signed-in shell. Deny an unbound local caller. Reject replaying a confirmation for another choice. Verify a fresh human confirmation works once. Admit both sessions to a task, repository and effort. For each scope, verify the sender reaches only the other admitted session and that revocation stops access.

### AC: audience-snapshot (verifies REQ:audience, REQ:identity)

Given a sender and two peers joined to A, one offline, plus another checkout B of the same branch, a broadcast reaches exactly the two peers. Lose the response, join a third peer, retry and observe the original ID and two recipients. While the membership authority is unreachable a new send fails, even with cached names. Reject removal on offline status alone. After verifying the session is dead, remove it and have its newly registered replacement join. The replacement cannot retrieve the old broadcast, remaining peers can read but cannot reply, and a fresh broadcast uses the new roster. A private message about A reaches only its addressee. A spoofed sender, incomplete roster and unauthorized scope cause zero deliveries. Refuse local questions and a direct peer message scoped to B when the peers share only A. Reject removal of a live peer. Verify an enrolled checkout can broadcast across machines only with its complete authorized roster.

### AC: private-history (verifies REQ:conversation, REQ:identity)

After one user leaves a channel, an active wait stops and a search, deep link or reused cursor reveals nothing. Rejoining grants no earlier history. A mention cannot invite an outsider. A second session cannot read another session’s mail. A verified logical successor can read its agent's answer.

### AC: answer-once (verifies REQ:decisions, REQ:cockpit)

Ask from WB, clarify and dismiss in Cockpit. One pending blocker remains. Another joined peer with session visibility cannot discover Q7 in any view, link, wait or count. Race two distinct answers and a cancellation across clients. Exactly one terminal entry survives, all views agree after reconnect and the waiter sees the outcome. Repeat with the answer from WB, an invalid choice, a lost response and a revoked decider. A losing client renders the terminal result, and a disconnected one shows uncertainty until reconciliation. No operational action fires.

### AC: recover (verifies REQ:persistence, REQ:conversation)

Run the common peer mail and activity wait checks offline locally and through each supported shared DALgo backend. Send concurrent messages with equal timestamps, retry identical and changed requests and interrupt fan-out. After restart verify no lost or duplicate logical deliveries. Read bounded pages over 100,000 messages, resume a disconnected wait and acknowledge a newer item first. The earlier unacknowledged item remains. With old unacknowledged mail present, verify a fresh general wait blocks until a new message arrives. Deliver a message after an empty inbox snapshot but before waiting with its activity cursor. Verify immediate wake and resumability after timeout. Interleave A and B mail. Resume an A-only inbox cursor without restating the filter. Only new A activity wakes it, an explicit B filter fails and the unfiltered inbox still contains all pending B mail. On shared boards a targeted wait must return an already answered decision immediately. Locally it must report unsupported. Test timeout, cancellation, expired cursor and driver refusal.

### AC: decommission (verifies REQ:cutover)

With both boards available, prove every replacement uses local data only and that a missing shared board never falls back. Upgrade a fixture with unread and acknowledged peer mail, a retry key, a full inbox and an ownership change. Prove parity after restart, replay, owner transfer and rebind. Retry the old key through the new command and verify the same ID and digest. Reject changed bytes or recipient. Race legacy send and ack at the cutoff, inject failure, recover the original state and verify every accepted operation after restart. Refuse a writer that cannot be fenced. Prove zero maintained callers and zero registered old verbs, exercise all replacement forms including stdin and JSON, and verify successor input still requires a recorded handoff.

### AC: local-retention (verifies REQ:permanent-local-retention)

Open an existing default board past its former posting window and send. Age
acknowledgements from two broadcast recipients around the 90-day boundary.
Verify read-only, acknowledged but unread, and active thread roots remain.
Verify eligible mail and replies disappear, original author capacity returns,
and an activity cursor can continue to newer messages. Retry with original and
changed inputs through the additional 90-day key window, then confirm the
remaining receipt charge is released. Interrupt the sweep mid-transaction,
restart and rerun it. Test that an isolated pilot still refuses new posts past
its deadline and retains completed messages.

## Open Questions

- Does SQLite through DALgo meet the required crash recovery, transaction and ordered query guarantees at the measured workload?
- What retention, erasure and capacity policy should apply to production shared boards and backups? See the [proposal for review](production-storage-proposal.md#limits-retention-and-recovery-for-approval).
