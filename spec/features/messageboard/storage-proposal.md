# WB MessageBoard · DALgo storage proposal

**For owner review · 29 December 2026 · no layout approved**

This is an approval exhibit for the [draft feature](README.md). It proposes a layout for review. It grants no authority to implement, provision, migrate or delete anything. The feature remains unchanged. Examples use invented identities and shortened IDs.

## What the owner would be approving

A build agent asks Mira whether to keep an alias. She sees one blocker in Cockpit, reads the question, answers once and the agent's authorized successor sees the result. A worktree broadcast is a new message. It shares none of this private exchange by default.

- One board per space in the existing **workbench** extension. One independent local board per WB projects root and OS owner. An explicit board selects exactly one authority.
- Store text once. Keep the question and its current status together. An answer is a separate message. Give each participant a small, ordered reference for history and independent inbox state.
- Commit delivery together for **up to 32 participants including the sender**. Reject larger audiences in full. No partial success or background delivery queue. Start with pages of 20.
- Use Firestore through DALgo on hosted boards. Qualify SQLite through DALgo for local use. Keep the logical model and tests common. Neither driver has been qualified for this feature.
- Preserve history and retry evidence during a bounded pilot. No automatic expiry of mail. The budget and retention decision below limits this proposal's scope.

### Why these boundaries

