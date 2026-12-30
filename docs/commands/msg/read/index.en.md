---
command: wb msg read
---

## What it is for
<!-- section: what-it-is-for -->

Mark a message read without consuming it.

## When to use it
<!-- section: when-to-use-it -->

Use a local MessageBoard worktree or an explicitly configured isolated shared board.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg read MESSAGE_ID --board local --worktree .
```

## Pitfalls
<!-- section: pitfalls -->

Use `wb msg ack` when you are ready to acknowledge consumption. Ordinary local mail stays available until every recipient has read and acknowledged it and the final acknowledgement is at least 90 days old.

On an isolated shared board, use the question ID and optionally set `--entry` to the exact delivered message ID.
