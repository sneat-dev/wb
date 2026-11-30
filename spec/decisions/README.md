---
format: https://specscore.md/decisions-index-specification
---

# Decisions

## Decisions

| # | Decision | Status | Date | Tags | Affected |
|---|----------|--------|------|------|----------|
| [0001](0001-archive-clean-untracked-deletion.md) | Archive clean deletes explicitly authorised untracked paths | Approved | 2026-08-29 | archived-clone-cleanup,issue-210 | [Archived Clone Cleanup](../features/archived-clone-cleanup/README.md) |
| [0002](0002-bench-open-source-and-self-hosting.md) | Bench is open source inside wb and self-hosts as wb serve | Approved | 2026-09-11 | bench,open-source,self-hosting,github-app,license | [GitHub App Repository Events](../features/github-app-repository-events/README.md), [Remote State](../features/remote-state/README.md), [Agent SDLC Throughput](../features/agent-sdlc-throughput/README.md) |
| [0003](0003-peer-transport-and-journal.md) | Peers connect over a WebSocket session on the hub's existing event journal | Draft | 2026-09-18 | peers,transport,websocket,journal,hub | [Peer connectivity](../features/peer-connectivity/README.md), [GitHub App Repository Events](../features/github-app-repository-events/README.md), [Self-hosted bench](../features/self-hosted-bench/README.md) |
| [0004](0004-agent-execution-one-engine.md) | Agent execution uses one engine, inherited leases, and additive records | Approved | 2026-10-24 | agent-execution,agent-dispatch,harnesses,experiments | [Agent Execution](../features/agent-execution/README.md), [Agent Dispatch](../features/agent-dispatch/README.md), [Worktree Lifecycle](../features/worktree-lifecycle/README.md) |
| [0005](0005-sneat-dev-console.md) | Sneat Dev Console is the hosted fleet overview; Cockpit stays the one-machine view | Draft | 2026-11-27 | console,cockpit,bench,hosted,teams,spaces,privacy,open-source | [Console Connect](../features/console-connect/README.md), [Remote State](../features/remote-state/README.md), [Cockpit](../features/cockpit/README.md), [Cockpit Views](../features/cockpit-views/README.md), [Self-hosted bench](../features/self-hosted-bench/README.md) |

## Open Questions

None at this time.

---
*This document follows the https://specscore.md/decisions-index-specification*
