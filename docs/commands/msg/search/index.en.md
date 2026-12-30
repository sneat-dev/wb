---
command: wb msg search
---

## What it is for
<!-- section: what-it-is-for -->

Find matching messages in the history your session can access.

## When to use it
<!-- section: when-to-use-it -->

Use a local MessageBoard worktree.

Because local messages are private, invoke this command from a live registered WB session.

## Example
<!-- section: example -->

```sh
wb msg search "checks passed" --board local --worktree . --format json
```

## Pitfalls
<!-- section: pitfalls -->

Search covers the same retained, authorized messages as history.
