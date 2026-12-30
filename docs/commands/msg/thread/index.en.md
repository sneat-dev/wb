---
command: wb msg thread
---

## What it is for
<!-- section: what-it-is-for -->

Show the authorized messages in one conversation.

## When to use it
<!-- section: when-to-use-it -->

Use a local MessageBoard worktree or an explicitly configured isolated shared board.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg thread MESSAGE_ID --board local --worktree . --format json
```

## Pitfalls
<!-- section: pitfalls -->

Use the same filter when continuing from a page cursor. Ordinary local cleanup can remove eligible replies from a visible conversation. The root stays accessible while any reply remains.
