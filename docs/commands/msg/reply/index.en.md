---
command: wb msg reply
---

## What it is for
<!-- section: what-it-is-for -->

Add a message to the selected private conversation.

## When to use it
<!-- section: when-to-use-it -->

This command is part of the isolated pilot.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg reply MESSAGE_ID --board local --worktree . "Ready for review."
```

## Pitfalls
<!-- section: pitfalls -->

Replies retain the original audience and refuse if the conversation access changed.
