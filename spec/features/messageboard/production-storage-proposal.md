# Cross-machine MessageBoard · production DALgo storage proposal

**Decision pending.** This is an option for owner review under the
[approved Hub architecture](README.md#req-hub-messaging). Publishing it
does not select a layout, authorize implementation, create indexes, enable
a route or authorize data changes. All examples are invented.

## What happens to a handoff

A build agent on a VM sends "Build 428 is ready" to Mira. The VM loses
the response. Mira's laptop is asleep. On retry the VM gets the same
message ID. Mira has one unread item when she reconnects. Reading it in
Cockpit clears the reminder in WB. Acknowledging it clears the inbox item.
Neither action answers a question.

**Recommendation.** Keep one copy of the text in the space and one small,
ordered entry per participant. Commit the receipt and every entry together,
including for groups of up to **32 people or sessions counting the author**.
A busy participant can slow a group. Reject excess load or an oversized
group before acceptance. Never truncate a roster. Keep the 32 limit even
on a board with 100,000 actors. This is coordination among collaborators,
not a public subscription feed.

| Choice | Consequence over the life of a board |
| --- | --- |
| Atomic delivery to bounded groups (proposed) | One durable boundary for visibility, receipts, capacity and ordering. No worker, partial delivery, queue recovery or second mail authority. Contention grows with audience overlap. |
| Durable per-recipient background delivery | Better isolation and larger groups. Requires outstanding work, claim recovery, fair scheduling, capacity reservations, late visibility and per-recipient failures forever. Revisit with separate approval if measured contention or real group sizes justify it. |
| Expand on inbox read | Cheap send. Rebuilding historical grants, unread counts and resumable delivery order on every read gets more expensive as history grows. |
| Copy bodies per recipient | Saves a lookup on opening mail. Multiplies storage, deletion and correction risk for the same text. |

Keep WB Hub replaceable. Only the space service behind authenticated
sneat-go endpoints reads or writes these records, through DALgo. Cockpit
uses the same operations. No DB access for clients or Hub, message replica
on a machine, notification mailbox, second contact list or migration from
[the isolated pilot](storage-proposal.md). Local stays offline by default.

## Placement and ownership

One immutable board per space in its existing workbench extension. The
authority's deployment identity and board ID survive gateway changes.
Use this **path prefix only**, with no new root or mutable board document.

```text
P = spaces/{spaceID}/ext/workbench/workbenchMailBoards/{boardID}
P = spaces/sp7/ext/workbench/workbenchMailBoards/b42
```

All nine kinds below are relative to P. For example, Mira's pointer is
`spaces/sp7/ext/workbench/workbenchMailBoards/b42/workbenchMailActors/h5/workbenchMailEntries/q7`.
The distinct collection names isolate production indexes and policies from
pilot data. IDs shown short stand for bounded opaque IDs, without paths or
user text. Use scattered non-recycled IDs and unambiguous length-framed
tuples. Reject collisions and overlong components before writing.

| Record path and key under P | Example key and fields | Why separate or embedded |
| --- | --- | --- |
| `workbenchMailActors/{actorID}` | `h5 → {kind:human, owner:u4, slotSlice:07, spaceGrant:m8, grant:g4, accessRev:7, joins:3, seq:14, directUnread:2, newest:14, open:1, blocking:1}` · `a7 → {kind:agent, owner:u4, spaceGrant:m8, slotSlice:03, grant:g9, accessRev:1, joins:0, seq:22, directUnread:0, newest:null, open:0, blocking:0}` · `s3 → {kind:session, owner:u4, spaceGrant:m8, accessRev:2, joins:1, seq:18, directUnread:0, newest:null, open:0, blocking:0, parent:a7, parentGrant:g9, slotSlice:18, grant:g6, machine:vm2, hub:east, chat:c8, issued:2030-01-01, keyRef:k5, rights:send, state:active}` | One mailbox per identity. Pin the immutable owner on every actor for indexed administration even if the parent is disabled. Each exact session is also a separately revocable binding. Embed bounded counters and grant references, never a growing session list, credential or signing key. |
| `workbenchMailHandles/{handleID}` | `mira → {actor:h5, revision:12, state:assigned}` | Unique canonical lowercase ASCII name (1–48 letters, digits or internal hyphens). Reserve in the actor transaction. Retain revision on release and increment on every change including reassignment back. |
| `workbenchMailProofs/{proofID}` | `c8 → {kind:bind, owner:u4, session:s3, target:a7, machine:vm2, intent:d8, expires:10:05Z, state:approved}` · `n9 → {kind:nonce, subject:s3, epoch:e8, expires:10:03Z, state:spent}` · `d6 → {kind:humanRead, actor:h5, grant:g4, client:k7, hub:east, machine:l2, state:redeemed, expires:10:15Z}` | Short-lived single-use challenges, human confirmations and spent request nonces share expiry machinery. A redeemed read challenge also anchors one bounded human read session. Disjoint purpose domains. Key by random challenge ID or fixed digest of the canonical replay domain, signer, epoch and nonce across all replicas. No bearer material or text. |
| `workbenchMailScopes/{scopeID}` | `w4 → {kind:checkout, ref:co71, owner:s3, revision:19, joined:8, sourceRevision:42, highestFence:27, permit:p6, fenceResult:issued, state:active}` | Unique typed stable checkout incarnation, task, repo, effort or channel ID. One bounded current permit and revision. No roster array. |
| `workbenchMailScopes/{scopeID}/workbenchMailMembers/{actorID}` | `w4/s3 → {actor:s3, grant:g6, role:sender, state:joined, join:j6, unread:2, newest:13}` | Independent request, grant, join, departure and unread state per participant. A new join replaces its generation and starts at zero. |
| `workbenchMailMessages/{messageID}` | `q7 → {thread:q7, kind:ask, author:a7, session:s3, machine:vm2, at:10:12Z, body:"Keep the alias?", audience:[a7@g9,h5@g4], task:t9, assignee:h5, assigneeGrant:g4, choices:[Keep,Remove], recommended:Keep, blocking:true, state:pending, slice:07, mentions:[h5], corrects:q1}` · `m9 → {thread:q7, kind:answer, author:h5, at:10:15Z, body:"Remove"}` | Root ID is thread ID. Embed the immutable bounded audience and join generations once. One document per reply. Embed question state and terminal ID, never a list of receipts or replies. Keep bounded lifecycle metadata on the root. |
| `workbenchMailActors/{actorID}/workbenchMailEntries/{messageID}` | `h5/q7 → {grant:g4, seq:14, thread:q7, direction:in, unread:true, pendingAck:true, reason:assigned, session:s3, task:t9, checkout:co71, repo:r2, effort:e2, bucket:direct}` | One content-free pointer per reader and an outgoing history pointer. Group bucket identifies scope and exact join. Flags, read and acknowledgement times belong to this participant alone. |
| `workbenchMailRequests/{requestID}` | `r7 → {actor:a7, grant:g9, op:ask, epoch:e8, target:h5@g4, revision:12, expires:2030-01-08T10:12Z, state:committed, inputDigest:d7, result:q7}` | Fixed digest of board, actor and exact retry key. One expiring preparation becomes the immutable outcome. Holds original request facts independently of current names. No second message body. |
| `workbenchMailBudgets/{sliceID}` | `07 → {chargedKiB:4812, messages:104, reservedEnds:2, liveActors:928, identitySlots:2401, memberSlots:8120, handleSlots:412, scopeSlots:315, policy:standard}` | 64 fixed equal shares (00–63) of the board's capacity. One chosen by a service-generated scattered root ID per thread. No global write per send. |

Use Spaceus membership and existing owner, contact and machine evidence.
Check board administration against the existing space manager role in
Spaceus. Keep route and send gates in authenticated service deployment
configuration per board and operation, fail closed on disagreement,
and require an admission drain before declaring a gate closed. Neither
administration nor admission confers mailbox access. Keep issuer epochs,
key material and disaster recovery fences with the existing trusted
authority and key management infrastructure. No additional DALgo paths
are implicit here. If continuity requires a new persistent record, stop
for separate design and approval.

## Transactions and failure boundaries

Require serializable DALgo transactions across all involved paths, ordered
range reads with conflict detection, create-if-absent, durable commits and
consistent snapshots. Read before writing. Retry the whole transaction
with the same intent under bounded contention. No external effects inside
retry callbacks. The current [Hub store](../../../api/githubapp/dalgostore/dalgostore.go)
alone is insufficient. Qualify the actual DALgo Firestore adapter with
[transaction contention](https://firebase.google.com/docs/firestore/transaction-data-contention)
and crash tests. No driver is presumed qualified.

### Admission, revocation and retry

1. Follow [identity and routing](README.md#identity-and-routing) on every
   request. Check independent Hub and machine admission or the Cockpit
   route, then consume a fresh verified proof by atomic create **before**
   executing, even for signed reads, renewal and transport ACK. A crash
   here burns the nonce only. Use a new proof for the same operation.
   Proposed maximum proof age 2 minutes, clock tolerance 30 seconds,
   challenges 5 minutes, runtime and control grants at most 15 minutes.
   These limits never weaken the five-second machine disconnect bound.
   Retain spent markers through the last possible accepted use plus clock
   tolerance. Reject clock uncertainty. Recheck validity at execution.
2. In the board transaction recheck the caller, binding, parent,
   delegation, board and current owner membership generation. Effective
   actor grant pins all its identity dependencies. Removal, re-entry,
   handoff or lost entitlement must not revive an old grant. Require a
   fresh non-repeating generation from the owning authority and a read
   fence in the same serialization boundary for access-changing writes.
   Read the authoritative Spaceus membership itself in that boundary,
   independent of the human's mailbox counters. The stored spaceGrant
   pins the observed generation. Unlike the pilot, checking a dependent
   agent need not read its owner's hot mailbox. A session still checks
   its parent agent. If the required source cannot provide this,
   disable that operation. Recheck before
   releasing results, closing streams on loss. Machine block fences new
   admissions. Only board revocation can fence an already admitted commit.
   Losing one device binding alone leaves the logical mailbox intact.
   A durable actor generation survives credential renewal and pairing a
   fresh session to the same still-authorized logical agent. That session
   can reconcile the agent's original key with fresh proof. A revoked
   actor generation or an exact session key never transfers to it.
3. For send, ask, post and reply, prepare a random service-issued opaque
   key before content submission. Return it and its deadline to the
   authorized caller. Create the prepared request with operation,
   selector, resolved target and grants, opaque roster and handle
   revisions, thread, context, routing options and issuer epoch. As in
   the CLI journey, body, choices, recommendation and blocking flag
   arrive at submission. Include optional mention IDs (unique, restricted
   to the frozen audience) and a single opaque correction reference in
   the 8 KiB metadata allowance, confirmation and input digest. Check
   both conversations before exposing a link. Neither field widens access. Bind them in the first successful commit's
   input digest and any required prior confirmation. Bind changes
   away and back through monotone revisions and grant generations.
   Human CLI actions need independent Cockpit confirmation of the
   final intent in a single-use proof consumed with the mutation.
   Require a separate approved human read session. Redeem an approved
   humanRead challenge once within five minutes (one read, one update).
   Record the approved client key reference, binding and nonrenewable
   session expiry up to 15 minutes after redemption on that proof row.
   Retain it through session expiry plus skew. Each human CLI read needs
   a fresh signed nonce, live human authorization and a read of this
   exact redeemed row in A. Revocation reads and updates it once. Never
   treat it as a grant for a write or an agent.
4. For other mutations allow a caller key with a canonical time epoch and
   unique random component or issue one before dispatch. Accept new
   caller keys with the current UTC day as issue interval. Honor
   the same epoch for retry, including first commit, until expiry.
   Retain and reconcile outcomes for **7 days** from issue, using start
   of interval for caller keys. Never assign a new epoch to old input.
   The same key cannot name two operations. Verify canonical form,
   board, actor, grant, issuer where applicable and absolute expiry.
   Prepared operations always require the original preparation row.
   Reject unknown prepared keys for mutation. Retain verification
   epochs through all valid keys, permanently reject retired epochs.
5. Check receipt before resolving mutable targets. Compare canonical
   digest of operation, selector, exact bytes, context, choices, flags
   and immutable prepared facts. On an authorized identical replay
   return the original minimal receipt without another confirmation,
   post or roster expansion. Changed input conflicts. Revalidate access
   before exposing any thread details. Outcome lookup returns committed,
   unknown (possibly racing commit), or expired without changing mail.
   After expiry never infer failure or silently retry. Serialize deadline
   and revocation with commit using authoritative time. Require proof
   of a commit-time guard or equivalent serialized expiry barrier, even
   during pauses and restore. For example, require a server-enforced
   maximum transaction lifetime. Admit only if trusted time at the
   transaction snapshot plus worst uncertainty and remaining lifetime
   is strictly before expiry. Reapply on every attempt. Refuse near the
   deadline if safety cannot be established. No client timer suffices.
   At expiry a bounded worker conditionally changes a still-prepared row
   to expired (one read and one write), conflicting with any commit.
   Keep the row for another day before cleanup. Outcome remains read-only.
   Once safe time proves no transaction can still commit, report expired
   even for a missing row using the authenticated deadline in the key.
   Without that proof return unavailable. Qualify the actual driver or
   keep the route off. Never rely on a sweep running promptly.
6. On first commit verify the complete pinned target against current
   state and fail stale on any mismatch. Atomically update the request
   with digest and result, consume applicable approvals, charge capacity,
   create the message and all entries, advance each participant's
   sequence and adjust counters. A new receipt for an unprepared
   operation is created in the mutation transaction. Commit before
   returning accepted. An uncertain dispatch stays unknown until
   reconciled. A committed send is already delivered to **every**
   participant even if the gateway and sender disappear.

### Which inbox opens

One command acts as **one** authorized actor. For a paired agent, the
proposed default is its logical mailbox for direct work. Use an explicit
`--mailbox session` for its own exact session, including checkout and
other session-only groups. Require an explicit selection on ambiguity.
A checkout context on a private ask does not select a different mailbox.
The human route has its own approved mailbox. Show the effective actor in
WB and Cockpit. Selection cannot confer rights. Never fall back or search
another actor to find an ID. Bind preparation, receipt and every mutation
to this same selection. A session must act as itself for its joins.
Reject direct self-mail and self-assigned questions by resolved actor ID
at preparation and at first commit. This includes aliases. Never create
two directions under one entry key. A group or ordinary reply needs at
least one other eligible participant. The terminal survivor exception
creates only outgoing history.

“Unfiltered” covers the selected actor only. Give a chat authorized for
both mailboxes separate subscriptions, grants, high-water marks and
reminder suppression. Include the safe selector in the session reminder.
For example, interleave logical sequence 52 and session sequence 3.
Draining one leaves the other pending. On approved replacement, resume
52 only under the original logical grant. The old 3 is inaccessible.
Budget two bindings out of eight, two independent renewals and two
summaries (2–130 core reads plus two authorization and proof costs)
when both are opted in. Never compare their sequences.

### Groups, questions and counters

- Serialize scope changes through the scope revision. Membership
  mutations also advance the actor's access revision. Query at most 33
  joined rows, validate every effective grant and join, include offline
  peers and require the complete eligible set including author to fit.
  Enforce 32 active joins per actor using its grant-specific joins
  counter updated once per transition in the same actor write. Reset on
  grant rotation. Retain the old join evidence on frozen roots and entries.
  Maintain a second joined count on the scope in its existing write.
  Reject a 33rd join. Race two joins at 31 and admit one. A stale joined
  row occupies a slot until reconciled, never authorizes or silently drops
  a recipient. After revocation or on encountering stale membership,
  reconcile at most 32 joined records per affected scope using the roster
  index. A manager can resume by re-reading that scope. For a revoked
  actor use the member index on its old grant to find up to 32 affected
  scopes. Remove only verified invalid joins through normal authorized
  removal (same costs plus discovery reads). Require the live checkout
  procedure where applicable. Keep incomplete scopes closed to sending
  until reconciled. Never decrement a replacement's join count.
  For checkout traffic additionally require the entire
  [live coordinator and permit procedure](storage-proposal.md#live-shared-checkout-procedure)
  including durable local fencing, cancellation, exact consent and
  invalidation before roster changes. No enrollment on unsupported
  machines. This proposal grants no local snapshot changes.
  For production, keep a separate **bounded fence result on the scope**.
  In the permit transaction replace the outstanding permit with durable
  consumption or cancellation evidence (checkout incarnation, coordinator
  epoch, fence number, exact permit ID, revision and disposition). Never
  expire or overwrite unresolved evidence, even on scope suspension,
  permit expiry, takeover or receipt cleanup. Cancel an expired permit
  conditionally by exact identity, recording cancellation even before
  a delayed issue. Serialize against consumption. Persist local resolution
  before the verified coordinator confirms reconciliation. Allow a new
  permit or roster change only after reconciliation. Retry confirmation
  idempotently and retain the high fence permanently. A verified takeover
  must reconcile the previous fence first. Return disposition only, never
  mail or authority to retry expired sends. Missing evidence fails closed.
- Require the author's own existing visible root entry to reply.
  Recheck every original recipient. A lost grant or departed member
  freezes a broadcast permanently. A channel reply can reach only
  still-authorized original joins. Record the exact subset on that
  reply as a bounded immutable mask over the root. Nobody inherits
  history by joining later. A context reference adds no permission.
  Check it separately before displaying links.
- Each entry uses the next sequence from its actor. Never reuse a
  position. Outgoing history has both flags false. Incoming mail starts
  unread and pending acknowledgement. In the same transaction update
  direct unread count and highest unread sequence on the actor, or the
  equivalent pair on the matching membership. Reading clears unread.
  Acknowledging clears both. If clearing the highest, seek the previous
  unread position in the same bucket with one descending limited query
  below it. Repeats never decrement twice. Reset counters on grant
  change. Exclude suspended scopes, expired grants and prior joins
  before summing. No scan of historical entries for a badge.
- One private question reserves one terminal message and two entries.
  Limit to 128 open questions per assignee generation. Update open and
  blocking counters in the assignee write. Answer by assignee or cancel
  by requester changes pending once, appends the terminal message and
  uses the reservation in the same transaction. The loser sees the
  authorized result. Read, clarification and ack leave it pending.
  Apply the [pilot terminal exception](storage-proposal.md#transactions-and-access)
  if one grant is lost. Only the survivor can finish in their original
  role. Write only their history entry and never touch a replacement
  grant's counters or send a hint to the lost grant. Preserve inaccessible
  evidence when both grants are gone.

## Queries, indexes and reminders

These are the proposed logical indexes. Each is scoped by the full parent
path or explicit board and space equality for collection-group queries.
Validate the full parent on results. Use exact key reads otherwise.
Default to single-field exemptions for payloads, arrays, digests, raw
timestamps, counters and unused fields. Include only listed composites,
document keys and required driver fields. Use scattered keys and shard
maintenance time indexes before timestamp order to limit concentration.
See [Firestore indexing guidance](https://firebase.google.com/docs/firestore/best-practices)
and [sharded timestamps](https://firebase.google.com/docs/firestore/solutions/shard-timestamp).

| Family | Equality prefix then ordered range, with document ID as tie-breaker |
| --- | --- |
| Actors, scopes | Owner + kind + state then ID for binding administration. Scope kind + state then ID for authorized management. Resolve stable names by key. |
| Members | Within scope, state then ID. Across scopes, space + board + actor + grant + state then scope ID. Store those bounded identity fields on the member. |
| Entries under actor | Grant then sequence. Also grant plus each supported filter then sequence. Inbox uses pendingAck with optional unread and optional checkout, each combination separately. History uses one of thread, initiating session, checkout, task, repo or effort. Bucket + unread under grant then descending sequence for repairs. Use ascending for activity and descending for pages where needed. |
| Messages | Assignee + assigneeGrant + pending, optionally blocking, then created time and ID. Thread then ID for maintenance. Root lifecycle state + shard then review time. |
| Proofs and requests | Expiry shard (00–63) then cleanup time, only on expirable rows. No queries by raw proof or key. |
| Handles and budgets | Key only. |

Use [the bounded cursor rules](storage-proposal.md#reading-without-gaps).
Take a consistent first page and actor high-water mark H. Bind protected
opaque keysets to board, actor, grant, access revision, consulted scope
generations, stream family, filters, H and last examined position.
Reauthorize every page. Expire cursors after 24 hours or on access
change, reset explicitly on invalidation. Activity starts strictly after
H and advances only over examined positions. Use at most 20 candidates
per call, including filtered pages. Check entry, current entitlement,
root and thread before disclosure. Literal search examines only authorized
bodies. No body index. Stale pointers may cost additional pages, never
a hidden unbounded scan or a visible count of excluded rows.

Share a reliable commit listener per active mailbox and its access
dependencies. Subscribe before taking the snapshot, buffer changes
during it and reconcile from durable state. Include membership, scope
suspension, access and decision changes even without a new sequence.
On interruption, missing coverage or overflow force reset and authorized
resnapshot. A backend without gap detection cannot enable this path.
Use the [Hub subscription contract](README.md#notifications-and-operations)
for opaque hints, per-binding generations, retransmission, suppression
and transport ACKs. No durable stream offsets or new notification queue.
No body, names or counts in hints. Next eligible hook validates a summary.
Heartbeat traffic never queries the mailbox. Measure listener costs
separately. No periodic inbox scans.

## Cost model

Logical documents on a successful first attempt. Count an absent key
lookup as one read. Count returned query rows, excluding driver minimums,
index work, listeners, retries, replication and backup. These are design
estimates, **not billing or throughput measurements**.

For **each** row below add the following where applicable.

- A reads for live caller checks including recheck before release.
  Count distinct additional identity, parent, membership and delegation
  lookups per phase. Add T for target owner, parent, context and scope
  authorization beyond the named reads. Cache only inside a snapshot.
  Hub admission is a separate live call. Signed traffic adds one spent
  proof create (plus a read if create-if-absent needs one) even for a
  failed operation after admission. Each spent proof later costs one
  cleanup read and delete. Each additional signed request pays again.
- Human confirmation adds one read and one update on consumption.
  Challenge issue costs one create, approval one read and update.
  A separate checkout permit issue or cancellation reads and updates the
  scope once. Consume in the send transaction with one extra scope write.
  Recovery reads one scope. Confirmation reads and updates it once.
  Control operations keyed by exact fence retain the result there.
- N counts all participants. J counts current memberships (0–32).
  K counts examined candidates (0–20). R counts distinct extra roots
  needed (0–K). Reads and writes include the request row for mutations
  unless explicitly called out. Body sizes are separate from counts.

| User operation | Reads beyond A and T | Writes beyond spent proofs |
| --- | --- | --- |
| Register named actor | Request, actor, handle and budget (4) | 4 |
| Pair or explicitly revoke an exact session | Request, session, parent and budget (4), applicable challenge above | Request, session and budget (3), plus challenge if used |
| Replace live session in its slot | As pairing plus previous session (5) | As pairing plus previous session (4), counting a budget verification update |
| List bindings or channels | Up to 20 authorized candidates, plus matching scopes for membership list | 0 |
| Provision scope | Request, scope, budget (3) | 3 |
| Join, leave or remove | Request, scope, member and actor (4), plus budget on new member key | Same rows. Include approval separately. |
| Change handle | Request, actor and old and new handles (4), plus budget on new key | Same rows |
| Prepare direct by handle / prepare group | Handle and target (2) / scope + N members + N actors | 1 preparation |
| Send or ask by handle | Request, handle, two actors, budget (5) | Body, request, budget, two actors, two entries (7) |
| Group send or channel post | Request, budget, scope, N members and N actors (3 + 2N) | Body, request, budget, N actors, N entries, N−1 recipient member counters (2 + 3N) |
| Prepare reply / commit reply | Corresponding direct or group lookup without handle, plus root and author entry. Check up to 32 original grants even for a reduced channel audience. | As corresponding prepare / send plus one root update on commit for thread activity |
| Answer or cancel | Request, budget, root, caller entry and both actors (6) | Up to 8 including root transition |
| Outcome or identical committed retry | 1 request plus any required visibility checks | 0 |
| Read or ack | Request, entry, actor, root for seal check, up to 2 for member and scope, at most 1 predecessor | Request, changed entry and up to 1 counter record (1–3 for a fresh key) |
| Inbox, history, thread or search | Actor + K entries + up to K messages + R roots, plus scope and member checks for distinct groups | 0 |
| Pending or blockers / counts | Up to 20 question roots / 1 actor for both counters | 0 |
| Summary or reconnect snapshot | 1 actor + J members + up to J scopes (1–65) | 0 |
| Wait | Initial actor or decision lookup, bounded page on change or catch-up, final authorized timeout check | 0 |
| Renew one still-active binding with live signer | One challenge redemption read beyond authorization | Challenge issue and consumption (2). One nonce per signed renewal including its bound control grant. Count signed challenge requests separately. |
| Idle hook / delivered hint / cumulative transport ACK | 0 / live authorization / live authorization only | 0 mailbox writes. Signed ACK still consumes a nonce. |

Example accounting assumption for a signed agent with no groups: A=6
(three caller checks twice), T=1 per direct target validation. A prepare
and send together then cost **21 reads, 10 writes** including two proofs,
before proof cleanup. With J=0 a signed summary costs 7 reads and 1
write. If the driver reads before nonce creation add one read per proof.
These examples assume no approval, permit or optional context and charge
actor reads again where named. Measure actual A and T per route before
enablement.

- A 32-participant post costs 67 core reads and 98 writes at commit,
  plus 65 reads and one write at preparation. For 32 distinct sessions
  with separate agents and owners, budget up to 64 additional target
  reads per phase for those parents and Spaceus memberships. That gives
  129 reads to prepare and 131 to commit before caller, context, manager,
  permit and proof overhead. A full inbox page costs
  at most 61 core reads before access checks. A direct-only summary
  costs the same with 10 or 10 million historical entries.
- At 90 direct sends and 10 posts to seven peers per day there are
  100 bodies, 260 pointers, 100 requests and **890** core commit writes
  (630 + 260). Add 100 preparation writes and 200 proof creates for
  two signed calls each. At 1,000 times that traffic across 100,000
  actors expect 1,190,000 writes per day before reads, acknowledgements,
  cleanup, listener costs or contention. At 1.5 KiB per body document,
  0.5 KiB per pointer and request, 90 days of messages and pointers
  plus seven days of requests cost about **24.4 GiB** at that scale
  (about 25 MiB at the smaller scale). Excludes indexes, security
  records, inactive threads and replicas. A million extra signed calls
  per day add a million nonce creates and eventual deletes.
- **Consumption and deletion.** At the large mix, 160,000 incoming
  deliveries per day acknowledged once without a separate read add
  640,000 writes including signed nonces and about 0.53 GiB of seven-day
  ack receipts at 0.5 KiB each. With continuous turnover at equilibrium,
  add 360,000 content and pointer deletes, 260,000 request deletes
  and 360,000 spent nonce deletes per day. That totals 2.81 million
  writes including deletes per day (2,810 at the smaller scale) before
  cleanup bookkeeping, renewals, optional actions or retries. Count
  progress and refunds per batch as described below.
- **Index sensitivity.** Budget up to 24 entry index rows per pointer
  (one grant, four inbox, six history and one bucket shape in up to two
  directions). At an illustrative 400 bytes per index row, 23.4 million
  pointers over 90 days could add about 209 GiB outside the mail quota.
  Sparse fields and direction choices matter. This is a stress example,
  not a driver estimate or byte ceiling. Measure actual encoded paths,
  all other indexes, single-field exemptions and billed storage before
  committing to a deployment. Require an explicit infrastructure budget.
- **Charged versus encoded.** Assuming maximum mutable growth still
  fits 2 KiB per body and 1 KiB per pointer after rounding, the large
  mix charges (200,000 + 260,000) KiB/day, **39.5 GiB** for 90 days.
  With immediate acknowledgements, no holds or reservations and timely
  cleanup that fits 64 GiB. Growing only the 10% group portion to
  32 participants charges 60.1 GiB. If **all 100,000 sends each day**
  are 32-participant posts the
  charge becomes 3.4 million KiB/day, **291.8 GiB** over 90 days.
  The default fills in at most 19.8 days, sooner on skew. Sustaining
  that mix requires an explicitly approved larger quota or lower
  admission rate. Even with ample bytes, slots cap sustained volume.
- **Idle subscriptions.** 1,000 streams × 8 active bindings renewed
  once per 15 minutes means 768,000 signed renewals/day, as many nonce
  creates and later deletes, plus 768,000 × A authorization reads.
  Require a fresh challenge each time. Add 768,000 challenge reads and
  1,536,000 writes (issue and consume), then cleanup. With a separate
  signed challenge request add another 768,000 nonces and corresponding
  authorization. That is 3,072,000 writes/day before cleanup for both
  signed steps. At five minutes triple these amounts. Earlier renewal,
  reconnects and signed control traffic cost extra. Heartbeats alone
  never renew. Stop on signer absence at expiry. Measure this overhead
  before choosing the deployed envelope.

## Limits, retention and recovery for approval

- **Capacity.** Propose 64 GiB logical mail and 16 million message
  slots per board divided equally across the slices. Include outstanding
  terminal reservations. Charge bounded encoded bytes rounded up to KiB
  for each message and pointer including maximum mutable growth. Preserve
  space for one maximum answer, both pointers and root transition on ask.
  Every new append rechecks the thread's slice. Warn at 70% and 85%.
  A full slice may reject new mail early. Never take reserved capacity.
  Do not charge again for replay. Keep independent operational capacity
  for receipts, proof cleanup, reads, decisions, revocation and recovery.
  Bound actor, membership and security storage through admission quotas
  and monitor actual bytes, expiry backlog and index growth. If overhead
  cannot be bounded with headroom, close new enrollment and sends first.
  Never evict unacknowledged mail to make room.
  Cap live actors at 100,000 per board by partitioning enrollment
  slots across the existing 64 budget slices (32 with 1,563 and 32
  with 1,562). Live means issued and not explicitly revoked, including
  offline sessions. Record slotSlice at creation, increment liveActors
  there and decrement exactly once on explicit revocation in the actor
  transaction. Release immediately regardless of retained history. Grant
  expiry alone neither revokes nor frees a slot. At 1,000 new sessions
  per day without releases even an empty board fills within 100 days.
  Show issue date, machine and binding ID in the owner's paginated list.
  Flag a binding for review after 30 days since issue. Only an explicit
  owner decision or authorized removal declares abandonment. Never infer
  inactivity from missing renewal writes. An owner or
  authorized administrator can revoke a child even after its parent is
  disabled. Never silently remove an offline participant.
  At saturation allow owner-confirmed replacement of a lost binding to
  the same logical agent. Revoke the old session and pair a fresh ID
  atomically using the same slice and slot. The count stays constant.
  No inheritance of exact-session mail, joins or keys. Checkout changes
  still need the coordinator. Keep completion and recovery capacity
  separate from new signups, including room for replacement metadata,
  challenges and retired records. Reserve that room before admitting
  ordinary work. For a concrete planning limit, propose 10 million
  lifetime actor keys and 100 million lifetime membership keys including
  compacted rows. Charge one identity or member slot on first creation in
  the corresponding actor slice, never on a rejoin using the same key.
  Also cap lifetime distinct handle and scope keys at 1,000,000 each,
  including retired names and scopes. Increment handleSlots on the
  actor slice and scopeSlots on a stable scope slice on first creation,
  in the same transaction. The handle and actor charges share one
  budget write at registration. Reassignment never refunds or recharges
  that existing name. At 100 new keys of each kind per day each lasts
  at most 10,000 days. Reject new keys before exceeding any slice limit.
  Preserve existing lookups, revocations and recovery. No expiry sweep
  for permanent control keys. Bound transient request and proof rows by
  rate, maximum validity and monitored cleanup backlog. Halt discretionary
  admissions if safe completion reserves would be consumed.
  Split totals evenly over 64 slices. Reserve the final 10% of identity
  keys per slice for replacements. At 1,000 new sessions and 8,000 new
  joins daily from empty, normal identity admission lasts at most 9,000
  days and membership admission at most 12,500 days. Skew, retained
  bytes and other actors shorten both. Alert at 70% and 85%. Increase
  only with approval before exhaustion. A fully exhausted reserve
  blocks further replacements and requires owner intervention. It
  cannot block revocation. Refuse enrollment if no quota is available.
  On sustained pressure offer the owner an explicit quota increase or
  reviewed retirement. Revoke first, drain obligations and wait through
  all retention and recovery windows. Compact eligible identities,
  handles, scopes and memberships in place to minimum non-reusable ID,
  retired generation, state and revision evidence. One read and update
  per compacted row plus dependency verification. No compaction while
  referenced evidence is needed. This too needs inventory and approval.
  With no eligible data or approved increase a board may remain closed
  to new work indefinitely. Existing reads and completion stay available.
- **Size and load.** Cap UTF-8 body at 64 KiB, options and context at
  8 KiB combined, audience at 16 KiB, encoded message at 128 KiB,
  pointer at 2 KiB and other records at 16 KiB each. Validate full
  transaction and index budgets against
  [Firestore limits](https://firebase.google.com/docs/firestore/quotas)
  including 1 MiB per document and 10 MiB per request. Initial test
  envelope per space: 100,000 actors, 32 active joins each, 100,000
  sends/day, bursts of 25 disjoint sends/s, 1,000 concurrent streams,
  8 bindings per stream, one stream per machine and Hub. Test 25 sends/s
  to one hot actor separately. One mailbox serializes by design. Limit
  attempts to three per dispatch, bound queues and return overload with
  retry guidance. Do not promise the disjoint rate for a shared inbox.
  Tune and publish safe rates before enabling traffic.
- **Retention.** No board end date. Keep the whole thread until at least
  90 days after the **latest** of last append, final acknowledgement
  and final proven permanent grant loss substituting for acknowledgement.
  Require each incoming entry to have both flags clear or durable proof
  of irreversible loss for that grant or join. If its time is unknown
  use first durable observation on the root, never guess an earlier time.
  Require all decisions terminal, no hold and all committed content
  replay windows closed (at most seven days from issue, already covered
  by 90 days since last append). An uncommitted reply preparation never
  pins a thread. Sealing invalidates it through the required root check.
  This matches the local acknowledgement clock
  but keeps the whole shared thread and accounts for permanent departure.
  A read alone never qualifies. An unresolved, inaccessible or held thread
  can occupy capacity indefinitely. Account for retained identities,
  generations, inactive joins and handles separately. Never silently
  recycle them. An erasure request requires a separately reviewed plan
  covering all references, receipts, backups and recovery.
- **Cleanup proposal only.** Sweep due roots by shard in bounded pages.
  Capture a root activity revision. Verify eligibility over thread messages
  and their frozen entries in batches of at most 20 documents, persisting
  progress and latest qualifying time on the root. A missing ack without
  permanent loss stops the pass. Restart later. An ack racing that pass
  therefore defers sealing by at least 90 days from the ack. Only
  monotone evidence counts. Temporary suspension is insufficient. Every
  append or hold change increments the revision and invalidates progress.
  Recheck revision, terminal state, age and hold atomically before sealing
  the root. Sealing rejects further appends and hides it on all paths.
  Every entry mutation also reads this root, so a first change cannot
  race past sealing. Late no-op read or ack receipts are self-contained
  status only. Keep them through expiry independently of content. Replay
  never reopens a thread. Preserve keyset cursors and sequence positions
  across routine cleanup. Skip sealed roots even mid-page. Never bump
  a participant's access revision for unrelated cleanup. Remove entries
  before their messages and root last.
  In each batch read and delete up to 20 items, update progress and refund
  the exact charge once in the same transaction. Budget one extra root
  read and update per eligibility page and seal, plus one root and one
  budget read and update per deletion batch beyond item operations.
  Count the final root only once as a read and delete instead of an
  update. Also count any grant evidence reads. Resume after crashes.
  Keep linked corrections independently authorized, with an unavailable
  link after expiry. Expired requests and proofs use separate bounded
  shard sweeps at one candidate read and one delete each, with transactional
  eligibility checks. A sweeper delay never extends validity. No automatic
  cascading deletion. Inventory, owner-approved deletion manifest and
  tested recovery are prerequisites for any deletion, including expiry.
- **Recovery.** Propose a 30-day encrypted recovery window, restricted
  access and tested restores in isolation. Backups alone cannot prove
  zero loss. Require authoritative durable recovery through the last
  durable commit **even if its response was lost**, including grants,
  spent proofs, requests, budget
  changes, sequence high-water marks and deletions. Fence old writers,
  compare with independent durable continuity evidence, replay intervening
  changes and erasures, reconcile Spaceus and Hub blocks and reset streams
  and cursors. No resurrection from backups. If only nonce continuity is
  missing, invalidate every prior grant, proof and challenge and wait
  through maximum validity plus skew before reauthorization. If mail,
  revocation, key retirement or deletion continuity is uncertain, stay
  closed. No accepted data loss allowance and no promised recovery time
  until proven. The recovery mechanism requires separate operational
  qualification before production.

## Evidence required before enablement

1. Run the same DALgo conformance suite for WB and Cockpit against the
   deployment driver. Race 100 duplicate sends through two gateways,
   crash before and after each commit, rotate a handle away and back,
   race expiry and revocation in both orders. Expect zero or one complete
   result, no grant revival and no second send after cleanup or restore.
2. Race joins, suspension, disconnected checkout owners and grant loss
   with 32-party commits. Reject 33. Pause the group **before** its atomic
   commit, deliver direct mail, then resume the group. The new sequence
   follows the direct one. Exercise the architecture's late-delivery
   scenario without any accepted-but-invisible interval. Verify every
   participant sees all or none and no new join reads old mail.
3. Race answer against cancel at full capacity and lost parent grants.
   Check the surviving actor, one terminal message, counters and refunds.
   Compare authorized summaries with full drains across grant changes,
   concurrent ack and a new high sequence. Test an all-filtered page,
   interrupted listener, sibling chats, expired cursors and a lost hint.
4. Measure transaction bytes, index entries, attempts, document operations,
   storage, tail latency, hot actors, reconnect storms and proof cleanup
   at the stated envelope. Demonstrate zero idle mailbox queries. Interrupt
   every cleanup batch and restore from before a deletion. Prove no gap,
   double refund or restored access. Restore after commit before response
   and recover the same receipt through a new approved binding for the
   same agent. Deny its predecessor's exact-session mail. Exercise many
   sibling agents while their owner receives mail and while the parent
   agent mailbox is hot. For a proposed go/no-go test run the stated
   hot workload for ten minutes. Require zero lost commits or duplicate
   effects, under 1% failed or throttled dispatches and p99 commit
   latency under two seconds. If missed, withhold that capacity claim
   and requalify at a lower approved rate or revisit counter separation.
   Race final handle, scope and membership slots and reject self-mail
   through aliases. Verify exact budget conservation, owner lookup after
   disabling a parent, mention privacy and correction-link visibility. Replace a lost
   signer at 100,000 live actors
   during sustained enrollment churn. Recover an unresolved checkout
   fence after eight days with no request receipt and race a delayed
   permit issue. Block deployment on missing evidence.

**Owner decision requested after review.** Accept or amend the nine record
kinds, indexes, mailbox selection, atomic group limit, retry and proof windows, capacity
policy, retention and recovery targets as design only. A change to this
layout comes back for approval. Implementation, infrastructure, migration,
deletion and production activation remain separate decisions.
