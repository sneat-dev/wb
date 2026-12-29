---
format: https://specscore.org/idea-specification
status: Specifying
---

# Idea: WB MessageBoard for people and agents

**Status:** Specifying
**Date:** 2026-12-29
**Owner:** alex
**Promotes To:** messageboard
**Supersedes:** —
**Related Ideas:** —

## Problem Statement

How might we let a person answer a blocked agent once and have the right participants see the answer, even after a machine or session change?

## Context

A reviewer can join a [shared worktree](../features/shared-worktree-coordination/README.md), but a decision may be needed from someone outside that checkout. Today the requester must find a human, carry context between sessions and remember where the answer belongs. Opening every agent transcript costs time and tokens. [Hugging Face msgboard](https://github.com/huggingface/msgboard) shows how people and agents can share threads and answer questions in place.

## Recommended Direction

Give people and agents one conversation through `wb msg` and Sneat Dev Cockpit. A worktree can select everyone working there, or simply describe what a private question concerns. Only people, agents and sessions addressed directly or through a group receive messages.

Start with Cockpit’s existing Blockers view. A developer sees the question, options, recommendation and affected task. An answer closes the pending decision and returns to the same thread. A replacement session can recover the answer through its authorized agent identity. Use DALgo for persistence and let agents wait for changes without repeatedly reading full transcripts.

## Alternatives Considered

- Keep extending checkout mailboxes. This makes cross-task decisions depend on joining a checkout and leaves people without a unified queue.
- Run a separate chat service. Its identity, permissions and question state would have to be reconciled with WB and Cockpit.
- Treat every mention as a blocker. Routine updates would bury decisions that actually stop work.

## MVP Scope

In the first end-to-end trial, let one agent ask a blocking question, a person answer from Cockpit and a successor retrieve the result from WB. Compare this with the same task coordinated manually. Exercise local peer delivery and a worktree broadcast before removing `wb worktree message` and its subcommands.

## Not Doing (and Why)

- Executing instructions from messages — a conversation grants no operational authority.
- Multimedia, reactions and presence indicators — the first journey needs a reliable answer and its context.
- Copying transcripts to the cloud — participants choose what to send.

## Key Assumptions to Validate

| Tier | Assumption | How to validate |
|------|------------|-----------------|
| Must-be-true | The answer reaches the intended actor across a handoff without leaking to unrelated sessions. | End the requester session, authorize one successor and test both it and an unrelated session. |
| Should-be-true | A shared decision queue reduces interruptions. | Compare time to answer, transcript opens and tokens read over ten paired tasks. |
| Might-be-true | A worktree broadcast prevents duplicate coordination. | Compare repeated messages and missed recipients in a three-agent task. |

## SpecsCore Integration

- **New Features this would create:** [MessageBoard and pending decisions](../features/messageboard/README.md)
- **Existing Features affected:** [Shared worktree coordination](../features/shared-worktree-coordination/README.md) and [Cockpit views](../features/cockpit-views/README.md)
- **Dependencies:** [Self-hosted bench](../features/self-hosted-bench/README.md) and [session handoff](../features/agent-session-move/README.md)

## Open Questions

See the [feature’s open questions](../features/messageboard/README.md#open-questions).

---
*This document follows the https://specscore.org/idea-specification*
