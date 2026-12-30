---
command: wb msg inbox
---

## What it is for
<!-- section: what-it-is-for -->

List unacknowledged mail and the latest ownership notice for the selected checkout.

## When to use it
<!-- section: when-to-use-it -->

Inspect your pending worktree messages before acknowledging them. An empty text inbox is quiet.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg inbox --board local --worktree . --format json
```

## Pitfalls
<!-- section: pitfalls -->

Listing leaves each message’s read and acknowledgement state untouched. An ordinary local list can trigger cleanup of eligible history. Legacy inboxes have no separate read state for a pending delivery.

For the isolated shared board, use `wb msg inbox --board fixture --format json`.
Resume with the page token in `--page`. Shared inbox lists are unfiltered.
