---
command: wb msg history
---

## What it is for
<!-- section: what-it-is-for -->

Browse the message history your session can access.

## When to use it
<!-- section: when-to-use-it -->

Use a local MessageBoard worktree or an explicitly configured isolated shared board.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg history --board local --worktree . --format json
```

## Pitfalls
<!-- section: pitfalls -->

Follow the returned page continuation for more results. Ordinary local history shows retained mail. Eligible expired items can disappear between pages.
