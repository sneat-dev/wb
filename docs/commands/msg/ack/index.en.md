---
command: wb msg ack
---

## What it is for
<!-- section: what-it-is-for -->

Acknowledge consumption of one mail item addressed to your session.

## When to use it
<!-- section: when-to-use-it -->

Use the ID returned by inbox. You can acknowledge items out of order.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg ack MESSAGE_ID --board local --worktree .
```

## Pitfalls
<!-- section: pitfalls -->

Acknowledging records consumption. Task completion and decision resolution are separate actions. To make ordinary local mail eligible for retention cleanup, every recipient also needs to mark it read with `wb msg read`. Cleanup can begin 90 days after the final acknowledgement.

On an isolated shared board, use the question ID and optionally set `--entry` to the exact delivered message ID.
