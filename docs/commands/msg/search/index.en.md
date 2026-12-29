---
command: wb msg search
---

## What it is for
<!-- section: what-it-is-for -->

Find matching messages in the history your session can access.

## When to use it
<!-- section: when-to-use-it -->

This command is part of the isolated pilot.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg search "checks passed" --board local --worktree . --format json
```

## Pitfalls
<!-- section: pitfalls -->

A search is scoped to the same authorized messages as history.
