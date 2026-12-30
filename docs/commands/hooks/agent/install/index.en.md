---
command: wb hooks agent install
---

## What it is for
<!-- section: what-it-is-for -->

Install the Claude Code pre-tool-use guard or add unread inbox reminders for Codex or Claude Code. Each installation preserves unrelated settings and existing hooks.

## When to use it
<!-- section: when-to-use-it -->

Use the plain command to install the Claude Code guard. Select one harness with `--inbox` to add `wb hooks agent inbox` to its startup, prompt and post-tool events. Repeat for the other harness if needed.

## Example
<!-- section: example -->

```sh
wb hooks agent install --inbox codex
wb hooks agent install --inbox claude
```

Open a new session. In Codex, review the three commands in `/hooks` before trusting them. A fresh Codex registration uses `CODEX_THREAD_ID` when available. Reminders require a matching registered thread.

## Pitfalls
<!-- section: pitfalls -->

Keep `--dry-run` output private because it includes the complete settings document. For a symlink, pass the real file with `--settings`. If you pin a workspace with an absolute `--projects-root`, select that same root when reading mail.
