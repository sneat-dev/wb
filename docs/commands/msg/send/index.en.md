---
command: wb msg send
---

## What it is for
<!-- section: what-it-is-for -->

Deliver a private update to one joined worktree session.

## When to use it
<!-- section: when-to-use-it -->

Send a peer an update when a check finishes or when the next action changes. A worktree broadcast requires a MessageBoard worktree.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg send --board local --about-worktree . --to-session wbs-peer --idempotency-key check-summary --message-file -
```

## Pitfalls
<!-- section: pitfalls -->

Provide one text argument or one file path. A dash reads stdin. Reuse an explicit request key with the exact message bytes and recipient to recover a retained receipt. For 90 days after ordinary local message cleanup, the original key will reject retransmission. After its retry record is cleaned up, reusing that key can make a new delivery.
