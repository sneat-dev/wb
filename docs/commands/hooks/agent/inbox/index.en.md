---
command: wb hooks agent inbox
---

## What it is for
<!-- section: what-it-is-for -->

Give a registered agent a count of unread local MessageBoard deliveries across its current worktree memberships. The agent receives a short hint to run `wb msg inbox --unread`. The hook never includes the message text or changes its read or acknowledgement state.

## When to use it
<!-- section: when-to-use-it -->

Use `wb hooks agent install` to connect Codex or Claude Code. The harness invokes this command on SessionStart, UserPromptSubmit and PostToolUse. It sends a JSON event on standard input and receives additional context only for a new batch.

## Example
<!-- section: example -->

```sh
wb hooks agent inbox
```

The harness supplies the event. To read your own mail interactively, run `wb msg inbox --unread`.

## Pitfalls
<!-- section: pitfalls -->

An idle session receives no events. Missing registration, a mismatched Codex thread, or a busy cache can leave the hook silent. Keep checking the inbox at handoff and cleanup. An evicted cache entry can cause a repeat reminder.