The registry includes `spaces` and `workbench`. Cockpit displays this data and owns its existing machine enrollment. Its [backend](https://github.com/sneat-dev/cockpit/tree/d5cbc6a2796167ccc277aa4b29a61ecfc9e70893/backend) already checks space membership. Reuse shared account, Spaceus and Contactus checks, authenticated machine evidence and shared notification delivery. Keep grants, agent delegation and message access distinct. A machine or space role alone cannot read a conversation. No second Cockpit inbox, contact database, notification queue or conversation text in machine snapshots. Reuse the shared notification service only for opaque hints. An outage there cannot undo delivery.

The [Hub DALgo adapter](../../../api/githubapp/dalgostore/dalgostore.go) offers equality queries and single-document atomic updates. The board needs a dedicated DALgo repository with serializable multi-record transactions, ordered ranges and conditional creation. The existing [local coordination store](../../../internal/worktreecollab/store.go) remains the authority for local joins and ownership. Its bounded per-checkout file is unsuitable as a cross-space or shared inbox.

Putting all replies and read flags on one thread would save reads on tiny threads but grow a contested document. Copying bodies into each inbox would make a 31-recipient broadcast of a 64 KiB body consume 2 MiB of text including the author's copy. A reference costs an extra lookup when displaying a message and keeps exactly one body.

## Exact proposed records

Hosted prefix **B** = `spaces/{spaceID}/ext/workbench`, e.g. `spaces/studio7/ext/workbench`. B is a path prefix, with no board-wide mutable document. The `workbench` prefix on each collection keeps its indexes and exemptions specific to this extension. Board identity includes deployment and space. Never resolve just an ID across boards.

The following eight record kinds include all new board records. Each example is one logical DALgo value, in compact notation. Times are UTC instants, sequences are positive 64-bit integers, IDs are opaque and safe as one path segment. Indexable IDs are at most 128 ASCII bytes. Store a schema revision on each value. Omit inapplicable optional fields. Text, lists and private metadata are never part of document keys.

| Relative document path under B | Example key and value | Why separate or embedded |
| --- | --- | --- |
| `workbenchActors/{actorID}` | `a7 → {kind:agent, owner:u4, name:builder, status:active, grant:g9, lastSeq:83}` | Durable mailbox identity. One small sequence counter per actor avoids a global send lock. A human uses a stable UID-derived key. Each logical agent and exact session has a non-recycled, distinct ID. |
| `workbenchHandles/{normalizedHandle}` | `builder → {actor:a7, state:reserved}` | A unique lookup by normalized handle for humans and agents. Create atomically with the actor. No session handles. Retain the reservation after retirement. |
| `workbenchChallenges/{challengeID}` | `c8 → {purpose:bind, agent:a7, session:s3, machine:m2, owner:u4, request:r2, expires:2026-12-29T11:05Z, state:used}` | Short-lived single-use proof state. Separate from long-lived identities. Never store a bearer secret or a question body here. |
| `workbenchScopes/{scopeID}` | `w4 → {kind:worktree, ref:checkout71, owner:s3, revision:19, sourceRevision:42, state:active}` | One per enrolled worktree, task, repository, effort or channel. Bind the typed stable source ID uniquely. No participant array on this record. |
| `workbenchScopes/{scopeID}/workbenchMembers/{actorID}` | `w4 / s3 → {status:joined, role:sender, join:j6, grant:g3, joinedAt:2026-12-29T10:12Z}` | One membership per actor per scope. Requested, granted, joined, left and revoked are states of this same record. Replace join ID on readmission. |
| `workbenchMessages/{messageID}` | `q7 → {thread:q7, kind:question, author:a7, session:s3, at:2026-12-29T11:00Z, body:"Keep the alias?", audience:[a7@g9,h5@g4], task:t9, assignee:h5, assigneeGrant:g4, blocking:true, choices:["Keep","Remove"], recommended:"Remove", state:pending}` | Root ID is thread ID. Store bounded options and the frozen audience on the root once. A reply is another document. Only the terminal decision summary may change on a question. |
| `workbenchActors/{actorID}/workbenchEntries/{messageID}` | `h5 / q7 → {seq:14, thread:q7, direction:in, pendingAck:true, unread:true, reason:assigned, task:t9, at:2026-12-29T11:00Z}` | One pointer per participant, including an outgoing history pointer for the author. Sequence is local to this actor. Read and ack touch only this actor's pointer. No content or mutable decision copy. |
| `workbenchRequests/{requestID}` | `r7 → {actor:a7, operation:ask, inputDigest:d7, result:q7, outcome:committed, at:2026-12-29T11:00Z}` | Durable retry lookup independent of mutable message or membership state. One per successful keyed mutation. Keep the original result, digest and necessary receipt facts, never a second body. |

### Variants and bounds

- `workbenchActors/h5` = `{kind:human, uid:u5, name:mira, grant:g4, status:active, lastSeq:14, open:2, blocking:1}`. `workbenchActors/s3` = `{kind:session, agent:a7, owner:u4, machine:m2, delegation:b6, grant:g3, status:active, lastSeq:7}`. A session row is its binding. Revoking a session stops its access to the agent without revoking the agent itself. No private session mail transfers. Normalize handles to lowercase ASCII, 1–40 letters, digits or hyphens, and refuse collisions.
- An answer `m8` = `{thread:q7, kind:answer, author:h5, body:"Remove", at:2026-12-29T11:04Z}`. The same commit changes q7 to `{state:answered, terminal:m8, decidedBy:h5, decidedAt:2026-12-29T11:04Z}` alongside its existing fields. Cancellation follows the same shape. Store the answer text only on m8. A correction starts another private root with an authorized link.
- A broadcast root `m9` = `{thread:m9, kind:broadcast, author:s3, scope:w4, revision:19, audience:[s3@g3/j6,s8@g8/j7], body:"Rebase after lunch", at:2026-12-29T11:08Z}`. Audience entries encode immutable actor, grant and applicable join IDs. These are frozen once by the sender, never a live roster or a set of per-person flags. Context and delivery scope are independent. A private question about w4 has no w4 membership requirement and is never included in the group's history.
- A channel uses the same scope/member paths. A channel root records its channel and the participating join IDs. New members see subsequent roots only. To avoid exposing older context, replies are visible only to still-authorized members who can see that root. Unlike a broadcast, a channel conversation can continue among remaining readers. No mention expands visibility.
- A human confirmation uses `workbenchChallenges/c9` = `{purpose:answer, human:h5, question:q7, actionDigest:d8, request:r8, expires:2026-12-29T11:09Z, state:confirmed}`. Bind board, authenticated initiator, device, exact payload and operation. A read session uses purpose `read` with its approved scope. Deny expired or consumed proofs regardless of cleanup. Five minutes to redeem. Secrets remain with the identity service.
- Store at most 64 KiB of UTF-8 body, 10 choices of 256 bytes each, 32 audience entries, 32 mention IDs and one opaque ID per context kind. Cap the encoded message at 96 KiB, actor and control records at 4 KiB, request at 16 KiB and entry at 2 KiB. Check encoded sizes before any write. Disable body, options, audience, challenge material, receipt details and arbitrary metadata indexing. No arbitrary maps of people.

## Transactions and access

All shared operations use the authenticated service behind sneat-go. Deny direct client database access to these paths. Resolve the space and caller from verified credentials. An agent process cannot use a human session. Verify current membership, owner, delegation, machine and relevant scope access on every operation, including retries, history, counts and delivery hints. Bind durable grants to a non-reusable membership incarnation. Revocation or departure invalidates the old grant immediately. A recreated identity cannot recover it. If the identity provider cannot prove current authorization and continuity at commit or return, fail closed. No client-supplied actor, revision or label is authority.

1. **Register and join.** Create the handle reservation and actor together. Confirm pairing or checkout enrollment independently in Cockpit. Redeem binding proof with session creation in one transaction. Each join, leave, removal or grant change updates the member and increments its scope revision atomically. Use a fresh join ID even when a member reuses a handle. Only membership changes contend on that scope. Cap active memberships per scope at 32. Serialize competing admissions by reading the scope and checking joined membership before updating the revision. Disabled or pending members do not consume a delivery slot.
2. **Submit once.** Generate a stable key before submission unless supplied, returning it to the caller before an uncertain network round trip. Use a caller-supplied key when the client cannot preserve a generated one across a crash. An interactive client must provide a recoverable receipt key before dispatch and must not silently retry with a new one. Derive a fixed-length request ID from the board, authenticated actor and length-delimited key. Compare a canonical input digest covering the operation, audience selector, exact bytes, requested context, options and immutable inputs. Check the request before expanding any roster. Reject changed input. Recheck access before returning even a prior result. An exact authorized retry uses the original outcome without executing again or consuming another challenge.
3. **Resolve and commit.** Read all inputs before writes. Resolve a private address or read the authoritative scope plus at most 33 joined members, rejecting overflow, unknown or incomplete participation. A shared checkout requires an owner-confirmed current revision that cannot change unnoticed during acceptance. Refuse when stale. Include joined offline sessions. Deduplicate by session ID, exclude the sender from recipients and refuse zero recipients. Verify all grants. Bound the total participant set including the author at 32. For each participant read the actor, increment its sequence once and create its entry. Outgoing entries have both inbox flags false. Create the message and request in the same transaction. Durable commit means every inbox reference exists. No partial fan-out, pending transfer or async repair. A failed commit delivers nothing. Send optional wake hints only after commit, keyed by actor and message. A hint is never an acknowledgement.
4. **Reply or decide.** Read the root and revalidate the frozen audience. A revoked broadcast member immediately loses access, including outstanding deliveries. Preserve evidence and remaining readers' history, but refuse all further replies on that broadcast. Joining alone changes nothing. For questions enforce exactly the requester and assignee on all views. Only the assignee answers and only the requester cancels. In one transaction check pending, consume any required confirmation, append the terminal message, update the question, advance both actors, create both entries and record the request. A concurrent loser gets the authorized result and no writes. Clarification never resolves a question.
5. **Consume.** Read sets unread false. Ack records consumption and clears both flags on that exact entry. Preserve the first timestamps. Neither changes another entry, a decision or a cursor. New keys for the same effect may add receipts. Notification dismissal is a read. Authorization always precedes rendering, including snippets and contextual links. Departure suppresses entries at read time without mass rewrites.

## Reading without gaps

The caller's entry sequence orders its history, including its own posts. Incrementing that actor in the same commit serializes concurrent deliveries even with identical clocks. Never sort a resumable feed by client time. All members common to two sends see those sends in the same relative order. No global sequence is required.

- Capture the actor's high sequence H and the first inbox page in a consistent read. A page continuation binds the same upper bound and last examined sequence. Use keyset pagination. Later pages exclude newer arrivals and recheck current flags and access. A continuation is not a frozen copy of read state. Never mark a delivery consumed by paging.
- A separate activity cursor resumes strictly after H, even for an empty inbox. Bind both cursors to board, actor, authorization generation, operation and exact filters. Protect against tampering. Reject a changed filter and explicitly resync on expiry. An inbox limited to one checkout never advances another subscription. A fresh general wait starts at the current end. A decision wait checks the root before sleeping. Cancellation is a distinct outcome.
- Subscribe before the final catch-up read. Share one change signal per active actor per service process. On signal or reconnect, read the durable range and advance only through events actually covered. Recheck authorization before returning content. Invalidate active waits on revocation. A timeout checks for missed commits before returning a safe cursor. Require reliable commit and revocation signals or a shared change listener. Do not query per idle client on a timer. An optional push hint is never the source of truth.
- Search uses case-folded literal matching on at most 20 authorized candidate bodies per step. Return a continuation even if all candidates are filtered out. No unbounded scan per call, external text index or public counts. History, blocker lists and threads follow the same bounded rule. Do not return an inaccessible candidate's ID, text, count or reason. Clients see opaque continuations.
- Query pending questions by assignee and state. Cap open assignments at 128 per assignee. Use small exact open and blocking counters on the assignee actor. Update them within the existing sequence write on ask and terminal transitions. Each pending question counts once for Needs attention. Bind the counters to the actor grant and scope pending queries by that same grant. Revoking the assignee grant closes access to that generation and resets its counters. Never decrement a replacement grant's counters on an old question. Closing, reading an inbox or viewing a session never adds a second question. A pending question stays visible to an authorized assignee even when its requester disconnects. Pending counts and pages must agree within a snapshot.

### Required access paths

All indexes are collection scoped. Leading equality fields precede the ordered field. Unique IDs serve point reads. Use ascending order and reverse scans where available, with explicit descending mirrors only for drivers that need them. Add no collection-group queries, implicit full-text index or automatic TTL.

| Collection | Secondary keys in order | Job |
| --- | --- | --- |
| workbenchActors | `owner, kind, status, actorID` | List a human's bindings, bounded by key |
| workbenchHandles, workbenchChallenges, workbenchRequests | none | Direct lookup by normalized handle, challenge ID or request ID |
| workbenchScopes | `kind, state, scopeID` | Authorized channel or scope selection |
| workbenchMembers | `status, actorID` within one scope | Roster with overflow detection |
| workbenchMessages | `assignee, assigneeGrant, state, messageID` | Pending assignments and blocking subset |
| workbenchEntries | `seq`, `pendingAck, seq`, `pendingAck, unread, seq` and those same three with `worktree` first | History, inbox, unread and their checkout variants |
| workbenchEntries | one pair `field, seq` for each of thread, repo, task, effort and initiatingSession | Threads, scoped history and session questions |

ID columns in this table mean the document key. References, scope and initiating session come from the original root on each entry. An initiating session filter never grants access. For additional filter combinations select one listed range and apply the remaining filters to bounded candidates. Activity catch-up uses the sequence range, checking visibility and requested flags at read time. Use order-preserving integer comparisons and key tie-breaks. No offsets. Validate exact missing-field, reverse-order, transaction-query and pagination semantics on each adapter before enabling it.

## Cost to operate

These are logical record operations per successful attempt, including the missing receipt lookup. They are estimates for design review, not measured provider charges. Counts assume resolved IDs, one read per actor even if also the sender, no self-send and no cached board documents. P counts distinct participants including author. K counts candidate entries. For hosted access add the authority costs below.

| Action | Board reads | Board writes | Typical → upper example (reads / writes) |
| --- | ---: | ---: | --- |
| Register actor and reserve handle | 3 | 3 | 3 / 3 |
| Issue challenge, then confirm, then consume with session creation | 2 + 2 + 4 | 2 + 2 + 3 | 8 / 7 across the three actions |
| Create a scope or channel | 2 | 2 | 2 / 2 |
| Admit a member with N already joined | 4 + N | 3 | N=4 gives 8 / 3, N=31 gives 35 / 3 |
| Leave or remove | 4 | 3 | 4 / 3 |
| Direct send to one recipient | 3 | 6 | 3 / 6 |
| Ask, with open-assignment check | 3 | 6 | 3 / 6, reject when the assignee already has 128 open |
| Direct reply | 4 | 6 | 4 / 6 |
| Answer or cancel in Cockpit | 4 | 7 | 4 / 7 |
| Broadcast or channel post with sender in roster | 2 + 2P | 2 + 2P | P=5 gives 12 / 12, P=32 gives 66 / 66 |
| Broadcast reply with unchanged membership | 3 + 2P | 2 + 2P | P=5 gives 13 / 12, P=32 gives 67 / 66 |
| Retry with existing receipt | 1 + authorization | 0 | Add a root lookup when required |
| List private root messages with bodies | 1 + 2K | 0 | K=5 gives 11 / 0, K=20 gives 41 / 0 |
| Pending and blocking counts | 1 | 0 | 1 / 0 for both totals |
| Pending question page | 1 + K | 0 | K=2 gives 3 / 0, K=20 gives 21 / 0 |
| Read or ack a private root | 4 | 2 | 4 / 2 including receipt |
| Start or resume general activity wait | 1 + K | 0 | Idle start 1 / 0, 20 pointers 21 / 0 before hydration |

Accounting assumptions and worst cases:

- Each new post costs one message, one receipt and P pairs of actor increments and entries. The terminal action also updates the original question. Handle resolution adds one read. Proof redemption for a human CLI action adds one read and one write in the action transaction, after separate issue and confirmation. A fulfilled retry cannot re-consume it. A channel reply checks at most the original participant set, then writes only for current readers.
- Add a root read for each distinct reply thread whose root is not already loaded. Add at most one membership and one scope read per group candidate for viewer authorization. Thus 20 unrelated group replies with bodies can take up to 101 board reads (1 + 20 × 5). A count alone loads no entry bodies. Listing one administrative page costs up to 20 results plus current access checks. The costs above exclude reads of existing checkout state, consent, machine credentials and identity authority. Reuse verified inputs within the transaction, never stale authorization from an earlier request.
- Model current space membership using the [Cockpit role check](https://github.com/sneat-dev/cockpit/blob/d5cbc6a2796167ccc277aa4b29a61ecfc9e70893/backend/README.md#sneat-space-role-mapping). Budget two shared documents plus one per distinct owner U, before any additional delegation or machine evidence. For five actors with two owners this adds four reads. At 32 distinct owners it adds 34. A logical agent acting via a session needs its session binding read if not already loaded. For sessions acting for logical agents, also budget one parent actor read per distinct parent not already loaded. If another provider cannot share the same authorization boundary, require a transactionally valid gate or refuse. Measure those additional reads in qualification.
- These counts exclude contention retries, empty-query minimum charges, index-entry reads, listener reconnects, and outside notification transport. Charge an additional query minimum on Firestore when no documents match. Measure both attempts and committed operations. See [Firestore pricing](https://firebase.google.com/docs/firestore/pricing), [document and request quotas](https://firebase.google.com/docs/firestore/quotas) and [index practices](https://firebase.google.com/docs/firestore/best-practices).

### Scale, retention and failure limits

| Illustrative workload | Messages | Entries | Board writes for initial sends | Raw data estimate |
| --- | ---: | ---: | ---: | ---: |
| 900 direct and 100 four-recipient broadcasts | 1,000 | 2,300 | 6,600 | 3,150 KiB |
| 90,000 direct and 10,000 four-recipient broadcasts | 100,000 | 230,000 | 660,000 | 315,000 KiB |
| 100,000 broadcasts of 31 recipients each | 100,000 | 3,200,000 | 6,600,000 | 1,800,000 KiB |

Assume 1.5 KiB per message including metadata, 0.5 KiB per receipt and 0.5 KiB per entry. Actor rows are updated in place. These are size scenarios, not measurements or upper bounds. They exclude indexing, administrative records, subsequent receipts and backups. With 100,000 maximum-size broadcasts the message, request and entry budgets alone reach 17,600,000 KiB. Each separate read and ack adds two writes and one retained request. One search of 100,000 candidates could require 5,000 separate steps. No promise of instant full-text search.

**Pilot proposal.** Retain messages, memberships, reservations, proofs and retry evidence for the pilot with no automatic deletion. Stop expanding the pilot at the first of 30 days, 100,000 posts or 2 GiB of logical records, and review actual usage with the owner. Treat these as operating thresholds, with alerts at 80%, not a transactional quota. Pause new admissions and new questions at the threshold. Reserve capacity to finish existing decisions, acknowledge mail, revoke access and recover. Do not enable general production usage until a separately approved retention and erasure policy covers every record and backup. Expiration of a challenge removes authority, independent of physical deletion.

The cost of one send grows with recipients, never with prior messages. History, entries and requests grow with activity, memberships with people and scopes, and proofs with attempts. Rate-limit proof creation, unauthorized queries and retries. The most likely bottlenecks are a very busy actor counter and rapid roster churn. Reject overload with an explicit retryable failure and no partial writes. Benchmark one hot actor, 32 overlapping recipients, contention retries, crash after commit, filtered waits and pagination at 100,000 messages. Measure operation counts, bytes including indexes, conflict rates and tail latency. Larger groups or sharded delivery need another layout review.

## Local storage and cutover

Propose a private SQLite file `<projects-root>/.wb/messageboard/board.sqlite` with OS-owner-only directory, database, journal and sidecars. One per local board. No mirror or automatic sync. Via [dalgo2sqlite](https://github.com/dal-go/dalgo2sqlite/tree/5801ffec1b9804de5b776ff0aacf6be5a733dacd) map each used collection to a table of the same name with an explicit primary key, typed indexed columns and bounded payload. No path emulation by string concatenation. Local uses actor ID, message ID and request ID primary keys and composite entry key `(actorID,messageID)` with actor first in its secondary indexes. Only session actors and joined worktree peer mail are available locally. No local handles, agent binding service, shared scopes, human questions or challenge tables. Keep local checkout identity as a typed reference. The existing coordination lock and membership snapshot govern local membership, owner notices and checkout identity. Validate membership while holding the lock through commit. A shared-client retry receipt never authorizes a local operation.

[dalgo2firestore](https://github.com/dal-go/dalgo2firestore/tree/c4741098343de645653acde6c953dd2fccf58cf4) and SQLite must pass the same applicable contract suite. A local change signal must work across processes. Test concurrent writers and real process termination, transaction retry, monotonic sequence and out-of-order ack. No fallback to memory, unqualified inGitDB or an unverified remote driver.

**No migration is authorized.** Before proposing a conversion, inventory each installation without collecting bodies. Preserve checkout identity, original IDs, exact request equivalence, receipts, pending mail, consumed positions, ownership notices and existing limits of 128 pending items per peer and 4,096 stored requests per checkout. A separate proposal must prove durable fencing of old writers, reconcile both stores after failure, preserve older data that exceeds new bounds and demonstrate rollback before switching authority. If any writer cannot be fenced, refuse. No destructive cleanup follows layout approval.

## Open Questions

Does the owner approve this bounded layout and pilot policy for the draft feature? Record the owner's exact response and date separately in the feature after review. A change to the layout needs renewed approval.
