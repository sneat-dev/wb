---
command: wb msg wait
---

## What it is for
<!-- section: what-it-is-for -->

Block for new eligible activity until the timeout expires.

## When to use it
<!-- section: when-to-use-it -->

This command is part of the isolated pilot. Use the activity cursor returned by inbox or a prior wait.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg wait --board local --worktree . --cursor CURSOR --timeout 1m --format json
```

## Pitfalls
<!-- section: pitfalls -->

Use the same subscription as the cursor. Waiting never acknowledges mail.
