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

Use an explicit idempotency key to retry a reply safely. Local replies retain the original audience and require a retained root message. After ordinary local cleanup, a reply key is protected from retransmission for at least 90 days. If the root expired, the command denies the reply before checking its key. If the root remains and the retry record is gone, the key can make a new delivery.
