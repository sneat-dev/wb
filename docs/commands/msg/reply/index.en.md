---
command: wb msg reply
---

## What it is for
<!-- section: what-it-is-for -->

Add a message to the selected private conversation.

## When to use it
<!-- section: when-to-use-it -->

Use a local MessageBoard worktree or an explicitly configured isolated shared board.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg reply MESSAGE_ID --board local --worktree . "Ready for review."
```

## Pitfalls
<!-- section: pitfalls -->

Use an explicit idempotency key before sending a shared reply. Replies retain the original audience and refuse if the conversation access changed.
