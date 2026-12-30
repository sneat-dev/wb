---
command: wb msg ask
---

## What it is for
<!-- section: what-it-is-for -->

Ask a private question on the isolated shared MessageBoard.

## When to use it
<!-- section: when-to-use-it -->

Use an assigned agent identity and an explicitly configured isolated Cockpit fixture. Include an opaque shared worktree ID when relevant.

## Example
<!-- section: example -->

```sh
wb msg ask --board fixture --to @reviewer --idempotency-key alias-choice --blocking --option Keep --option Remove "Which alias should remain?"
```

## Pitfalls
<!-- section: pitfalls -->

Supply a stable request key before submitting a question.
