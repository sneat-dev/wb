---
command: wb msg remove
---

## What it is for
<!-- section: what-it-is-for -->

Remove a verified dead peer from the joined roster of a local MessageBoard checkout.

## When to use it
<!-- section: when-to-use-it -->

The current owner can remove a joined peer after the native process observer
confirms the exact enrolled process generation has exited. Pruning the registry
leaves the registered process generation proof available.

## Example
<!-- section: example -->

```sh
wb msg remove --board local --worktree . --session wbs-exited-peer
```

## Pitfalls
<!-- section: pitfalls -->

The command refuses live or uncertain peers and cannot remove the current
owner. A newly registered peer must join to receive future broadcasts. Its
new join does not grant access to earlier deliveries.
