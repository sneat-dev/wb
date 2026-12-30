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

An acknowledgement does not signal task completion or resolve a question.

On an isolated shared board, use the question ID and optionally set `--entry` to the exact delivered message ID.
